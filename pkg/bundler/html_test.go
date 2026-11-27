package bundler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/startracex/build/pkg/plugin"
)

// pageFiles maps output base names to their text so a test can assert on either.
func pageFiles(t *testing.T, result *Result) map[string]string {
	t.Helper()
	out := make(map[string]string, len(result.Files))
	for _, file := range result.Files {
		out[filepath.Base(file.Path)] = file.Data
	}
	return out
}

// htmlProject builds a project directory from name -> content and returns its path.
func htmlProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		writeFile(t, filepath.Join(dir, name), body)
	}
	return dir
}

func TestHTMLEntryBuildsScriptsAndCopiesStyles(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body><div id="app"></div><script type="module" src="./main.ts"></script><link rel="stylesheet" href="./style.css"></body></html>`,
		"main.ts":    "import { value } from \"./util.js\";\ndocument.title = value;\n",
		"util.ts":    "export const value = \"hello\";\n",
		"style.css":  "body { color: red; }\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeLib,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := pageFiles(t, result)
	page := files["index.html"]
	if !strings.Contains(page, `src="./main.js"`) {
		t.Fatalf("script src not rewritten:\n%s", page)
	}
	if !strings.Contains(page, `href="./style.css"`) {
		t.Fatalf("stylesheet href not rewritten:\n%s", page)
	}
	if !strings.Contains(files["style.css"], "color: red") {
		t.Fatalf("stylesheet not copied:\n%s", files["style.css"])
	}
	if !strings.Contains(files["util.js"], "hello") {
		t.Fatalf("script not emitted:\n%s", files["util.js"])
	}
}

func TestHTMLEntrySingleFileOutput(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "import { value } from \"./util.js\";\nexport const n = value;\n",
		"util.ts":    "export const value = 1;\n",
	})
	bundle := filepath.Join(dir, "dist", "index.js")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutFile: bundle}},
	})
	if err != nil {
		t.Fatal(err)
	}
	page := pageFiles(t, result)["index.html"]
	if !strings.Contains(page, `src="./index.js"`) {
		t.Fatalf("script src not rewritten to the single bundle:\n%s", page)
	}
	if js := result.JavaScript(); !strings.Contains(js, "value = 1") {
		t.Fatalf("dependency not bundled:\n%s", js)
	}
}

// TestHTMLEntryExtractsInlineModule checks that an inline module becomes its own file, so its imports
// resolve like any other entry and the page keeps a src attribute.
func TestHTMLEntryExtractsInlineModule(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body><script type="module">import { value } from "./util.js";document.title = value;</script></body></html>`,
		"util.ts":    "export const value = \"inline\";\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := pageFiles(t, result)
	page := files["index.html"]
	if !strings.Contains(page, `src="./index.0.js"`) {
		t.Fatalf("inline module not extracted:\n%s", page)
	}
	if strings.Contains(page, "document.title") {
		t.Fatalf("inline body kept beside the new src:\n%s", page)
	}
	if js := files["index.0.js"]; !strings.Contains(js, "inline") {
		t.Fatalf("inline module not bundled:\n%s", js)
	}
}

// TestHTMLEntrySharesScriptsAndStyles checks that two pages referencing the same files emit them once.
func TestHTMLEntrySharesScriptsAndStyles(t *testing.T) {
	page := `<!doctype html><html><body><script type="module" src="./main.ts"></script><link rel="stylesheet" href="./style.css"></body></html>`
	dir := htmlProject(t, map[string]string{
		"a.html":    page,
		"b.html":    page,
		"main.ts":   "export const value = 1;\n",
		"style.css": "body { color: red; }\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "a.html"), filepath.Join(dir, "b.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, file := range result.Files {
		counts[filepath.Base(file.Path)]++
	}
	for _, name := range []string{"main.js", "style.css", "a.html", "b.html"} {
		if counts[name] != 1 {
			t.Fatalf("%s emitted %d times: %v", name, counts[name], pathsOf(result.Files))
		}
	}
	for _, name := range []string{"a.html", "b.html"} {
		if page := pageFiles(t, result)[name]; !strings.Contains(page, `src="./main.js"`) {
			t.Fatalf("%s does not point at the shared script:\n%s", name, page)
		}
	}
}

// TestHTMLEntryLeavesNonJavaScriptScripts checks that data and template scripts are not modules.
func TestHTMLEntryLeavesNonJavaScriptScripts(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body>` +
			`<script type="importmap">{"imports":{"x":"./x.js"}}</script>` +
			`<script type="application/json" id="data">{"a":1}</script>` +
			`<script type="text/template"><p>hi</p></script>` +
			`<script type="module" src="./main.ts"></script></body></html>`,
		"main.ts": "export const value = 1;\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	page := pageFiles(t, result)["index.html"]
	for _, want := range []string{`{"imports":{"x":"./x.js"}}`, `{"a":1}`, `<p>hi</p>`} {
		if !strings.Contains(page, want) {
			t.Fatalf("page lost %q:\n%s", want, page)
		}
	}
	if strings.Count(page, "<script") != 4 {
		t.Fatalf("a script tag was added or removed:\n%s", page)
	}
}

// TestHTMLEntryReachesGenerateBundle checks that a page is part of the file set a plugin sees.
func TestHTMLEntryReachesGenerateBundle(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "export const value = 1;\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
		Plugins: []plugin.Plugin{{
			Name: "inject",
			GenerateBundle: func(_ plugin.HookCtx, files []plugin.File) ([]plugin.File, error) {
				for i := range files {
					if strings.HasSuffix(files[i].Path, ".html") {
						files[i].Data = strings.Replace(files[i].Data, "</body>", "<p>injected</p></body>", 1)
					}
				}
				return files, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	page := pageFiles(t, result)["index.html"]
	if !strings.Contains(page, "<p>injected</p>") {
		t.Fatalf("plugin could not rewrite the page:\n%s", page)
	}
	if result.Manifest[filepath.ToSlash(filepath.Join(dir, "index.html"))] == "" {
		t.Fatalf("manifest lost the page: %v", result.Manifest)
	}
}

// TestHTMLEntryReportsUnreadableScript checks that a src the build cannot read fails the build
// instead of leaving a path that will not exist in the output.
func TestHTMLEntryReportsUnreadableScript(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body><script type="module" src="./missing.ts"></script></body></html>`,
	})
	_, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err == nil || !strings.Contains(err.Error(), "missing.ts") {
		t.Fatalf("error = %v", err)
	}
}

// TestHTMLEntryWithoutScriptsFails keeps a page that loads nothing from silently building no output.
func TestHTMLEntryWithoutScriptsFails(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<!doctype html><html><body><p>static</p></body></html>`,
	})
	_, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err == nil || !strings.Contains(err.Error(), "loads no script") {
		t.Fatalf("error = %v", err)
	}
}

// TestHTMLImportIsAsset checks that a page imported from a module is copied like any other asset.
func TestHTMLImportIsAsset(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.ts":  "import page from \"./page.html\";\nexport const url = page;\n",
		"page.html": "<!doctype html><title>x</title>\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := pageFiles(t, result)
	var asset string
	for name := range files {
		if strings.HasSuffix(name, ".html") {
			asset = name
		}
	}
	if asset == "" {
		t.Fatalf("page not emitted as an asset: %v", pathsOf(result.Files))
	}
	if js := files["index.js"]; !strings.Contains(js, asset) {
		t.Fatalf("module does not point at %s:\n%s", asset, js)
	}
}

func TestRemapRenamedOutputsFollowsContent(t *testing.T) {
	result := &Result{
		Files:    []Output{{Path: "dist/main.abc.js", Data: "code"}},
		Sources:  map[string]string{"/src/main.ts": "dist/main.js"},
		Manifest: map[string]string{"/src/main.ts": "dist/main.js"},
	}
	remapRenamedOutputs([]Output{{Path: "dist/main.js", Data: "code"}}, result)
	if got := result.Sources["/src/main.ts"]; got != "dist/main.abc.js" {
		t.Fatalf("sources = %q", got)
	}
	if got := result.Manifest["/src/main.ts"]; got != "dist/main.abc.js" {
		t.Fatalf("manifest = %q", got)
	}
}

// TestHTMLEntryPreservesSourceBytes checks that only the URL changes: doctype case, quoting,
// self-closing tags, indentation, and comments survive a build untouched.
func TestHTMLEntryPreservesSourceBytes(t *testing.T) {
	page := "<!doctype html>\n<html lang='en'>\n  <head>\n    <meta charset=\"utf-8\" />\n" +
		"    <!-- <script src=\"./old.ts\"></script> -->\n" +
		"    <script type='module' src='./main.ts'></script>\n" +
		"  </head>\n</html>\n"
	dir := htmlProject(t, map[string]string{
		"index.html": page,
		"main.ts":    "export const v = 1;\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(page, "./main.ts", "./main.js", 1)
	if got := pageFiles(t, result)["index.html"]; got != want {
		t.Fatalf("page not preserved:/n got %q\nwant %q", got, want)
	}
}

// TestHTMLEntryRewritesAssetURLs checks the tag/attribute set Vite rewrites, and that one file
// referenced four times is emitted once.
func TestHTMLEntryRewritesAssetURLs(t *testing.T) {
	page := `<html><body>` +
		`<img src="./logo.png">` +
		`<img srcset="./logo.png 1x, ./big.png 2x">` +
		`<video poster="./logo.png"><source src="./big.png"></video>` +
		`<link rel="icon" href="./logo.png">` +
		`<script type="module" src="./main.ts"></script>` +
		`</body></html>`
	dir := htmlProject(t, map[string]string{
		"index.html": page,
		"main.ts":    "export const v = 1;\n",
		"logo.png":   "PNG",
		"big.png":    "BIG",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := pageFiles(t, result)
	out := files["index.html"]
	if strings.Contains(out, "./logo.png") || strings.Contains(out, "./big.png") {
		t.Fatalf("asset URL not rewritten:/n%s", out)
	}
	if strings.Count(out, "logo-") != 4 || strings.Count(out, "big-") != 2 {
		t.Fatalf("unexpected asset references:/n%s", out)
	}
	assets := 0
	for name := range files {
		if strings.HasSuffix(name, ".png") {
			assets++
		}
	}
	if assets != 2 {
		t.Fatalf("emitted %d png files, want 2: %v", assets, pathsOf(result.Files))
	}
}

// TestHTMLEntrySharesAssetsWithModules checks that a page and a module importing the same file
// agree on one emitted copy.
func TestHTMLEntrySharesAssetsWithModules(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<html><body><img src="./logo.png"><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "import logo from \"./logo.png\";\nexport const mark = logo;\n",
		"logo.png":   "PNG",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := pageFiles(t, result)
	emitted := ""
	for name := range files {
		if strings.HasSuffix(name, ".png") {
			if emitted != "" {
				t.Fatalf("asset emitted twice: %v", pathsOf(result.Files))
			}
			emitted = name
		}
	}
	if emitted == "" {
		t.Fatalf("asset not emitted: %v", pathsOf(result.Files))
	}
	if !strings.Contains(files["index.html"], "./"+emitted) || !strings.Contains(files["main.js"], "./"+emitted) {
		t.Fatalf("page and module disagree on %s:/n%s/n%s", emitted, files["index.html"], files["main.js"])
	}
}
