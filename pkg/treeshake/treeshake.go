package treeshake

import (
	"encoding/json/v2"
	"path"
	"strings"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/scanner"
	"github.com/startracex/tsgo/pkg/vfs"
	"github.com/startracex/wangpkg/pkg/pathutil"
)

// IsPureDecl reports whether dropping a declaration would change nothing at run time:
// a function, a class whose heritage, computed keys and static initializers are pure,
// or variables with pure initializers.
func IsPureDecl(src string, stmt *ast.Node) bool {
	// A decorator runs when the declaration is evaluated, in either syntax, so it cannot be dropped.
	if ast.HasDecorators(stmt) {
		return false
	}
	switch stmt.Kind {
	case ast.KindFunctionDeclaration:
		return true
	case ast.KindClassDeclaration:
		return isPureClass(src, stmt)
	case ast.KindVariableStatement:
		listNode := stmt.AsVariableStatement().DeclarationList
		if listNode == nil {
			return true
		}
		// A using declaration disposes its binding at the end of the scope, which is a side effect.
		if ast.IsVarUsing(listNode) || ast.IsVarAwaitUsing(listNode) {
			return false
		}
		list := listNode.AsVariableDeclarationList()
		if list.Declarations == nil {
			return true
		}
		for _, declNode := range list.Declarations.Nodes {
			init := declNode.AsVariableDeclaration().Initializer
			if init != nil && !IsPureExpr(src, init) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// isPureClass reports whether defining the class evaluates only pure expressions.
// Heritage, computed keys and static initializers run when the class is defined,
// while method and accessor bodies and instance fields run later, with the instance.
func isPureClass(src string, n *ast.Node) bool {
	// A decorator runs while the class is defined, so it cannot be dropped.
	if ast.HasDecorators(n) {
		return false
	}
	base := n.ClassLikeData()
	if base == nil {
		return false
	}
	if base.HeritageClauses != nil {
		for _, h := range base.HeritageClauses.Nodes {
			hc := h.AsHeritageClause()
			// An implements clause is a type-only bound and leaves no run time work.
			if hc.Token == ast.KindImplementsKeyword || hc.Types == nil {
				continue
			}
			for _, t := range hc.Types.Nodes {
				var expr *ast.Node
				switch t.Kind {
				case ast.KindExpressionWithTypeArguments:
					expr = t.AsExpressionWithTypeArguments().Expression
				default:
					expr = t
				}
				if !IsPureExpr(src, expr) {
					return false
				}
			}
		}
	}
	if base.Members == nil {
		return true
	}
	for _, mem := range base.Members.Nodes {
		if ast.HasDecorators(mem) {
			return false
		}
		// A computed key is evaluated when the class is defined, even on an instance member.
		if name := mem.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if !IsPureExpr(src, name.AsComputedPropertyName().Expression) {
				return false
			}
		}
		switch mem.Kind {
		case ast.KindClassStaticBlockDeclaration:
			return false
		case ast.KindPropertyDeclaration:
			if !ast.HasSyntacticModifier(mem, ast.ModifierFlagsStatic) {
				continue
			}
			init := mem.AsPropertyDeclaration().Initializer
			if init != nil && !IsPureExpr(src, init) {
				return false
			}
		}
	}
	return true
}

// IsPureExpr reports whether evaluating n has no observable effect.
// A call counts as pure only with a PURE annotation, or a known Object.* callee whose arguments are all pure.
func IsPureExpr(src string, n *ast.Node) bool {
	if n == nil {
		return true
	}
	switch n.Kind {
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindRegularExpressionLiteral,
		ast.KindNullKeyword, ast.KindTrueKeyword, ast.KindFalseKeyword,
		ast.KindNoSubstitutionTemplateLiteral, ast.KindIdentifier, ast.KindThisKeyword,
		// Creating a function or a closure runs nothing until it is called.
		ast.KindArrowFunction, ast.KindFunctionExpression:
		return true
	case ast.KindClassExpression:
		return isPureClass(src, n)
	case ast.KindParenthesizedExpression:
		inner := n.AsParenthesizedExpression().Expression
		if hasPureAnnotation(src, n.Pos()) && isPureCallOrNew(src, inner) {
			return pureCallArgs(src, inner)
		}
		return IsPureExpr(src, inner)
	case ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression, ast.KindNonNullExpression:
		// Type-only wrappers are erased, so only the operand runs.
		return IsPureExpr(src, n.Expression())
	case ast.KindArrayLiteralExpression:
		list := n.AsArrayLiteralExpression().Elements
		if list == nil {
			return true
		}
		for _, el := range list.Nodes {
			if el.Kind != ast.KindSpreadElement && el.Kind != ast.KindOmittedExpression && !IsPureExpr(src, el) {
				return false
			}
			if el.Kind == ast.KindSpreadElement && !IsPureExpr(src, el.AsSpreadElement().Expression) {
				return false
			}
		}
		return true
	case ast.KindObjectLiteralExpression:
		list := n.AsObjectLiteralExpression().Properties
		if list == nil {
			return true
		}
		for _, prop := range list.Nodes {
			// A computed key is evaluated when the literal is created.
			if name := prop.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
				if !IsPureExpr(src, name.AsComputedPropertyName().Expression) {
					return false
				}
			}
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				if !IsPureExpr(src, prop.AsPropertyAssignment().Initializer) {
					return false
				}
			case ast.KindShorthandPropertyAssignment:
				continue
			default:
				return false
			}
		}
		return true
	case ast.KindPropertyAccessExpression:
		return IsPureExpr(src, n.AsPropertyAccessExpression().Expression)
	case ast.KindElementAccessExpression:
		access := n.AsElementAccessExpression()
		return IsPureExpr(src, access.Expression) && IsPureExpr(src, access.ArgumentExpression)
	case ast.KindPrefixUnaryExpression:
		unary := n.AsPrefixUnaryExpression()
		if unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken {
			return false
		}
		return IsPureExpr(src, unary.Operand)
	case ast.KindConditionalExpression:
		cond := n.AsConditionalExpression()
		return IsPureExpr(src, cond.Condition) && IsPureExpr(src, cond.WhenTrue) && IsPureExpr(src, cond.WhenFalse)
	case ast.KindBinaryExpression:
		bin := n.AsBinaryExpression()
		if bin.OperatorToken != nil {
			switch op := bin.OperatorToken.Kind; {
			// An assignment writes to its target, so dropping the expression would drop the write.
			case ast.IsAssignmentOperator(op):
				return false
			// in and instanceof run user code through proxies and Symbol.hasInstance.
			case op == ast.KindInKeyword, op == ast.KindInstanceOfKeyword:
				return false
			}
		}
		return IsPureExpr(src, bin.Left) && IsPureExpr(src, bin.Right)
	case ast.KindTemplateExpression:
		spans := n.AsTemplateExpression().TemplateSpans
		if spans == nil {
			return true
		}
		for _, span := range spans.Nodes {
			if !IsPureExpr(src, span.AsTemplateSpan().Expression) {
				return false
			}
		}
		return true
	case ast.KindCallExpression, ast.KindNewExpression:
		if hasPureAnnotation(src, n.Pos()) {
			return pureCallArgs(src, n)
		}
		if n.Kind == ast.KindCallExpression && isKnownPureCallee(n.AsCallExpression().Expression) {
			return pureCallArgs(src, n)
		}
		return false
	default:
		return false
	}
}

// isKnownPureCallee reports callees that are safe to treat as pure when args are pure.
// Mutating members are left out on purpose: Object.assign writes to its target and Object.freeze,
// Object.seal and Object.defineProperty change an object other code can still observe.
func isKnownPureCallee(n *ast.Node) bool {
	if n == nil {
		return false
	}
	for n.Kind == ast.KindParenthesizedExpression {
		n = n.AsParenthesizedExpression().Expression
	}
	if n.Kind != ast.KindPropertyAccessExpression {
		return false
	}
	access := n.AsPropertyAccessExpression()
	if access.Expression == nil || access.Expression.Kind != ast.KindIdentifier || access.Expression.Text() != "Object" {
		return false
	}
	name := access.Name()
	if name == nil {
		return false
	}
	switch name.Text() {
	case "create", "keys", "values", "entries", "fromEntries", "is":
		return true
	default:
		return false
	}
}

func isPureCallOrNew(src string, n *ast.Node) bool {
	if n == nil {
		return false
	}
	for n.Kind == ast.KindParenthesizedExpression {
		n = n.AsParenthesizedExpression().Expression
	}
	return n.Kind == ast.KindCallExpression || n.Kind == ast.KindNewExpression
}

func pureCallArgs(src string, n *ast.Node) bool {
	if n == nil {
		return true
	}
	for n.Kind == ast.KindParenthesizedExpression {
		n = n.AsParenthesizedExpression().Expression
	}
	switch n.Kind {
	case ast.KindCallExpression:
		call := n.AsCallExpression()
		if call.Expression != nil && !IsPureExpr(src, call.Expression) {
			return false
		}
		for _, arg := range n.Arguments() {
			if !IsPureExpr(src, arg) {
				return false
			}
		}
		return true
	case ast.KindNewExpression:
		nw := n.AsNewExpression()
		if nw.Expression != nil && !IsPureExpr(src, nw.Expression) {
			return false
		}
		for _, arg := range n.Arguments() {
			if !IsPureExpr(src, arg) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// hasPureAnnotation reports whether a PURE block comment sits in the trivia pos carries up to its token.
// A line comment never counts, because a banner such as "// #__PURE__" would otherwise mark the next statement.
func hasPureAnnotation(src string, pos int) bool {
	if pos < 0 || pos > len(src) {
		return false
	}
	end := min(scanner.SkipTrivia(src, pos), len(src))
	for i := pos; i < end; {
		switch {
		case strings.HasPrefix(src[i:end], "//"):
			for i < end && src[i] != '\n' && src[i] != '\r' {
				i++
			}
		case strings.HasPrefix(src[i:end], "/*"):
			closeAt := strings.Index(src[i+2:end], "*/")
			if closeAt < 0 {
				return false
			}
			stop := i + 2 + closeAt + 2
			if commentHasPure(src[i:stop]) {
				return true
			}
			i = stop
		default:
			// The span is trivia, so anything else is a space or a separator SkipTrivia also accepts.
			i++
		}
	}
	return false
}

func commentHasPure(s string) bool {
	return strings.Contains(s, "#__PURE__") || strings.Contains(s, "@__PURE__")
}

// SideEffectsField is the nearest package.json at or above a directory that settles side-effect pruning.
// The walk stops at the first package.json it finds, whether or not that file carries the field,
// so a false Found still means the directory tree is decided.
type SideEffectsField struct {
	PkgDir string
	// Value is the raw "sideEffects" value: a bool or a list of path patterns.
	Value any
	Found bool
}

// FindSideEffectsField reads the nearest package.json at or above dir.
// A nil fs reads the OS file system. The result depends only on the directory tree,
// so a caller that asks about many files in one tree can keep it.
func FindSideEffectsField(fs vfs.FS, dir string) SideEffectsField {
	// UpDir yields dir and every directory above it, which is the order the field is searched in.
	for current := range pathutil.UpDir(dir, filepath.Dir) {
		raw, err := modpath.ReadFile(fs, filepath.Join(current, "package.json"))
		if err != nil {
			continue
		}
		var meta struct {
			SideEffects any `json:"sideEffects"`
		}
		if json.Unmarshal(raw, &meta) != nil || meta.SideEffects == nil {
			return SideEffectsField{PkgDir: current}
		}
		return SideEffectsField{PkgDir: current, Value: meta.SideEffects, Found: true}
	}
	return SideEffectsField{}
}

// Free reports whether file can be skipped when it is imported only for its side effects.
func (f SideEffectsField) Free(file string) bool {
	if !f.Found {
		return false
	}
	switch v := f.Value.(type) {
	case bool:
		return !v
	case []any:
		rel, err := filepath.Rel(f.PkgDir, file)
		if err != nil {
			return false
		}
		rel = filepath.ToSlash(rel)
		for _, item := range v {
			pat, ok := item.(string)
			if !ok {
				continue
			}
			if matchSideEffectPattern(pat, rel) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// ModuleSideEffectsFree reports whether file can be skipped when side-effect-only imported,
// per the nearest package.json "sideEffects".
// A nil fs reads the OS file system.
func ModuleSideEffectsFree(fs vfs.FS, file string) bool {
	return FindSideEffectsField(fs, filepath.Dir(file)).Free(file)
}

// matchSideEffectPattern reports whether a package.json "sideEffects" glob names rel.
// "**" spans any number of directories while "*", "?" and "[...]" stay inside one,
// so patterns such as "./src/**/*.css" cover the files they name.
func matchSideEffectPattern(pattern, rel string) bool {
	pattern = strings.TrimPrefix(filepath.ToSlash(pattern), "./")
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "./")
	if pattern == "" || rel == "" {
		return false
	}
	if matchGlob(pattern, rel) {
		return true
	}
	// A slash-free pattern such as "*.css" also names a nested file of the same name;
	// keeping that file can only retain side effects.
	return !strings.Contains(pattern, "/") && matchGlob(pattern, path.Base(rel))
}

// matchGlob matches a slash path against a glob where "**" crosses directory boundaries.
func matchGlob(pattern, rel string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(rel, "/"))
}

func matchSegments(pat, seg []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for len(pat) > 0 && pat[0] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 0 {
				return true
			}
			for i := range len(seg) + 1 {
				if matchSegments(pat, seg[i:]) {
					return true
				}
			}
			return false
		}
		if len(seg) == 0 {
			return false
		}
		if matched, err := path.Match(pat[0], seg[0]); err != nil || !matched {
			return false
		}
		pat, seg = pat[1:], seg[1:]
	}
	return len(seg) == 0
}
