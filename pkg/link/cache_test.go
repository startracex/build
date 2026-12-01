package link

import (
	"testing"

	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
	"github.com/startracex/tsgo/pkg/vfs/vfstest"
)

// readCountFS counts the file reads a link call makes,
// so a test can tell whether the second call probed the file system again.
type readCountFS struct {
	vfs.FS
	reads int
}

func (f *readCountFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.reads++
	return f.FS.ReadFile(path)
}

// A split build links several files from one graph,
// and side-effect pruning reads package.json for every module.
// The cache has to turn that into one lookup per module for the whole build.
func TestCacheSkipsSecondLookup(t *testing.T) {
	fsys := &readCountFS{FS: vfstest.FromMap(map[string]string{
		"/proj/package.json": `{"name":"proj","sideEffects":false}`,
		"/proj/src/m0.js":    "export const v0 = 1;\n",
		"/proj/src/m1.js":    "import { v0 } from \"./m0.js\";\nexport const v1 = v0;\n",
		"/proj/src/main.js":  "export * from \"./m1.js\";\n",
	}, tspath.CaseSensitive)}
	mods := map[string]Module{
		"/proj/src/m0.js":   {ID: "/proj/src/m0.js", Code: "export const v0 = 1;\n"},
		"/proj/src/m1.js":   {ID: "/proj/src/m1.js", Code: "import { v0 } from \"./m0.js\";\nexport const v1 = v0;\n"},
		"/proj/src/main.js": {ID: "/proj/src/main.js", Code: "export * from \"./m1.js\";\n"},
	}
	opts := Options{Format: "esm", Resolver: testResolver{}, FS: fsys, Cache: &Cache{}}
	if _, err := Link(mods, "/proj/src/main.js", opts); err != nil {
		t.Fatal(err)
	}
	first := fsys.reads
	if first == 0 {
		t.Fatal("the first call was expected to read package.json")
	}
	if _, err := Link(mods, "/proj/src/main.js", opts); err != nil {
		t.Fatal(err)
	}
	if fsys.reads != first {
		t.Fatalf("second link made %d more reads, want 0", fsys.reads-first)
	}
}

// Files in one directory share the package.json lookup, since the walk starts there,
// while a "sideEffects" array still decides each file on its own.
func TestCacheKeysSideEffectsByDirectory(t *testing.T) {
	fsys := &readCountFS{FS: vfstest.FromMap(map[string]string{
		"/proj/package.json": `{"name":"proj","sideEffects":["./src/keep.js"]}`,
	}, tspath.CaseSensitive)}
	cache := &Cache{}
	if cache.sideEffectsFree(fsys, "/proj/src/keep.js") {
		t.Fatal("a file named by sideEffects must keep its side effects")
	}
	if !cache.sideEffectsFree(fsys, "/proj/src/drop.js") {
		t.Fatal("a file the array does not name is free of side effects")
	}
	// One walk reads /proj/src/package.json and then /proj/package.json, and the second file reuses it.
	if fsys.reads != 2 {
		t.Fatalf("reads = %d, want 2 for one shared lookup", fsys.reads)
	}
}

// Without a cache each call probes again, which is what the cached path has to improve on.
func TestNoCacheRepeatsLookup(t *testing.T) {
	fsys := &readCountFS{FS: vfstest.FromMap(map[string]string{
		"/proj/package.json": `{"name":"proj","sideEffects":false}`,
		"/proj/src/main.js":  "export const v = 1;\n",
	}, tspath.CaseSensitive)}
	mods := map[string]Module{"/proj/src/main.js": {ID: "/proj/src/main.js", Code: "export const v = 1;\n"}}
	opts := Options{Format: "esm", Resolver: testResolver{}, FS: fsys}
	if _, err := Link(mods, "/proj/src/main.js", opts); err != nil {
		t.Fatal(err)
	}
	first := fsys.reads
	if _, err := Link(mods, "/proj/src/main.js", opts); err != nil {
		t.Fatal(err)
	}
	if fsys.reads == first {
		t.Fatal("an uncached link was expected to probe again")
	}
}
