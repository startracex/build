package jsedit

import (
	"testing"

	"github.com/startracex/tsgo/pkg/ast"
)

// TestParseEmittedJSAcceptsJSX pins the grammar emitted code is read with: ScriptKindJS is the JSX
// language variant, so JSX-preserved output becomes a real element tree instead of a relational
// expression. A dependency bump that flipped the variant would silently corrupt every rewrite that
// trusts these positions, so this test guards the assumption rather than the function.
func TestParseEmittedJSAcceptsJSX(t *testing.T) {
	src := `export const App = () => <div className="x">{name}</div>;`
	file := ParseEmittedJS(src)
	if diags := file.Diagnostics(); len(diags) != 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	if !containsJSX(file.AsNode()) {
		t.Fatalf("JSX was not parsed as an element:\n%s", src)
	}
}

// TestParseEmittedJSLeavesDiagnosticsToCaller records why every caller has to check: the function
// parses with the JSX grammar and reports nothing, so TypeScript-only syntax comes back as a broken
// tree plus diagnostics rather than as an error.
func TestParseEmittedJSLeavesDiagnosticsToCaller(t *testing.T) {
	file := ParseEmittedJS(`const a = <Foo>bar;`)
	if len(file.Diagnostics()) == 0 {
		t.Fatal("a type assertion must leave diagnostics behind")
	}
	if !containsJSX(file.AsNode()) {
		t.Fatal("the assertion was expected to parse as an element")
	}
}

// containsJSX reports whether n or any child is a JSX node.
func containsJSX(n *ast.Node) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
		return true
	}
	found := false
	n.ForEachChild(func(child *ast.Node) bool {
		found = containsJSX(child)
		return found
	})
	return found
}

func TestStripSourceMappingComment(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"none", "const a = 1;\n", "const a = 1;\n"},
		{"lf", "a\n//# sourceMappingURL=x.map\nb\n", "a\nb\n"},
		{"crlf", "a\r\n//# sourceMappingURL=x.map\r\nb\r\n", "a\r\nb\r\n"},
		{"cr", "a\r//# sourceMappingURL=x.map\rb\r", "a\rb\r"},
		{"ls", "a\u2028//# sourceMappingURL=x.map\u2028b\u2028", "a\u2028b\u2028"},
		{"ps", "a\u2029//# sourceMappingURL=x.map\u2029b\u2029", "a\u2029b\u2029"},
		{"legacy-at", "a\n//@ sourceMappingURL=x.map\nb\n", "a\nb\n"},
		{"indented", "a\n   //# sourceMappingURL=x.map\nb\n", "a\nb\n"},
		{"block", "a\n/*# sourceMappingURL=x.map */\nb\n", "a\nb\n"},
		{"block-at", "a\n/*@ sourceMappingURL=x.map */\nb\n", "a\nb\n"},
		{"block-indented", "a\n  /*# sourceMappingURL=x.map */  \nb\n", "a\nb\n"},
		{"mixed", "a\r\nb\nc\r//# sourceMappingURL=x.map\nd", "a\r\nb\nc\rd"},
		{"code-after-ls", "//# sourceMappingURL=x.map\u2028console.log(1)", "console.log(1)"},
		{"code-after-cr", "//# sourceMappingURL=x.map\rconsole.log(1)", "console.log(1)"},
		{"trailing", "a\n//# sourceMappingURL=x.map", "a\n"},
		{"mid-file", "//# sourceMappingURL=x.map\ncode();\n", "code();\n"},
		{"not-a-directive", "a\n// sourceMappingURL=x.map\nb\n", "a\n// sourceMappingURL=x.map\nb\n"},
		{"no-space", "a\n//#sourceMappingURL=x.map\nb\n", "a\n//#sourceMappingURL=x.map\nb\n"},
		{"inline", "a\nconst u = \"//# sourceMappingURL=x.map\";\nb\n", "a\nconst u = \"//# sourceMappingURL=x.map\";\nb\n"},
	}
	for _, c := range cases {
		if got := StripSourceMappingComment(c.in); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

// TestStripSourceMappingCommentNoAlloc guards the fast path: a module without a map comment must not be copied.
func TestStripSourceMappingCommentNoAlloc(t *testing.T) {
	src := "const a = 1;\nconst b = 2;\n"
	if allocs := testing.AllocsPerRun(100, func() { _ = StripSourceMappingComment(src) }); allocs != 0 {
		t.Errorf("expected no allocation for source without a map comment, got %v", allocs)
	}
}
