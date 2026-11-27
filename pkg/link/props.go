package link

import (
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/build/pkg/treeshake"
	"github.com/startracex/tsgo/pkg/ast"
)

// scanObjectProps scans the properties of an object-literal binding that survive: used ones and
// ones that cannot be pruned. Pruned properties are never read, so their initializers are skipped.
func (m *esModule) scanObjectProps(mods map[string]*esModule, loc *esLocal) error {
	if loc == nil || loc.stmt == nil || loc.escapes {
		return m.scanNode(mods, loc.stmt)
	}
	init := objectInitOfLocal(loc)
	if init == nil || init.Kind != ast.KindObjectLiteralExpression {
		return m.scanNode(mods, loc.stmt)
	}
	list := init.AsObjectLiteralExpression().Properties
	if list == nil {
		return nil
	}
	used := objectUsedProps(init, loc.props)
	for _, prop := range list.Nodes {
		key := objectPropKey(prop)
		if key != "" && !used[key] && objectPropPrunable(m.src, prop) {
			continue
		}
		if err := m.scanNode(mods, prop); err != nil {
			return err
		}
	}
	return nil
}

func objectInitOfLocal(loc *esLocal) *ast.Node {
	if loc == nil || loc.stmt == nil || loc.stmt.Kind != ast.KindVariableStatement {
		return nil
	}
	listNode := loc.stmt.AsVariableStatement().DeclarationList
	if listNode == nil {
		return nil
	}
	list := listNode.AsVariableDeclarationList()
	if list.Declarations == nil {
		return nil
	}
	for _, declNode := range list.Declarations.Nodes {
		decl := declNode.AsVariableDeclaration()
		name := decl.Name()
		if name != nil && name.Kind == ast.KindIdentifier && name.Text() == loc.name {
			return decl.Initializer
		}
	}
	return nil
}

// objectPropKey returns the static property name of an object literal element, or "" when the name
// is computed or the element is a spread.
func objectPropKey(prop *ast.Node) string {
	switch prop.Kind {
	case ast.KindPropertyAssignment:
		return propertyKeyText(prop.AsPropertyAssignment().Name())
	case ast.KindShorthandPropertyAssignment:
		if name := prop.AsShorthandPropertyAssignment().Name(); name != nil {
			return name.Text()
		}
	case ast.KindMethodDeclaration:
		return propertyKeyText(prop.AsMethodDeclaration().Name())
	case ast.KindGetAccessor:
		return propertyKeyText(prop.AsGetAccessorDeclaration().Name())
	case ast.KindSetAccessor:
		return propertyKeyText(prop.AsSetAccessorDeclaration().Name())
	}
	return ""
}

func propertyKeyText(name *ast.Node) string {
	if name == nil {
		return ""
	}
	switch name.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNumericLiteral:
		return name.Text()
	default:
		return ""
	}
}

// objectPropPrunable reports whether an unused property can be removed without dropping runtime work.
func objectPropPrunable(src string, prop *ast.Node) bool {
	switch prop.Kind {
	case ast.KindPropertyAssignment:
		return treeshake.IsPureExpr(src, prop.AsPropertyAssignment().Initializer)
	case ast.KindShorthandPropertyAssignment:
		return true
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		// Defining a method has no effect; its body runs only when called.
		return true
	default:
		// Spread properties and computed keys are not removable.
		return false
	}
}

// objectUsedProps returns properties that must stay: those callers read plus those its methods read via `this`, which keeps a prop alive even when no caller names it.
func objectUsedProps(init *ast.Node, props map[string]bool) map[string]bool {
	extra := objectThisProps(init)
	if len(extra) == 0 {
		return props
	}
	merged := make(map[string]bool, len(props)+len(extra))
	for key := range props {
		merged[key] = true
	}
	for key := range extra {
		merged[key] = true
	}
	return merged
}

// objectThisProps lists property names an object literal's methods read through `this`.
func objectThisProps(init *ast.Node) map[string]bool {
	names := map[string]bool{}
	if init == nil || init.Kind != ast.KindObjectLiteralExpression {
		return names
	}
	list := init.AsObjectLiteralExpression().Properties
	if list == nil {
		return names
	}
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		if n.Kind == ast.KindPropertyAccessExpression {
			access := n.AsPropertyAccessExpression()
			if access.Expression != nil && access.Expression.Kind == ast.KindThisKeyword && access.Name() != nil {
				names[access.Name().Text()] = true
			}
		}
		n.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	for _, prop := range list.Nodes {
		switch prop.Kind {
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			walk(prop)
		}
	}
	return names
}

// objectPropStripEdits removes unused, prunable properties from a non-escaping object binding.
func (m *esModule) objectPropStripEdits(stmt *ast.Node) []sourcemap.Edit {
	var edits []sourcemap.Edit
	for _, loc := range m.locals {
		if loc.stmt != stmt || loc.escapes || len(loc.props) == 0 {
			continue
		}
		init := objectInitOfLocal(loc)
		if init == nil || init.Kind != ast.KindObjectLiteralExpression {
			continue
		}
		list := init.AsObjectLiteralExpression().Properties
		if list == nil {
			continue
		}
		used := objectUsedProps(init, loc.props)
		nodes := list.Nodes
		for i, prop := range nodes {
			key := objectPropKey(prop)
			if key == "" || used[key] || !objectPropPrunable(m.src, prop) {
				continue
			}
			start := prop.Pos()
			end := prop.End()
			// Drop trailing comma after previous prop or leading comma before next.
			if i+1 < len(nodes) {
				// include whitespace/comma up to next prop
				end = nodes[i+1].Pos()
			} else if i > 0 {
				// include comma after previous prop
				prevEnd := nodes[i-1].End()
				start = prevEnd
			}
			edits = append(edits, sourcemap.Edit{Start: start, End: end})
		}
	}
	return edits
}
