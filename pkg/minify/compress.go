package minify

import (
	"math"
	"strconv"
	"strings"

	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/ast"
)

// compress returns one pass of dead-code and size edits; callers repeat it because a fold can expose another.
func compress(cache *sourceCache, src string) ([]sourcemap.Edit, error) {
	file, err := cache.parseTree(src)
	if err != nil {
		return nil, err
	}
	c := &compressor{src: src}
	c.visit(file.AsNode())
	return c.edits, nil
}

type compressor struct {
	src   string
	edits []sourcemap.Edit
}

// visit rewrites n and returns before descending whenever it replaced the whole node.
func (c *compressor) visit(n *ast.Node) {
	if n == nil {
		return
	}
	if inJSDoc(n) {
		// A JSDoc type annotation is not code, and rewriting it would edit a comment.
		return
	}
	switch n.Kind {
	case ast.KindSourceFile, ast.KindModuleBlock, ast.KindCaseClause, ast.KindDefaultClause:
		c.visitList(n.Statements())
		return
	case ast.KindBlock:
		c.visitBlock(n)
		return
	case ast.KindIfStatement:
		if c.visitIf(n) {
			return
		}
	case ast.KindWhileStatement:
		if c.visitWhile(n) {
			return
		}
	case ast.KindBinaryExpression:
		if c.visitBinary(n) {
			return
		}
	case ast.KindPrefixUnaryExpression:
		if c.visitUnary(n) {
			return
		}
	case ast.KindParenthesizedExpression:
		if c.visitParen(n) {
			return
		}
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		if c.shortenBool(n) {
			return
		}
	case ast.KindNumericLiteral:
		if c.shortenNumber(n) {
			return
		}
	}
	c.visitChildren(n)
}

func (c *compressor) visitChildren(n *ast.Node) {
	n.ForEachChild(func(child *ast.Node) bool {
		c.visit(child)
		return false
	})
}

// visitList applies list-level rules, then descends into the statements that survive.
func (c *compressor) visitList(stmts []*ast.Node) {
	dead := false
	prev, runEnd := (*ast.Node)(nil), -1
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		if inJSDoc(stmt) {
			// A typedef comment parses as a statement of its own, so it neither breaks a var run nor counts as one.
			continue
		}
		if dead {
			if isDeclaration(stmt) {
				dead = false
			} else {
				c.dropStatement(stmt)
				continue
			}
		}
		if stmt.Kind == ast.KindEmptyStatement || stmt.Kind == ast.KindDebuggerStatement {
			c.dropStatement(stmt)
			continue
		}
		if start, end, ok := mergeable(prev, runEnd, c.src, stmt); ok {
			c.replace(start, end, ",")
			runEnd = declarationList(stmt).End()
			c.visitChildren(stmt)
			continue
		}
		c.visit(stmt)
		if isJump(stmt) {
			dead = true
		}
		prev, runEnd = stmt, -1
		if list := declarationList(stmt); list != nil {
			runEnd = list.End()
		}
	}
}

// mergeable reports the range that joins cur onto the var/let/const run ending at runEnd.
func mergeable(prev *ast.Node, runEnd int, src string, cur *ast.Node) (int, int, bool) {
	if prev == nil || runEnd < 0 {
		return 0, 0, false
	}
	before := declarationList(prev)
	after := declarationList(cur)
	if before == nil || after == nil || kindOf(before) != kindOf(after) {
		return 0, 0, false
	}
	declarations := after.AsVariableDeclarationList().Declarations
	if declarations == nil || len(declarations.Nodes) == 0 || declarations.Nodes[0] == nil {
		return 0, 0, false
	}
	end := jsedit.TokenStart(src, declarations.Nodes[0])
	if end <= runEnd {
		return 0, 0, false
	}
	return runEnd, end, true
}

func declarationList(n *ast.Node) *ast.Node {
	if n == nil || n.Kind != ast.KindVariableStatement {
		return nil
	}
	list := n.AsVariableStatement().DeclarationList
	if list == nil || list.Kind != ast.KindVariableDeclarationList {
		return nil
	}
	return list
}

// kindOf separates var, let, and const, which cannot share one declaration list.
func kindOf(list *ast.Node) int {
	switch {
	case ast.IsVarConst(list):
		return 2
	case ast.IsVarLet(list):
		return 1
	default:
		return 0
	}
}

func (c *compressor) visitBlock(n *ast.Node) {
	stmts := n.AsBlock().Statements.Nodes
	if len(stmts) == 0 {
		// A body slot needs its braces; only a bare block statement can go away.
		if bareBlock(n) {
			c.dropStatement(n)
		}
		return
	}
	if !bareBlock(n) || hasLexical(stmts) {
		c.visitList(stmts)
		return
	}
	c.replace(jsedit.TokenStart(c.src, n), jsedit.TokenStart(c.src, stmts[0]), "")
	c.replace(stmts[len(stmts)-1].End(), n.End(), "")
	c.visitList(stmts)
}

// bareBlock reports a block in statement position, whose braces only group statements.
func bareBlock(n *ast.Node) bool {
	if n.Parent == nil {
		return false
	}
	switch n.Parent.Kind {
	case ast.KindSourceFile, ast.KindBlock, ast.KindModuleBlock, ast.KindCaseClause, ast.KindDefaultClause:
		return true
	default:
		return false
	}
}

// hasLexical reports declarations that the block scope holds, so removing the braces would move them.
func hasLexical(stmts []*ast.Node) bool {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindVariableStatement:
			if list := declarationList(stmt); list != nil && kindOf(list) != 0 {
				return true
			}
		case ast.KindFunctionDeclaration, ast.KindClassDeclaration:
			return true
		}
	}
	return false
}

func (c *compressor) visitIf(n *ast.Node) bool {
	stmt := n.AsIfStatement()
	value, ok := boolLiteral(stmt.Expression)
	if !ok {
		return false
	}
	if value {
		c.keepBranch(n, stmt.ThenStatement, stmt.ElseStatement)
		return true
	}
	if stmt.ElseStatement == nil {
		c.dropStatement(n)
		return true
	}
	c.keepBranch(n, stmt.ElseStatement, stmt.ThenStatement)
	return true
}

// keepBranch removes the if header and the dead branch, leaving keep in place so its positions survive.
func (c *compressor) keepBranch(n, keep, dead *ast.Node) {
	if isEmptyStatement(keep) {
		c.dropStatement(n)
		return
	}
	c.replace(jsedit.TokenStart(c.src, n), jsedit.TokenStart(c.src, keep), "")
	if dead != nil {
		c.replace(keep.End(), n.End(), "")
	}
	c.visit(keep)
}

func (c *compressor) visitWhile(n *ast.Node) bool {
	stmt := n.AsWhileStatement()
	if stmt.Statement == nil {
		return false
	}
	if value, ok := boolLiteral(stmt.Expression); !ok || !value {
		return false
	}
	c.replace(jsedit.TokenStart(c.src, n), jsedit.TokenStart(c.src, stmt.Statement), "for(;;)")
	c.visit(stmt.Statement)
	return true
}

// visitBinary folds an operation whose operands are both literals, keeping only a strictly shorter result.
func (c *compressor) visitBinary(n *ast.Node) bool {
	bin := n.AsBinaryExpression()
	if bin.OperatorToken == nil || bin.Left == nil || bin.Right == nil {
		return false
	}
	left, ok := c.literal(bin.Left)
	if !ok {
		return false
	}
	right, ok := c.literal(bin.Right)
	if !ok {
		return false
	}
	result, ok := foldLiteral(bin.OperatorToken.Kind, left, right)
	if !ok {
		return false
	}
	start, end := jsedit.TokenStart(c.src, n), n.End()
	if len(result) >= end-start {
		return false
	}
	c.replace(start, end, result)
	return true
}

// visitUnary folds ! on a boolean, which is exactly the !0/!1 spelling it prints as anyway.
func (c *compressor) visitUnary(n *ast.Node) bool {
	unary := n.AsPrefixUnaryExpression()
	if unary.Operator != ast.KindExclamationToken || unary.Operand == nil {
		return false
	}
	value, ok := boolLiteral(unary.Operand)
	if !ok {
		return false
	}
	start, end := jsedit.TokenStart(c.src, n), n.End()
	if 2 >= end-start {
		return false
	}
	if value {
		c.replace(start, end, "!1")
	} else {
		c.replace(start, end, "!0")
	}
	return true
}

// visitParen drops parentheses around an expression that already binds tighter than any operator.
func (c *compressor) visitParen(n *ast.Node) bool {
	inner := n.AsParenthesizedExpression().Expression
	if !primary(inner) {
		return false
	}
	start, end := jsedit.TokenStart(c.src, n), n.End()
	text := c.src[jsedit.TokenStart(c.src, inner):inner.End()]
	if len(text) >= end-start {
		return false
	}
	c.replace(start, end, text)
	return true
}

// primary reports expressions that need no grouping, so parentheses around them are redundant.
func primary(n *ast.Node) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case ast.KindIdentifier, ast.KindThisKeyword, ast.KindStringLiteral, ast.KindNumericLiteral,
		ast.KindBigIntLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression,
		ast.KindRegularExpressionLiteral, ast.KindTrueKeyword, ast.KindFalseKeyword,
		ast.KindNullKeyword, ast.KindArrayLiteralExpression, ast.KindCallExpression,
		ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return true
	default:
		return false
	}
}

func (c *compressor) shortenBool(n *ast.Node) bool {
	if namePosition(n) {
		return false
	}
	text := "!1"
	if n.Kind == ast.KindTrueKeyword {
		text = "!0"
	}
	start, end := jsedit.TokenStart(c.src, n), n.End()
	if len(text) >= end-start {
		return false
	}
	c.replace(start, end, text)
	return true
}

func (c *compressor) shortenNumber(n *ast.Node) bool {
	start, end := jsedit.TokenStart(c.src, n), n.End()
	raw := c.src[start:end]
	short := shortestNumber(raw)
	if short == "" {
		return false
	}
	c.replace(start, end, short)
	return true
}

// shortestNumber returns the shortest literal that parses to the same double, or "" when raw already is.
func shortestNumber(raw string) string {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return ""
	}
	best := ""
	consider := func(candidate string) {
		if candidate == "" || len(candidate) >= len(raw) || (best != "" && len(candidate) >= len(best)) {
			return
		}
		if same, ok := parseSame(candidate, v); ok && same {
			best = candidate
		}
	}
	consider(strconv.FormatFloat(v, 'g', -1, 64))
	consider(exponentForm(v))
	consider(leadingDotForm(v))
	return best
}

// parseSame reports whether text parses to exactly v.
func parseSame(text string, v float64) (bool, bool) {
	got, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return false, false
	}
	return got == v, true
}

func exponentForm(v float64) string {
	text := strconv.FormatFloat(v, 'e', -1, 64)
	mantissa, exp, ok := strings.Cut(text, "e")
	if !ok {
		return ""
	}
	n, err := strconv.Atoi(exp)
	if err != nil {
		return ""
	}
	return mantissa + "e" + strconv.Itoa(n)
}

func leadingDotForm(v float64) string {
	if v <= 0 || v >= 1 {
		return ""
	}
	text := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.HasPrefix(text, "0.") {
		return ""
	}
	return text[1:]
}

// literal is a compile-time operand value; raw holds the text a string fold needs.
type literal struct {
	raw  string
	num  float64
	kind literalKind
}

type literalKind uint8

const (
	literalNumber literalKind = iota
	literalString
	literalBool
)

func (c *compressor) literal(n *ast.Node) (literal, bool) {
	n = ast.SkipParentheses(n)
	if n == nil {
		return literal{}, false
	}
	start, end := jsedit.TokenStart(c.src, n), n.End()
	if start < 0 || end > len(c.src) || start >= end {
		return literal{}, false
	}
	raw := c.src[start:end]
	switch n.Kind {
	case ast.KindNumericLiteral:
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return literal{}, false
		}
		return literal{kind: literalNumber, num: v, raw: raw}, true
	case ast.KindStringLiteral:
		// A literal with escapes needs decoding to fold; leave those alone.
		if len(raw) < 2 || strings.Contains(raw, "\\") {
			return literal{}, false
		}
		return literal{kind: literalString, raw: raw[1 : len(raw)-1]}, true
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		return literal{kind: literalBool, num: boolValue(n)}, true
	default:
		return literal{}, false
	}
}

func foldLiteral(op ast.Kind, left, right literal) (string, bool) {
	if left.kind != right.kind {
		return "", false
	}
	switch left.kind {
	case literalNumber:
		return foldNumber(op, left.num, right.num)
	case literalString:
		if op != ast.KindPlusToken {
			return "", false
		}
		return quoteString(left.raw + right.raw)
	case literalBool:
		switch op {
		case ast.KindEqualsEqualsEqualsToken, ast.KindEqualsEqualsToken:
			return boolText(left.num == right.num), true
		case ast.KindExclamationEqualsEqualsToken, ast.KindExclamationEqualsToken:
			return boolText(left.num != right.num), true
		}
	}
	return "", false
}

func foldNumber(op ast.Kind, a, b float64) (string, bool) {
	var v float64
	switch op {
	case ast.KindPlusToken:
		v = a + b
	case ast.KindMinusToken:
		v = a - b
	case ast.KindAsteriskToken:
		v = a * b
	case ast.KindSlashToken:
		if b == 0 {
			return "", false
		}
		v = a / b
	case ast.KindPercentToken:
		if b == 0 {
			return "", false
		}
		v = math.Mod(a, b)
	case ast.KindAsteriskAsteriskToken:
		v = math.Pow(a, b)
	case ast.KindAmpersandToken, ast.KindBarToken, ast.KindCaretToken,
		ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken:
		return foldBitwise(op, a, b)
	default:
		return "", false
	}
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return "", false
	}
	if v == 0 && math.Signbit(v) {
		// -0 prints as 0, which differs under 1/x; leave the expression alone.
		return "", false
	}
	return strconv.FormatFloat(v, 'g', -1, 64), true
}

// foldBitwise mirrors the int32 coercion JavaScript applies to bit operators.
func foldBitwise(op ast.Kind, a, b float64) (string, bool) {
	if !integral(a) || !integral(b) {
		return "", false
	}
	x, y, shift := int32(a), int32(b), int32(b)&31
	switch op {
	case ast.KindAmpersandToken:
		return strconv.FormatInt(int64(x&y), 10), true
	case ast.KindBarToken:
		return strconv.FormatInt(int64(x|y), 10), true
	case ast.KindCaretToken:
		return strconv.FormatInt(int64(x^y), 10), true
	case ast.KindLessThanLessThanToken:
		return strconv.FormatInt(int64(x<<shift), 10), true
	case ast.KindGreaterThanGreaterThanToken:
		return strconv.FormatInt(int64(x>>shift), 10), true
	case ast.KindGreaterThanGreaterThanGreaterThanToken:
		return strconv.FormatUint(uint64(uint32(x)>>uint32(shift)), 10), true
	}
	return "", false
}

func integral(v float64) bool {
	return v == math.Trunc(v) && v >= math.MinInt32 && v <= math.MaxInt32
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func boolValue(n *ast.Node) float64 {
	if n.Kind == ast.KindTrueKeyword {
		return 1
	}
	return 0
}

// quoteString returns a double-quoted literal, or "" when the text needs escaping.
func quoteString(s string) (string, bool) {
	if strings.ContainsAny(s, "\"\\\n\r\u2028\u2029") {
		return "", false
	}
	return "\"" + s + "\"", true
}

func boolLiteral(n *ast.Node) (bool, bool) {
	n = ast.SkipParentheses(n)
	if n == nil || !ast.IsBooleanLiteral(n) {
		return false, false
	}
	return n.Kind == ast.KindTrueKeyword, true
}

func isEmptyStatement(n *ast.Node) bool {
	if n == nil || n.Kind == ast.KindEmptyStatement {
		return true
	}
	if n.Kind != ast.KindBlock {
		return false
	}
	block := n.AsBlock()
	return block.Statements == nil || len(block.Statements.Nodes) == 0
}

func isJump(n *ast.Node) bool {
	switch n.Kind {
	case ast.KindReturnStatement, ast.KindThrowStatement, ast.KindBreakStatement, ast.KindContinueStatement:
		return true
	default:
		return false
	}
}

// isDeclaration marks statements that must survive dead code because they hoist a binding.
func isDeclaration(n *ast.Node) bool {
	switch n.Kind {
	case ast.KindVariableStatement, ast.KindFunctionDeclaration, ast.KindClassDeclaration:
		return true
	default:
		return false
	}
}

// namePosition reports identifiers that name a property, label, or key rather than a value.
func namePosition(n *ast.Node) bool {
	parent := n.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression:
		return parent.AsPropertyAccessExpression().Name() == n
	case ast.KindPropertyAssignment:
		return parent.AsPropertyAssignment().Name() == n
	case ast.KindPropertyDeclaration:
		return parent.AsPropertyDeclaration().Name() == n
	case ast.KindMethodDeclaration:
		return parent.AsMethodDeclaration().Name() == n
	case ast.KindGetAccessor:
		return parent.AsGetAccessorDeclaration().Name() == n
	case ast.KindSetAccessor:
		return parent.AsSetAccessorDeclaration().Name() == n
	case ast.KindBindingElement:
		return parent.AsBindingElement().PropertyName == n
	case ast.KindImportSpecifier:
		return parent.AsImportSpecifier().PropertyName == n
	case ast.KindExportSpecifier:
		return parent.AsExportSpecifier().PropertyName == n
	case ast.KindLabeledStatement:
		return parent.AsLabeledStatement().Label == n
	case ast.KindBreakStatement:
		return parent.AsBreakStatement().Label == n
	case ast.KindContinueStatement:
		return parent.AsContinueStatement().Label == n
	case ast.KindMetaProperty:
		// new.target and import.meta name a fixed property.
		return parent.AsMetaProperty().Name() == n
	case ast.KindNamespaceExport:
		// export * as ns names the binding the importer sees.
		return parent.AsNamespaceExport().Name() == n
	case ast.KindQualifiedName:
		return parent.AsQualifiedName().Right == n
	}
	return false
}

// dropStatement removes n, leaving the syntax a statement slot needs.
func (c *compressor) dropStatement(n *ast.Node) {
	text := ""
	if statementSlot(n) {
		text = ";"
	} else {
		text = separator(c.src, n.End())
	}
	c.replace(jsedit.TokenStart(c.src, n), n.End(), text)
}

// statementSlot reports positions where a bare ; must stand in for the removed statement.
func statementSlot(n *ast.Node) bool {
	if n.Parent == nil {
		return false
	}
	switch n.Parent.Kind {
	case ast.KindIfStatement, ast.KindWhileStatement, ast.KindDoStatement,
		ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement,
		ast.KindWithStatement, ast.KindLabeledStatement:
		return true
	default:
		return false
	}
}

// separator keeps a ; where removing text could otherwise join two statements.
// Only a byte that can continue an expression needs it; a keyword or identifier cannot.
func separator(src string, pos int) string {
	switch nextSignificant(src, pos) {
	case '(', '[', '`', '+', '-', '/', '*', '%', ',':
		return ";"
	default:
		return ""
	}
}

func (c *compressor) replace(start, end int, text string) {
	if start < 0 || end < start || end > len(c.src) {
		return
	}
	if c.src[start:end] == text {
		return
	}
	c.edits = append(c.edits, sourcemap.Edit{Start: start, End: end, Text: text})
}
