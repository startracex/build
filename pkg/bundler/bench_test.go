package bundler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeModuleGraph writes a deterministic module graph: every module imports up to three earlier ones,
// so the graph is wide and has shared dependencies, and one entry reaches all of them.
func writeModuleGraph(tb testing.TB, dir string, n int) string {
	tb.Helper()
	write := func(path, body string) {
		tb.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		tb.Fatal(err)
	}
	for i := range n {
		var b strings.Builder
		var refs []string
		for d := max(0, i-3); d < i; d++ {
			fmt.Fprintf(&b, "import { v%d } from \"./m%d.js\";\n", d, d)
			refs = append(refs, fmt.Sprintf("v%d", d))
		}
		if len(refs) == 0 {
			fmt.Fprintf(&b, "export const v%d = 1;\n", i)
		} else {
			fmt.Fprintf(&b, "export const v%d = %s;\n", i, strings.Join(refs, " + "))
		}
		fmt.Fprintf(&b, "export function f%d(x: number) { return x * %d + v%d; }\n", i, i, i)
		write(filepath.Join(src, fmt.Sprintf("m%d.ts", i)), b.String())
	}
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "export * from \"./m%d.js\";\n", i)
	}
	entry := filepath.Join(src, "main.ts")
	write(entry, b.String())
	return entry
}

// writeSplitGraph writes n modules plus entries that each re-export a slice of them,
// so a split build links one file per entry and walks the same modules again for each file.
func writeSplitGraph(tb testing.TB, dir string, n, entries int) []string {
	tb.Helper()
	write := func(path, body string) {
		tb.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		tb.Fatal(err)
	}
	for i := range n {
		var b strings.Builder
		var refs []string
		for d := max(0, i-3); d < i; d++ {
			fmt.Fprintf(&b, "import { v%d } from \"./m%d.js\";\n", d, d)
			refs = append(refs, fmt.Sprintf("v%d", d))
		}
		if len(refs) == 0 {
			fmt.Fprintf(&b, "export const v%d = 1;\n", i)
		} else {
			fmt.Fprintf(&b, "export const v%d = %s;\n", i, strings.Join(refs, " + "))
		}
		write(filepath.Join(src, fmt.Sprintf("m%d.ts", i)), b.String())
	}
	per := max(1, n/entries)
	var paths []string
	for e := range entries {
		var b strings.Builder
		for i := e * per; i < min((e+1)*per, n); i++ {
			fmt.Fprintf(&b, "export * from \"./m%d.js\";\n", i)
		}
		path := filepath.Join(src, fmt.Sprintf("entry%d.ts", e))
		write(path, b.String())
		paths = append(paths, path)
	}
	return paths
}

// BenchmarkSplitBuild measures a build whose split output links one file per entry from one graph,
// which is where a parse repeated per link call shows up.
func BenchmarkSplitBuild(b *testing.B) {
	dir := b.TempDir()
	entries := writeSplitGraph(b, dir, 300, 6)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := Generate(context.Background(), Options{
			Mode:        ModeApp,
			Concurrency: 8,
			Entries:     entries,
			Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
		}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkGenerateSequential measures a build that runs every stage inline, as the baseline for the worker count.
func BenchmarkGenerateSequential(b *testing.B) { benchmarkGenerate(b, 1) }

// BenchmarkGenerateConcurrent measures the same build spread over workers.
func BenchmarkGenerateConcurrent(b *testing.B) { benchmarkGenerate(b, 8) }

func benchmarkGenerate(b *testing.B, workers int) {
	dir := b.TempDir()
	entry := writeModuleGraph(b, dir, 400)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := Generate(context.Background(), Options{
			Mode:        ModeApp,
			Minify:      true,
			Concurrency: workers,
			Entries:     []string{entry},
			Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
		}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRebuild compares a from-scratch build with a rebuild of the same files,
// which reuses every module the previous build transpiled.
func BenchmarkRebuild(b *testing.B) {
	dir := b.TempDir()
	entry := writeModuleGraph(b, dir, 400)
	opts := Options{
		Mode:        ModeApp,
		Concurrency: 8,
		Entries:     []string{entry},
		Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	}
	ctx := context.Background()
	b.Run("full", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := Generate(ctx, opts); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("rebuild", func(b *testing.B) {
		builder, err := NewBuilder(ctx, opts)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := builder.Rebuild(ctx); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := builder.Rebuild(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkLoadGraph isolates the walk and the define rewrite from linking, emitting, and minifying,
// so the two halves of a build can be compared.
func BenchmarkLoadGraphSequential(b *testing.B) { benchmarkLoadGraph(b, 1) }

// BenchmarkLoadGraphConcurrent measures the walk spread over workers.
func BenchmarkLoadGraphConcurrent(b *testing.B) { benchmarkLoadGraph(b, 8) }

func benchmarkLoadGraph(b *testing.B, workers int) {
	dir := b.TempDir()
	entry := writeModuleGraph(b, dir, 400)
	opts := Options{
		Mode:        ModeApp,
		Concurrency: workers,
		Entries:     []string{entry},
		Outputs:     []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	}
	outputs, err := opts.normalizedOutputs()
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, _, err := loadGraph(context.Background(), opts, outputs); err != nil {
			b.Fatal(err)
		}
	}
}
