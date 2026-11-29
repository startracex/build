package minify

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func minified(t *testing.T, src string, opts Options) string {
	t.Helper()
	res, err := Minify("input.js", src, opts)
	if err != nil {
		t.Fatalf("minify: %v", err)
	}
	return res.Code
}

func TestMinifyMapUsesFileName(t *testing.T) {
	res, err := Minify("src/input.js", "const alpha = 1; console.log(alpha);", Options{Compress: true, Mangle: true})
	if err != nil {
		t.Fatalf("minify: %v", err)
	}
	if res.Map == nil {
		t.Fatal("expected a source map")
	}
	var raw struct {
		Sources []string `json:"sources"`
	}
	if err := json.Unmarshal([]byte(res.Map.JSON()), &raw); err != nil {
		t.Fatalf("parse map: %v", err)
	}
	if len(raw.Sources) != 1 || raw.Sources[0] != "src/input.js" {
		t.Fatalf("sources = %v, want [src/input.js]", raw.Sources)
	}
}

// TestPrintDropsRedundantSemicolons pins where a statement terminator can go:
// a closing brace ends the statement already,
// but the one at the end of the file stays because output may be concatenated.
func TestPrintDropsRedundantSemicolons(t *testing.T) {
	cases := []struct{ src, want string }{
		{"function f() { a(); }", "function f(){a()}\n"},
		{"class A { x = 1; }", "class A{x=1}\n"},
		{"if (a) { b(); } else { c(); }", "if(a){b()}else{c()}\n"},
		{"try { a(); } catch (e) { b(); }", "try{a()}catch(e){b()}\n"},
		{"switch (x) { case 1: a(); break; default: b(); }", "switch(x){case 1:a();break;default:b()}\n"},
		{"{ a(); }", "{a()}\n"},
		{"do { a(); } while (x);", "do{a()}while(x);\n"},
		{"a();", "a();\n"},
		{"for (;;) ;", "for(;;);\n"},
		// A terminator between two statements is the only thing separating them.
		{"function f() { return; var x = 1; }", "function f(){return;var x=1}\n"},
	}
	for _, tc := range cases {
		if got := minified(t, tc.src, Options{}); got != tc.want {
			t.Errorf("print(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

// TestPrintDropsTrivia pins the token separator rules, the only place that can change what a token stream means.
func TestPrintDropsTrivia(t *testing.T) {
	cases := []struct{ src, want string }{
		{"const  a  =  1 ;\n", "const a=1;\n"},
		{"a  in  b ;", "a in b;\n"},
		{"a  +  +b ;", "a+ +b;\n"},
		{"a  -  -b ;", "a- -b;\n"},
		{"a  /  /re/ ;", "a/ /re/;\n"},
		{"a  <  !b ;", "a<!b;\n"},
		{"typeof  a ;", "typeof a;\n"},
		{"1  .toString() ;", "1 .toString();\n"},
		{"a  ?  .5  :  1 ;", "a? .5:1;\n"},
		{"if (a) {\n\tb()\n}\n", "if(a){b()}\n"},
		{"/* keep? no */ a() ;", "a();\n"},
		{"x = `a  b` ;", "x=`a  b`;\n"},
		{"x = `a ${ b + 1 } c` ;", "x=`a ${b+1} c`;\n"},
		{"x = /a b/g ;", "x=/a b/g;\n"},
		{"export  {  a , b } ;", "export{a,b};\n"},
		{"class A { x = 1 ; y = 2 }", "class A{x=1;y=2}\n"},
		{"function f() { return  /a b/g ; }", "function f(){return/a b/g}\n"},
		{"x = a  /  b  /  c ;", "x=a/b/c;\n"},
		{"x = a  ??  b ;", "x=a??b;\n"},
		{"x = a ?. b ;", "x=a?.b;\n"},
		{"x = a ? .5 : 1 ;", "x=a? .5:1;\n"},
		{"x = 1 in  a ;", "x=1 in a;\n"},
	}
	for _, tc := range cases {
		if got := minified(t, tc.src, Options{}); got != tc.want {
			t.Errorf("print(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

// TestPrintKeepsAutomaticSemicolons covers the line breaks the printer replaces with an explicit ;
// so a statement cannot join its neighbour.
func TestPrintKeepsAutomaticSemicolons(t *testing.T) {
	cases := []struct{ src, want string }{
		{"a()\n(b())\n", "a()(b())\n"},
		{"a()\nb()\n", "a();b()\n"},
		{"function f() { return\n1 }\n", "function f(){return;1}\n"},
		{"let a = 1\nlet b = 2\n", "let a=1;let b=2\n"},
		{"for (;;) a()\nb()\n", "for(;;)a();b()\n"},
		{"do a()\nwhile (b)\nc()\n", "do a();while(b);c()\n"},
		{"switch (x) { case 1: a()\ncase 2: b() }\n", "switch(x){case 1:a();case 2:b()}\n"},
	}
	for _, tc := range cases {
		if got := minified(t, tc.src, Options{}); got != tc.want {
			t.Errorf("print(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestCompressFoldsAndPrunes(t *testing.T) {
	cases := []struct{ src, want string }{
		{"if (true) { a() } else { b() }", "a()\n"},
		{"if (false) { a() } else { b() }", "b()\n"},
		{"if (false) { a() }", ""},
		{"while (true) { a() }", "for(;;){a()}\n"},
		{"debugger; a();", "a();\n"},
		{"function f() { return 1; dead(); }", "function f(){return 1}\n"},
		{"function f() { return; var x = 1; }", "function f(){return;var x=1}\n"},
		{"a();;b();", "a();b();\n"},
		{"{ a() }", "a()\n"},
		{"{ let x = 1 }", "{let x=1}\n"},
		{"const a = 1; const b = 2;", "const a=1,b=2;\n"},
		{"var a = 1\nvar b = 2\n", "var a=1,b=2\n"},
		{"x = 1 + 2;", "x=3;\n"},
		{"x = 1000;", "x=1e3;\n"},
		{"x = 0.5;", "x=.5;\n"},
		{"x = !true;", "x=!1;\n"},
		{"x = !false;", "x=!0;\n"},
		{"x = true;", "x=!0;\n"},
		{"x = 'a' + 'b';", "x=\"ab\";\n"},
		{"x = 2 * 3 * 4;", "x=24;\n"},
		{"x = (a).b;", "x=a.b;\n"},
		{"x = ({ a: 1 });", "x=({a:1});\n"},
		{"x = (a + b) * c;", "x=(a+b)*c;\n"},
		{"x = (1 - 2).toString();", "x=(-1).toString();\n"},
	}
	for _, tc := range cases {
		if got := minified(t, tc.src, Options{Compress: true}); got != tc.want {
			t.Errorf("compress(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

// TestCompressKeepsSideEffects guards the rules that look like dead code but are not.
func TestCompressKeepsSideEffects(t *testing.T) {
	cases := []string{
		"if (f()) { }",
		"function f() { return 1; function g() {} }",
		"class A { static x = sideEffect() }",
		"{ let x = 1; use(x) }",
	}
	for _, src := range cases {
		got := minified(t, src, Options{Compress: true})
		switch {
		case strings.Contains(src, "f()") && !strings.Contains(got, "f()"):
			t.Errorf("compress(%q) dropped a call: %q", src, got)
		case strings.Contains(src, "function g") && !strings.Contains(got, "function g"):
			t.Errorf("compress(%q) dropped a hoisted declaration: %q", src, got)
		case strings.Contains(src, "sideEffect") && !strings.Contains(got, "sideEffect"):
			t.Errorf("compress(%q) dropped a static initializer: %q", src, got)
		case strings.Contains(src, "use(x)") && !strings.Contains(got, "use("):
			t.Errorf("compress(%q) dropped a lexical block: %q", src, got)
		}
	}
}

func TestMangleScopes(t *testing.T) {
	src := `function outer(first, second) {
  const inner = first + second;
  return function nested(third) {
    return inner + third;
  };
}
`
	got := minified(t, src, Options{Mangle: true})
	if strings.Contains(got, "first") || strings.Contains(got, "second") || strings.Contains(got, "inner") || strings.Contains(got, "third") {
		t.Fatalf("binding kept its name: %s", got)
	}
	if !strings.Contains(got, "outer") {
		t.Fatalf("top-level binding was renamed without MangleTopLevel: %s", got)
	}
}

// TestMangleKeepsPublicNames checks that an exported binding keeps the name the module promises.
func TestMangleKeepsPublicNames(t *testing.T) {
	src := `const hidden = 1;
const shown = 2;
function helper(value) { return value; }
export { shown, helper };
export default helper(hidden);
`
	got := minified(t, src, Options{Mangle: true, MangleTopLevel: true})
	for _, name := range []string{"shown", "helper"} {
		if !strings.Contains(got, name) {
			t.Fatalf("exported name %q was renamed: %s", name, got)
		}
	}
	if !strings.Contains(got, "export{shown,helper}") {
		t.Fatalf("export list changed shape: %s", got)
	}
}

// TestMangleKeepsShorthandKeys checks that {a} becomes {a:x} so the property name survives.
func TestMangleKeepsShorthandKeys(t *testing.T) {
	src := `function build(value) {
  const object = { value };
  const { value: local } = object;
  return [object, local];
}
export { build };
`
	got := minified(t, src, Options{Mangle: true})
	if !strings.Contains(got, "value:") {
		t.Fatalf("shorthand key lost its name: %s", got)
	}
	if strings.Contains(got, "{value}") || strings.Contains(got, ",value}") {
		t.Fatalf("shorthand was not expanded: %s", got)
	}
}

func TestMangleSkipsUnsafeFiles(t *testing.T) {
	for _, src := range []string{
		"function f(scope) { with (scope) { return value; } }",
		"function f(name) { return eval(name); }",
	} {
		got := minified(t, src, Options{Mangle: true})
		want := minified(t, src, Options{})
		if got != want {
			t.Fatalf("mangle touched a file it cannot analyze:\n got %s\nwant %s", got, want)
		}
	}
}

// TestCompressIgnoresJSDocTypes pins that a typedef comment is not a statement:
// the parser adds one to the statement list, and it must not split a var run.
func TestCompressIgnoresJSDocTypes(t *testing.T) {
	src := `const a = 1;
/** @typedef {Object} Options
 * @property {string} name
 */
const b = "!";
`
	if got, want := minified(t, src, Options{Compress: true}), "const a=1,b=\"!\";\n"; got != want {
		t.Fatalf("compress(%q) = %q, want %q", src, got, want)
	}
}

// TestMangleIgnoresJSDocTypes checks that a type annotation is not a reference.
// Counting one would hand the shortest name to the wrong binding.
func TestMangleIgnoresJSDocTypes(t *testing.T) {
	src := `function pick(first, second) {
  /** @param {{second: number}} second */
  return [first, second];
}
export { pick };
`
	got := minified(t, src, Options{Mangle: true})
	if want := "function pick(a,b){return[a,b]}export{pick};\n"; got != want {
		t.Fatalf("mangle(%q) = %q, want %q", src, got, want)
	}
}

// TestCompressLoosensConst covers the const-to-let rewrite. It is not a general rule: `const a = 1;
// a = 2` throws a TypeError at run time, so a declaration that is written anywhere must keep const,
// and a `let` there would quietly change what the program does. Module scope keeps const as well.
func TestCompressLoosensConst(t *testing.T) {
	loosened := []struct{ src, want string }{
		{"function f(x) { const a = g(x); return () => a; }", "function f(x){let a=g(x);return()=>a}\n"},
		{"function f(xs) { for (const v of xs) log(v); }", "function f(xs){for(let v of xs)log(v)}\n"},
		{"function f(x) { const { a, b } = x; return a + b; }", "function f(x){let{a,b}=x;return a+b}\n"},
		{"{ const a = 1; use(a); }", "{let a=1;use(a)}\n"},
	}
	for _, tc := range loosened {
		if got := minified(t, tc.src, Options{Compress: true}); got != tc.want {
			t.Errorf("compress(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}

	kept := []struct{ src, want, why string }{
		{"function f(x) { const a = g(x); a = 2; return a; }", "function f(x){const a=g(x);a=2;return a}\n", "assignment"},
		{"function f(x) { const a = g(x); a++; return a; }", "function f(x){const a=g(x);a++;return a}\n", "increment"},
		{"function f(x) { const a = g(x); [a] = [1]; return a; }", "function f(x){const a=g(x);[a]=[1];return a}\n", "destructuring assignment"},
		{"function f(x) { const a = g(x); ({ a } = x); return a; }", "function f(x){const a=g(x);({a}=x);return a}\n", "object destructuring assignment"},
		{"function f(xs) { for (const v of xs) { v = 1; } }", "function f(xs){for(const v of xs){v=1}}\n", "for-of binding written in the body"},
		{"function f(x) { const a = g(x); return () => { a = 1; }; }", "function f(x){const a=g(x);return()=>{a=1}}\n", "assignment inside a closure"},
		{"function f(x) { const a = g(x); return () => a++; }", "function f(x){const a=g(x);return()=>a++}\n", "increment inside a closure"},
		// The keyword belongs to the list, so one written binding keeps every binding in it on const.
		{"function f(x) { const a = g(x), b = g(x); b = 1; return [a, b]; }", "function f(x){const a=g(x),b=g(x);b=1;return[a,b]}\n", "sibling in the same declaration list"},
		// Module scope is what the file publishes, so it keeps the longer keyword.
		{"const a = 1; export { a };", "const a=1;export{a};\n", "module scope"},
		{"const a = g(); export function h() { return () => a; }", "const a=g();export function h(){return()=>a}\n", "module scope read from a closure"},
	}
	for _, tc := range kept {
		if got := minified(t, tc.src, Options{Compress: true}); got != tc.want {
			t.Errorf("compress(%q) = %q, want %q (%s keeps const)", tc.src, got, tc.want, tc.why)
		}
	}
}

func TestMinifyIsIdempotent(t *testing.T) {
	src := `const a = 1 + 2; if (a) { log(a) } else { log(0) }
function f(x) { const y = x * 2; return y }
`
	opts := Options{Compress: true, Mangle: true, MangleTopLevel: true}
	once := minified(t, src, opts)
	twice := minified(t, once, opts)
	if once != twice {
		t.Fatalf("second pass changed the output:\n%s\n%s", once, twice)
	}
}

// TestMinifyStaysIdempotentWithJSDoc guards the case where comments decide how many references a binding has:
// a second run has no comments left, so a count that included them would reassign the short names.
func TestMinifyStaysIdempotentWithJSDoc(t *testing.T) {
	src := `const prefix = "!";
/** @typedef {Object} Options
 * @property {string} context
 */
const fallback = "?";
function create(options, extra) {
  /** @param {{context: string}} options */
  const context = options && typeof options.context === "string" ? options.context : process.cwd();
  const { context: local } = options;
  return [context, local, extra, prefix, fallback];
}
export { create };
`
	opts := Options{Compress: true, Mangle: true, MangleTopLevel: true}
	once := minified(t, src, opts)
	twice := minified(t, once, opts)
	if once != twice {
		t.Fatalf("second pass changed the output:\n%s\n%s", once, twice)
	}
}

func TestMinifyEmptyAndShebang(t *testing.T) {
	if got := minified(t, "  \n\t ", Options{}); got != "  \n\t " {
		t.Fatalf("blank input changed: %q", got)
	}
	got := minified(t, "#!/usr/bin/env node\nconst  a = 1 ;\n", Options{})
	if !strings.HasPrefix(got, "#!/usr/bin/env node\n") {
		t.Fatalf("shebang lost: %q", got)
	}
	if !strings.Contains(got, "const a=1;") {
		t.Fatalf("body not minified: %q", got)
	}
}

func TestMinifyReportsSyntaxError(t *testing.T) {
	if _, err := Minify("input.js", "const = ;", Options{}); err == nil {
		t.Fatal("expected a syntax error")
	}
	if _, err := Minify("input.js", "const a = <div />;", Options{}); err == nil {
		t.Fatal("expected JSX to be rejected")
	}
}

func TestSourceMapPointsAtInput(t *testing.T) {
	src := "const  alpha  =  1 ;\nfunction  beta ( gamma ) {  return  alpha  +  gamma  }\n"
	res, err := Minify("input.js", src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Map == nil {
		t.Fatal("no source map")
	}
	points := decodePoints(t, res.Map.JSON())
	if len(points) < 10 {
		t.Fatalf("map has %d points, want one per token", len(points))
	}
	inLines := strings.Split(src, "\n")
	outLines := strings.Split(res.Code, "\n")
	for _, p := range points {
		if p.genLine >= len(outLines) || p.srcLine >= len(inLines) {
			t.Fatalf("point out of range: %+v", p)
		}
		inRest := inLines[p.srcLine][p.srcCol:]
		token, _, _ := strings.Cut(inRest, " ")
		if token == "" {
			continue
		}
		outRest := outLines[p.genLine][p.genCol:]
		if !strings.HasPrefix(outRest, token) {
			t.Fatalf("token %q at %d:%d maps to %q", token, p.genLine, p.genCol, outRest)
		}
	}
}

// mapPointCol mirrors the decoded shape the sourcemap package keeps internal.
type mapPointCol struct {
	genLine, genCol int
	srcLine, srcCol int
}

// decodePoints reads the mappings field independently of the encoder under test.
func decodePoints(t *testing.T, raw string) []mapPointCol {
	t.Helper()
	var payload struct {
		Mappings string `json:"mappings"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("map is not JSON: %v", err)
	}
	var points []mapPointCol
	srcLine, srcCol := 0, 0
	for genLine, line := range strings.Split(payload.Mappings, ";") {
		if line == "" {
			continue
		}
		genCol := 0
		for part := range strings.SplitSeq(line, ",") {
			values, ok := decodeVLQ(part)
			if !ok || len(values) < 4 {
				continue
			}
			genCol += values[0]
			srcLine += values[2]
			srcCol += values[3]
			points = append(points, mapPointCol{genLine: genLine, genCol: genCol, srcLine: srcLine, srcCol: srcCol})
		}
	}
	return points
}

// testBase64Digits is spelled out here rather than shared with the encoder,
// so a wrong table in the encoder cannot also corrupt the check that is meant to catch it.
const testBase64Digits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

func decodeVLQ(part string) ([]int, bool) {
	var out []int
	value, shift := 0, 0
	for i := 0; i < len(part); i++ {
		digit := strings.IndexByte(testBase64Digits, part[i])
		if digit < 0 {
			return nil, false
		}
		value += (digit & 31) << shift
		if digit&32 != 0 {
			shift += 5
			continue
		}
		if value&1 != 0 {
			value = -(value >> 1)
		} else {
			value >>= 1
		}
		out = append(out, value)
		value, shift = 0, 0
	}
	return out, true
}

// semanticsPrograms are modules whose output must not change under any option set.
var semanticsPrograms = map[string]string{
	"asi": `
const log = [];
let a = 1
let b = 2
log.push(a + b)
let c = 1
c
++c
log.push(c)
const x = 1
const y = x
+ 2
log.push(y)
const f = () => {
  return
  42
}
log.push(String(f()))
const chain = () => () => "chained"
log.push(chain()())
let k = 0
const inc = () => { k++ }
inc
debugger
(function () { k += 10 })()
log.push(k)
console.log(log.join(","))
`,
	"scopes": `
const log = [];
function outer(first) {
  let second = first + 1;
  const inner = (third) => first + second + third;
  {
    let second = 100;
    log.push(inner(second));
  }
  log.push(inner(0));
  return inner;
}
const made = outer(1);
log.push(made(1));
var shared = "top";
function readsShared() { return shared; }
{
  var shared = "reassigned";
}
log.push(readsShared());
for (let index = 0; index < 2; index++) {
  setTimeout(() => log.push("t" + index), 0);
}
try {
  throw new Error("boom");
} catch (error) {
  log.push(error.message);
}
console.log(log.join(","));
`,
	"classes": `
const log = [];
class Base {
  #secret = 7;
  static counter = 0;
  static { Base.counter = 1; }
  constructor(name) { this.name = name; }
  get label() { return this.name + ":" + this.#secret; }
  set label(value) { this.name = value; }
  peek() { return this.#secret; }
  static create(name) { return new Base(name); }
}
class Derived extends Base {
  constructor(name) { super(name); this.extra = 1; }
  get label() { return "d" + super.label; }
}
const instance = Derived.create("x");
log.push(instance.label, instance.peek(), Base.counter);
instance.label = "y";
log.push(instance.label);
log.push(Object.keys({ a: 1, b: 2 }).join("|"));
console.log(log.join(","));
`,
	"control": `
const log = [];
outer: for (let i = 0; i < 3; i++) {
  for (let j = 0; j < 3; j++) {
    if (j === 1) continue outer;
    if (i === 2) break outer;
    log.push(i + "" + j);
  }
}
switch (log.length) {
  case 2:
    log.push("two");
    break;
  case 0:
    log.push("zero");
  default:
    log.push("default");
}
const attempt = () => {
  try {
    return "try";
  } finally {
    log.push("finally");
  }
};
log.push(attempt());
let count = 0;
do { count++; } while (count < 2);
log.push(count);
console.log(log.join(","));
`,
	"numbers": `
const log = [];
log.push(1 + 2, 10 - 3, 4 * 5, 7 / 2, 7 % 3, 2 ** 10);
log.push(0.1 + 0.2, 1 / 3, -0 === 0, 1 / -0 === -Infinity);
log.push(5 & 3, 5 | 2, 5 ^ 1, 1 << 4, -16 >> 2, -16 >>> 28);
log.push(1000, 1000000, 0.5, 0.000001, 123456789);
log.push(true ? "yes" : "no", false && "never", null || "fallback");
log.push(String(undefined), String(NaN), typeof undefinedValue);
console.log(log.join(","));
`,
	"strings": `
const log = [];
const name = "world";
log.push("hello" + " " + name);
log.push(` + "`tpl ${name} ${1 + 2}`" + `);
log.push("a'b".length, 'a"b'.length);
log.push("tab\\there".indexOf("\\t"));
const pattern = /(\\w+)@(\\w+)/g;
log.push("a@b c@d".replace(pattern, "$2:$1"));
log.push(("multi\\nline").split("\\n").length);
log.push("\\u00e9".length);
console.log(log.join(","));
`,
	"destructure": `
const log = [];
const source = { alpha: 1, beta: 2, gamma: { delta: 3 } };
const { alpha, beta: renamed, gamma: { delta }, ...rest } = source;
log.push(alpha, renamed, delta, Object.keys(rest).length);
const [one, , three = 9, ...others] = [1, 2, undefined, 4, 5];
log.push(one, three, others.length);
function take({ alpha = 0, extra = 5 } = {}, [head = 1] = []) {
  return alpha + extra + head;
}
log.push(take(source), take());
let swapA = 1, swapB = 2;
[swapA, swapB] = [swapB, swapA];
log.push(swapA, swapB);
const object = { alpha, renamed };
log.push(JSON.stringify(object));
console.log(log.join(","));
`,
	"async": `
const log = [];
async function* source() {
  yield 1;
  yield 2;
  yield 3;
}
async function collect() {
  let total = 0;
  for await (const value of source()) total += value;
  return total;
}
function* counter(limit) {
  let index = 0;
  while (index < limit) yield index++;
}
const items = [...counter(3)];
const [first, ...remaining] = items;
log.push(first, remaining.length);
log.push(await collect());
const pending = Promise.resolve("resolved");
log.push(await pending);
log.push(await new Promise((resolve) => resolve("nested")));
console.log(log.join(","));
`,
	// Const declarations a closure captures are the case a const-to-let rewrite can get wrong:
	// the binding must stay per-iteration and must never be reassigned.
	"constClosures": `
function counter(start) {
  const base = start * 2;
  const make = () => base + 1;
  return [make(), make()];
}
console.log(counter(3).join(","));
function keep(values) {
  const out = [];
  for (const value of values) out.push(() => value);
  return out.map((read) => read()).join("");
}
console.log(keep([1, 2, 3]));
function tighten(input) {
  const total = input.length;
  return () => total;
}
console.log(tighten("abcd")());
`,

	"patterns": `
const log = [];
const defaults = { stack: "s", mimes: "m" };
function pick({ ignoreStack = defaults.stack, mimes = defaults.mimes } = {}) {
  return [ignoreStack, mimes].join("|");
}
log.push(pick(), pick({ ignoreStack: "x" }));
function spread(...args) { return args.length; }
log.push(spread(1, 2, 3));
const source = { a: 1, b: 2, c: 3 };
const { a = 9, ...others } = source;
log.push(a, Object.keys(others).length);
const [[inner], { deep = 5 } = {}] = [[1]];
log.push(inner, deep);
const object = {
  shorthand: 1,
  method() { return this.shorthand; },
  get accessor() { return 2; },
  ["computed" + "Key"]: 3,
  *gen() { yield 4; },
};
log.push(object.method(), object.accessor, object.computedKey, object.gen().next().value);
console.log(log.join(","));
`,
	"modern": `
const log = [];
const maybe = null;
log.push(maybe?.value ?? "fallback");
const nested = { a: { b: () => 1 } };
log.push(nested?.a?.b?.());
log.push(nested.a.b(), 0 ?? 2, null || undefined);
class Shape {
  #size = 1;
  static kind = "shape";
  static #count = 0;
  constructor(size) { this.#size = size; Shape.#count++; }
  static get count() { return Shape.#count; }
  get size() { return this.#size; }
  static { Shape.kind = Shape.kind.toUpperCase(); }
}
const shape = new Shape(5);
log.push(shape.size, Shape.kind, Shape.count);
const target = { nested: { value: 7 } };
function checkTarget() { return new.target === undefined; }
log.push(checkTarget());
function Tag(strings, ...values) { return strings.raw.join("~") + values.join("&"); }
log.push(Tag` + "`a${1}b${2}`" + `);
const regex = /[/\\]]+/g;
log.push("a/b]c".split(regex).length);
log.push(0x1f, 1e3, 2n ** 8n === 256n, 1_000);
console.log(log.join(","));
`,
	"loops": `
const log = [];
const makers = [];
for (let index = 0; index < 3; index++) {
  makers.push(() => index);
}
log.push(makers.map((make) => make()).join(""));
for (const key in { x: 1, y: 2 }) log.push("k" + key);
for (const value of new Set([1, 2])) log.push("v" + value);
let guard = 0;
while (guard < 5) {
  guard++;
  if (guard === 2) continue;
  if (guard === 4) break;
  log.push("w" + guard);
}
const entries = [];
for (const [key, value] of Object.entries({ a: 1 })) entries.push(key + value);
log.push(entries.join(""));
console.log(log.join(","));
`,
	"edge": `const log = [];
const holder = {
  value: 1,
  get doubled() { return this.value * 2; },
  method() { return arguments.length; },
};
log.push(holder.doubled, holder.method(1, 2, 3));
log.push(typeof missingGlobal);
log.push((function named() { return typeof named; })());
const arrow = () => this;
log.push(typeof arrow);
const tagged = (strings, ...values) => strings.raw.join("|") + values.join("+");
log.push(tagged` + "`a${1}b${2}`" + `);
log.push(delete holder.value, "value" in holder);
let sideEffects = 0;
const bump = () => { sideEffects++; return sideEffects; };
log.push(bump() + bump());
log.push((sideEffects = 10, sideEffects * 2));
log.push(void 0 === undefined);
console.log(log.join(","));
`,
}

func TestMinifyKeepsSemantics(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	optionSets := []Options{
		{},
		{Compress: true},
		{Compress: true, Mangle: true},
		{Compress: true, Mangle: true, MangleTopLevel: true},
	}
	for name, src := range semanticsPrograms {
		want := runNode(t, node, src)
		for _, opts := range optionSets {
			res, err := Minify("input.js", src, opts)
			if err != nil {
				t.Fatalf("%s %+v: %v", name, opts, err)
			}
			if got := runNode(t, node, res.Code); got != want {
				t.Fatalf("%s %+v changed behaviour:\nwant %s\ngot  %s\ncode %s", name, opts, want, got, res.Code)
			}
		}
	}
}

// TestMinifyKeepsModuleNames runs a two-file graph,
// so import and export specifiers are exercised the way a real build emits them.
func TestMinifyKeepsModuleNames(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dep := `const internal = 41;
let counter = 0;
export const used = internal + 1;
export function bump() { counter += 1; return counter; }
export { counter as current };
export default internal;
`
	main := `import value, { used, bump, current } from "./dep.mjs";
import * as namespace from "./dep.mjs";
console.log([value, used, bump(), bump(), current, namespace.used].join(","));
`
	optionSets := []Options{
		{},
		{Compress: true},
		{Compress: true, Mangle: true},
		{Compress: true, Mangle: true, MangleTopLevel: true},
	}
	want := runModule(t, node, dep, main)
	for _, opts := range optionSets {
		got := runModule(t, node, minified(t, dep, opts), minified(t, main, opts))
		if got != want {
			t.Fatalf("%+v changed behaviour:\nwant %s\ngot  %s", opts, want, got)
		}
	}
}

func runModule(t *testing.T, node, dep, main string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "dep.mjs"), []byte(dep), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.mjs"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join(dir, "main.mjs")).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func runNode(t *testing.T, node, code string) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "input.mjs")
	if err := os.WriteFile(file, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, file)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s\ncode:\n%s", err, out, code)
	}
	return strings.TrimSpace(string(out))
}
