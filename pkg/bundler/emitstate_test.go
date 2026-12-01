package bundler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs/vfstest"
)

// One build can give the same asset two different names and public paths.
// Each bundle has to carry its own output's URL,
// and each output has to write the file its bundle points at.
func TestAssetsRenderPerOutput(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "icon.svg"), `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	writeFile(t, filepath.Join(dir, "index.ts"), `import icon from "./icon.svg?url";
export const src = icon;
`)
	out := filepath.Join(dir, "out")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutFile: filepath.Join(out, "a.mjs"), PublicPath: "/cdn/", AssetFileNames: "static/[name]-[hash].[ext]"},
			{Format: FormatESM, OutFile: filepath.Join(out, "b.mjs")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	first := outputNamed(t, result.Files, "a.mjs")
	second := outputNamed(t, result.Files, "b.mjs")
	if !strings.Contains(first, `"/cdn/static/icon-`) {
		t.Fatalf("first output did not use its own public path and name pattern:\n%s", first)
	}
	if !strings.Contains(second, `"./icon-`) || strings.Contains(second, "/cdn/") {
		t.Fatalf("second output kept another output's URL:\n%s", second)
	}
	// A bundle that names a file the build never wrote is worse than either name,
	// so each output writes the copy its own bundle points at.
	var patternNamed, defaultNamed int
	for _, f := range result.Files {
		p := filepath.ToSlash(f.Path)
		if !strings.HasSuffix(p, ".svg") {
			continue
		}
		if strings.Contains(p, "/static/") {
			patternNamed++
		} else {
			defaultNamed++
		}
	}
	if patternNamed != 1 || defaultNamed != 1 {
		t.Fatalf("asset files = %v", pathsOf(result.Files))
	}
}

// Two outputs that share a directory and a name pattern render one asset to one path.
// Both bundles point at that copy, so the file set carries it once rather than once per output.
func TestSharedAssetWrittenOnce(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "icon.svg"), `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	writeFile(t, filepath.Join(dir, "index.ts"), `import icon from "./icon.svg?url";
export const src = icon;
`)
	out := filepath.Join(dir, "out")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutFile: filepath.Join(out, "a.mjs")},
			{Format: FormatESM, OutFile: filepath.Join(out, "b.mjs")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var assets []string
	for _, f := range result.Files {
		if strings.HasSuffix(f.Path, ".svg") {
			assets = append(assets, filepath.ToSlash(f.Path))
		}
	}
	if len(assets) != 1 {
		t.Fatalf("asset copies = %v, want one shared copy", assets)
	}
	// Dropping the second copy is only right because both bundles name the copy that remains.
	for _, name := range []string{"a.mjs", "b.mjs"} {
		bundle := outputNamed(t, result.Files, name)
		if !strings.Contains(bundle, filepath.Base(assets[0])) {
			t.Fatalf("%s does not name the shared asset:\n%s", name, bundle)
		}
	}
}

// Two outputs that put different bytes at one path cannot both be honored.
// The writer would keep the last copy and drop the other output's file,
// so the build refuses the configuration.
func TestConflictingOutputsRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "icon.svg"), `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	// The public path reaches the bundle through the asset URL,
	// so the two outputs disagree about what belongs at out/index.js.
	writeFile(t, filepath.Join(dir, "index.ts"), `import icon from "./icon.svg?url";
export const src = icon;
`)
	out := filepath.Join(dir, "out")
	_, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutDir: out, PublicPath: "/a/"},
			{Format: FormatESM, OutDir: out, PublicPath: "/b/"},
		},
	})
	if err == nil {
		t.Fatal("two outputs writing one path were accepted")
	}
	if !strings.Contains(err.Error(), "two outputs write different contents") {
		t.Fatalf("err = %v", err)
	}
}

// Declarations belong to the output that asks for them.
// An output without them must not gain a .d.ts file from another output's pass.
func TestDeclarationsFollowEachOutput(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), "export const value: number = 1;\n")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeLib,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutDir: filepath.Join(dir, "typed"), Declaration: new(true)},
			{Format: FormatESM, OutDir: filepath.Join(dir, "plain")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, f := range result.Files {
		if strings.HasSuffix(filepath.ToSlash(f.Path), ".d.ts") {
			declared = append(declared, filepath.ToSlash(f.Path))
		}
	}
	if len(declared) != 1 || !strings.Contains(declared[0], "/typed/") {
		t.Fatalf("declarations = %v in %v", declared, pathsOf(result.Files))
	}
}

// An asset unit carries no output setting, so two outputs share one read of it.
func TestAssetLoadsOnceAcrossOutputs(t *testing.T) {
	root := virtualRoot("asset-once")
	icon := root + "/src/icon.svg"
	fsys := vfstest.FromMap(map[string]string{
		icon: `<svg/>`,
		root + "/src/index.ts": `import icon from "./icon.svg?url";
export const src = icon;
`,
	}, tspath.CaseSensitive)
	counted := &countingFS{FS: fsys, prefix: icon}
	_, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{root + "/src/index.ts"},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutFile: root + "/a.mjs", PublicPath: "/a/"},
			{Format: FormatESM, OutFile: root + "/b.mjs", PublicPath: "/b/"},
		},
		FS:  counted,
		CWD: root,
	})
	if err != nil {
		t.Fatal(err)
	}
	if counted.cacheReads != 1 {
		t.Fatalf("asset read %d times, want 1", counted.cacheReads)
	}
}

// Two outputs that differ only by directory emit the same files.
// The second one copies the first instead of linking the graph again,
// so every path it reports has to move with its own root.
func TestOutputsShareOneLink(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "dep.ts"), "export const value = 1;\n")
	writeFile(t, filepath.Join(dir, "index.ts"), `import { value } from "./dep";
export const doubled = value * 2;
`)
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutDir: first},
			{Format: FormatESM, OutDir: second},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range result.Files {
		files[filepath.ToSlash(f.Path)] = f.Data
	}
	firstRoot := filepath.ToSlash(first) + "/"
	secondRoot := filepath.ToSlash(second) + "/"
	count := 0
	for path, data := range files {
		rel, ok := strings.CutPrefix(path, firstRoot)
		if !ok {
			continue
		}
		count++
		other, ok := files[secondRoot+rel]
		if !ok {
			t.Fatalf("%s is missing from the second output: %v", rel, pathsOf(result.Files))
		}
		if other != data {
			t.Fatalf("%s differs between outputs", rel)
		}
	}
	if count == 0 {
		t.Fatalf("first output wrote nothing: %v", pathsOf(result.Files))
	}
}

// A page is written under the first output's root,
// so it has to link to that output's files rather than to whichever output published last.
func TestPageLinksFirstOutput(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "export const value = 1;\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutDir: filepath.Join(dir, "first")},
			{Format: FormatESM, OutDir: filepath.Join(dir, "second")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pages := 0
	for _, file := range result.Files {
		if !strings.HasSuffix(file.Path, "index.html") {
			continue
		}
		pages++
		if !strings.Contains(filepath.ToSlash(file.Path), "/first/") {
			t.Fatalf("page written outside the first output: %s", file.Path)
		}
		if strings.Contains(file.Data, "second") {
			t.Fatalf("page links into the second output:/n%s", file.Data)
		}
		if !strings.Contains(file.Data, `src="./assets/main-`) {
			t.Fatalf("page does not link beside itself:/n%s", file.Data)
		}
	}
	if pages != 1 {
		t.Fatalf("pages = %d in %v", pages, pathsOf(result.Files))
	}
}
