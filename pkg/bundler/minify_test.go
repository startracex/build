package bundler

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/startracex/build/pkg/sourcemap"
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
