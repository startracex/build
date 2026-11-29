package treeshake

import (
	"encoding/json/v2"
	"path"
	"strings"

	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/scanner"
	"github.com/startracex/tsgo/pkg/vfs"
	"github.com/startracex/wangpkg/pkg/pathutil"
)

// IsPureDecl reports whether dropping a declaration would change nothing at run time: a function,
// a class whose heritage and static initializers are pure, or variables with pure initializers.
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

func isPureClass(src string, stmt *ast.Node) bool {
	cls := stmt.AsClassDeclaration()
	if cls.HeritageClauses != nil {
		for _, h := range cls.HeritageClauses.Nodes {
			hc := h.AsHeritageClause()
			if hc.Types == nil {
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
	if cls.Members == nil {
		return true
	}
	for _, mem := range cls.Members.Nodes {
		if ast.HasDecorators(mem) {
			return false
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
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindNullKeyword, ast.KindTrueKeyword, ast.KindFalseKeyword,
		ast.KindNoSubstitutionTemplateLiteral, ast.KindIdentifier, ast.KindThisKeyword:
		return true
	case ast.KindParenthesizedExpression:
		inner := n.AsParenthesizedExpression().Expression
		if hasPureAnnotation(src, n.Pos()) && isPureCallOrNew(src, inner) {
			return pureCallArgs(src, inner)
		}
		return IsPureExpr(src, inner)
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
	case "assign", "create", "freeze", "keys", "values", "entries", "fromEntries", "is":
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

// hasPureAnnotation reports whether a PURE annotation is leading trivia at pos,
// or just before the token if Pos skips trivia.
func hasPureAnnotation(src string, pos int) bool {
	if pos < 0 || pos > len(src) {
		return false
	}
	tok := min(scanner.SkipTrivia(src, pos), len(src))
	if commentHasPure(src[pos:tok]) {
		return true
	}
	// Pos may already be at the token; scan immediately preceding trivia.
	i := pos
	for i > 0 {
		i--
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		if c == '/' && i > 0 && src[i-1] == '*' {
			end := i + 1
			j := i - 1
			for j > 0 {
				if src[j] == '*' && src[j-1] == '/' {
					if commentHasPure(src[j-1 : end]) {
						return true
					}
					i = j - 1
					break
				}
				j--
			}
			if j <= 0 {
				return false
			}
			continue
		}
		return false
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

func matchSideEffectPattern(pattern, rel string) bool {
	pattern = filepath.ToSlash(pattern)
	rel = filepath.ToSlash(rel)
	pattern = strings.TrimPrefix(pattern, "./")
	rel = strings.TrimPrefix(rel, "./")
	if pattern == rel {
		return true
	}
	if matched, _ := path.Match(pattern, rel); matched {
		return true
	}
	if matched, _ := path.Match(pattern, path.Base(rel)); matched {
		return true
	}
	if rest, ok := strings.CutPrefix(pattern, "**/"); ok {
		if matched, _ := path.Match(rest, path.Base(rel)); matched {
			return true
		}
		if matched, _ := path.Match(rest, rel); matched {
			return true
		}
		// any directory prefix
		parts := strings.Split(rel, "/")
		for i := range parts {
			sub := strings.Join(parts[i:], "/")
			if matched, _ := path.Match(rest, sub); matched {
				return true
			}
		}
	}
	// *.css matches nested paths ending with .css (common webpack shorthand)
	if strings.HasPrefix(pattern, "*.") && !strings.Contains(pattern, "/") {
		return strings.HasSuffix(rel, pattern[1:])
	}
	return false
}
