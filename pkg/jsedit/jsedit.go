package jsedit

import (
	"strings"
	"unicode"

	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/parser"
	"github.com/startracex/tsgo/pkg/scanner"
	"github.com/startracex/tsgo/pkg/tspath"
)

// StripShebang removes a leading #! line from JavaScript source.
func StripShebang(js string) string {
	if !strings.HasPrefix(js, "#!") {
		return js
	}
	if _, after, ok := strings.Cut(js, "\n"); ok {
		return after
	}
	return ""
}

// StripSourceMappingComment removes //# and legacy //@ sourceMappingURL comments in line and block form;
// line terminators follow JavaScript rules (LF, CR, CRLF, LS, PS),
// and a comment ends at its own terminator so trailing code stays.
func StripSourceMappingComment(src string) string {
	// Fast path: most modules carry no source map comment at all.
	if strings.LastIndex(src, "sourceMappingURL=") == -1 {
		return src
	}
	exotic := strings.ContainsRune(src, '\u2028') || strings.ContainsRune(src, '\u2029')
	var b strings.Builder
	b.Grow(len(src))
	rest := src
	for len(rest) > 0 {
		lineEnd, next := cutLine(rest, exotic)
		if isSourceMappingLine(rest[:lineEnd]) {
			rest = rest[next:]
			continue
		}
		b.WriteString(rest[:next])
		rest = rest[next:]
	}
	return b.String()
}

// SplitSourceMappingComment separates a trailing sourceMappingURL comment from the code before it,
// so a tool that drops comments can put the comment back unchanged.
func SplitSourceMappingComment(code string) (body, comment string) {
	const marker = "//# sourceMappingURL="
	index := strings.LastIndex(code, marker)
	if index < 0 {
		return code, ""
	}
	end := strings.IndexByte(code[index:], '\n')
	if end < 0 {
		return code[:index], code[index:]
	}
	return code[:index], code[index : index+end]
}

// AppendSourceMappingURL puts a //# sourceMappingURL comment naming url after code.
func AppendSourceMappingURL(code, url string) string {
	return strings.TrimRight(code, "\n") + "\n//# sourceMappingURL=" + url + "\n"
}

// ReplaceSourceMappingURL drops an existing sourceMappingURL comment and appends one naming url.
func ReplaceSourceMappingURL(code, url string) string {
	return AppendSourceMappingURL(StripSourceMappingComment(code), url)
}

// cutLine returns the end of the first line (excluding its terminator) and the start of the next.
func cutLine(src string, exotic bool) (lineEnd, next int) {
	lf := strings.IndexByte(src, '\n')
	limit := len(src)
	if lf >= 0 {
		limit = lf
	}
	// Keep the terminator search inside the current line; searching the whole remainder makes an LF-only file O(n^2).
	cr := strings.IndexByte(src[:limit], '\r')
	ls, ps := -1, -1
	if exotic {
		ls = strings.Index(src[:limit], "\u2028")
		ps = strings.Index(src[:limit], "\u2029")
	}
	best := -1
	switch {
	case cr >= 0:
		best = cr
	case ls >= 0 && (ps < 0 || ls < ps):
		best = ls
	case ps >= 0:
		best = ps
	}
	if best < 0 {
		if lf >= 0 {
			return lf, lf + 1
		}
		return len(src), len(src)
	}
	switch src[best] {
	case '\r':
		if best+1 < len(src) && src[best+1] == '\n' {
			return best, best + 2
		}
		return best, best + 1
	default: // U+2028 / U+2029
		return best, best + 3
	}
}

func isSourceMappingLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(trimmed, "//"):
		return hasSourceMappingURL(trimmed[2:])
	case strings.HasPrefix(trimmed, "/*"):
		return hasSourceMappingURL(strings.TrimSuffix(trimmed[2:], "*/"))
	}
	return false
}

// hasSourceMappingURL reports whether rest is a "# sourceMappingURL=" or legacy "@ sourceMappingURL=" directive.
func hasSourceMappingURL(rest string) bool {
	if rest == "" || (rest[0] != '#' && rest[0] != '@') {
		return false
	}
	return strings.HasPrefix(rest[1:], " sourceMappingURL=")
}

// ParseEmittedJS parses transpiled JavaScript for AST-based rewrites.
func ParseEmittedJS(src string) *ast.SourceFile {
	fileName := tspath.RootedFilePathFromNormalized("/emit.js")
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: fileName,
		PathKey:  tspath.CaseSensitive.PathKey(tspath.RootedPath(fileName)),
	}, src, core.ScriptKindJS)
}

// TokenStart returns the source index after leading trivia for n.
func TokenStart(src string, n *ast.Node) int {
	if n == nil || n.Pos() < 0 {
		return 0
	}
	return scanner.SkipTrivia(src, n.Pos())
}

// WalkRequires visits require(...) call arguments under n.
func WalkRequires(n *ast.Node, fn func(arg *ast.Node)) {
	if n == nil {
		return
	}
	if ast.IsRequireCall(n, true) {
		args := n.Arguments()
		if len(args) == 1 {
			fn(args[0])
		}
	}
	n.ForEachChild(func(child *ast.Node) bool {
		WalkRequires(child, fn)
		return false
	})
}

// WalkImportCalls visits the specifier of every import(...) call under n, skipping computed arguments.
func WalkImportCalls(n *ast.Node, fn func(arg *ast.Node)) {
	if n == nil {
		return
	}
	if ast.IsImportCall(n) {
		args := n.Arguments()
		if len(args) >= 1 && args[0] != nil {
			switch args[0].Kind {
			case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
				fn(args[0])
			}
		}
	}
	n.ForEachChild(func(child *ast.Node) bool {
		WalkImportCalls(child, fn)
		return false
	})
}

// ContainsJSX reports whether n or any child is a JSX node. The parser accepts the JSX variant,
// so a caller that needs plain JavaScript has to ask.
func ContainsJSX(n *ast.Node) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
		return true
	}
	found := false
	n.ForEachChild(func(child *ast.Node) bool {
		found = ContainsJSX(child)
		return found
	})
	return found
}

// IsIdentifierName reports whether name is a non-reserved JS identifier.
func IsIdentifierName(name string) bool {
	if name == "" || isReserved(name) {
		return false
	}
	for i, r := range name {
		if i == 0 {
			if r != '$' && r != '_' && !unicode.IsLetter(r) {
				return false
			}
			continue
		}
		if r != '$' && r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func isReserved(name string) bool {
	switch name {
	case "break", "case", "catch", "class", "const", "continue", "debugger", "default",
		"delete", "do", "else", "enum", "export", "extends", "false", "finally", "for",
		"function", "if", "import", "in", "instanceof", "new", "null", "return", "super",
		"switch", "this", "throw", "true", "try", "typeof", "var", "void", "while", "with",
		"yield", "let", "static", "implements", "interface", "package", "private",
		"protected", "public", "await":
		return true
	default:
		return false
	}
}
