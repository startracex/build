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

// assetOut returns the base name and text of the first output whose base name starts with prefix.
// Page builds hash their file names, so a test cannot spell an output name out in advance.
func assetOut(t *testing.T, result *Result, prefix string) (string, string) {
	t.Helper()
	for _, file := range result.Files {
		if name := filepath.Base(file.Path); strings.HasPrefix(name, prefix) {
			return name, file.Data
		}
	}
	t.Fatalf("no output starting with %q: %v", prefix, pathsOf(result.Files))
	return "", ""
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
	if !strings.Contains(page, `src="./assets/index.0-`) {
		t.Fatalf("inline module not extracted:\n%s", page)
	}
	if strings.Contains(page, "document.title") {
		t.Fatalf("inline body kept beside the new src:\n%s", page)
	}
	if _, js := assetOut(t, result, "index.0-"); !strings.Contains(js, "inline") {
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
		name := filepath.Base(file.Path)
		for _, prefix := range []string{"main-", "style-", "a.html", "b.html"} {
			if strings.HasPrefix(name, prefix) {
				counts[prefix]++
			}
		}
	}
	for _, prefix := range []string{"main-", "style-", "a.html", "b.html"} {
		if counts[prefix] != 1 {
			t.Fatalf("%s emitted %d times: %v", prefix, counts[prefix], pathsOf(result.Files))
		}
	}
	for _, name := range []string{"a.html", "b.html"} {
		if page := pageFiles(t, result)[name]; !strings.Contains(page, `src="./assets/main-`) {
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
			GenerateBundle: func(_ context.Context, files map[string]plugin.File) (map[string]plugin.File, error) {
				for key, file := range files {
					if strings.HasSuffix(key, ".html") {
						file.Data = strings.Replace(file.Data, "</body>", "<p>injected</p></body>", 1)
						files[key] = file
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

func TestGenerateBundleFileNameFollowsSources(t *testing.T) {
	result := &Result{
		Files:    []Output{{Path: "dist/main.js", Data: "code"}},
		Sources:  map[string]string{"/src/main.ts": "dist/main.js"},
		Manifest: map[string]string{"/src/main.ts": "dist/main.js"},
	}
	err := applyGenerateBundle([]plugin.Plugin{{
		GenerateBundle: func(_ context.Context, files map[string]plugin.File) (map[string]plugin.File, error) {
			files["dist/main.js"] = plugin.File{Data: "rewritten code", FileName: "dist/main.abc.js"}
			return files, nil
		},
	}}, context.Background(), result)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Files[0].Path; got != "dist/main.abc.js" {
		t.Fatalf("output path = %q", got)
	}
	if got := result.Files[0].Data; got != "rewritten code" {
		t.Fatalf("output data = %q", got)
	}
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
	js, _ := assetOut(t, result, "main-")
	want := strings.Replace(page, "./main.ts", "./assets/"+js, 1)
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
	_, js := assetOut(t, result, "main-")
	if !strings.Contains(files["index.html"], "./assets/"+emitted) || !strings.Contains(js, "./assets/"+emitted) {
		t.Fatalf("page and module disagree on %s:/n%s/n%s", emitted, files["index.html"], js)
	}
}

// TestHTMLEntryDefaultsToAppMode checks that a page needs no explicit mode: a website bundles its scripts instead of emitting one file per module.
func TestHTMLEntryDefaultsToAppMode(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<html><body><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "import { value } from \"./util.js\";\nexport const n = value;\n",
		"util.ts":    "export const value = 1;\n",
	})
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range result.Files {
		if strings.Contains(filepath.Base(file.Path), "util") {
			t.Fatalf("library layout used: %v", pathsOf(result.Files))
		}
	}
	if page := pageFiles(t, result)["index.html"]; !strings.Contains(page, `src="./assets/main-`) {
		t.Fatalf("page not built as an app:\n%s", page)
	}
}

// TestHTMLEntryHandlesSelfClosingTags checks that <img /> and <link /> are found like any other tag:
// the tokenizer reports them as self-closing, not as start tags.
func TestHTMLEntryHandlesSelfClosingTags(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<html><head><link href="./a.css" rel="stylesheet" /></head><body>` +
			`<img src="./logo.png" /><script type="module" src="./main.ts" /></body></html>`,
		"main.ts":  "export const v = 1;\n",
		"a.css":    ".a { color: red; }\n",
		"logo.png": "PNG",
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
	if !strings.Contains(page, `href="./assets/a-`) || !strings.Contains(page, `src="./assets/logo-`) {
		t.Fatalf("self-closing tags not rewritten:\n%s", page)
	}
	if strings.Count(page, "/>") != 3 {
		t.Fatalf("self-closing form not preserved:\n%s", page)
	}
}

// TestHTMLEntryUsesAssetLayout checks the Vite layout a page build defaults to: scripts, chunks, and
// assets under assets/ with a content hash, pages keeping their own directory, and no source mirror.
func TestHTMLEntryUsesAssetLayout(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html":       `<html><body><img src="./logo.png"><script type="module" src="./src/main.ts"></script></body></html>`,
		"pages/about.html": `<html><body><script type="module" src="../src/about.ts"></script></body></html>`,
		"src/main.ts":      "export const load = () => import(\"./lazy.js\");\n",
		"src/lazy.ts":      "export const v = 1;\n",
		"src/about.ts":     "export const about = 1;\n",
		"logo.png":         "PNG",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html"), filepath.Join(dir, "pages", "about.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range result.Files {
		if strings.Contains(filepath.ToSlash(file.Path), "/src/") {
			t.Fatalf("output mirrors the source tree: %v", pathsOf(result.Files))
		}
	}
	index := pageFiles(t, result)["index.html"]
	if !strings.Contains(index, `src="./assets/main-`) || !strings.Contains(index, `src="./assets/logo-`) {
		t.Fatalf("index.html does not use assets/:\n%s", index)
	}
	about := pageFiles(t, result)["about.html"]
	if !strings.Contains(about, `src="../assets/about-`) {
		t.Fatalf("nested page does not climb to assets/:\n%s", about)
	}
	if _, ok := assetOut(t, result, "lazy-"); ok == "" {
		t.Fatal("dynamic import chunk missing")
	}
}

// TestHTMLEntryKeepsExplicitPatterns checks that a caller's name pattern wins over the page defaults.
func TestHTMLEntryKeepsExplicitPatterns(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<html><body><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "export const v = 1;\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist"), EntryFileNames: "js/[name].js"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if page := pageFiles(t, result)["index.html"]; !strings.Contains(page, `src="./js/main.js"`) {
		t.Fatalf("explicit pattern ignored:\n%s", page)
	}
}

// TestHTMLEntryLinksImportedCSS checks that CSS an entry imports reaches the page, since the
// stylesheet has no tag of its own.
func TestHTMLEntryLinksImportedCSS(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<html><head><title>t</title></head><body><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "import \"./style.css\";\nexport const v = 1;\n",
		"style.css":  "body { color: red; }\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	css := ""
	for _, file := range result.Files {
		if strings.HasSuffix(file.Path, ".css") {
			css = filepath.Base(file.Path)
		}
	}
	if css == "" {
		t.Fatalf("stylesheet not emitted: %v", pathsOf(result.Files))
	}
	page := pageFiles(t, result)["index.html"]
	if !strings.Contains(page, `<link rel="stylesheet" href="./assets/`+css+`">`) {
		t.Fatalf("imported CSS not linked:\n%s", page)
	}
	if !strings.Contains(page, "</title><link") {
		t.Fatalf("link not placed at the end of the head:\n%s", page)
	}
}

// TestHTMLEntryIndentsInjectedLink checks that a formatted page keeps its layout when the link goes in.
func TestHTMLEntryIndentsInjectedLink(t *testing.T) {
	page := "<html>\n  <head>\n    <title>t</title>\n  </head>\n  <body>\n" +
		"    <script type=\"module\" src=\"./main.ts\"></script>\n  </body>\n</html>\n"
	dir := htmlProject(t, map[string]string{
		"index.html": page,
		"main.ts":    "import \"./style.css\";\nexport const v = 1;\n",
		"style.css":  "body { color: red; }\n",
	})
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.html")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := pageFiles(t, result)["index.html"]
	if !strings.Contains(got, "\n  <link rel=\"stylesheet\" href=\"./assets/main-") {
		t.Fatalf("link not indented with the closing tag:\n%s", got)
	}
	if !strings.Contains(got, "css\">\n  </head>") {
		t.Fatalf("closing head moved:\n%s", got)
	}
}

// TestHTMLEntrySingleFileKeepsCSSBesideBundle checks that a single-file page build writes the CSS
// its script imported into the bundle's own directory, not beside the page.
func TestHTMLEntrySingleFileKeepsCSSBesideBundle(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": `<html><head></head><body><script type="module" src="./main.ts"></script></body></html>`,
		"main.ts":    "import \"./style.css\";\nexport const v = 1;\n",
		"style.css":  "body { color: red; }\n",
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
	for _, file := range result.Files {
		if !strings.HasSuffix(file.Path, ".css") {
			continue
		}
		if got := filepath.Dir(file.Path); got != filepath.Join(dir, "dist", "assets") {
			t.Fatalf("stylesheet written to %s: %v", got, pathsOf(result.Files))
		}
		return
	}
	t.Fatalf("stylesheet not emitted: %v", pathsOf(result.Files))
}
