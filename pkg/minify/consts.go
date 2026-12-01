package minify

import (
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/ast"
)

// loosenConsts rewrites a const declaration to let when nothing ever assigns it.
// The shorter keyword saves two bytes, and let has the same temporal dead zone,
// so the only guarantee dropped is the one that would throw on a reassignment this file never performs.
// A module-scope declaration keeps const, matching oxc-minify:
// it is the shape the module publishes, and reading the emitted file should still show it.
func loosenConsts(cache *sourceCache, src string) ([]sourcemap.Edit, error) {
	file, err := cache.parseTree(src)
	if err != nil {
		return nil, err
	}
	a, ok := analyze(file)
	if !ok {
		return nil, nil
	}
	a.resolve()

	// One written binding keeps its whole declaration list on const,
	// because the keyword belongs to the list and not to the binding.
	loosable := map[*ast.Node]bool{}
	var order []*ast.Node
	for _, b := range a.bindings {
		list := declarationListOf(b)
		if list == nil {
			continue
		}
		if _, seen := loosable[list]; !seen {
			loosable[list] = true
			order = append(order, list)
		}
		if b.written || b.scope.top {
			loosable[list] = false
		}
	}

	var edits []sourcemap.Edit
	for _, list := range order {
		if !loosable[list] || !ast.IsVarConst(list) {
			continue
		}
		start := jsedit.TokenStart(src, list)
		if start < 0 || start+len("const") > len(src) || src[start:start+len("const")] != "const" {
			continue
		}
		edits = append(edits, sourcemap.Edit{Start: start, End: start + len("const"), Text: "let"})
	}
	return edits, nil
}

// declarationListOf finds the var/let/const list a binding was declared in.
func declarationListOf(b *binding) *ast.Node {
	for _, decl := range b.decls {
		for n := decl.node; n != nil; n = n.Parent {
			if n.Kind == ast.KindVariableDeclarationList {
				return n
			}
		}
	}
	return nil
}
