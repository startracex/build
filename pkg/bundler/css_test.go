package bundler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// cssOut returns the text of the first output whose base name starts with prefix, such as "main.css".
func cssOut(t *testing.T, result *Result, prefix string) string {
	t.Helper()
	for _, file := range result.Files {
		if strings.HasPrefix(filepath.Base(file.Path), prefix) {
			return file.Data
		}
	}
	t.Fatalf("no output starting with %q: %v", prefix, pathsOf(result.Files))
	return ""
}

// cssFiles lists the emitted files with the given extension.
func cssFiles(result *Result, ext string) []string {
	var out []string
	for _, file := range result.Files {
		if strings.HasSuffix(file.Path, ext) {
			out = append(out, filepath.Base(file.Path))
		}
	}
	return out
}

// TestCSSURLsAreRewritten checks that a url() the build owns points at the emitted asset, while a
// remote URL, a root-relative path, and a data URL are left as written.
func TestCSSURLsAreRewritten(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./style.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "style.css"), `.a { background: url(./img/logo.png); }
.b { background: url("/abs.png"); }
.c { background: url(https://example.com/x.png); }
.d { background: url(data:image/gif;base64,R0lGOD); }
`)
	writeFile(t, filepath.Join(dir, "img", "logo.png"), "PNG")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	style := cssOut(t, result, "main.css")
	if !strings.Contains(style, `url(./logo-`) {
		t.Fatalf("local url not rewritten:\n%s", style)
	}
	for _, want := range []string{`url("/abs.png")`, `url(https://example.com/x.png)`, `url(data:image/gif;base64,R0lGOD)`} {
		if !strings.Contains(style, want) {
			t.Fatalf("kept url %q missing:\n%s", want, style)
		}
	}
	if pngs := cssFiles(result, ".png"); len(pngs) != 1 {
		t.Fatalf("png outputs = %v", pngs)
	}
}

// TestCSSImportIsInlined checks that a local @import is replaced by the file it names, that @charset
// from the imported file is dropped, and that a media condition becomes a wrapper.
func TestCSSImportIsInlined(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./style.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "style.css"), `@import "./base.css";
@import "./print.css" print;
.app { color: blue; }
`)
	writeFile(t, filepath.Join(dir, "base.css"), "@charset \"utf-8\";\n.base { color: red; }\n")
	writeFile(t, filepath.Join(dir, "print.css"), ".print { color: black; }\n")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	style := cssOut(t, result, "main.css")
	if strings.Contains(style, "@import") {
		t.Fatalf("import left in place:\n%s", style)
	}
	if strings.Contains(style, "@charset") {
		t.Fatalf("charset kept from an imported file:\n%s", style)
	}
	if !strings.Contains(style, ".base { color: red; }") {
		t.Fatalf("imported rules missing:\n%s", style)
	}
	if !strings.Contains(style, "@media print {") || !strings.Contains(style, ".print { color: black; }") {
		t.Fatalf("media import not wrapped:\n%s", style)
	}
	// The imported rules must come before the importing file's own rules, or the cascade flips.
	if strings.Index(style, ".base {") > strings.Index(style, ".app {") {
		t.Fatalf("import order lost:\n%s", style)
	}
}

// TestCSSImportWrapsLayerAndSupports checks the at-rules an @import condition asks for, outermost first.
func TestCSSImportWrapsLayerAndSupports(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./style.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "style.css"), "@import \"./theme.css\" layer(base) supports(display: grid) screen;\n")
	writeFile(t, filepath.Join(dir, "theme.css"), ".theme { display: grid; }\n")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	style := cssOut(t, result, "main.css")
	for _, want := range []string{"@layer base {", "@supports (display: grid) {", "@media screen {", ".theme { display: grid; }"} {
		if !strings.Contains(style, want) {
			t.Fatalf("missing %q:\n%s", want, style)
		}
	}
	if strings.Count(style, "\n}") != 3 {
		t.Fatalf("wrappers not closed:\n%s", style)
	}
}

// TestCSSImportErrors checks that an unreadable or circular @import fails the build instead of leaving
// a URL the output cannot resolve.
func TestCSSImportErrors(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name: "missing",
			files: map[string]string{
				"style.css": "@import \"./nope.css\";\n",
			},
			want: `@import "./nope.css"`,
		},
		{
			name: "cycle",
			files: map[string]string{
				"style.css": "@import \"./other.css\";\n",
				"other.css": "@import \"./style.css\";\n",
			},
			want: "circular",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "main.ts"), "import \"./style.css\";\nexport const v = 1;\n")
			for name, body := range c.files {
				writeFile(t, filepath.Join(dir, name), body)
			}
			_, err := Generate(context.Background(), Options{
				Mode:    ModeApp,
				Entries: []string{filepath.Join(dir, "main.ts")},
				Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
			})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// TestCSSCascadeOrderFollowsImports checks that the concatenation follows the module's import order
// rather than sorting file names, since a later import has to win the cascade.
func TestCSSCascadeOrderFollowsImports(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./z.css\";\nimport \"./a.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "z.css"), ".z { color: red; }\n")
	writeFile(t, filepath.Join(dir, "a.css"), ".a { color: blue; }\n")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	style := cssOut(t, result, "main.css")
	if strings.Index(style, ".z {") > strings.Index(style, ".a {") {
		t.Fatalf("cascade order follows file names, not imports:\n%s", style)
	}
}

// TestCSSURLsResolveFromSourceDir checks that a url() is read relative to the stylesheet that wrote
// it, not to the output, so a sheet in a subdirectory can reach a sibling asset with "../".
func TestCSSURLsResolveFromSourceDir(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./src/styles/app.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "src", "styles", "app.css"), ".a { background: url(../../img/logo.png); }\n")
	writeFile(t, filepath.Join(dir, "img", "logo.png"), "PNG")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Both the stylesheet and the image land in the same directory, so the url is a plain sibling.
	style := cssOut(t, result, "main.css")
	if !strings.Contains(style, `url(./logo-`) {
		t.Fatalf("url not resolved from the source directory:\n%s", style)
	}
	if pngs := cssFiles(result, ".png"); len(pngs) != 1 {
		t.Fatalf("png outputs = %v", pngs)
	}
}

// TestCSSURLsUsePublicPath checks that --public-path prefixes the assets a stylesheet points at, so a
// sheet served from a CDN still finds them.
func TestCSSURLsUsePublicPath(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./style.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "style.css"), ".a { background: url(./img/logo.png); }\n")
	writeFile(t, filepath.Join(dir, "img", "logo.png"), "PNG")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{
			OutDir:         filepath.Join(dir, "dist"),
			PublicPath:     "/static/",
			AssetFileNames: "assets/[name]-[hash].[ext]",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	style := cssOut(t, result, "main-")
	if !strings.Contains(style, "url(/static/assets/logo-") {
		t.Fatalf("public path not applied:\n%s", style)
	}
}

// TestCSSIsMinified checks that --minify shrinks the emitted stylesheet.
func TestCSSIsMinified(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./style.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "style.css"), "/* note */\nbody {\n  color: red;\n  margin: 0px;\n}\n")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Minify:  true,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if style := cssOut(t, result, "main.css"); style != "body{color:red;margin:0}" {
		t.Fatalf("minified = %q", style)
	}
}

// TestPageStyleBlockIsRewritten checks that a <style> body is treated as CSS: its urls are emitted and
// rewritten, and the rest of the page keeps its bytes.
func TestPageStyleBlockIsRewritten(t *testing.T) {
	dir := htmlProject(t, map[string]string{
		"index.html": "<html><head><style>\n  .a { background: url(./img/hero.png); }\n</style></head>" +
			"<body><script type=\"module\" src=\"./main.ts\"></script></body></html>",
		"main.ts":      "export const v = 1;\n",
		"img/hero.png": "PNG",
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
	if !strings.Contains(page, `url(./assets/hero-`) {
		t.Fatalf("style url not rewritten:\n%s", page)
	}
	if pngs := cssFiles(result, ".png"); len(pngs) != 1 {
		t.Fatalf("style asset not emitted once: %v", pngs)
	}
}

// TestLibModeCSSKeepsRelativeURLs checks that a copied stylesheet points at its asset from where the
// stylesheet itself lands.
func TestLibModeCSSKeepsRelativeURLs(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ts"), "import \"./css/site.css\";\nexport const v = 1;\n")
	writeFile(t, filepath.Join(dir, "css", "site.css"), ".a { background: url(../img/logo.png); }\n")
	writeFile(t, filepath.Join(dir, "img", "logo.png"), "PNG")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeLib,
		Entries: []string{filepath.Join(dir, "main.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var style string
	for _, file := range result.Files {
		if strings.HasSuffix(file.Path, "site.css") {
			style = file.Data
		}
	}
	if style == "" {
		t.Fatalf("stylesheet not emitted: %v", pathsOf(result.Files))
	}
	if !strings.Contains(style, `url(./logo-`) {
		t.Fatalf("url not relative to the copied stylesheet:\n%s", style)
	}
}
