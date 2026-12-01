package bundler

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/plugin"
	"github.com/startracex/properpack/pkg/resolve"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/core"
)

func TestBuildRequiresMode(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 1;`)
	_, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutDir: filepath.Join(dir, "dist"),
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported mode") {
		t.Fatalf("error = %v", err)
	}
}

func TestBuildToWritesFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 1;`)
	var written []Output
	result, err := Build(context.Background(), Options{
		Mode:    ModeLib,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutDir:      filepath.Join(dir, "dist"),
			SourceMap:   new(true),
			Declaration: new(true),
		}},
		Plugins: []plugin.Plugin{{
			Generate: func(_ context.Context, files map[string]plugin.File) (map[string]plugin.File, error) {
				files[filepath.Join(dir, "dist", "extra.txt")] = plugin.File{Data: "extra\n"}
				return files, nil
			},
		}},
	}, func(file Output) error {
		written = append(written, file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Files) != 0 {
		t.Fatalf("BuildTo kept files: %v", pathsOf(result.Files))
	}
	if result.JavaScript() == "" {
		t.Fatal("BuildTo lost the entry JavaScript")
	}
	if result.Sources[filepath.ToSlash(filepath.Join(dir, "index.ts"))] == "" {
		t.Fatalf("sources = %v", result.Sources)
	}
	names := map[string]string{}
	for _, file := range written {
		names[filepath.Base(file.Path)] = file.Data
	}
	for _, name := range []string{"index.js", "index.js.map", "index.d.ts", "extra.txt"} {
		if _, ok := names[name]; !ok {
			t.Fatalf("missing %s in %v", name, pathsOf(written))
		}
	}
}

func TestBuildToWriterError(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 1;`)
	sentinel := errors.New("disk full")
	_, err := Build(context.Background(), Options{
		Mode:    ModeLib,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	}, func(Output) error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v", err)
	}
	if _, err := Build(context.Background(), Options{}, nil); err == nil {
		t.Fatal("nil writer should be rejected")
	}
}

func TestFixtureBundle(t *testing.T) {
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join("testdata", "app", "index.ts")}})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if strings.Contains(code, "__factories") || strings.Contains(code, "__esModule") || strings.Contains(code, "__importDefault") || strings.Contains(code, "require(") {
		t.Fatalf("bundle still uses a CommonJS runtime:\n%s", code)
	}
	abs, err := filepath.Abs(filepath.Join("testdata", "app", "index.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(code, filepath.ToSlash(abs)) || strings.Contains(code, abs) {
		t.Fatalf("bundle contains an absolute path:\n%s", code)
	}
	if strings.Contains(code, `from "./`) || strings.Contains(code, `import("./`) {
		t.Fatalf("local modules were not inlined:\n%s", code)
	}
	if !strings.Contains(code, "React.createElement") {
		t.Fatal("tsx file was not transpiled to React.createElement")
	}
	if !strings.Contains(code, "export default") || !strings.Contains(code, "function add") || !strings.Contains(code, "export {") {
		t.Fatalf("bundle is not linked ESM:\n%s", code)
	}
	if strings.Contains(code, "drop-math") {
		t.Fatalf("unused export was not tree-shaken:\n%s", code)
	}

	out := runBundle(t, code)
	if out.Add != 5 || out.Product != 8 || out.Greet != "hello world" || out.Default != "hello world" {
		t.Fatalf("exports = %+v", out)
	}
	if out.Label != "bundled" || out.Banner != "ok" || out.Note != "indexed" {
		t.Fatalf("linked modules = %+v", out)
	}
	if out.Hello != "function" {
		t.Fatalf("Hello = %q", out.Hello)
	}
	if out.Read != 2 {
		t.Fatalf("live binding read() = %d, want 2", out.Read)
	}
	if out.Load != 7 {
		t.Fatalf("dynamic import load() = %d, want 7", out.Load)
	}
}

func TestImportCycle(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.ts")
	b := filepath.Join(dir, "b.ts")
	if err := os.WriteFile(a, []byte(`import { fromA } from "./b.js";
export const mark = "A";
export function both(): string { return mark + fromA(); }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(`import { mark } from "./a.js";
export function fromA(): string { return mark; }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{a}})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	dir = t.TempDir()
	bundlePath := filepath.Join(dir, "bundle.mjs")
	scriptPath := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(bundlePath, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scriptPath, []byte(`
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
if (m.both() !== "AA") process.exit(1);
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", scriptPath, bundlePath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

func TestBundleLibrary(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `import { secret } from "pkg"; export const value = secret;`)
	writeFile(t, filepath.Join(dir, "node_modules", "pkg", "package.json"), `{"name":"pkg","type":"module","main":"index.js"}`)
	writeFile(t, filepath.Join(dir, "node_modules", "pkg", "index.js"), `export const secret = "BUNDLED_SECRET";`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Mode:    ModeLib,
		Outputs: []OutputOptions{{
			OutDir: out,
		}},
		Bundle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var body string
	for _, file := range result.Files {
		if file.Path == filepath.Join(out, "index.js") {
			body = file.Data
		}
	}
	if strings.Contains(body, `from "pkg"`) {
		t.Fatalf("package should be bundled:\n%s", body)
	}
}

func TestJSXEmitModes(t *testing.T) {
	cases := []struct {
		mode JSX
		want core.JsxEmit
	}{
		{"", core.JsxEmitReact},
		{JSXReact, core.JsxEmitReact},
		{JSXAutomatic, core.JsxEmitReactJSX},
		{JSXReactJSXDev, core.JsxEmitReactJSXDev},
		{JSXPreserve, core.JsxEmitPreserve},
		{JSXReactNative, core.JsxEmitReactNative},
	}
	for _, tc := range cases {
		got, err := jsxEmit(tc.mode)
		if err != nil || got != tc.want {
			t.Errorf("jsxEmit(%q) = %v, %v; want %v", tc.mode, got, err, tc.want)
		}
	}
	if _, err := jsxEmit(JSX("bad")); err == nil {
		t.Fatal("expected unsupported jsx mode to fail")
	}
}

func TestJSXAutomatic(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", "react"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ui.tsx"), []byte(`
export function Hello(name: string) {
  return <span className="hi">{name}</span>;
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node_modules", "react", "package.json"), []byte(`{
  "name": "react",
  "exports": { "./jsx-runtime": "./jsx-runtime.js" }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node_modules", "react", "jsx-runtime.js"), []byte(`
export function jsx(type, props) { return { type, props }; }
export function jsxs(type, props) { return { type, props }; }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, err := Bundle(context.Background(), Options{
		Mode:            ModeApp,
		Entries:         []string{filepath.Join(dir, "ui.tsx")},
		CompilerOptions: &core.CompilerOptions{Jsx: core.JsxEmitReactJSX},
	})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if strings.Contains(code, `require("react/jsx-runtime")`) {
		t.Fatal("jsx runtime was left external")
	}
	out := runNode(t, code, `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
const el = m.Hello("Ada");
if (!el || el.type !== "span" || !el.props || el.props.className !== "hi") {
  console.error(JSON.stringify(el));
  process.exit(1);
}
console.log("ok");
`)
	if strings.TrimSpace(out) != "ok" {
		t.Fatalf("output %q", out)
	}
}

func TestMissingImport(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "index.ts")
	if err := os.WriteFile(entry, []byte(`import { missing } from "./missing.js";
export const value = missing;
`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{entry}})
	if err == nil || !strings.Contains(err.Error(), "missing.js") {
		t.Fatalf("error = %v", err)
	}
}

func TestSyntaxError(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "broken.ts")
	if err := os.WriteFile(entry, []byte("export const x: = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{entry}})
	if err == nil || !strings.Contains(err.Error(), "TS") {
		t.Fatalf("error = %v", err)
	}
}

func TestResolveHook(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "index.ts")
	other := filepath.Join(dir, "other.ts")
	if err := os.WriteFile(entry, []byte(`import { thing } from "alias:thing";
export const value = thing;
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("export const thing = 11;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Resolve: func(_, spec string) (string, bool, error) {
			if spec == "alias:thing" {
				return other, true, nil
			}
			return "", false, nil
		},
	})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	out := runBundle(t, code)
	if out.Value != 11 {
		t.Fatalf("value = %d", out.Value)
	}
}

func TestPluginHooks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.ts")
	virtualID := filepath.Join(dir, "plugin-virtual")
	entry := filepath.Join(dir, "index.ts")
	outFile := filepath.Join(dir, "out.js")
	markerTransform := "/* plugin-transform */"
	markerBundle := "/* plugin-bundle */"

	if err := os.WriteFile(real, []byte("export const fromFile = 3;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte(`import { fromFile } from "bare:pkg";
import { virtualVal } from "virtual:mod";
export const sum = fromFile + virtualVal;
`), 0o644); err != nil {
		t.Fatal(err)
	}

	plugs := []plugin.Plugin{{
		Resolve: func(_ context.Context, source, _ string) (string, bool, bool, error) {
			switch source {
			case "bare:pkg":
				return real, false, true, nil
			case "virtual:mod":
				return virtualID, false, true, nil
			}
			return "", false, false, nil
		},
		Load: func(_ context.Context, id string) (string, bool, error) {
			if filepath.ToSlash(id) == modpath.ModuleID(virtualID) {
				return "export const virtualVal = 7;\n", true, nil
			}
			return "", false, nil
		},
		Transform: func(_ context.Context, code, _ string) (string, *sourcemap.Map, error) {
			return code + "\n" + markerTransform + "\n", nil, nil
		},
		Generate: func(_ context.Context, files map[string]plugin.File) (map[string]plugin.File, error) {
			for key, file := range files {
				if strings.HasSuffix(key, ".js") {
					file.Data += "\n" + markerBundle + "\n"
					files[key] = file
				}
			}
			files[filepath.Join(dir, "extra.txt")] = plugin.File{Data: "extra\n"}
			return files, nil
		},
	}}

	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Outputs: []OutputOptions{{
			OutFile: outFile,
		}},
		Plugins: plugs,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	code := result.JavaScript()
	if !strings.Contains(code, markerTransform) {
		t.Fatalf("transform marker missing:\n%s", code)
	}
	if !strings.Contains(code, markerBundle) {
		t.Fatalf("Generate marker missing:\n%s", code)
	}
	runNode(t, code, `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
if (m.sum !== 10) { console.error("sum", m.sum); process.exit(1); }
`)
	var extra bool
	for _, f := range result.Files {
		if strings.HasSuffix(f.Path, "extra.txt") && f.Data == "extra\n" {
			extra = true
		}
	}
	if !extra {
		t.Fatalf("Generate did not append extra.txt; files=%v", result.Files)
	}
}

func TestPluginInitHook(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "index.ts")
	outFile := filepath.Join(dir, "from-init.js")
	if err := os.WriteFile(entry, []byte("export const value = __VALUE__;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var order []string
	plugs := []plugin.Plugin{
		InitPlugin(func(_ context.Context, opts Options) (Options, error) {
			order = append(order, "define")
			opts.Define = map[string]string{"__VALUE__": "41"}
			return opts, nil
		}),
		InitPlugin(func(_ context.Context, opts Options) (Options, error) {
			order = append(order, "output")
			opts.Outputs = []OutputOptions{{OutFile: outFile}}
			return opts, nil
		}),
		{
			Init: func(_ context.Context, value any) (any, error) {
				order = append(order, "keep")
				return nil, nil
			},
		},
	}

	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Outputs: []OutputOptions{{OutFile: filepath.Join(dir, "original.js")}},
		Plugins: plugs,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if got, want := strings.Join(order, ","), "define,output,keep"; got != want {
		t.Fatalf("Init order = %q, want %q", got, want)
	}
	code := result.JavaScript()
	if !strings.Contains(code, "41") || strings.Contains(code, "__VALUE__") {
		t.Fatalf("Init define was not applied:\n%s", code)
	}
	var renamed bool
	for _, f := range result.Files {
		if strings.HasSuffix(f.Path, "from-init.js") {
			renamed = true
		}
		if strings.HasSuffix(f.Path, "original.js") {
			t.Fatalf("original output survived Init: %s", f.Path)
		}
	}
	if !renamed {
		t.Fatalf("Init output rename missing; files=%v", result.Files)
	}
}

func TestPluginInitRejectsWrongType(t *testing.T) {
	_, err := Generate(context.Background(), Options{
		Mode: ModeApp,
		Plugins: []plugin.Plugin{{
			Init: func(context.Context, any) (any, error) { return "bad", nil },
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "want bundler.Options") {
		t.Fatalf("error = %v, want Init type mismatch", err)
	}
}

type bundleResult struct {
	Add     int    `json:"add"`
	Greet   string `json:"greet"`
	Default string `json:"default"`
	Label   string `json:"label"`
	Product int    `json:"product"`
	Banner  string `json:"banner"`
	Hello   string `json:"hello"`
	Note    string `json:"note"`
	Read    int    `json:"read"`
	Load    int    `json:"load"`
	Value   int    `json:"value"`
}

func TestShadowedImport(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "c.ts"), []byte("export const n = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.ts"), []byte(`import { n } from "./c.js";
export function wrapped(): number {
  const n = 2;
  return n;
}
export function outer(): number {
  return n;
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	out := runNode(t, code, `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
if (m.wrapped() !== 2 || m.outer() !== 1) {
  console.error(m.wrapped(), m.outer());
  process.exit(1);
}
console.log("ok");
`)
	if strings.TrimSpace(out) != "ok" {
		t.Fatalf("output %q", out)
	}
}

func TestCJSFormat(t *testing.T) {
	code, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join("testdata", "app", "index.ts")},
		Outputs: []OutputOptions{{
			Format: FormatCJS,
		}},
	})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if strings.Contains(code, "export default") {
		t.Fatal("cjs bundle contains an ESM export")
	}
	abs, err := filepath.Abs(filepath.Join("testdata", "app", "index.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(code, filepath.ToSlash(abs)) || strings.Contains(code, abs) {
		t.Fatalf("cjs bundle contains an absolute path:\n%s", code)
	}
	out := runCJS(t, code)
	if out.Add != 5 || out.Default != "hello world" || out.Read != 2 {
		t.Fatalf("exports = %+v", out)
	}
}

func TestPackageResolution(t *testing.T) {
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join("testdata", "pkgapp", "src", "index.ts")}})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if strings.Contains(code, "__factories") || strings.Contains(code, "__esModule") || strings.Contains(code, "require(") {
		t.Fatalf("bundle still uses a CommonJS runtime:\n%s", code)
	}
	abs, err := filepath.Abs(filepath.Join("testdata", "pkgapp", "src", "index.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(code, filepath.ToSlash(abs)) || strings.Contains(code, "C:/") || strings.Contains(code, "C:\\") {
		t.Fatalf("bundle contains an absolute path:\n%s", code)
	}
	if strings.Contains(code, "drop-me") {
		t.Fatalf("unused package export was not tree-shaken:\n%s", code)
	}
	if !strings.Contains(code, `from "node:path"`) {
		t.Fatalf("node builtin was not kept as an ESM import:\n%s", code)
	}
	raw := runNode(t, code, `
import { pathToFileURL } from "node:url";
import { sep } from "node:path";
const m = await import(pathToFileURL(process.argv[2]).href);
console.log(JSON.stringify({
  fromMain: m.fromMain,
  fromModule: m.fromModule,
  fromExports: m.fromExports,
  fromSub: m.fromSub,
  title: m.title,
  sep
}));
`)
	var got struct {
		FromMain    string `json:"fromMain"`
		FromModule  string `json:"fromModule"`
		FromExports string `json:"fromExports"`
		FromSub     string `json:"fromSub"`
		Title       string `json:"title"`
		Sep         string `json:"sep"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if got.FromMain != "main"+got.Sep || got.FromModule != "from-module" || got.FromExports != "exports-import" || got.FromSub != "sub" || got.Title != "app" {
		t.Fatalf("resolved exports = %+v", got)
	}

	cjs, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join("testdata", "pkgapp", "src", "index.ts")},
		Outputs: []OutputOptions{{
			Format: FormatCJS,
		}},
	})
	if err != nil {
		t.Fatalf("cjs bundle: %v", err)
	}
	cjsRaw := runNodeExt(t, cjs, "cjs", `
const { sep } = require("node:path");
const m = require(process.argv[2]);
console.log(JSON.stringify({
  fromModule: m.fromModule,
  fromExports: m.fromExports,
  fromMain: m.fromMain,
  sep
}));
`)
	var cjsGot struct {
		FromModule  string `json:"fromModule"`
		FromExports string `json:"fromExports"`
		FromMain    string `json:"fromMain"`
		Sep         string `json:"sep"`
	}
	if err := json.Unmarshal([]byte(cjsRaw), &cjsGot); err != nil {
		t.Fatalf("decode %q: %v", cjsRaw, err)
	}
	if cjsGot.FromModule != "from-main" || cjsGot.FromExports != "exports-require" || cjsGot.FromMain != "main"+cjsGot.Sep {
		t.Fatalf("cjs resolution = %+v", cjsGot)
	}
	if strings.Contains(cjs, "__commonJS") {
		t.Fatalf("static CJS exports used runtime helper:\n%s", cjs)
	}
}

func TestCJSDynamicInterop(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "dyn.js"), `
const key = "fromDyn";
exports[key] = "dynamic-value";
`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
import { fromDyn } from "./dyn.js";
export { fromDyn };
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "__commonJS") {
		t.Fatalf("dynamic CJS should use __commonJS:\n%s", code)
	}
	raw := runNode(t, code, `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
console.log(JSON.stringify({ fromDyn: m.fromDyn }));
`)
	var got struct {
		FromDyn string `json:"fromDyn"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if got.FromDyn != "dynamic-value" {
		t.Fatalf("fromDyn = %q", got.FromDyn)
	}
}

func TestCJSHelperNameCollision(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "dyn.js"), `
const key = "fromDyn";
exports[key] = "dynamic-value";
`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
import { fromDyn } from "./dyn.js";
export const __commonJS = "user";
export { fromDyn };
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "var __commonJS = (cb)") {
		t.Fatalf("helper should keep preferred name:\n%s", code)
	}
	if !strings.Contains(code, `__commonJS$2`) && !strings.Contains(code, `"user"`) {
		t.Fatalf("user __commonJS binding should be renamed:\n%s", code)
	}
	raw := runNode(t, code, `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
console.log(JSON.stringify({ fromDyn: m.fromDyn, helper: m.__commonJS }));
`)
	var got struct {
		FromDyn string `json:"fromDyn"`
		Helper  string `json:"helper"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if got.FromDyn != "dynamic-value" || got.Helper != "user" {
		t.Fatalf("got = %+v", got)
	}
}

func TestCSSAndAssetQueries(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "app.css"), `body { color: red; }`)
	writeFile(t, filepath.Join(dir, "note.txt"), `hello raw`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
import "./app.css";
import text from "./note.txt?raw";
import url from "./note.txt?url";
export { text, url };
`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutFile:  filepath.Join(out, "bundle.mjs"),
			Manifest: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	js := result.JavaScript()
	if !strings.Contains(js, "hello raw") {
		t.Fatalf("bundle missing raw asset:\n%s", js)
	}
	// ?url assets get a content-hash in the emitted path.
	if !strings.Contains(js, "note-") || !strings.Contains(js, ".txt") {
		t.Fatalf("bundle missing hashed url asset:\n%s", js)
	}
	var sawCSS, sawManifest bool
	for _, f := range result.Files {
		if strings.HasSuffix(f.Path, "bundle.css") {
			sawCSS = true
			if !strings.Contains(f.Data, "color: red") {
				t.Fatalf("css = %s", f.Data)
			}
		}
		if strings.HasSuffix(f.Path, "manifest.json") {
			sawManifest = true
		}
	}
	if !sawCSS || !sawManifest {
		t.Fatalf("missing css or manifest in %#v", result.Files)
	}
}

func TestDefineDropAliasDual(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "src", "util.ts"), `export const tag = "util";`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
import { tag } from "@/util";
console.log("drop-me");
export const mode = __MODE__;
export { tag };
`)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutFile: filepath.Join(dir, "out", "index.mjs")},
			{Format: FormatCJS, OutFile: filepath.Join(dir, "out", "index.cjs")},
		},
		Alias:  map[string]string{"@": filepath.ToSlash(filepath.Join(dir, "src"))},
		Define: map[string]string{"__MODE__": `"prod"`},
		Drop:   []string{"console"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Files) < 2 {
		t.Fatalf("files = %#v", result.Files)
	}
	var esm, cjs string
	for _, f := range result.Files {
		switch {
		case strings.HasSuffix(f.Path, ".mjs"):
			esm = f.Data
		case strings.HasSuffix(f.Path, ".cjs"):
			cjs = f.Data
		}
	}
	if esm == "" || cjs == "" {
		t.Fatalf("missing dual outputs: %#v", result.Files)
	}
	if strings.Contains(esm, "drop-me") || strings.Contains(esm, "__MODE__") {
		t.Fatalf("define/drop failed:\n%s", esm)
	}
	if !strings.Contains(esm, `"prod"`) || !strings.Contains(esm, "util") {
		t.Fatalf("esm:\n%s", esm)
	}
}

func TestIIFEFormat(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 42;`)
	code, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			Format: FormatIIFE,
			Name:   "App",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "var App = (function") || !strings.Contains(code, "module.exports") {
		t.Fatalf("iife:\n%s", code)
	}
	check := runNodeExt(t, code, "js", `
const fs = require("fs");
const vm = require("vm");
const code = fs.readFileSync(process.argv[2], "utf8");
const sandbox = {};
vm.runInNewContext(code, sandbox);
console.log(JSON.stringify({ value: sandbox.App && sandbox.App.value }));
`)
	var got struct {
		Value int `json:"value"`
	}
	if err := json.Unmarshal([]byte(check), &got); err != nil || got.Value != 42 {
		t.Fatalf("iife runtime = %q err=%v", check, err)
	}
}

func TestUMDNamedDefaultExports(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `
export const named = 3;
export default 9;
`)
	code, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			Format: FormatUMD,
			Name:   "Pkg",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "module.exports") {
		t.Fatalf("expected CJS-linked body:\n%s", code)
	}
	raw := runNodeExt(t, code, "cjs", `
const m = require(process.argv[2]);
console.log(JSON.stringify({ named: m.named, d: m.default }));
`)
	var got struct {
		Named int `json:"named"`
		D     int `json:"d"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Named != 3 || got.D != 9 {
		t.Fatalf("umd exports = %q err=%v", raw, err)
	}
}

func TestUMDFormat(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 7;`)
	code, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			Format: FormatUMD,
			Name:   "Lib",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, `root["Lib"]`) || !strings.Contains(code, "module.exports = factory()") {
		t.Fatalf("umd:\n%s", code)
	}
	raw := runNodeExt(t, code, "cjs", `
const m = require(process.argv[2]);
console.log(JSON.stringify({ value: m.value }));
`)
	var got struct {
		Value int `json:"value"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Value != 7 {
		t.Fatalf("umd require = %q", raw)
	}
}

func TestPropertyTreeShake(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "data.ts"), `
export const bag = {
  keep: "KEEP_PROP",
  drop: "DROP_PROP",
};
`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
import { bag } from "./data";
export const value = bag.keep;
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "KEEP_PROP") {
		t.Fatalf("kept prop missing:\n%s", code)
	}
	if strings.Contains(code, "DROP_PROP") {
		t.Fatalf("unused object prop was not shaken:\n%s", code)
	}
}

func TestAppSourceMapCompose(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `
export function hello(name: string): string {
  return "hi " + name;
}
`)
	sm := true
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutFile:   filepath.Join(dir, "out", "bundle.mjs"),
			SourceMap: &sm,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var mapData string
	for _, f := range result.Files {
		if strings.HasSuffix(f.Path, ".map") {
			mapData = f.Data
		}
	}
	if mapData == "" {
		t.Fatal("missing source map")
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(mapData), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["version"] != float64(3) {
		t.Fatalf("map = %s", mapData)
	}
	mappings, _ := raw["mappings"].(string)
	if mappings == "" {
		t.Fatalf("empty mappings: %s", mapData)
	}
	sources, _ := raw["sources"].([]any)
	if len(sources) == 0 {
		t.Fatalf("no sources: %s", mapData)
	}
}

func TestIIFERequiresGlobalName(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 1;`)
	_, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			Format: FormatIIFE,
		}},
	})
	if err == nil {
		t.Fatal("expected error for missing global name")
	}
}

func TestMultiEntrySharedChunk(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "util.ts"), `export const shared = "SHARED_MARK";`)
	writeFile(t, filepath.Join(dir, "a.ts"), `
import { shared } from "./util";
export const fromA = shared;
`)
	writeFile(t, filepath.Join(dir, "b.ts"), `
import { shared } from "./util";
export const fromB = shared;
`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "a.ts"), filepath.Join(dir, "b.ts")},
		Mode:    ModeApp,
		Outputs: []OutputOptions{{
			OutDir: out,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sharedFiles, entryFiles int
	sharedHits := 0
	for _, f := range result.Files {
		if !strings.HasSuffix(f.Path, ".js") && !strings.HasSuffix(f.Path, ".mjs") {
			continue
		}
		if strings.Contains(f.Path, "shared") || strings.Contains(f.Path, "chunks") {
			sharedFiles++
			if strings.Contains(f.Data, "SHARED_MARK") {
				sharedHits++
			}
		} else {
			entryFiles++
			if strings.Contains(f.Data, "SHARED_MARK") {
				t.Fatalf("shared mark inlined into entry %s:\n%s", f.Path, f.Data)
			}
		}
	}
	if sharedFiles == 0 || sharedHits == 0 {
		t.Fatalf("expected shared chunk with mark; files=%v", result.Files)
	}
	if entryFiles < 2 {
		t.Fatalf("expected two entry files, got %d in %#v", entryFiles, result.Files)
	}
}

func TestSplittingDynamicImport(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "lazy.ts"), `export const lazy = "lazy";`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
export async function load() {
  const m = await import("./lazy");
  return m.lazy;
}
`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Mode:    ModeApp,
		Outputs: []OutputOptions{{
			OutDir: out,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	js := result.JavaScript()
	if !strings.Contains(js, "import(") || strings.Contains(js, `Promise.resolve`) {
		t.Fatalf("expected chunk import:\n%s", js)
	}
	var sawChunk bool
	for _, f := range result.Files {
		if strings.Contains(f.Path, "chunks") {
			sawChunk = true
		}
	}
	if !sawChunk {
		t.Fatalf("no chunk files: %#v", result.Files)
	}
}

// The dependency cache holds the packages a dev loop reads again and again, and nothing else:
// a project module is edited constantly, so caching it there would only accumulate stale entries.
func TestDepsCacheCachesPackagesOnly(t *testing.T) {
	dir := t.TempDir()
	depsCache := filepath.Join(dir, "node_modules", ".build", "deps")
	writeFile(t, filepath.Join(dir, "node_modules", "dep", "package.json"), `{"name":"dep","type":"module","module":"index.js"}`)
	writeFile(t, filepath.Join(dir, "node_modules", "dep", "index.js"), `export const dep = 1;
`)
	writeFile(t, filepath.Join(dir, "src", "index.ts"), `import { dep } from "dep";
export const value = dep;
`)
	opts := Options{
		Mode:         ModeApp,
		Entries:      []string{filepath.Join(dir, "src", "index.ts")},
		Outputs:      []OutputOptions{{OutFile: filepath.Join(dir, "out.mjs")}},
		DepsCacheDir: depsCache,
	}
	before, err := Generate(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(depsCache)
	if err != nil {
		t.Fatalf("dependency cache not written: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("cache holds %d entries, want the one dependency: %v", len(entries), namesOf(entries))
	}
	entry := filepath.Join(depsCache, entries[0].Name())
	first, err := os.Stat(entry)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Generate(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := filesOf(after), filesOf(before); !maps.Equal(got, want) {
		t.Fatalf("cached build output differs:\n%v\n---\n%v", got, want)
	}
	// A hit is never written back, so the entry keeps the time the first build stamped on it.
	reused, err := os.Stat(entry)
	if err != nil {
		t.Fatal(err)
	}
	if !reused.ModTime().Equal(first.ModTime()) {
		t.Fatalf("dependency entry rewritten on a hit: %v -> %v", first.ModTime(), reused.ModTime())
	}
	entries, err = os.ReadDir(depsCache)
	if err != nil || len(entries) != 1 {
		t.Fatalf("a second build changed the entry count: %v %v", err, namesOf(entries))
	}
}

func namesOf(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestTranspileCache(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	writeFile(t, filepath.Join(dir, "index.ts"), `export const n = 1;`)
	opts := Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutFile: filepath.Join(dir, "a.mjs"),
		}},
		CacheDir: cache,
	}
	if _, err := Generate(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(cache)
	if err != nil || len(entries) == 0 {
		t.Fatalf("cache not written: %v", err)
	}
	if _, err := Generate(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
}

// A cache entry holds the text from before Transform and define/drop run,
// so a changed transform must reach the output instead of a stale entry,
// and neither change may cost a cache entry it never wrote.
func TestTranspileCacheIgnoresLaterStages(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	writeFile(t, filepath.Join(dir, "index.ts"), `export const tag = "MARK";
export const flag = __FLAG__;
`)
	build := func(marker, flag string) string {
		t.Helper()
		result, err := Generate(context.Background(), Options{
			Mode:     ModeApp,
			Entries:  []string{filepath.Join(dir, "index.ts")},
			Outputs:  []OutputOptions{{OutFile: filepath.Join(dir, "out.mjs")}},
			CacheDir: cacheDir,
			Define:   map[string]string{"__FLAG__": `"` + flag + `"`},
			Plugins: []plugin.Plugin{{
				// The name is the same in both builds on purpose: a name cannot fingerprint behavior.
				Name: "rewrite",
				Transform: func(_ context.Context, code, _ string) (string, *sourcemap.Map, error) {
					return strings.ReplaceAll(code, `"MARK"`, `"`+marker+`"`), nil, nil
				},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var js string
		for _, f := range result.Files {
			switch filepath.Ext(f.Path) {
			case ".mjs", ".js":
				js += f.Data
			}
		}
		return js
	}
	cacheEntries := func() int {
		t.Helper()
		entries, err := os.ReadDir(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}

	first := build("one", "alpha")
	if !strings.Contains(first, `"one"`) || !strings.Contains(first, `"alpha"`) {
		t.Fatalf("first build did not reach the transform and define stages:\n%s", first)
	}
	if n := cacheEntries(); n != 1 {
		t.Fatalf("cache entries after the first build = %d, want 1", n)
	}
	second := build("two", "beta")
	if !strings.Contains(second, `"two"`) || !strings.Contains(second, `"beta"`) {
		t.Fatalf("a cache entry from before the transform was reused:\n%s", second)
	}
	if strings.Contains(second, `"one"`) || strings.Contains(second, `"alpha"`) {
		t.Fatalf("second build kept output from the first build:\n%s", second)
	}
	if n := cacheEntries(); n != 1 {
		t.Fatalf("cache entries = %d after changing only the transform and define, want the same entry", n)
	}
}

func runBundle(t *testing.T, code string) bundleResult {
	t.Helper()
	raw := runNode(t, code, `
import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
const load = typeof m.load === "function" ? await m.load() : 0;
console.log(JSON.stringify({
  add: m.add ? m.add(2, 3) : 0,
  greet: m.greet ? m.greet("world") : "",
  default: typeof m.default === "function" ? m.default("world") : "",
  label: m.label || "",
  product: m.product || 0,
  banner: m.banner || "",
  hello: typeof m.Hello,
  note: m.note || "",
  read: m.read ? m.read() : 0,
  load,
  value: m.value || 0,
}));
`)
	var result bundleResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return result
}

func runCJS(t *testing.T, code string) bundleResult {
	t.Helper()
	raw := runNodeExt(t, code, "cjs", `
const m = require(process.argv[2]);
Promise.resolve(typeof m.load === "function" ? m.load() : 0).then((load) => {
  console.log(JSON.stringify({
    add: m.add ? m.add(2, 3) : 0,
    greet: m.greet ? m.greet("world") : "",
    default: typeof m.default === "function" ? m.default("world") : "",
    label: m.label || "",
    product: m.product || 0,
    banner: m.banner || "",
    hello: typeof m.Hello,
    note: m.note || "",
    read: m.read ? m.read() : 0,
    load: load || 0,
    value: m.value || 0,
  }));
}).catch((err) => { console.error(err); process.exit(1); });
`)
	var result bundleResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return result
}

func TestEmitDefaultsMatchTSC(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 1;`)
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Mode:    ModeLib,
		Outputs: []OutputOptions{{
			OutDir: filepath.Join(dir, "dist"),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = outputNamed(t, result.Files, "index.js")
	for _, file := range result.Files {
		lower := strings.ToLower(file.Path)
		if strings.HasSuffix(lower, ".map") || strings.HasSuffix(lower, ".d.ts") {
			t.Fatalf("unexpected emit with unset flags: %s", file.Path)
		}
	}
}

func TestExportConditions(t *testing.T) {
	got := resolve.ExportConditions([]string{"development", "module", "import", ""})
	if len(got) < 2 || got[0] != "module" {
		t.Fatalf("exportConditions = %v", got)
	}
	seen := map[string]int{}
	for _, c := range got {
		seen[c]++
	}
	if seen["module"] != 1 || seen["development"] != 1 || seen["import"] != 0 || seen["require"] != 0 || seen["default"] != 0 {
		t.Fatalf("exportConditions = %v", got)
	}
}

func TestManualChunks(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "vendor.ts"), `export const vend = "VENDOR";`)
	writeFile(t, filepath.Join(dir, "a.ts"), `
import { vend } from "./vendor";
export const a = vend + "-a";
`)
	writeFile(t, filepath.Join(dir, "b.ts"), `
import { vend } from "./vendor";
export const b = vend + "-b";
`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "a.ts"), filepath.Join(dir, "b.ts")},
		Outputs: []OutputOptions{{
			OutDir: out,
			ManualChunks: map[string]string{
				"vendor": "vendor",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sawManual bool
	for _, f := range result.Files {
		if strings.Contains(filepath.ToSlash(f.Path), "chunks/vendor.js") {
			sawManual = true
			if !strings.Contains(f.Data, "VENDOR") {
				t.Fatalf("manual chunk missing vendor:\n%s", f.Data)
			}
		}
	}
	if !sawManual {
		t.Fatalf("missing chunks/vendor.js in %#v", pathsOf(result.Files))
	}
}

func TestDefineConstantFold(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `
const flag = __DEV__;
export const live = flag ? "dev" : "prod";
if (false) {
  console.log("DEAD_BRANCH");
}
`)
	code, err := Bundle(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Define:  map[string]string{"__DEV__": "false"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(code, "DEAD_BRANCH") {
		t.Fatalf("dead branch not folded:\n%s", code)
	}
	if !strings.Contains(code, "prod") {
		t.Fatalf("expected prod branch:\n%s", code)
	}
}

func TestDualOutputsSplitOnce(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "shared.ts"), `export const s = "SHARED";`)
	writeFile(t, filepath.Join(dir, "a.ts"), `
import { s } from "./shared";
export const a = s;
`)
	writeFile(t, filepath.Join(dir, "b.ts"), `
import { s } from "./shared";
export const b = s;
`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "a.ts"), filepath.Join(dir, "b.ts")},
		Outputs: []OutputOptions{
			{Format: FormatESM, OutDir: filepath.Join(out, "esm")},
			{Format: FormatCJS, OutDir: filepath.Join(out, "cjs")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var esmShared, cjsShared int
	for _, f := range result.Files {
		p := filepath.ToSlash(f.Path)
		if strings.Contains(p, "/esm/") && strings.Contains(p, "shared") && strings.HasSuffix(p, ".js") {
			esmShared++
		}
		if strings.Contains(p, "/cjs/") && strings.Contains(p, "shared") && strings.HasSuffix(p, ".js") {
			cjsShared++
		}
	}
	if esmShared == 0 || cjsShared == 0 {
		t.Fatalf("expected shared chunks in both formats: %#v", pathsOf(result.Files))
	}
}

func pathsOf(files []Output) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

func TestAppDeclarationsAndSourceMap(t *testing.T) {
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join("testdata", "app", "index.ts")},
		Outputs: []OutputOptions{{
			OutFile:   filepath.Join("dist", "app.mjs"),
			SourceMap: new(true),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	js := outputNamed(t, result.Files, "app.mjs")
	if !strings.Contains(js, "sourceMappingURL=app.mjs.map") {
		t.Fatalf("bundle missing source map comment:\n%s", js)
	}
	if strings.Contains(js, "drop-math") || strings.Contains(js, `from "./`) {
		t.Fatalf("app bundle changed shape:\n%s", js)
	}
	raw := outputNamed(t, result.Files, "app.mjs.map")
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["version"] != float64(3) {
		t.Fatalf("map version = %v", decoded["version"])
	}
	sources, _ := decoded["sources"].([]any)
	var sawTS bool
	for _, source := range sources {
		name, _ := source.(string)
		if strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx") {
			sawTS = true
		}
	}
	if !sawTS || decoded["mappings"] == "" {
		t.Fatalf("map sources = %v mappings = %v", sources, decoded["mappings"])
	}
	for _, file := range result.Files {
		if strings.HasSuffix(strings.ToLower(file.Path), ".d.ts") || strings.HasSuffix(strings.ToLower(file.Path), ".d.ts.map") {
			t.Fatalf("app mode wrote a declaration: %s", file.Path)
		}
	}
}

func TestLibraryMode(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `
import { add } from "./math";
export { add };
import { secret } from "left-out";
export const sum = add(2, 3);
export const leaked: string = secret;
export function load(): Promise<number> {
  return import("./dep").then((mod) => mod.value);
}
`)
	writeFile(t, filepath.Join(dir, "math.ts"), `
export function add(a: number, b: number): number { return a + b; }
`)
	writeFile(t, filepath.Join(dir, "dep.ts"), `
export const value = 7;
`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Mode:    ModeLib,
		Outputs: []OutputOptions{{
			OutDir:         out,
			SourceMap:      new(true),
			Declaration:    new(true),
			DeclarationMap: new(true),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	js := outputNamed(t, result.Files, "index.js")
	if !strings.Contains(js, `from "./math.js"`) || !strings.Contains(js, `from "left-out"`) || !strings.Contains(js, `import("./dep.js")`) {
		t.Fatalf("library entry did not keep module boundaries:\n%s", js)
	}
	if strings.Contains(js, "return a + b") {
		t.Fatalf("math was inlined into the entry:\n%s", js)
	}
	math := outputNamed(t, result.Files, "math.js")
	if !strings.Contains(math, "function add") {
		t.Fatalf("math.js:\n%s", math)
	}
	dts := outputNamed(t, result.Files, "math.d.ts")
	if !strings.Contains(dts, "add(a: number, b: number): number") {
		t.Fatalf("math.d.ts:\n%s", dts)
	}
	indexDTS := outputNamed(t, result.Files, "index.d.ts")
	if !strings.Contains(indexDTS, `from "./math.js"`) || !strings.Contains(indexDTS, "sum: number") || strings.Contains(indexDTS, "sum: any") {
		t.Fatalf("index.d.ts:\n%s", indexDTS)
	}
	if !strings.Contains(indexDTS, "sourceMappingURL=index.d.ts.map") {
		t.Fatalf("index.d.ts missing declaration map comment:\n%s", indexDTS)
	}
	declMap := outputNamed(t, result.Files, "index.d.ts.map")
	var declDecoded map[string]any
	if err := json.Unmarshal([]byte(declMap), &declDecoded); err != nil {
		t.Fatal(err)
	}
	if declDecoded["version"] != float64(3) || declDecoded["mappings"] == "" {
		t.Fatalf("declaration map = %s", declMap)
	}
	declSources, _ := declDecoded["sources"].([]any)
	var sawDeclSource bool
	for _, source := range declSources {
		name, _ := source.(string)
		if strings.HasSuffix(name, "index.ts") && !filepath.IsAbs(name) {
			sawDeclSource = true
		}
	}
	if !sawDeclSource {
		t.Fatalf("declaration map sources = %v", declSources)
	}
	raw := outputNamed(t, result.Files, "index.js.map")
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["version"] != float64(3) || decoded["mappings"] == "" {
		t.Fatalf("library map = %s", raw)
	}
	for _, file := range result.Files {
		if !strings.HasPrefix(file.Path, filepath.ToSlash(out)) {
			t.Fatalf("output %s is outside %s", file.Path, out)
		}
	}
}

func TestExternalPackage(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `
import { secret } from "left-out";
export const value = secret;
`)
	writeFile(t, filepath.Join(dir, "node_modules", "left-out", "package.json"), `{"type":"module","main":"index.js"}`)
	writeFile(t, filepath.Join(dir, "node_modules", "left-out", "index.js"), `export const secret = "BUNDLED_SECRET";`)
	code, err := Bundle(context.Background(), Options{
		Mode:     ModeApp,
		Entries:  []string{filepath.Join(dir, "index.ts")},
		External: []string{"left-out"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(code, "BUNDLED_SECRET") || !strings.Contains(code, `from "left-out"`) {
		t.Fatalf("external package was bundled:\n%s", code)
	}
}

func TestSideEffectsFalse(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "package.json"), `{"sideEffects":false}`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
import "./effect.js";
export function value(): number { return 1; }
`)
	writeFile(t, filepath.Join(dir, "effect.ts"), `
console.log("SIDE_EFFECT_MARKER");
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(code, "SIDE_EFFECT_MARKER") {
		t.Fatalf("side-effect-free module was kept:\n%s", code)
	}
}

func TestJSONImportTrimsWhitespace(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "data.json"), "\r\n\r\n{\r\n  \"x\": 1\r\n}\r\n\r\n")
	writeFile(t, filepath.Join(dir, "index.ts"), `
import data from "./data.json";
export default data;
`)
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutDir: filepath.Join(dir, "out"),
			Format: FormatCJS,
		}},
		Mode: ModeLib,
	})
	if err != nil {
		t.Fatal(err)
	}
	var dataJS string
	var names []string
	for _, f := range result.Files {
		names = append(names, f.Path)
		if filepath.Base(f.Path) == "data.js" {
			dataJS = f.Data
		}
	}
	if dataJS == "" {
		t.Fatalf("missing data.js in %v", names)
	}
	if strings.Contains(dataJS, "module.exports = \n") || strings.Contains(dataJS, "module.exports = \r") {
		t.Fatalf("JSON shim kept leading whitespace:\n%s", dataJS)
	}
	if !strings.HasPrefix(strings.TrimSpace(dataJS), "module.exports = {") {
		t.Fatalf("JSON shim = %q", dataJS)
	}
}

func TestSideEffectImportKept(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `import "./effect.js";`)
	writeFile(t, filepath.Join(dir, "effect.ts"), `
console.log("SIDE_EFFECT_MARKER");
export const unused = 1;
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "SIDE_EFFECT_MARKER") {
		t.Fatalf("side-effect import dropped console.log:\n%s", code)
	}
	if strings.Contains(code, "unused") {
		t.Fatalf("unused export from side-effect module was kept:\n%s", code)
	}
}

func TestPureAnnotationTreeShake(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `
function mark(tag: string) { return tag; }
const kept = /*#__PURE__*/ mark("KEEP_PURE");
const dropped = /*#__PURE__*/ mark("DROP_PURE");
/*#__PURE__*/ mark("DROP_STMT");
export { kept };
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "KEEP_PURE") {
		t.Fatalf("used PURE call was dropped:\n%s", code)
	}
	if strings.Contains(code, "DROP_PURE") || strings.Contains(code, "DROP_STMT") {
		t.Fatalf("unused PURE calls were kept:\n%s", code)
	}
}

func TestUnusedClassTreeShake(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `
class Dropped { method() { return "DROP_CLASS"; } }
class Kept { method() { return "KEEP_CLASS"; } }
export function value() { return new Kept().method(); }
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "KEEP_CLASS") {
		t.Fatalf("used class was dropped:\n%s", code)
	}
	if strings.Contains(code, "DROP_CLASS") || strings.Contains(code, "class Dropped") {
		t.Fatalf("unused class was kept:\n%s", code)
	}
}

func TestSideEffectsGlob(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "package.json"), `{"sideEffects":["*.css"]}`)
	writeFile(t, filepath.Join(dir, "index.ts"), `
import "./effect.js";
import "./style.css";
export function value(): number { return 1; }
`)
	writeFile(t, filepath.Join(dir, "effect.ts"), `
console.log("JS_SIDE_EFFECT");
`)
	writeFile(t, filepath.Join(dir, "style.css"), `.x { color: red; }`)
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "index.ts")},
		Outputs: []OutputOptions{{
			OutDir: filepath.Join(dir, "out"),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var js string
	var hasCSS bool
	for _, f := range result.Files {
		switch filepath.Ext(f.Path) {
		case ".js", ".mjs":
			js += f.Data
		case ".css":
			hasCSS = true
		}
	}
	if strings.Contains(js, "JS_SIDE_EFFECT") {
		t.Fatalf("JS side-effect module should be shaken with sideEffects:[\"*.css\"]:\n%s", js)
	}
	if !hasCSS {
		t.Fatal("CSS side-effect import was not kept")
	}
}

func TestUnusedImportKeepsSideEffects(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.js"), `
import { unused } from "./effect.js";
export const value = 1;
`)
	writeFile(t, filepath.Join(dir, "effect.js"), `
console.log("UNUSED_IMPORT_EFFECT");
export function unused() { return 1; }
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.js")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "UNUSED_IMPORT_EFFECT") {
		t.Fatalf("an unused import dropped the module's side effects:\n%s", code)
	}
	if strings.Contains(code, "function unused") {
		t.Fatalf("an unused import kept the export it never used:\n%s", code)
	}
}

func TestUnusedImportDroppedWhenPackageHasNoSideEffects(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "pkg", "package.json"), `{"sideEffects":false}`)
	writeFile(t, filepath.Join(dir, "index.js"), `
import { unused } from "./pkg/effect.js";
export const value = 1;
`)
	writeFile(t, filepath.Join(dir, "pkg", "effect.js"), `
console.log("PACKAGE_EFFECT");
export function unused() { return 1; }
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.js")}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(code, "PACKAGE_EFFECT") {
		t.Fatalf(`a package with "sideEffects":false kept its effects:\n%s`, code)
	}
}

func TestUnusedReexportKeepsSideEffects(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "mod.js"), `
console.log("REEXPORT_EFFECT");
export function f() { return 1; }
`)
	writeFile(t, filepath.Join(dir, "barrel.js"), `export { f } from "./mod.js";`)
	writeFile(t, filepath.Join(dir, "index.js"), `
import { f } from "./barrel.js";
export const value = 1;
`)
	code, err := Bundle(context.Background(), Options{
		Mode: ModeApp, Entries: []string{filepath.Join(dir, "index.js")}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "REEXPORT_EFFECT") {
		t.Fatalf("an unused re-export dropped the module's side effects:\n%s", code)
	}
}

func TestOutputsHaveIndependentEmitSettings(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 1;`)
	withMaps := filepath.Join(dir, "with-maps")
	plain := filepath.Join(dir, "plain")
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Mode:    ModeLib,
		Outputs: []OutputOptions{
			{
				OutDir:         withMaps,
				SourceMap:      new(true),
				Declaration:    new(true),
				DeclarationMap: new(true),
			},
			{OutDir: plain, Declaration: new(true)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	maps, declarations, plainMaps, plainDeclarations := 0, 0, 0, 0
	for _, file := range result.Files {
		path := filepath.ToSlash(file.Path)
		switch {
		case strings.HasPrefix(path, filepath.ToSlash(withMaps)+"/") && strings.HasSuffix(path, ".js.map"):
			maps++
		case strings.HasPrefix(path, filepath.ToSlash(withMaps)+"/") && strings.HasSuffix(path, ".d.ts"):
			declarations++
		case strings.HasPrefix(path, filepath.ToSlash(plain)+"/") && strings.HasSuffix(path, ".map"):
			plainMaps++
		case strings.HasPrefix(path, filepath.ToSlash(plain)+"/") && strings.HasSuffix(path, ".d.ts"):
			plainDeclarations++
		}
	}
	if maps == 0 || declarations == 0 {
		t.Fatalf("first output missing maps or declarations: %v", pathsOf(result.Files))
	}
	if plainMaps != 0 {
		t.Fatalf("second output emitted maps: %v", pathsOf(result.Files))
	}
	if plainDeclarations == 0 {
		t.Fatalf("second output missing declarations: %v", pathsOf(result.Files))
	}
}

func TestOutputsInheritCompilerOptions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.ts"), `export const value = 1;`)
	inherited := filepath.Join(dir, "inherited")
	overridden := filepath.Join(dir, "overridden")
	result, err := Generate(context.Background(), Options{
		Entries: []string{filepath.Join(dir, "index.ts")},
		Mode:    ModeLib,
		CompilerOptions: &core.CompilerOptions{
			SourceMap:      core.TSTrue,
			Declaration:    core.TSTrue,
			DeclarationMap: core.TSTrue,
		},
		Outputs: []OutputOptions{
			{OutDir: inherited},
			{
				OutDir:         overridden,
				SourceMap:      new(false),
				DeclarationMap: new(false),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inheritedPrefix := filepath.ToSlash(inherited) + "/"
	overriddenPrefix := filepath.ToSlash(overridden) + "/"
	counts := map[string]int{}
	for _, file := range result.Files {
		path := filepath.ToSlash(file.Path)
		switch {
		case strings.HasPrefix(path, inheritedPrefix) && strings.HasSuffix(path, ".js.map"):
			counts["inheritedJSMap"]++
		case strings.HasPrefix(path, inheritedPrefix) && strings.HasSuffix(path, ".d.ts.map"):
			counts["inheritedDTSMap"]++
		case strings.HasPrefix(path, inheritedPrefix) && strings.HasSuffix(path, ".d.ts"):
			counts["inheritedDTS"]++
		case strings.HasPrefix(path, overriddenPrefix) && strings.HasSuffix(path, ".d.ts"):
			counts["overriddenDTS"]++
		case strings.HasPrefix(path, overriddenPrefix) && strings.HasSuffix(path, ".map"):
			counts["overriddenMap"]++
		}
	}
	if counts["inheritedJSMap"] == 0 || counts["inheritedDTS"] == 0 || counts["inheritedDTSMap"] == 0 {
		t.Fatalf("inherited output missing tsconfig artifacts: %v", pathsOf(result.Files))
	}
	if counts["overriddenDTS"] == 0 {
		t.Fatalf("overridden output missing inherited declarations: %v", pathsOf(result.Files))
	}
	if counts["overriddenMap"] != 0 {
		t.Fatalf("overridden output ignored explicit false: %v", pathsOf(result.Files))
	}
}

func outputNamed(t *testing.T, files []Output, name string) string {
	t.Helper()
	var data string
	n := 0
	for _, file := range files {
		if filepath.Base(file.Path) == name {
			data = file.Data
			n++
		}
	}
	if n != 1 {
		var names []string
		for _, file := range files {
			names = append(names, file.Path)
		}
		t.Fatalf("file %s matched %d outputs in %v", name, n, names)
	}
	return data
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runNode(t *testing.T, code, script string) string {
	t.Helper()
	return runNodeExt(t, code, "esm", script)
}

func runNodeExt(t *testing.T, code, kind, script string) string {
	t.Helper()
	dir := t.TempDir()
	ext := ".mjs"
	scriptExt := ".mjs"
	switch kind {
	case "cjs":
		ext = ".cjs"
		scriptExt = ".cjs"
	case "js":
		ext = ".js"
		scriptExt = ".cjs"
	}
	bundlePath := filepath.Join(dir, "bundle"+ext)
	scriptPath := filepath.Join(dir, "check"+scriptExt)
	if err := os.WriteFile(bundlePath, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", scriptPath, bundlePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return string(out)
}

// A canceled context stops the walk before it parses and emits the whole graph.
func TestCanceledBuildStopsEarly(t *testing.T) {
	dir := t.TempDir()
	entry := writeModuleGraph(t, dir, 200)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Generate(ctx, Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist")}},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}
