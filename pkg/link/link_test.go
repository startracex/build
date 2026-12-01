package link

import (
	"strings"
	"testing"
)

// TestDefaultAnonymousDeclarations guards `export default function(){}` / `class{}`:
// the stripped declaration must stay valid and the default export must survive.
func TestDefaultAnonymousDeclarations(t *testing.T) {
	cases := []struct {
		name string
		src  string
		tail string
		want string
	}{
		{"function", `export default function () { return "f"; }`,
			`console.log(JSON.stringify({ value: m.default() }));`, `"f"`},
		{"async-function", `export default async function () { return "f"; }`,
			`console.log(JSON.stringify({ value: await m.default() }));`, `"f"`},
		{"generator", `export default function* () { yield "f"; }`,
			`console.log(JSON.stringify({ value: [...m.default()] }));`, `["f"]`},
		{"class", `export default class { greet() { return "c"; } }`,
			`console.log(JSON.stringify({ value: new m.default().greet() }));`, `"c"`},
		{"class-extends", `class Base { greet() { return "b"; } }
export default class extends Base {}`,
			`console.log(JSON.stringify({ value: new m.default().greet() }));`, `"b"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := linkTest(t, map[string]string{"index.js": tc.src}, "index.js", Options{})
			got := runESMScript(t, code, tc.tail)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("default export missing: %s\n%s", got, code)
			}
		})
	}
}

// TestCJSStaticExportReusesLocal guards exports whose name matches an existing module local.
func TestCJSStaticExportReusesLocal(t *testing.T) {
	cases := []struct {
		name string
		cjs  string
		body string
		kind string
	}{
		{
			name: "wholesale-shorthand",
			cjs: `const x = 1;
module.exports = { x };
`,
			body: `import def from "./dep.js";
console.log(JSON.stringify(def));`,
			kind: "esm",
		},
		{
			name: "exports-property",
			cjs: `const x = 1;
exports.x = x;
`,
			body: `import def, { x } from "./dep.js";
console.log(JSON.stringify({ def, x }));`,
			kind: "esm",
		},
		{
			name: "shadowed-property",
			cjs: `const a = 1;
module.exports = { a: 2 };
`,
			body: `import def, { a } from "./dep.js";
console.log(JSON.stringify({ def, a }));`,
			kind: "esm",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := linkTest(t, map[string]string{
				"index.js": tc.body,
				"dep.js":   tc.cjs,
			}, "index.js", Options{})
			if strings.Contains(code, "const x = x") || strings.Contains(code, "const a = a") {
				t.Fatalf("self-referential declaration:\n%s", code)
			}
			got := runESMTopLevel(t, code, "")
			switch tc.name {
			case "wholesale-shorthand":
				if !strings.Contains(got, `"x":1`) {
					t.Fatalf("default export lost x: %s\n%s", got, code)
				}
			case "exports-property":
				if !strings.Contains(got, `"x":1`) || !strings.Contains(got, `"def":{"x":1}`) {
					t.Fatalf("exports property lost: %s\n%s", got, code)
				}
			case "shadowed-property":
				if !strings.Contains(got, `"a":2`) {
					t.Fatalf("export should be 2: %s\n%s", got, code)
				}
			}
		})
	}
}

// TestObjectPropertyPruningKeepsSideEffects guards dropping unused object properties whose initializers run code.
func TestObjectPropertyPruningKeepsSideEffects(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { log } from "./log.js";
const o = { a: log("EFFECT"), b: 1 };
console.log(JSON.stringify({ b: o.b }));
`,
		"log.js": `export function log(s) { globalThis.__log = (globalThis.__log || []).concat(s); return s; }
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	if !strings.Contains(code, "EFFECT") {
		t.Fatalf("side-effectful property initializer was pruned:\n%s", code)
	}
	got := runESMTopLevel(t, code, "globalThis.__log = [];")
	if !strings.Contains(got, `"EFFECT"`) {
		t.Fatalf("side effect did not run: %s\n%s", got, code)
	}
}

// TestObjectAccessorBodyReferencesStayLive guards getters in non-escaping object literals:
// their bodies must be scanned so imported bindings they read are not dropped.
func TestObjectAccessorBodyReferencesStayLive(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { helper } from "./helper.js";
const o = { get x() { return helper(); } };
console.log(JSON.stringify({ x: o.x }));
`,
		"helper.js": `export function helper() { return "H"; }
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	got := runESMImports(t, code)
	_ = got
	// The bundle is an entry with no exports; execute it and read stdout via a wrapper.
	out := runESMTopLevel(t, code, "")
	if !strings.Contains(out, `"H"`) {
		t.Fatalf("getter body reference was dropped: %s\n%s", out, code)
	}
}

// TestOverlappingEditsKeepModuleBody guards the rename inside a pruned object property.
// An edit set that overlaps would silently drop the whole module body.
func TestOverlappingEditsKeepModuleBody(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { helper } from "./helper.js";
import { other } from "./0x.js";
const o = { a: helper(), b: 1 };
console.log(JSON.stringify({ b: o.b, other }));
`,
		"0x.js": `const helper = 2;
export const other = helper + 1;
`,
		"helper.js": `const helper = () => 1;
export { helper };
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	if !strings.Contains(code, "console.log") {
		t.Fatalf("module body was dropped:\n%s", code)
	}
	out := runESMTopLevel(t, code, "")
	if !strings.Contains(out, `"other":3`) || !strings.Contains(out, `"b":1`) {
		t.Fatalf("module body was dropped: %s\n%s", out, code)
	}
}

// TestInternalNamespaceReexport guards `export * as ns from "./m"`.
func TestInternalNamespaceReexport(t *testing.T) {
	mods := map[string]string{
		"index.js": `export * as ns from "./m.js";
`,
		"m.js": `export const value = 1;
export default "d";
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	got := runESMImports(t, code)
	if !strings.Contains(got, `"value":1`) || !strings.Contains(got, `"default":"d"`) {
		t.Fatalf("namespace re-export lost members: %s\n%s", got, code)
	}
}

// TestNamespaceImportReexport guards `import * as ns ...; export { ns }`.
func TestNamespaceImportReexport(t *testing.T) {
	mods := map[string]string{
		"index.js": `import * as ns from "./m.js";
export { ns };
`,
		"m.js": `export const value = 2;
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	got := runESMImports(t, code)
	if !strings.Contains(got, `"value":2`) {
		t.Fatalf("namespace import re-export lost members: %s\n%s", got, code)
	}
}

// TestExternalReexports guards re-exports that target an external module.
func TestExternalReexports(t *testing.T) {
	mods := map[string]string{
		"index.js": `export { named } from "ext";
export { named as alias } from "ext";
export { default as extDefault } from "ext";
export * as ns from "ext";
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	for _, want := range []string{`from "ext"`, "named", "alias", "extDefault", `* as`} {
		if !strings.Contains(code, want) {
			t.Fatalf("external re-export lost %q:\n%s", want, code)
		}
	}
}

// TestExternalImportedBindingReexport guards re-exporting a binding that came from an external import.
func TestExternalImportedBindingReexport(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { named } from "ext";
import def from "ext";
export { named as renamed };
export default def;
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	if !strings.Contains(code, `import`) || !strings.Contains(code, `from "ext"`) {
		t.Fatalf("external import backing a re-export was dropped:\n%s", code)
	}
	if !strings.Contains(code, "renamed") || !strings.Contains(code, "export default") {
		t.Fatalf("re-exported bindings were dropped:\n%s", code)
	}
}

// TestExternalSideEffectImport guards `import "ext"`.
func TestExternalSideEffectImport(t *testing.T) {
	code := linkTest(t, map[string]string{
		"index.js": `import "ext";
console.log("body");
`,
	}, "index.js", Options{})
	if !strings.Contains(code, `import "ext"`) {
		t.Fatalf("external side-effect import was dropped:\n%s", code)
	}
	cjs := linkTest(t, map[string]string{
		"index.js": `import "ext";
console.log("body");
`,
	}, "index.js", Options{Format: "cjs"})
	if !strings.Contains(cjs, `require("ext")`) {
		t.Fatalf("external side-effect import was dropped in cjs:\n%s", cjs)
	}
}

// TestClassMemberNamesAreNotRenamed guards class field names sharing a module local name.
func TestClassMemberNamesAreNotRenamed(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { A } from "./a.js";
import { foo } from "./0x.js";
const inst = new A();
console.log(JSON.stringify({ field: inst.foo, foo }));
`,
		"0x.js": `export const foo = 9;
`,
		"a.js": `const foo = 1;
export class A { foo = 2; }
export const v = foo;
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	out := runESMTopLevel(t, code, "")
	if !strings.Contains(out, `"field":2`) {
		t.Fatalf("class field name was renamed: %s\n%s", out, code)
	}
}

// TestLabelsAndImportMetaAreNotRenamed guards `import.meta` and statement labels sharing local names.
func TestLabelsAndImportMetaAreNotRenamed(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { v } from "./a.js";
import { foo, meta, outer } from "./0x.js";
console.log(JSON.stringify({ v, foo, meta, outer }));
`,
		"0x.js": `export const foo = 9;
export const meta = "m";
export const outer = "o";
`,
		"a.js": `const meta = 1;
const outer = 2;
let n = 0;
outer: for (let i = 0; i < 2; i++) { n += i; if (i === 0) continue outer; }
export const v = import.meta.url + ":" + meta + ":" + outer + ":" + n;
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	if !strings.Contains(code, "outer:") {
		t.Fatalf("label was renamed:\n%s", code)
	}
	if !strings.Contains(code, "import.meta") {
		t.Fatalf("import.meta was renamed:\n%s", code)
	}
	out := runESMTopLevel(t, code, "")
	if !strings.Contains(out, `:1:2:1`) {
		t.Fatalf("module body broke after renaming: %s\n%s", out, code)
	}
}

// TestImportOrderSideEffects guards dependency evaluation order following import declarations.
func TestImportOrderSideEffects(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { x } from "./z.js";
import { y } from "./a.js";
console.log(JSON.stringify({ x, y }));
`,
		"z.js": `globalThis.__log = (globalThis.__log || []).concat("z");
export const x = 1;
`,
		"a.js": `globalThis.__log = (globalThis.__log || []).concat("a");
export const y = 2;
`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	out := runESMTopLevel(t, code, "globalThis.__log = [];")
	if !strings.Contains(out, `"z","a"`) {
		t.Fatalf("dependencies ran out of import order: %s\n%s", out, code)
	}
}

// TestBundledRequireRewrites guards CommonJS require() of modules that are inlined into the bundle.
func TestBundledRequireRewrites(t *testing.T) {
	cases := []struct {
		name string
		mods map[string]string
		tail string
		want string
	}{
		{
			name: "cjs-require",
			mods: map[string]string{
				"index.js": `import core from "./core.js";
export const v = core;`,
				"core.js": `const lang = require("./lang.js");
module.exports = { lang };`,
				"lang.js": `module.exports = { name: "ts" };`,
			},
			tail: `console.log(JSON.stringify(m.v));`,
			want: `"name":"ts"`,
		},
		{
			name: "esm-require",
			mods: map[string]string{
				"index.js": `const m = require("./dep.js");
export const v = m.value;`,
				"dep.js": `export const value = 7;`,
			},
			tail: `console.log(JSON.stringify({ value: m.v }));`,
			want: `"value":7`,
		},
		{
			name: "dynamic-cjs-body",
			mods: map[string]string{
				"index.js": `import make from "./factory.js";
export const v = make();`,
				"factory.js": `const key = "fromDyn";
module.exports = function () { return require("./dep.js")[key]; };
exports[key] = "dynamic-value";`,
				"dep.js": `export const fromDyn = "inner";`,
			},
			tail: `console.log(JSON.stringify({ value: m.v }));`,
			want: `"value":"inner"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := linkTest(t, tc.mods, "index.js", Options{})
			if strings.Contains(code, `require("./`) {
				t.Fatalf("bundled require was left in place:\n%s", code)
			}
			got := runESMScript(t, code, tc.tail)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("require result = %s, want %s\n%s", got, tc.want, code)
			}
		})
	}
}

// TestStatementSeparationKept guards statements without semicolons on both sides of an edited one.
func TestStatementSeparationKept(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { a, d } from "./m.js";
console.log(JSON.stringify({ a, d }));`,
		"m.js": "export const a = 1\nexport default 2\nexport const d = 3\n",
	}
	code := linkTest(t, mods, "index.js", Options{})
	out := runESMTopLevel(t, code, "")
	if !strings.Contains(out, `"a":1`) || !strings.Contains(out, `"d":3`) {
		t.Fatalf("statements were joined:\n%s\n%s", out, code)
	}
}

// TestCJSFormatExports guards entry exports in CommonJS output, including an anonymous default.
func TestCJSFormatExports(t *testing.T) {
	mods := map[string]string{
		"index.js": `export default function () { return "f"; }
export const v = 1;
export { v as renamed };
`,
	}
	code := linkTest(t, mods, "index.js", Options{Format: "cjs"})
	got := runCJSScript(t, code, `console.log(JSON.stringify({ v: m.v, renamed: m.renamed, d: m.default() }));`)
	if !strings.Contains(got, `"v":1`) || !strings.Contains(got, `"renamed":1`) || !strings.Contains(got, `"d":"f"`) {
		t.Fatalf("cjs exports = %s\n%s", got, code)
	}
}

// TestNamespaceReexportThroughStar guards a namespace re-export whose module re-exports by star.
func TestNamespaceReexportThroughStar(t *testing.T) {
	mods := map[string]string{
		"index.js": `export * as ns from "./m.js";`,
		"m.js": `export * from "./n.js";
export const own = 1;`,
		"n.js": `export const fromN = 2;`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	got := runESMScript(t, code, `console.log(JSON.stringify({ own: m.ns.own, fromN: m.ns.fromN }));`)
	if !strings.Contains(got, `"own":1`) || !strings.Contains(got, `"fromN":2`) {
		t.Fatalf("namespace lost star exports: %s\n%s", got, code)
	}
}

// TestPreservedExportsSurface guards the exports a shared chunk must expose for its importers.
func TestPreservedExportsSurface(t *testing.T) {
	mods := map[string]string{
		"chunkroot.js": `export const root = "R";`,
		"other.js": `export const shared = "S";
export default "D";`,
	}
	code := linkTest(t, mods, "chunkroot.js", Options{PreserveExports: []string{"chunkroot.js", "other.js"}})
	if !strings.Contains(code, `const shared = "S"`) {
		t.Fatalf("preserved module body missing:\n%s", code)
	}
	for _, want := range []string{"root,", "shared,", `export default`} {
		if !strings.Contains(code, want) {
			t.Fatalf("preserved export %q missing:\n%s", want, code)
		}
	}
	plain := linkTest(t, mods, "chunkroot.js", Options{})
	if strings.Contains(plain, "const shared") {
		t.Fatalf("unpreserved module was rendered:\n%s", plain)
	}
	got := runESMScript(t, code, `console.log(JSON.stringify({ root: m.root, shared: m.shared, def: m.default }));`)
	if !strings.Contains(got, `"root":"R"`) || !strings.Contains(got, `"shared":"S"`) || !strings.Contains(got, `"def":"D"`) {
		t.Fatalf("chunk surface = %s\n%s", got, code)
	}
}

// TestChunkReexports guards re-exports whose target module is emitted in another chunk.
func TestChunkReexports(t *testing.T) {
	mods := map[string]string{
		"index.js":  `export { shared } from "./shared.js";`,
		"shared.js": `export const shared = 1;`,
	}
	code := linkTest(t, mods, "index.js", Options{
		Chunks:       testChunks{"shared.js": "chunks/shared.js"},
		LinkingChunk: "index.js",
	})
	if !strings.Contains(code, `from "./chunks/shared.js"`) {
		t.Fatalf("chunk re-export not pointed at the chunk:\n%s", code)
	}
	if strings.Contains(code, "const shared = 1") {
		t.Fatalf("chunk module was inlined:\n%s", code)
	}
	star := linkTest(t, map[string]string{
		"index.js":  `export * from "./shared.js";`,
		"shared.js": `export const shared = 1;`,
	}, "index.js", Options{
		Chunks:       testChunks{"shared.js": "chunks/shared.js"},
		LinkingChunk: "index.js",
	})
	if !strings.Contains(star, `export * from "./chunks/shared.js"`) {
		t.Fatalf("chunk star re-export not pointed at the chunk:\n%s", star)
	}
}

// TestExternalStarReexport guards `export * from "ext"` for ESM output.
func TestExternalStarReexport(t *testing.T) {
	code := linkTest(t, map[string]string{
		"index.js": `export * from "ext";
`,
	}, "index.js", Options{})
	if !strings.Contains(code, `export * from "ext"`) {
		t.Fatalf("external star re-export was dropped:\n%s", code)
	}
	chained := linkTest(t, map[string]string{
		"index.js": `export * from "./dep.js";
`,
		"dep.js": `export * from "ext";
`,
	}, "index.js", Options{})
	if !strings.Contains(chained, `export * from "ext"`) {
		t.Fatalf("chained external star re-export was dropped:\n%s", chained)
	}
	if _, err := linkModulesTest(t, map[string]string{
		"index.js": `export * from "ext";
`,
	}, "index.js", Options{Format: "cjs"}); err == nil {
		t.Fatal("cjs output should reject an unresolvable external star re-export")
	}
}

// TestCyclicNamespaceReexports guards namespace re-exports that point at each other.
func TestCyclicNamespaceReexports(t *testing.T) {
	mods := map[string]string{
		"index.js": `import { b } from "./a.js";
console.log(JSON.stringify({ nested: typeof b.NamespaceOfB }));`,
		"a.js": `export * as b from "./b.js";`,
		"b.js": `export const NamespaceOfB = "b";
export * as a from "./a.js";`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	out := runESMTopLevel(t, code, "")
	if !strings.Contains(out, `"nested":"string"`) {
		t.Fatalf("cyclic namespace re-export broke: %s\n%s", out, code)
	}
}

// TestDynamicImportWithOptions guards import(spec, options) whose target is inlined.
func TestDynamicImportWithOptions(t *testing.T) {
	mods := map[string]string{
		"index.js": `export async function load() {
  const m = await import("./dep.js", { with: { type: "javascript" } });
  return m.value;
}`,
		"dep.js": `export const value = 5;`,
	}
	code := linkTest(t, mods, "index.js", Options{})
	if strings.Contains(code, `import("./dep.js"`) {
		t.Fatalf("dynamic import of a bundled module was left in place:\n%s", code)
	}
	got := runESMScript(t, code, `console.log(JSON.stringify({ value: await m.load() }));`)
	if !strings.Contains(got, `"value":5`) {
		t.Fatalf("dynamic import result = %s\n%s", got, code)
	}
}

// TestStarExportGraph guards the visited set that stops re-export walks:
// a star cycle has to end instead of looping, and a diamond has to keep the shared export
// that a second path reaches after the first path unwound.
func TestStarExportGraph(t *testing.T) {
	cases := []struct {
		name string
		mods map[string]string
		want []string
	}{
		{
			name: "cycle",
			mods: map[string]string{
				"index.js": `export * from "./a.js";
export const own = 1;
`,
				"a.js": `export * from "./b.js";
export const fromA = "a";
`,
				"b.js": `export * from "./a.js";
export const fromB = "b";
`,
			},
			want: []string{`"own":1`, `"fromA":"a"`, `"fromB":"b"`},
		},
		{
			name: "diamond",
			mods: map[string]string{
				"index.js": `export * from "./a.js";
export * from "./b.js";
`,
				"a.js": `export * from "./shared.js";
export const fromA = "a";
`,
				"b.js": `export * from "./shared.js";
export const fromB = "b";
`,
				"shared.js": `export const shared = "s";
`,
			},
			want: []string{`"fromA":"a"`, `"fromB":"b"`, `"shared":"s"`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := linkTest(t, tc.mods, "index.js", Options{})
			got := runESMImports(t, code)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %s in %s\n%s", want, got, code)
				}
			}
		})
	}
}

// TestParseCacheReusesTree guards the cache a second output or a rebuild reads:
// the same text yields the same tree, changed text parses again,
// and each Link call still gets its own declarations to fill in.
func TestParseCacheReusesTree(t *testing.T) {
	ctx := &linkContext{opts: Options{ParseCache: &ParseCache{}}}
	const src = "export const a = 1;\n"
	first, err := parseLinkedModule(ctx, "index.js", src, "index.js")
	if err != nil {
		t.Fatal(err)
	}
	second, err := parseLinkedModule(ctx, "index.js", src, "index.js")
	if err != nil {
		t.Fatal(err)
	}
	if first.file != second.file {
		t.Fatal("the same text parsed twice")
	}
	if first == second || first.locals["a"] == second.locals["a"] {
		t.Fatal("two Link calls share mutable declarations")
	}
	// Linking writes its state into the locals, so one call must not see the other's.
	second.locals["a"].final = "renamed"
	if first.locals["a"].final != "" {
		t.Fatalf("link state leaked between calls: %q", first.locals["a"].final)
	}
	third, err := parseLinkedModule(ctx, "index.js", "export const a = 2;\n", "index.js")
	if err != nil {
		t.Fatal(err)
	}
	if third.file == first.file {
		t.Fatal("changed text reused the old tree")
	}
	if out := linkTest(t, map[string]string{"index.js": src}, "index.js", Options{ParseCache: &ParseCache{}}); !strings.Contains(out, "export") {
		t.Fatalf("link through the cache produced no exports:\n%s", out)
	}
}

// TestExportlessBundleStaysAModule guards an entry that exports nothing:
// the emitted file still has to read as a module, and a body that only spells "import" or "export"
// inside a string must not be mistaken for module syntax that already marks it.
func TestExportlessBundleStaysAModule(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"plain", `console.log("side effect");`},
		{"import-in-string", `console.log("import value from \"x\"");`},
		{"export-in-string", `console.log("export default 1");`},
		{"import-in-comment", "// import value from \"x\"\nconsole.log(\"side effect\");"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := linkTest(t, map[string]string{"index.js": tc.src}, "index.js", Options{})
			if !strings.Contains(code, "export {};") {
				t.Fatalf("exportless bundle is not marked as a module:\n%s", code)
			}
			got := runESMScript(t, code, `console.log(JSON.stringify(Object.keys(m)));`)
			if !strings.Contains(got, "[]") {
				t.Fatalf("bundle did not load as an empty module: %s\n%s", got, code)
			}
		})
	}
}
