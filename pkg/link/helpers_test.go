package link

import (
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"

	"github.com/startracex/properpack/pkg/filepath"
)

// testResolver resolves relative specifiers against the importer and treats bare specifiers as external.
type testResolver struct{}

func (testResolver) Resolve(importer, spec string) (string, bool, error) {
	if strings.HasPrefix(spec, ".") {
		dir := path.Dir(filepath.ToSlash(importer))
		return path.Clean(path.Join(dir, spec)), false, nil
	}
	return spec, true, nil
}

// testChunks maps module ids to chunk paths for code-splitting tests.
type testChunks map[string]string

func (c testChunks) ChunkPath(moduleID string) (string, bool) {
	rel, ok := c[moduleID]
	return rel, ok
}

func linkModulesTest(t *testing.T, mods map[string]string, entry string, opts Options) (string, error) {
	t.Helper()
	table := make(map[string]Module, len(mods))
	for id, code := range mods {
		table[id] = Module{ID: id, Code: code}
	}
	opts.Resolver = testResolver{}
	res, err := Link(table, entry, opts)
	if err != nil {
		return "", err
	}
	return res.Code, nil
}

func linkTest(t *testing.T, mods map[string]string, entry string, opts Options) string {
	t.Helper()
	code, err := linkModulesTest(t, mods, entry, opts)
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	return code
}

// runESMImports executes an ES module bundle and returns the JSON shape of its namespace.
func runESMImports(t *testing.T, code string) string {
	t.Helper()
	return runNodeModule(t, code, "esm")
}

func runNodeModule(t *testing.T, code, kind string) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	ext := ".mjs"
	script := `const { pathToFileURL } = await import("node:url");
const m = await import(pathToFileURL(process.argv[2]).href);
console.log(JSON.stringify(m));`
	scriptExt := ".mjs"
	if kind == "cjs" {
		ext = ".cjs"
		scriptExt = ".cjs"
		script = `const m = require(process.argv[2]);
console.log(JSON.stringify(m));`
	}
	bundle := filepath.Join(dir, "bundle"+ext)
	check := filepath.Join(dir, "check"+scriptExt)
	if err := os.WriteFile(bundle, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(check, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", check, bundle).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s\n--- bundle ---\n%s", err, out, code)
	}
	return strings.TrimSpace(string(out))
}

// runCJSScript executes a CommonJS bundle and runs tail with `m` bound to module.exports.
func runCJSScript(t *testing.T, code, tail string) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.cjs")
	check := filepath.Join(dir, "check.cjs")
	if err := os.WriteFile(bundle, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "const m = require(process.argv[2]);\n" + tail
	if err := os.WriteFile(check, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", check, bundle).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s\n--- bundle ---\n%s", err, out, code)
	}
	return strings.TrimSpace(string(out))
}

// runESMScript executes the bundle and runs tail with `m` bound to its namespace.
func runESMScript(t *testing.T, code, tail string) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.mjs")
	check := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(bundle, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `const { pathToFileURL } = await import("node:url");
const m = await import(pathToFileURL(process.argv[2]).href);
` + tail
	if err := os.WriteFile(check, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", check, bundle).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s\n--- bundle ---\n%s", err, out, code)
	}
	return strings.TrimSpace(string(out))
}

// runESMTopLevel executes a script body whose dynamic import of the bundle is appended.
func runESMTopLevel(t *testing.T, code, body string) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.mjs")
	check := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(bundle, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	script := body + `
const { pathToFileURL } = await import("node:url");
const m = await import(pathToFileURL(process.argv[2]).href);
console.log(JSON.stringify({ module: m, log: globalThis.__log }));`
	if err := os.WriteFile(check, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", check, bundle).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s\n--- bundle ---\n%s", err, out, code)
	}
	return strings.TrimSpace(string(out))
}
