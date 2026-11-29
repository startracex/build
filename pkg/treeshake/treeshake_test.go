package treeshake

import (
	"testing"

	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/parser"
	"github.com/startracex/tsgo/pkg/tspath"
)

func parseTestSource(t *testing.T, src string) *ast.SourceFile {
	t.Helper()
	rooted := tspath.RootedFilePathFromNormalized("/test.ts")
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: rooted,
		PathKey:  tspath.CaseSensitive.PathKey(tspath.RootedPath(rooted)),
	}, src, core.ScriptKindTS)
	if len(file.Statements.Nodes) == 0 {
		t.Fatalf("no statements parsed from %q", src)
	}
	return file
}

// initializer returns the initializer of the first declaration in src.
func initializer(t *testing.T, src string) *ast.Node {
	t.Helper()
	file := parseTestSource(t, src)
	stmt := file.Statements.Nodes[0]
	if stmt.Kind != ast.KindVariableStatement {
		t.Fatalf("first statement of %q is %v, want a variable statement", src, stmt.Kind)
	}
	decls := stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations
	if decls == nil || len(decls.Nodes) == 0 {
		t.Fatalf("no declarations parsed from %q", src)
	}
	return decls.Nodes[0].AsVariableDeclaration().Initializer
}

func TestIsPureExpr(t *testing.T) {
	cases := []struct {
		name string
		src  string
		pure bool
	}{
		{"literal", `const x = 1;`, true},
		{"template", "const x = `a${b}c`;", true},
		{"object", `const x = {a: 1, b};`, true},
		{"object computed key with work", `const x = {[k()]: 1};`, false},
		{"arrow", `const x = () => go();`, true},
		{"function", `const x = function () { go(); };`, true},
		{"class with pure body", `const x = class { m() { go(); } };`, true},
		{"class with pure heritage", `const x = class extends B {};`, true},
		{"class with computed key", `const x = class { [k()]() {} };`, false},
		{"logical", `const x = a || b;`, true},
		{"logical with call", `const x = a || go();`, false},
		{"assignment", `const x = a = b;`, false},
		{"compound assignment", `const x = a += b;`, false},
		{"in operator", `const x = a in b;`, false},
		{"instanceof operator", `const x = a instanceof b;`, false},
		{"conditional", `const x = a ? b : c;`, true},
		{"element access", `const x = a[0];`, true},
		{"element access with call", `const x = a[k()];`, false},
		{"as expression", `const x = a as unknown as B;`, true},
		{"non null", `const x = a!.b;`, true},
		{"prefix negation", `const x = -a;`, true},
		{"prefix update", `const x = ++a;`, false},
		{"call", `const x = go();`, false},
		{"known pure callee", `const x = Object.keys(o);`, true},
		{"Object.assign mutates its target", `const x = Object.assign(o, p);`, false},
		{"Object.freeze mutates its argument", `const x = Object.freeze(o);`, false},
		{"pure annotation", `const x = /*#__PURE__*/ go();`, true},
		{"pure annotation at sign", `const x = /*@__PURE__*/ go();`, true},
		{"pure annotation inside parens", `const x = /*#__PURE__*/ (go());`, true},
		{"pure annotation with effectful argument", `const x = /*#__PURE__*/ go(sideEffect());`, false},
		{"line comment is not an annotation", "const x = // #__PURE__\n go();", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsPureExpr(tc.src, initializer(t, tc.src)); got != tc.pure {
				t.Fatalf("IsPureExpr(%q) = %v, want %v", tc.src, got, tc.pure)
			}
		})
	}
}

func TestIsPureDecl(t *testing.T) {
	cases := []struct {
		name string
		src  string
		pure bool
	}{
		{"function", `function f() { go(); }`, true},
		{"class", `class A { m() { go(); } }`, true},
		{"class with instance field work", `class A { x = sideEffect(); }`, true},
		{"class with static field work", `class A { static x = sideEffect(); }`, false},
		{"class with static block", `class A { static { sideEffect(); } }`, false},
		{"class with computed method key", `class A { [sideEffect()]() {} }`, false},
		{"class with pure computed key", `class A { [key]() {} }`, true},
		{"class with implements", `class A implements I {}`, true},
		{"decorated class", `@dec class A {}`, false},
		{"variable", `const a = 1, b = 2;`, true},
		{"variable with call", `const a = go();`, false},
		{"using declaration", `using a = b;`, false},
		{"variable with pure annotation", `const a = /*#__PURE__*/ go();`, true},
		{"statement", `go();`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsPureDecl(tc.src, parseTestSource(t, tc.src).Statements.Nodes[0]); got != tc.pure {
				t.Fatalf("IsPureDecl(%q) = %v, want %v", tc.src, got, tc.pure)
			}
		})
	}
}

func TestSideEffectsFieldFree(t *testing.T) {
	patterns := func(items ...string) SideEffectsField {
		values := make([]any, len(items))
		for i, item := range items {
			values[i] = item
		}
		return SideEffectsField{PkgDir: "/pkg", Value: values, Found: true}
	}
	cases := []struct {
		name  string
		field SideEffectsField
		file  string
		free  bool
	}{
		{"missing field keeps side effects", SideEffectsField{PkgDir: "/pkg"}, "/pkg/src/a.js", false},
		{"false frees every file", SideEffectsField{PkgDir: "/pkg", Value: false, Found: true}, "/pkg/src/a.js", true},
		{"true keeps every file", SideEffectsField{PkgDir: "/pkg", Value: true, Found: true}, "/pkg/src/a.js", false},
		{"empty list frees every file", patterns(), "/pkg/src/a.js", true},
		{"named file", patterns("./src/keep.js"), "/pkg/src/keep.js", false},
		{"unnamed file", patterns("./src/keep.js"), "/pkg/src/drop.js", true},
		{"leading double star", patterns("**/*.css"), "/pkg/src/a/b.css", false},
		{"double star in the middle", patterns("./src/**/*.css"), "/pkg/src/a/b.css", false},
		{"trailing double star", patterns("./src/**"), "/pkg/src/a/b.js", false},
		{"double star alone", patterns("**"), "/pkg/a/b.js", false},
		{"bare extension pattern", patterns("*.css"), "/pkg/src/a.css", false},
		{"single star stays in one directory", patterns("./src/*.css"), "/pkg/src/a.css", false},
		{"single star does not cross directories", patterns("./src/*.css"), "/pkg/src/deep/a.css", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.field.Free(tc.file); got != tc.free {
				t.Fatalf("Free(%q) with %v = %v, want %v", tc.file, tc.field.Value, got, tc.free)
			}
		})
	}
}
