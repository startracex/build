package minify

import (
	"github.com/startracex/tsgo/pkg/ast"
)

// renameForm is how an occurrence must be spelled once its binding changes name.
type renameForm uint8

const (
	// formPlain is a bare identifier.
	formPlain renameForm = iota
	// formKeyValue keeps the original key of a shorthand object member: {a} becomes {a:x}.
	formKeyValue
	// formLocalAs keeps the original imported name: import {a} becomes import {a as x}.
	formLocalAs
)

type occurrence struct {
	node *ast.Node
	form renameForm
}

type binding struct {
	name    string
	scope   *scope
	decls   []occurrence
	refs    []occurrence
	fixed   bool
	newName string
	// written marks a binding an assignment or ++/-- targets, so const must stay const.
	written bool
}

type scope struct {
	parent   *scope
	children []*scope
	names    map[string]*binding
	order    []*binding
	// funcScope marks where var declarations land: the program or a function body.
	funcScope bool
	// body marks the block a function body opens, where a function declaration is
	// function-scoped rather than Annex B block-scoped.
	body bool
	top  bool
}

// reference is a name read at a scope, resolved once the whole file is walked so
// a use before its declaration still binds.
type reference struct {
	node  *ast.Node
	form  renameForm
	name  string
	scope *scope
	write bool
}

type analyzer struct {
	declared map[*ast.Node]bool
	stack    []*scope
	root     *scope
	bindings []*binding
	refs     []reference
	exports  []reference
	free     map[string]bool
	ok       bool
}

// analyze builds the scope tree; ok is false when the file uses syntax whose
// bindings cannot be renamed safely, such as with or a direct eval call.
func analyze(file *ast.SourceFile) (*analyzer, bool) {
	a := &analyzer{
		declared: map[*ast.Node]bool{},
		free:     map[string]bool{},
		ok:       true,
	}
	a.visit(file.AsNode())
	return a, a.ok
}

func (a *analyzer) current() *scope { return a.stack[len(a.stack)-1] }

func (a *analyzer) push(funcScope bool) {
	s := &scope{
		parent:    a.currentOrNil(),
		names:     map[string]*binding{},
		funcScope: funcScope,
		top:       len(a.stack) == 0,
	}
	if parent := a.currentOrNil(); parent != nil {
		parent.children = append(parent.children, s)
	} else {
		a.root = s
	}
	a.stack = append(a.stack, s)
}

// pushBody opens the block of a function body, which is not a var target but does
// hold the function-scoped declarations a body may contain.
func (a *analyzer) pushBody() {
	a.push(false)
	a.current().body = true
}

func (a *analyzer) currentOrNil() *scope {
	if len(a.stack) == 0 {
		return nil
	}
	return a.stack[len(a.stack)-1]
}

func (a *analyzer) pop() { a.stack = a.stack[:len(a.stack)-1] }

func (a *analyzer) functionScope() *scope {
	for i := len(a.stack) - 1; i >= 0; i-- {
		if a.stack[i].funcScope {
			return a.stack[i]
		}
	}
	return a.current()
}

func (a *analyzer) visit(n *ast.Node) {
	if n == nil || !a.ok {
		return
	}
	if inJSDoc(n) {
		// A JSDoc type annotation is not code: its identifiers name types, not bindings.
		return
	}
	switch n.Kind {
	case ast.KindIdentifier:
		a.reference(n)
		return
	case ast.KindSourceFile, ast.KindModuleBlock:
		a.push(true)
		a.visitStatements(n.Statements())
		a.pop()
		return
	case ast.KindBlock:
		a.push(false)
		a.visitStatements(n.Statements())
		a.pop()
		return
	case ast.KindFunctionDeclaration:
		a.bindName(n.Name(), a.current(), !a.declarationScope() || exported(n))
		a.visitFunction(n)
		return
	case ast.KindFunctionExpression, ast.KindArrowFunction:
		a.visitFunction(n)
		return
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		a.visitFunction(n)
		return
	case ast.KindClassDeclaration:
		a.bindName(n.Name(), a.current(), exported(n))
		a.visitChildren(n)
		return
	case ast.KindClassExpression:
		a.push(false)
		a.bindName(n.Name(), a.current(), false)
		a.visitChildren(n)
		a.pop()
		return
	case ast.KindClassStaticBlockDeclaration:
		// A static block is its own var scope; its body block nests inside it.
		a.push(true)
		a.visitChildren(n)
		a.pop()
		return
	case ast.KindSwitchStatement:
		// The discriminant runs outside the case block, so a case-level let must not capture it.
		statement := n.AsSwitchStatement()
		a.visit(statement.Expression)
		a.visit(statement.CaseBlock)
		return
	case ast.KindCaseBlock:
		a.push(false)
		a.visitChildren(n)
		a.pop()
		return
	case ast.KindForStatement:
		a.push(false)
		a.visitChildren(n)
		a.pop()
		return
	case ast.KindForInStatement, ast.KindForOfStatement:
		// The iterated expression runs outside the loop scope.
		statement := n.AsForInOrOfStatement()
		a.visit(statement.Expression)
		a.push(false)
		a.visit(statement.Initializer)
		a.visit(statement.Statement)
		a.pop()
		return
	case ast.KindCatchClause:
		clause := n.AsCatchClause()
		a.push(false)
		if clause.VariableDeclaration != nil {
			a.bindName(clause.VariableDeclaration.Name(), a.current(), false)
		}
		a.visitChildren(n)
		a.pop()
		return
	case ast.KindWithStatement:
		a.ok = false
		return
	case ast.KindCallExpression:
		if isDirectEval(n) {
			a.ok = false
			return
		}
	case ast.KindVariableStatement:
		exported := n.ModifierFlags()&ast.ModifierFlagsExport != 0
		list := n.AsVariableStatement().DeclarationList
		if list != nil && list.Kind == ast.KindVariableDeclarationList {
			declarations := list.AsVariableDeclarationList().Declarations
			if declarations != nil {
				for _, decl := range declarations.Nodes {
					a.bindVariable(decl, exported)
				}
			}
		}
		a.visitChildren(n)
		return
	case ast.KindVariableDeclaration:
		a.bindVariable(n, false)
		a.visitChildren(n)
		return
	case ast.KindParameter:
		a.bindName(n.Name(), a.current(), false)
		a.visitChildren(n)
		return
	case ast.KindImportClause, ast.KindNamespaceImport, ast.KindImportSpecifier:
		a.bindName(n.Name(), a.current(), false)
		a.visitChildren(n)
		return
	case ast.KindExportSpecifier:
		a.exportSpecifier(n)
		return
	}
	a.visitChildren(n)
}

func (a *analyzer) visitChildren(n *ast.Node) {
	n.ForEachChild(func(child *ast.Node) bool {
		a.visit(child)
		return false
	})
}

func (a *analyzer) visitStatements(stmts []*ast.Node) {
	for _, stmt := range stmts {
		a.visit(stmt)
	}
}

// declarationScope reports a scope where a function declaration is function-scoped,
// so renaming it cannot desync the Annex B alias sloppy mode adds in nested blocks.
func (a *analyzer) declarationScope() bool {
	s := a.current()
	return s.funcScope || s.body
}

// visitFunction binds parameters and the body in one function scope, so a var in
// the body shares the scope its parameters were declared in.
func (a *analyzer) visitFunction(n *ast.Node) {
	a.push(true)
	if n.Kind == ast.KindFunctionExpression {
		a.bindName(n.Name(), a.current(), false)
	}
	for _, param := range n.Parameters() {
		a.visit(param)
	}
	if body := n.Body(); body != nil {
		if body.Kind == ast.KindBlock {
			a.pushBody()
			a.visitStatements(body.Statements())
			a.pop()
		} else {
			a.visit(body)
		}
	}
	a.pop()
}

// bindVariable declares a var, let, or const name in the scope the keyword implies.
func (a *analyzer) bindVariable(n *ast.Node, exported bool) {
	if n == nil || n.Kind != ast.KindVariableDeclaration {
		return
	}
	target := a.current()
	switch {
	case n.Parent != nil && n.Parent.Kind == ast.KindCatchClause:
		// A catch binding lives in the catch clause, not in the enclosing function.
	case n.Parent != nil && !ast.IsVarLet(n.Parent) && !ast.IsVarConst(n.Parent):
		target = a.functionScope()
	}
	a.bindName(n.AsVariableDeclaration().Name(), target, exported && target.top)
}

// bindName records every identifier a name node introduces.
func (a *analyzer) bindName(name *ast.Node, s *scope, fixed bool) {
	if name == nil || s == nil {
		return
	}
	switch name.Kind {
	case ast.KindIdentifier:
		a.bind(name, s, fixed)
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		for _, element := range ast.GetElementsOfBindingOrAssignmentPattern(name) {
			switch {
			case element == nil:
			case element.Kind == ast.KindBindingElement:
				a.bindName(element.Name(), s, fixed)
			default:
				a.bindName(element, s, fixed)
			}
		}
	}
}

func (a *analyzer) bind(name *ast.Node, s *scope, fixed bool) {
	text := nameText(name)
	if text == "" || s == nil || a.declared[name] || !hasRange(name) {
		return
	}
	a.declared[name] = true
	form := formOf(name)
	if existing := s.names[text]; existing != nil {
		existing.fixed = existing.fixed || fixed
		existing.decls = append(existing.decls, occurrence{node: name, form: form})
		return
	}
	b := &binding{name: text, scope: s, fixed: fixed}
	b.decls = append(b.decls, occurrence{node: name, form: form})
	s.names[text] = b
	s.order = append(s.order, b)
	a.bindings = append(a.bindings, b)
}

// reference records an identifier use, unless it names a property, a label, or a binding already declared.
func (a *analyzer) reference(n *ast.Node) {
	if a.declared[n] || namePosition(n) || !hasRange(n) {
		return
	}
	a.refs = append(a.refs, reference{
		node:  n,
		form:  formOf(n),
		name:  n.Text(),
		scope: a.current(),
		write: writeTarget(n),
	})
}

// writeTarget reports whether n is assigned rather than read: the left side of an
// assignment, a ++/-- operand, or a name inside a destructuring target.
func writeTarget(n *ast.Node) bool {
	for cur := n; cur.Parent != nil; {
		parent := cur.Parent
		switch parent.Kind {
		case ast.KindParenthesizedExpression,
			ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression,
			ast.KindSpreadElement, ast.KindSpreadAssignment,
			ast.KindShorthandPropertyAssignment:
			// A destructuring target wraps the name in literals; keep climbing.
			cur = parent
			continue
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			return binary.Left == cur && binary.OperatorToken != nil &&
				ast.IsAssignmentOperator(binary.OperatorToken.Kind)
		case ast.KindPrefixUnaryExpression:
			return isIncDec(parent.AsPrefixUnaryExpression().Operator)
		case ast.KindPostfixUnaryExpression:
			return isIncDec(parent.AsPostfixUnaryExpression().Operator)
		case ast.KindForInStatement, ast.KindForOfStatement:
			return parent.AsForInOrOfStatement().Initializer == cur
		}
		return false
	}
	return false
}

func isIncDec(operator ast.Kind) bool {
	return operator == ast.KindPlusPlusToken || operator == ast.KindMinusMinusToken
}

// hasRange rejects nodes the parser synthesized without a source position, such as
// the implicit this parameter; they cannot be rewritten in the text.
func hasRange(n *ast.Node) bool {
	return n != nil && n.Pos() >= 0 && n.End() > n.Pos()
}

// inJSDoc reports a node the parser recovered from a comment. Such a node
// describes a type rather than code, so it neither declares nor references a
// binding, and rewriting it would edit a comment.
func inJSDoc(n *ast.Node) bool {
	if n.Flags&ast.NodeFlagsJSDoc != 0 {
		return true
	}
	// A @typedef or @import tag adds a declaration of its own to the statement
	// list; emitted JavaScript has no such statement in its source text.
	return n.Kind == ast.KindJSTypeAliasDeclaration || n.Kind == ast.KindJSImportDeclaration
}

// exportSpecifier keeps an exported local name intact and records the local it refers to.
func (a *analyzer) exportSpecifier(n *ast.Node) {
	spec := n.AsExportSpecifier()
	local := spec.Name()
	if spec.PropertyName != nil {
		local = spec.PropertyName
	}
	if text := nameText(local); text != "" {
		a.exports = append(a.exports, reference{node: local, name: text, scope: a.current()})
	}
	if spec.PropertyName != nil && spec.PropertyName.Kind == ast.KindComputedPropertyName {
		a.visit(spec.PropertyName)
	}
}

// formOf picks the spelling a rename needs from the node's parent.
func formOf(n *ast.Node) renameForm {
	parent := n.Parent
	if parent == nil {
		return formPlain
	}
	switch parent.Kind {
	case ast.KindShorthandPropertyAssignment:
		if parent.AsShorthandPropertyAssignment().Name() == n {
			return formKeyValue
		}
	case ast.KindBindingElement:
		element := parent.AsBindingElement()
		// Only an object pattern pairs a key with a binding; an array element has no
		// key to keep, and a default value is a reference rather than a key.
		if element.Name() == n && element.PropertyName == nil && element.DotDotDotToken == nil &&
			parent.Parent != nil && parent.Parent.Kind == ast.KindObjectBindingPattern {
			return formKeyValue
		}
	case ast.KindImportSpecifier:
		spec := parent.AsImportSpecifier()
		if spec.Name() == n && spec.PropertyName == nil {
			return formLocalAs
		}
	}
	return formPlain
}

// exported reports whether a declaration carries the export modifier.
func exported(n *ast.Node) bool {
	return n != nil && n.ModifierFlags()&ast.ModifierFlagsExport != 0
}

func isDirectEval(n *ast.Node) bool {
	callee := ast.SkipParentheses(n.AsCallExpression().Expression)
	return callee != nil && callee.Kind == ast.KindIdentifier && callee.Text() == "eval"
}

func lookup(s *scope, name string) *binding {
	for ; s != nil; s = s.parent {
		if b := s.names[name]; b != nil {
			return b
		}
	}
	return nil
}

// resolve attaches every reference to its binding, and marks a binding public when an export names it.
func (a *analyzer) resolve() {
	for _, ref := range a.refs {
		b := lookup(ref.scope, ref.name)
		if b == nil {
			a.free[ref.name] = true
			continue
		}
		b.refs = append(b.refs, occurrence{node: ref.node, form: ref.form})
		b.written = b.written || ref.write
	}
	for _, ref := range a.exports {
		if b := lookup(ref.scope, ref.name); b != nil {
			b.fixed = true
		}
	}
}
