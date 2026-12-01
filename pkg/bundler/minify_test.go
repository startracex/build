package bundler

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/startracex/properpack/pkg/plugin"
	"github.com/startracex/properpack/pkg/sourcemap"
)

// nodeRun imports bundlePath from a check script and returns its combined output.
func nodeRun(t *testing.T, bundlePath, script string) (string, error) {
	t.Helper()
	scriptPath := filepath.Join(t.TempDir(), "check.mjs")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", scriptPath, bundlePath).CombinedOutput()
	return string(out), err
}

const minifyEntry = `function greet(name: string): string {
	return "hello " + name;
}
function helper(value: number) {
	const doubled = value * 2;
	return doubled + 1;
}
export const message = greet("world");
export const computed = helper(20);
export function add(a: number, b: number) {
	return a + b;
}
`

func TestMinifyShrinksBundle(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), minifyEntry)
	build := func(minify bool) string {
		result, err := Generate(context.Background(), Options{
			Mode:    ModeApp,
			Minify:  minify,
			Entries: []string{filepath.Join(dir, "index.ts")},
			Outputs: []OutputOptions{{OutFile: filepath.Join(dir, "out.mjs")}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result.JavaScript()
	}
	plain := build(false)
	shrunk := build(true)
	if len(shrunk) >= len(plain) {
		t.Fatalf("minify did not shrink: %d -> %d\n%s", len(plain), len(shrunk), shrunk)
	}
	for _, name := range []string{"greet", "helper", "doubled"} {
		if strings.Contains(shrunk, name) {
			t.Fatalf("local binding %q kept its name: %s", name, shrunk)
		}
	}
	if !strings.Contains(shrunk, "add") {
		t.Fatalf("exported name was renamed: %s", shrunk)
	}
	got := runNode(t, shrunk, `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
const ok = m.message === "hello world" && m.computed === 41 && m.add(2, 3) === 5;
console.log(ok ? "ok" : "bad");
`)
	if strings.TrimSpace(got) != "ok" {
		t.Fatalf("minified bundle behaved differently: %s", got)
	}
}

func TestMinifyKeepsSourceMap(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "index.ts")
	writeFile(t, entry, minifyEntry)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Minify:  true,
		Entries: []string{entry},
		Outputs: []OutputOptions{{
			OutFile:   filepath.Join(dir, "out.mjs"),
			SourceMap: new(true),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := outputNamed(t, result.Files, "out.mjs.map")
	m, err := sourcemap.ParseMap(raw)
	if err != nil {
		t.Fatalf("map does not parse: %v", err)
	}
	text := m.JSON()
	if !strings.Contains(text, "index.ts") {
		t.Fatalf("map lost its source: %s", text)
	}
	if !strings.Contains(text, "greet") {
		t.Fatalf("map lost its sourcesContent: %s", text)
	}
	if strings.Contains(text, "minify") {
		t.Fatalf("map still points at the intermediate text: %s", text)
	}
	code := outputNamed(t, result.Files, "out.mjs")
	if !strings.Contains(code, "//# sourceMappingURL=out.mjs.map") {
		t.Fatalf("source map comment lost: %s", code)
	}
}

func TestMinifyLibraryImports(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "dep.ts"), `export function double(value: number) { return value * 2; }`)
	writeFile(t, filepath.Join(dir, "index.ts"), `import { double } from "./dep";
export const answer = double(21);
`)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeLib,
		Minify:  true,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	code := outputNamed(t, result.Files, "index.js")
	dep := outputNamed(t, result.Files, "dep.js")
	for _, body := range []string{code, dep} {
		if strings.Contains(body, "\n\n") || strings.Contains(body, "\t") {
			t.Fatalf("output was not minified:\n%s", body)
		}
	}
	writeFile(t, filepath.Join(dir, "dist", "index.js"), code)
	writeFile(t, filepath.Join(dir, "dist", "dep.js"), dep)
	out, err := nodeRun(t, filepath.Join(dir, "dist", "index.js"), `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
console.log(m.answer === 42 ? "ok" : "bad");
`)
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "ok" {
		t.Fatalf("minified library behaved differently: %s", out)
	}
}

func TestMinifyIIFEKeepsGlobalName(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 42;`)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Minify:  true,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutFile:   filepath.Join(dir, "out.js"),
			Format:    FormatIIFE,
			Name:      "MyBundle",
			SourceMap: new(true),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	code := outputNamed(t, result.Files, "out.js")
	if !strings.Contains(code, "var MyBundle=") {
		t.Fatalf("IIFE global name was renamed: %s", code)
	}
	if strings.Contains(code, "module") {
		t.Fatalf("IIFE body was not mangled: %s", code)
	}
	check := runNodeExt(t, code, "js", `
const fs = require("fs");
const vm = require("vm");
const sandbox = {};
vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), sandbox);
console.log(JSON.stringify({ bundle: !!sandbox.MyBundle, value: sandbox.MyBundle && sandbox.MyBundle.value }));
`)
	if got := strings.TrimSpace(check); got != `{"bundle":true,"value":42}` {
		t.Fatalf("minified IIFE runtime = %s", got)
	}
	raw := outputNamed(t, result.Files, "out.js.map")
	if !strings.Contains(raw, "index.ts") || strings.Contains(raw, `"minify"`) {
		t.Fatalf("map lost its sources: %s", raw)
	}
}

func TestMinifyKeepsFormatPerOutput(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), minifyEntry)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Minify:  true,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{OutFile: filepath.Join(dir, "out.js"), Format: FormatIIFE, Name: "MyBundle"},
			{OutFile: filepath.Join(dir, "out.mjs"), Format: FormatESM},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	iife := outputNamed(t, result.Files, "out.js")
	esm := outputNamed(t, result.Files, "out.mjs")
	if !strings.Contains(iife, "var MyBundle=") {
		t.Fatalf("IIFE global name was renamed: %s", iife)
	}
	if strings.Contains(esm, "greet") || strings.Contains(esm, "doubled") {
		t.Fatalf("ESM top-level names were not mangled: %s", esm)
	}
	if !strings.Contains(esm, "add") {
		t.Fatalf("exported name was renamed: %s", esm)
	}
}

func TestMinifyFormatSurvivesGenerateRename(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 42;`)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Minify:  true,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutFile: filepath.Join(dir, "out.js"),
			Format:  FormatIIFE,
			Name:    "MyBundle",
		}},
		Plugins: []plugin.Plugin{{
			Generate: func(_ context.Context, files map[string]plugin.File) (map[string]plugin.File, error) {
				for key, f := range files {
					if strings.HasSuffix(key, "out.js") {
						f.FileName = filepath.Join(dir, "renamed.js")
						files[key] = f
					}
				}
				return files, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	code := outputNamed(t, result.Files, "renamed.js")
	if !strings.Contains(code, "var MyBundle=") {
		t.Fatalf("renamed IIFE lost its global name: %s", code)
	}
	entry := filepath.ToSlash(filepath.Join(dir, "index.ts"))
	if got := result.Sources[entry]; !strings.HasSuffix(got, "renamed.js") {
		t.Fatalf("Sources did not follow FileName: %q", got)
	}
}

// Only outputs of the same shape can emit the same text, so only a pair of them turns the cache on.
func TestShareMinifyOutputs(t *testing.T) {
	same := []OutputOptions{
		{OutFile: "a/out.js", Format: FormatESM},
		{OutFile: "b/out.js", Format: FormatESM},
	}
	if !shareMinifyOutputs(same) {
		t.Fatal("outputs that differ only by directory should share")
	}
	for name, outputs := range map[string][]OutputOptions{
		"one output":  {{OutFile: "a/out.js", Format: FormatESM}},
		"format":      {{OutFile: "a/out.js", Format: FormatESM}, {OutFile: "b/out.js", Format: FormatCJS}},
		"global name": {{OutFile: "a/out.js", Format: FormatIIFE, Name: "A"}, {OutFile: "b/out.js", Format: FormatIIFE, Name: "B"}},
		"public path": {{OutFile: "a/out.js", Format: FormatESM, PublicPath: "/a/"}, {OutFile: "b/out.js", Format: FormatESM, PublicPath: "/b/"}},
	} {
		if shareMinifyOutputs(outputs) {
			t.Fatalf("%s: the cache should stay off", name)
		}
	}
}

// Two outputs that carry the same JavaScript share one minify run, and each still maps to its own file.
func TestMinifySharesResultAcrossOutputs(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), minifyEntry)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Minify:  true,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{OutFile: filepath.Join(dir, "a.mjs"), SourceMap: new(true)},
			{OutFile: filepath.Join(dir, "b.mjs"), SourceMap: new(true)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The trailer names each output, so the shared part is the text before it.
	shared := func(name string) string {
		code := outputNamed(t, result.Files, name)
		body, _, _ := strings.Cut(code, "//# sourceMappingURL=")
		return body
	}
	if a, b := shared("a.mjs"), shared("b.mjs"); a != b {
		t.Fatalf("outputs of the same text differ:\n%s\n%s", a, b)
	}
	for _, name := range []string{"a.mjs.map", "b.mjs.map"} {
		m, err := sourcemap.ParseMap(outputNamed(t, result.Files, name))
		if err != nil {
			t.Fatalf("%s does not parse: %v", name, err)
		}
		if text := m.JSON(); !strings.Contains(text, "index.ts") || !strings.Contains(text, "greet") {
			t.Fatalf("%s lost its source or content: %s", name, text)
		}
	}
}

func TestGenerateSeesMinifiedJS(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), minifyEntry)
	var seen string
	_, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Minify:  true,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{OutFile: filepath.Join(dir, "out.mjs")}},
		Plugins: []plugin.Plugin{{
			Generate: func(_ context.Context, files map[string]plugin.File) (map[string]plugin.File, error) {
				for key, file := range files {
					if strings.HasSuffix(key, "out.mjs") {
						seen = file.Data
					}
				}
				return files, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(seen, "greet") || strings.Contains(seen, "doubled") {
		t.Fatalf("hook saw unminified code: %s", seen)
	}
	if strings.Count(seen, "\n") > 2 {
		t.Fatalf("hook saw unminified whitespace: %s", seen)
	}
}
