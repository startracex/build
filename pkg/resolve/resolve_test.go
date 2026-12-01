package resolve

import (
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
	"github.com/startracex/tsgo/pkg/vfs/osvfs"
)

// TestResolutionCompilerOptionsUsesConditionsAsGiven checks that the resolver keeps tsconfig moduleResolution,
// adding no platform condition.
func TestResolutionCompilerOptionsUsesConditionsAsGiven(t *testing.T) {
	src := &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindNodeNext}

	opts := resolutionCompilerOptions([]string{"browser"}, src, BaseURLFallback{})
	if opts.ModuleResolution != core.ModuleResolutionKindNodeNext {
		t.Fatalf("moduleResolution = %v, want the tsconfig value", opts.ModuleResolution)
	}
	if !slices.Contains(opts.CustomConditions, "module") {
		t.Fatalf("module condition missing: %v", opts.CustomConditions)
	}
	if !slices.Contains(opts.CustomConditions, "browser") {
		t.Fatalf("caller condition missing: %v", opts.CustomConditions)
	}
	if opts.NoDtsResolution != core.TSTrue {
		t.Fatalf("declaration resolution should stay off for the JavaScript graph")
	}
}

// TestResolutionCompilerOptionsNoImplicitBrowser checks no condition is added when the caller supplies none.
func TestResolutionCompilerOptionsNoImplicitBrowser(t *testing.T) {
	opts := resolutionCompilerOptions(nil, nil, BaseURLFallback{})
	if slices.Contains(opts.CustomConditions, "browser") {
		t.Fatalf("browser condition added without being asked: %v", opts.CustomConditions)
	}
	if opts.ModuleResolution != core.ModuleResolutionKindBundler {
		t.Fatalf("default moduleResolution = %v, want bundler", opts.ModuleResolution)
	}
}

// TestResolutionCompilerOptionsDeduplicatesConditions checks repeated conditions collapse to one entry.
func TestResolutionCompilerOptionsDeduplicatesConditions(t *testing.T) {
	opts := resolutionCompilerOptions([]string{"browser", "browser"}, nil, BaseURLFallback{})
	count := 0
	for _, condition := range opts.CustomConditions {
		if condition == "browser" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("browser condition repeated %d times: %v", count, opts.CustomConditions)
	}
}

func TestNewStoresConfig(t *testing.T) {
	dir := t.TempDir()
	res, err := New(Config{
		EntryDir:   dir,
		Conditions: []string{"browser"},
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.cfg.EntryDir != dir {
		t.Fatalf("EntryDir = %q, want %q", res.cfg.EntryDir, dir)
	}
	if len(res.cfg.Conditions) != 1 || res.cfg.Conditions[0] != "browser" {
		t.Fatalf("Conditions = %v", res.cfg.Conditions)
	}
}

// countingFS counts the file-system queries a resolution makes.
type countingFS struct {
	vfs.FS
	reads atomic.Int64
}

func (f *countingFS) FileExists(path tspath.RootedFilePath) bool {
	f.reads.Add(1)
	return f.FS.FileExists(path)
}

func (f *countingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	f.reads.Add(1)
	return f.FS.DirectoryExists(path)
}

func (f *countingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.reads.Add(1)
	return f.FS.ReadFile(path)
}

func (f *countingFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.reads.Add(1)
	return f.FS.Stat(path)
}

// resolveProject writes a project whose imports exercise both the relative and the package lookup.
func resolveProject(t *testing.T) (dir string, fsys *countingFS) {
	t.Helper()
	dir = t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		abs := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("main.ts", "export const main = 1;\n")
	write("util.ts", "export const util = 1;\n")
	write("icon.svg", `<svg/>`)
	write("node_modules/pkg/package.json", `{"name":"pkg","module":"./esm.js","main":"./cjs.js"}`)
	write("node_modules/pkg/esm.js", "export const pkg = 1;\n")
	return dir, &countingFS{FS: osvfs.FS()}
}

// TestResolveCacheSkipsSecondLookup covers the promise the cache makes: loading, chunk planning,
// and linking ask for the same import, and only the first ask may read the file system.
func TestResolveCacheSkipsSecondLookup(t *testing.T) {
	dir, fsys := resolveProject(t)
	res, err := New(Config{FS: fsys, CWD: dir, EntryDir: dir, Format: "esm"})
	if err != nil {
		t.Fatal(err)
	}
	importer := filepath.Join(dir, "main.ts")
	// An asset import is the case that still probes the file system after the compiler cache,
	// so it is the one that shows the request memo doing its job.
	for _, spec := range []string{"./util.js", "./icon.svg", "pkg"} {
		first, external, err := res.Resolve(importer, spec)
		if err != nil || external || first == "" {
			t.Fatalf("resolve %q = %q, external=%v, err=%v", spec, first, external, err)
		}
		reads := fsys.reads.Load()
		second, external, err := res.Resolve(importer, spec)
		if err != nil || external || second != first {
			t.Fatalf("second resolve %q = %q, external=%v, err=%v", spec, second, external, err)
		}
		if got := fsys.reads.Load() - reads; got != 0 {
			t.Fatalf("second resolve of %q read the file system %d times, want 0", spec, got)
		}
	}
}

// TestResolveHookNotCached keeps a plugin in control: a hook may answer differently per call,
// so the memo must not swallow the second request.
func TestResolveHookNotCached(t *testing.T) {
	dir, fsys := resolveProject(t)
	var calls atomic.Int64
	res, err := New(Config{
		FS:       fsys,
		CWD:      dir,
		EntryDir: dir,
		Format:   "esm",
		ResolveHook: func(importer, spec string) (string, bool, bool, error) {
			calls.Add(1)
			return "", false, false, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	importer := filepath.Join(dir, "main.ts")
	for range 2 {
		if _, _, err := res.Resolve(importer, "./util.js"); err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("resolve hook calls = %d, want 2", got)
	}
}

// TestSubpathImportStaysInternal covers a "#" specifier,
// which the nearest package.json "imports" field maps to a file in this project.
// It is not a dependency, so library mode must not mark it external:
// an external "#util" would survive into the output, where only that package can resolve it.
func TestSubpathImportStaysInternal(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		abs := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{"name":"app","imports":{"#util":"./src/util.ts"}}`)
	write("src/util.ts", "export const util = 1;\n")
	write("src/main.ts", "import { util } from \"#util\";\n")

	want := filepath.ToSlash(filepath.Join(dir, "src", "util.ts"))
	for _, lib := range []bool{false, true} {
		res, err := New(Config{EntryDir: dir, CWD: dir, LibBuild: lib})
		if err != nil {
			t.Fatal(err)
		}
		got, external, err := res.Resolve(filepath.Join(dir, "src", "main.ts"), "#util")
		if err != nil || external || got != want {
			t.Fatalf("lib=%v: resolve #util = %q, external=%v, err=%v", lib, got, external, err)
		}
	}
}
