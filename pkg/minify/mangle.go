package minify

import (
	"sort"

	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/sourcemap"
)

// mangle renames local bindings, returning the edits that rewrite every declaration and reference.
func mangle(cache *sourceCache, src string, topLevel bool) ([]sourcemap.Edit, error) {
	file, err := cache.parseTree(src)
	if err != nil {
		return nil, err
	}
	a, ok := analyze(file)
	if !ok {
		return nil, nil
	}
	a.resolve()
	a.assign(topLevel)
	return a.edits(src), nil
}

// reserved names may never be handed to a binding: they are read implicitly by the runtime.
var reserved = map[string]bool{
	"arguments": true,
	"eval":      true,
	"undefined": true,
	"NaN":       true,
	"Infinity":  true,
}

// assign gives the most used bindings the shortest names,
// reusing a name only in a scope that cannot see the binding that already holds it.
func (a *analyzer) assign(topLevel bool) {
	used := map[string]bool{}
	for name := range reserved {
		used[name] = true
	}
	for name := range a.free {
		used[name] = true
	}
	// A name that stays put anywhere in the file must not be shadowed by a rename elsewhere.
	for _, b := range a.bindings {
		if !a.renameable(b, topLevel) {
			used[b.name] = true
		}
	}
	if a.root != nil {
		a.assignScope(a.root, used, topLevel)
	}
}

func (a *analyzer) assignScope(s *scope, used map[string]bool, topLevel bool) {
	var candidates []*binding
	for _, b := range s.order {
		if a.renameable(b, topLevel) {
			candidates = append(candidates, b)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		ui, uj := len(candidates[i].refs)+len(candidates[i].decls), len(candidates[j].refs)+len(candidates[j].decls)
		if ui != uj {
			return ui > uj
		}
		return candidates[i].decls[0].node.Pos() < candidates[j].decls[0].node.Pos()
	})
	var added []string
	next := 0
	for _, b := range candidates {
		for {
			name := shortName(next)
			next++
			if used[name] || !jsedit.IsIdentifierName(name) {
				continue
			}
			b.newName = name
			used[name] = true
			added = append(added, name)
			break
		}
	}
	for _, child := range s.children {
		a.assignScope(child, used, topLevel)
	}
	for _, name := range added {
		delete(used, name)
	}
}

func (a *analyzer) renameable(b *binding, topLevel bool) bool {
	if b.fixed {
		return false
	}
	return topLevel || !b.scope.top
}

func (a *analyzer) edits(src string) []sourcemap.Edit {
	var edits []sourcemap.Edit
	for _, b := range a.bindings {
		if b.newName == "" || b.newName == b.name {
			continue
		}
		for _, occ := range b.decls {
			if e, ok := rename(src, occ, b); ok {
				edits = append(edits, e)
			}
		}
		for _, occ := range b.refs {
			if e, ok := rename(src, occ, b); ok {
				edits = append(edits, e)
			}
		}
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	return edits
}

func rename(src string, occ occurrence, b *binding) (sourcemap.Edit, bool) {
	start, end := jsedit.TokenStart(src, occ.node), occ.node.End()
	if start < 0 || end <= start {
		return sourcemap.Edit{}, false
	}
	text := b.newName
	switch occ.form {
	case formKeyValue:
		// The key must keep its name so property lookups still match; the printer adds no space after the colon.
		text = b.name + ":" + b.newName
	case formLocalAs:
		text = b.name + " as " + b.newName
	}
	return sourcemap.Edit{Start: start, End: end, Text: text}, true
}

const firstNameChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ$_"
const restNameChars = firstNameChars + "0123456789"

// shortName is the base54 sequence: a..z A..Z $ _, then aa, ab, ..., a9, ba, ...
func shortName(index int) string {
	if index < len(firstNameChars) {
		return firstNameChars[index : index+1]
	}
	index -= len(firstNameChars)
	length := 2
	for {
		count := len(firstNameChars)
		for i := 1; i < length; i++ {
			count *= len(restNameChars)
		}
		if index < count {
			break
		}
		index -= count
		length++
	}
	buf := make([]byte, length)
	for pos := length - 1; pos >= 1; pos-- {
		buf[pos] = restNameChars[index%len(restNameChars)]
		index /= len(restNameChars)
	}
	buf[0] = firstNameChars[index%len(firstNameChars)]
	return string(buf)
}
