// Package css reads the URLs a stylesheet points at and minifies stylesheet text.
// A stylesheet's url() and @import targets belong to the build, so they are resolved, hashed,
// and rewritten the way module imports are; everything else in the file is left byte for byte,
// the way the HTML entry rewrites only its URLs.
package css

import (
	"bytes"
	"strings"
	"sync"

	"github.com/tdewolff/minify/v2"
	minifycss "github.com/tdewolff/minify/v2/css"
	"github.com/tdewolff/parse/v2"
	tcss "github.com/tdewolff/parse/v2/css"
)

// Kind distinguishes url() references from @import targets so the build emits each differently.
type Kind int

const (
	// URL is a url() value, such as an image, a font, or an imported stylesheet inside image-set.
	URL Kind = iota
	// Import is an @import statement that pulls in another stylesheet.
	Import
)

// Ref is one URL a stylesheet points at, located by the byte range of its value.
type Ref struct {
	Kind Kind
	// Value is the URL as written, without quotes; a query or fragment stays on it.
	Value string
	// Start and End bound the value inside the source, quotes excluded.
	Start, End int
	// StmtStart and StmtEnd bound the whole @import statement, semicolon included. They are zero for a url().
	StmtStart, StmtEnd int
	// Condition is what follows the URL of an @import, such as `screen and (min-width: 40em)`,
	// `layer(base)`, or `supports(display: grid)`; it is empty when the import is unconditional.
	Condition string
}

// Refs lists the URLs a stylesheet points at, in source order.
// A value the lexer cannot hand back exactly, such as one using backslash escapes,
// is skipped rather than rewritten.
func Refs(src string) []Ref {
	var refs []Ref
	lexer := tcss.NewLexer(parse.NewInputString(src))
	offset := 0
	// pending tracks an @import whose statement has not reached its semicolon yet;
	// valueEnd is where the URL token ends,
	// so the condition is what follows the token rather than its closing quote.
	pending := -1
	valueEnd := 0
	for {
		tokenType, data := lexer.Next()
		if tokenType == tcss.ErrorToken {
			break
		}
		start := offset
		offset += len(data)
		if pending >= 0 {
			switch tokenType {
			case tcss.SemicolonToken:
				refs[pending].StmtEnd = offset
				refs[pending].Condition = strings.TrimSpace(src[valueEnd:start])
				pending = -1
			case tcss.WhitespaceToken, tcss.CommentToken:
			case tcss.StringToken, tcss.URLToken:
				if value, vstart, vend, ok := tokenValue(src, start, data, tokenType); ok {
					refs[pending].Value, refs[pending].Start, refs[pending].End = value, vstart, vend
					valueEnd = offset
				}
			}
			continue
		}
		switch tokenType {
		case tcss.AtKeywordToken:
			if strings.EqualFold(string(data), "@import") {
				refs = append(refs, Ref{Kind: Import, StmtStart: start})
				pending = len(refs) - 1
			}
		case tcss.URLToken:
			if value, vstart, vend, ok := tokenValue(src, start, data, tokenType); ok {
				refs = append(refs, Ref{Kind: URL, Value: value, Start: vstart, End: vend})
			}
		}
	}
	// An @import without a semicolon still names a file; keep it, bounded by the end of the input.
	if pending >= 0 && refs[pending].StmtEnd == 0 {
		refs[pending].StmtEnd = offset
	}
	return refs
}

// tokenValue returns the URL a string or url() token carries,
// with the byte range of the value inside the source. Quotes are excluded from the range,
// so a caller can replace the value and keep the rest.
func tokenValue(src string, start int, data []byte, tokenType tcss.TokenType) (string, int, int, bool) {
	if tokenType == tcss.StringToken {
		if len(data) < 2 {
			return "", 0, 0, false
		}
		quote := data[0]
		if (quote != '"' && quote != '\'') || data[len(data)-1] != quote {
			return "", 0, 0, false
		}
		return textValue(string(data[1:len(data)-1]), start+1, start+len(data)-1)
	}
	open := bytes.IndexByte(data, '(')
	if open < 0 || data[len(data)-1] != ')' {
		return "", 0, 0, false
	}
	inner := data[open+1 : len(data)-1]
	trimmed := bytes.TrimSpace(inner)
	lead := len(inner) - len(bytes.TrimLeft(inner, " \t\r\n\f"))
	if len(trimmed) >= 2 && (trimmed[0] == '"' || trimmed[0] == '\'') && trimmed[len(trimmed)-1] == trimmed[0] {
		return textValue(string(trimmed[1:len(trimmed)-1]), start+open+1+lead+1, start+open+1+lead+len(trimmed)-1)
	}
	return textValue(string(trimmed), start+open+1+lead, start+open+1+lead+len(trimmed))
}

// textValue rejects a value the lexer kept escaped,
// since rewriting it would need unescaping and re-escaping that the build does not do.
func textValue(value string, start, end int) (string, int, int, bool) {
	if strings.ContainsAny(value, "\\\n\r") {
		return "", 0, 0, false
	}
	return value, start, end, true
}

var (
	minifierOnce sync.Once
	minifier     *minify.M
)

// Minify shrinks a stylesheet, dropping comments, whitespace,
// and redundant units the way Vite's CSS minifier does.
// An input the minifier rejects is returned unchanged with its error.
func Minify(src string) (string, error) {
	minifierOnce.Do(func() {
		minifier = minify.New()
		minifier.AddFunc("text/css", minifycss.Minify)
	})
	var out strings.Builder
	if err := minifier.Minify("text/css", &out, strings.NewReader(src)); err != nil {
		return src, err
	}
	return out.String(), nil
}

// SplitSuffix separates a query or fragment from a URL,
// so the file part can be resolved and the suffix put back.
func SplitSuffix(value string) (path, suffix string) {
	if i := strings.IndexAny(value, "?#"); i >= 0 {
		return value[:i], value[i:]
	}
	return value, ""
}

// Remote reports whether a URL points outside the build: a scheme such as https:, data:,
// or a protocol-relative //host path. A root-relative /path is also left alone,
// since the build does not own the server's layout.
func Remote(value string) bool {
	if value == "" || strings.HasPrefix(value, "#") || strings.HasPrefix(value, "/") {
		return true
	}
	if i := strings.IndexByte(value, ':'); i > 0 && !strings.ContainsAny(value[:i], "/\\") {
		return true
	}
	return false
}
