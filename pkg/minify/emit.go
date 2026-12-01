package minify

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/scanner"
)

// opaque is a range the scanner must copy verbatim:
// regular-expression literals and the template chunks around substitutions,
// whose whitespace is significant.
type opaque struct {
	start int
	end   int
}

// print drops trivia, keeps one space where two tokens would merge,
// and adds the semicolons that the removed line breaks used to supply.
// renames are emitted in place of the tokens they start, which saves writing them into the text first.
func print(cache *sourceCache, src string, org *origin, renames []sourcemap.Edit) (string, []sourcemap.Point, error) {
	file, err := cache.parseTree(src)
	if err != nil {
		return "", nil, err
	}
	meta := scanPrintMeta(src, file)
	p := &printer{
		src:  src,
		org:  org,
		ren:  renames,
		need: meta.need,
		drop: meta.drop,
		copy: meta.copy,
	}
	p.b.Grow(len(src))
	if err := p.run(); err != nil {
		return "", nil, err
	}
	if p.b.Len() > 0 && p.last != '\n' {
		p.b.WriteByte('\n')
	}
	return p.b.String(), p.out, nil
}

type printer struct {
	src  string
	org  *origin
	need []int    // statement ends that must keep an explicit ;
	drop []int    // ; tokens a closing brace makes redundant
	copy []opaque // ranges copied verbatim
	ren  []sourcemap.Edit

	di   int // cursor into drop
	b    strings.Builder
	out  []sourcemap.Point
	line int
	col  int
	last byte
	ni   int
	ri   int // cursor into ren
}

func (p *printer) run() error {
	s := scanner.NewScanner()
	s.SetScriptTarget(core.ScriptTargetESNext)
	s.SetText(p.src)
	pos, ci := 0, 0
	for pos < len(p.src) {
		for ci < len(p.copy) && p.copy[ci].end <= pos {
			ci++
		}
		if ci < len(p.copy) && p.copy[ci].start == pos {
			p.verbatim(p.copy[ci])
			pos = p.copy[ci].end
			ci++
			continue
		}
		s.ResetPos(pos)
		kind := s.Scan()
		if kind == ast.KindEndOfFile {
			break
		}
		start, end := s.TokenStart(), s.TokenEnd()
		if kind == ast.KindUnknown || end <= start {
			return fmt.Errorf("minify: unexpected token at %d", start)
		}
		// The scanner skipped trivia up to a verbatim range, which owns the token it starts.
		if ci < len(p.copy) && p.copy[ci].start <= start {
			o := p.copy[ci]
			if o.start < pos {
				o.start = pos
			}
			p.verbatim(o)
			pos = o.end
			ci++
			continue
		}
		if kind == ast.KindSemicolonToken && p.droppable(start) {
			pos = end
			continue
		}
		// A renamed name replaces the token it starts; the edit may cover more than that token,
		// as a shorthand property or an import specifier keeps its original name.
		for p.ri < len(p.ren) && p.ren[p.ri].Start < start {
			p.ri++
		}
		if p.ri < len(p.ren) && p.ren[p.ri].Start == start {
			edit := p.ren[p.ri]
			p.flush(start)
			p.emit(start, edit.Text)
			pos = edit.End
			p.ri++
			continue
		}
		p.flush(start)
		p.emit(start, p.src[start:end])
		pos = end
	}
	p.flush(len(p.src))
	return nil
}

func (p *printer) verbatim(o opaque) {
	p.flush(o.start)
	p.emit(o.start, p.src[o.start:o.end])
}

// droppable reports a ; token that a closing brace ends anyway.
// Tokens are scanned in order, so the cursor only moves forward.
func (p *printer) droppable(at int) bool {
	for p.di < len(p.drop) && p.drop[p.di] < at {
		p.di++
	}
	return p.di < len(p.drop) && p.drop[p.di] == at
}

// flush writes the semicolons due before next, skipping any the previous token already supplies.
func (p *printer) flush(next int) {
	for p.ni < len(p.need) && p.need[p.ni] <= next {
		if p.last != ';' && p.last != 0 {
			p.b.WriteByte(';')
			p.col++
			p.last = ';'
		}
		p.ni++
	}
}

func (p *printer) emit(start int, text string) {
	if p.b.Len() > 0 && needSpace(p.last, text) {
		p.b.WriteByte(' ')
		p.col++
	}
	line, col := p.org.at(start)
	p.out = append(p.out, sourcemap.Point{GenLine: p.line, GenCol: p.col, SrcLine: line, SrcCol: col})
	p.b.WriteString(text)
	p.line, p.col = advance(p.line, p.col, text)
	p.last = text[len(text)-1]
}

// printMeta is what the printer has to know about a tree before it walks the tokens:
// where a ; must stand in for a removed line break, where one is redundant,
// and which ranges the scanner cannot tokenize on its own.
type printMeta struct {
	need []int
	drop []int
	copy []opaque
}

// scanPrintMeta collects the three lists in one walk, since each of them looks at every node.
func scanPrintMeta(src string, file *ast.SourceFile) printMeta {
	var meta printMeta
	walk(file.AsNode(), func(n *ast.Node) {
		if needsSemicolon(n.Kind) {
			if end := n.End(); end > 0 && end <= len(src) {
				hasSemi := src[end-1] == ';'
				switch nextSignificant(src, end) {
				case '}':
					// A closing brace terminates the statement, so a written ; before it is redundant.
					if hasSemi {
						meta.drop = append(meta.drop, end-1)
					}
				case 0:
					// The end of the file terminates the statement already.
				default:
					if !hasSemi {
						meta.need = append(meta.need, end)
					}
				}
			}
		}
		switch n.Kind {
		case ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral:
			meta.addOpaque(src, n)
		case ast.KindTemplateExpression:
			template := n.AsTemplateExpression()
			meta.addOpaque(src, template.Head.AsNode())
			if template.TemplateSpans == nil {
				return
			}
			for _, span := range template.TemplateSpans.Nodes {
				if span == nil || span.Kind != ast.KindTemplateSpan {
					continue
				}
				meta.addOpaque(src, span.AsTemplateSpan().Literal.AsNode())
			}
		}
	})
	sort.Ints(meta.need)
	meta.need = dedupe(meta.need)
	sort.Ints(meta.drop)
	meta.drop = dedupe(meta.drop)
	sort.Slice(meta.copy, func(i, j int) bool { return meta.copy[i].start < meta.copy[j].start })
	return meta
}

// addOpaque records the token range of n, which the scanner must copy verbatim.
func (m *printMeta) addOpaque(src string, n *ast.Node) {
	if n == nil {
		return
	}
	start, end := jsedit.TokenStart(src, n), n.End()
	if start < end {
		m.copy = append(m.copy, opaque{start: start, end: end})
	}
}

func dedupe(sorted []int) []int {
	out := sorted[:0]
	for i, v := range sorted {
		if i == 0 || v != sorted[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// needsSemicolon reports statements whose last token is not a brace.
func needsSemicolon(kind ast.Kind) bool {
	switch kind {
	case ast.KindExpressionStatement, ast.KindVariableStatement, ast.KindReturnStatement,
		ast.KindThrowStatement, ast.KindBreakStatement, ast.KindContinueStatement,
		ast.KindDoStatement, ast.KindDebuggerStatement, ast.KindImportDeclaration,
		ast.KindExportDeclaration, ast.KindExportAssignment, ast.KindImportEqualsDeclaration,
		ast.KindPropertyDeclaration:
		return true
	default:
		return false
	}
}

// nextSignificant returns the first byte after pos that is not whitespace or a comment, or 0 at the end.
func nextSignificant(src string, pos int) byte {
	for i := pos; i < len(src); {
		switch src[i] {
		case ' ', '\t', '\r', '\n':
			i++
		case '/':
			if i+1 < len(src) && src[i+1] == '/' {
				nl := strings.IndexByte(src[i:], '\n')
				if nl < 0 {
					return 0
				}
				i += nl
				continue
			}
			if i+1 < len(src) && src[i+1] == '*' {
				closing := strings.Index(src[i+2:], "*/")
				if closing < 0 {
					return 0
				}
				i += 2 + closing + 2
				continue
			}
			return '/'
		default:
			return src[i]
		}
	}
	return 0
}

// needSpace reports whether prev and next would merge into a different token.
func needSpace(prev byte, next string) bool {
	if next == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(next)
	if identByte(prev) && identRune(r) {
		return true
	}
	switch prev {
	case '+':
		return r == '+'
	case '-':
		return r == '-'
	case '/':
		return r == '/' || r == '*'
	case '<':
		// <!-- opens an HTML-like comment in a script, so < and !-- must stay apart.
		return strings.HasPrefix(next, "!--")
	case '?':
		return r == '.'
	case '.':
		return r >= '0' && r <= '9'
	}
	return prev >= '0' && prev <= '9' && r == '.'
}

func identByte(b byte) bool {
	if b >= utf8.RuneSelf {
		return true
	}
	return b == '$' || b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func identRune(r rune) bool {
	return r == '$' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || r >= utf8.RuneSelf
}

// advance tracks the generated line and UTF-16 column through text.
func advance(line, col int, text string) (int, int) {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		i += size
		if r == '\n' {
			line++
			col = 0
			continue
		}
		if r == '\r' {
			if i < len(text) && text[i] == '\n' {
				i++
			}
			line++
			col = 0
			continue
		}
		col += utf16.RuneLen(r)
	}
	return line, col
}

type lineIndex struct {
	src    string
	starts []int
}

func newLineIndex(src string) lineIndex {
	starts := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return lineIndex{src: src, starts: starts}
}

func (l lineIndex) position(pos int) (int, int) {
	if pos < 0 {
		pos = 0
	}
	if pos > len(l.src) {
		pos = len(l.src)
	}
	i := sort.Search(len(l.starts), func(i int) bool { return l.starts[i] > pos })
	line := i - 1
	col := 0
	for _, r := range l.src[l.starts[line]:pos] {
		col += utf16.RuneLen(r)
	}
	return line, col
}
