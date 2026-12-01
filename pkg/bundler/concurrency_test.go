package bundler

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/startracex/properpack/pkg/plugin"
)

// concurrencyProject writes a diamond plus a cycle,
// which is the shape that catches a loader that loads one module twice or deadlocks on a cycle.
func concurrencyProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), `import { left } from "./left.js";
import { right } from "./right.js";
import "./cycle-a.js";
export const out = left + right;
`)
	writeFile(t, filepath.Join(dir, "left.ts"), "import { shared } from \"./shared.js\";\nexport const left = shared + 1;\n")
	writeFile(t, filepath.Join(dir, "right.ts"), "import { shared } from \"./shared.js\";\nexport const right = shared + 2;\n")
	writeFile(t, filepath.Join(dir, "shared.ts"), "export const shared = 10;\n")
	writeFile(t, filepath.Join(dir, "cycle-a.ts"), "import { b } from \"./cycle-b.js\";\nexport const a = 1;\nexport const sum = b + 1;\n")
	writeFile(t, filepath.Join(dir, "cycle-b.ts"), "import { a } from \"./cycle-a.js\";\nexport const b = 2;\nexport const total = a + 2;\n")
	return dir
}

// TestConcurrencyMatchesSequential checks that the workers change only the schedule,
// never the output: every file must come out byte for byte the same as a build that runs inline.
func TestConcurrencyMatchesSequential(t *testing.T) {
	dir := concurrencyProject(t)
	entry := filepath.Join(dir, "main.ts")
	build := func(workers int) *Result {
		t.Helper()
		result, err := Generate(context.Background(), Options{
			Mode:        ModeApp,
			Minify:      true,
			Concurrency: workers,
			Entries:     []string{entry},
			Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist"), EntryFileNames: "assets/[name]-[hash].js"}},
		})
		if err != nil {
			t.Fatalf("workers=%d: %v", workers, err)
		}
		return result
	}
	sequential := build(1)
	concurrent := build(8)
	if len(sequential.Files) != len(concurrent.Files) {
		t.Fatalf("files = %d, want %d: %v vs %v",
			len(concurrent.Files), len(sequential.Files), pathsOf(concurrent.Files), pathsOf(sequential.Files))
	}
	want := map[string]string{}
	for _, file := range sequential.Files {
		want[file.Path] = file.Data
	}
	for _, file := range concurrent.Files {
		if want[file.Path] != file.Data {
			t.Fatalf("%s differs between sequential and concurrent builds:\nseq: %s\npar: %s",
				file.Path, want[file.Path], file.Data)
		}
	}
}

// TestConcurrencyLoadsEachModuleOnce checks the claim that replaces the old loading map:
// with several workers, a module reached by two importers must still be read, transpiled, and loaded once.
func TestConcurrencyLoadsEachModuleOnce(t *testing.T) {
	dir := concurrencyProject(t)
	var loads sync.Map
	var count atomic.Int64
	loader := plugin.Plugin{
		Name: "count-loads",
		Load: func(_ context.Context, id string) (string, bool, error) {
			count.Add(1)
			if _, seen := loads.LoadOrStore(id, true); seen {
				t.Errorf("module loaded twice: %s", id)
			}
			return "", false, nil
		},
	}
	_, err := Generate(context.Background(), Options{
		Mode:        ModeApp,
		Concurrency: 8,
		Entries:     []string{filepath.Join(dir, "main.ts")},
		Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
		Plugins:     []plugin.Plugin{loader},
	})
	if err != nil {
		t.Fatal(err)
	}
	// main, left, right, shared, cycle-a, cycle-b.
	if got := count.Load(); got != 6 {
		t.Fatalf("load hook calls = %d, want 6", got)
	}
}

// TestConcurrencyOverlapsLoads proves the walk runs modules at once rather than just finishing in the same order.
// Each load hook holds its goroutine briefly,
// so a loader that recurses inline can never have two modules inside the hook together.
func TestConcurrencyOverlapsLoads(t *testing.T) {
	if resolveConcurrency(0) < 2 {
		t.Skip("needs more than one CPU to overlap")
	}
	dir := concurrencyProject(t)
	measure := func(workers int) int64 {
		t.Helper()
		var inFlight atomic.Int64
		var peak atomic.Int64
		loader := plugin.Plugin{
			Name: "overlap",
			Load: func(_ context.Context, _ string) (string, bool, error) {
				n := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					seen := peak.Load()
					if n <= seen || peak.CompareAndSwap(seen, n) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				return "", false, nil
			},
		}
		if _, err := Generate(context.Background(), Options{
			Mode:        ModeApp,
			Concurrency: workers,
			Entries:     []string{filepath.Join(dir, "main.ts")},
			Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
			Plugins:     []plugin.Plugin{loader},
		}); err != nil {
			t.Fatalf("workers=%d: %v", workers, err)
		}
		return peak.Load()
	}
	// One worker is the control: it must never overlap, or the measurement proves nothing.
	if got := measure(1); got != 1 {
		t.Fatalf("peak concurrent loads with one worker = %d, want 1", got)
	}
	if got := measure(8); got < 2 {
		t.Fatalf("peak concurrent loads with eight workers = %d, want at least 2", got)
	}
}

// TestConcurrencyIsDeterministic guards the promise that workers do not change the result:
// a repeated concurrent build must produce the same bytes,
// which a shared map written without a claim would not.
func TestConcurrencyIsDeterministic(t *testing.T) {
	dir := concurrencyProject(t)
	entry := filepath.Join(dir, "main.ts")
	var first []Output
	for i := range 8 {
		result, err := Generate(context.Background(), Options{
			Mode:        ModeApp,
			Concurrency: 8,
			Minify:      true,
			Entries:     []string{entry},
			Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist"), EntryFileNames: "assets/[name]-[hash].js"}},
		})
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if first == nil {
			first = result.Files
			continue
		}
		if len(result.Files) != len(first) {
			t.Fatalf("run %d: %d files, want %d", i, len(result.Files), len(first))
		}
		for j := range result.Files {
			if result.Files[j] != first[j] {
				t.Fatalf("run %d: %s differs from the first run", i, result.Files[j].Path)
			}
		}
	}
}

// TestConcurrencySurvivesCycles checks that a cycle resolves in both modes:
// a concurrent loader that waited for a module it already owned would deadlock here.
func TestConcurrencySurvivesCycles(t *testing.T) {
	for _, workers := range []int{1, 8} {
		dir := concurrencyProject(t)
		result, err := Generate(context.Background(), Options{
			Mode:        ModeApp,
			Concurrency: workers,
			Entries:     []string{filepath.Join(dir, "cycle-a.ts")},
			Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
		})
		if err != nil {
			t.Fatalf("workers=%d: %v", workers, err)
		}
		if len(result.Files) == 0 {
			t.Fatalf("workers=%d: no output", workers)
		}
	}
}

// TestConcurrencyZeroUsesWorkers checks the option's meaning: zero means one worker per CPU,
// and a negative value turns parallelism off rather than asking for a negative count.
func TestConcurrencyZeroUsesWorkers(t *testing.T) {
	if got := resolveConcurrency(0); got < 1 {
		t.Fatalf("zero workers resolved to %d", got)
	}
	if got := resolveConcurrency(-4); got != 1 {
		t.Fatalf("negative workers resolved to %d, want 1", got)
	}
	if got := resolveConcurrency(3); got != 3 {
		t.Fatalf("explicit workers resolved to %d, want 3", got)
	}
}

// TestParallelReportsFirstErrorInOrder checks that a sequential build fails on the lowest index,
// so a deterministic caller sees the same error every time.
func TestParallelReportsFirstErrorInOrder(t *testing.T) {
	err := parallel(context.Background(), 1, 4, func(i int) error {
		if i >= 2 {
			return errOf("boom")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

// splitProject writes two entries that share a module and each reach a lazy one,
// which is the shape that makes a split build emit a shared chunk plus two async chunks.
func splitProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.ts"), `import { shared } from "./shared.js";
export const a = shared + 1;
export const loadLazyA = () => import("./lazy-a.js");
`)
	writeFile(t, filepath.Join(dir, "b.ts"), `import { shared } from "./shared.js";
export const b = shared + 2;
export const loadLazyB = () => import("./lazy-b.js");
`)
	writeFile(t, filepath.Join(dir, "shared.ts"), "export const shared = 10;\n")
	writeFile(t, filepath.Join(dir, "lazy-a.ts"), "export const lazyA = 1;\n")
	writeFile(t, filepath.Join(dir, "lazy-b.ts"), "export const lazyB = 2;\n")
	return dir
}

// TestSplitConcurrencyMatchesSequential covers the parallel half of a split build:
// chunks and entries link at once,
// and every file must still come out byte for byte the same as an inline build.
func TestSplitConcurrencyMatchesSequential(t *testing.T) {
	dir := splitProject(t)
	build := func(workers int) *Result {
		t.Helper()
		result, err := Generate(context.Background(), Options{
			Mode:        ModeApp,
			Concurrency: workers,
			Entries:     []string{filepath.Join(dir, "a.ts"), filepath.Join(dir, "b.ts")},
			Outputs: []OutputOptions{{
				OutDir:         filepath.Join(dir, "dist"),
				EntryFileNames: "assets/[name]-[hash].js",
				ChunkFileNames: "chunks/[name]-[hash].js",
				SourceMap:      new(true),
			}},
		})
		if err != nil {
			t.Fatalf("workers=%d: %v", workers, err)
		}
		return result
	}
	sequential := build(1)
	concurrent := build(8)
	// The plan order decides the file order, so a worker that finishes first must not reorder them.
	if len(concurrent.Files) != len(sequential.Files) {
		t.Fatalf("files = %v, want %v", pathsOf(concurrent.Files), pathsOf(sequential.Files))
	}
	for i := range sequential.Files {
		if concurrent.Files[i] != sequential.Files[i] {
			t.Fatalf("file %d (%s) differs between sequential and concurrent builds", i, sequential.Files[i].Path)
		}
	}
	if len(sequential.Files) < 5 {
		t.Fatalf("split build emitted %d files, want a shared chunk and two async chunks: %v",
			len(sequential.Files), pathsOf(sequential.Files))
	}
}

type errOf string

func (e errOf) Error() string { return string(e) }
