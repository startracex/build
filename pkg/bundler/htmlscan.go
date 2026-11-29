package bundler

import (
	"strings"

	"golang.org/x/net/html"
)

// htmlScanner walks a page with x/net/html's tokenizer and reports the start tags the build may rewrite.
// Each tag comes with the byte range it occupies. The tokenizer owns the state machine: comments,
// doctypes, bogus comments, raw text bodies, and character references.
// That state machine is what a hand-written scan gets wrong. The tokenizer does not report offsets,
// but Raw is the exact source slice for each token. The tokens tile the input,
// so adding up their lengths recovers the offsets.
type htmlScanner struct {
	z      *html.Tokenizer
	offset int
	// headEnd is where </head> starts, or 0 when the page has no explicit head close tag.
	headEnd int
}

// newHTMLScanner starts a scan over one page source.
func newHTMLScanner(src string) *htmlScanner {
	return &htmlScanner{z: html.NewTokenizer(strings.NewReader(src))}
}

// htmlTag is one start tag with the byte ranges of its attributes.
type htmlTag struct {
	name  string
	attrs []htmlAttr
	// text is the raw body of a script, style, textarea, or title element.
	text  string
	start int // offset of '<'
	end   int // offset just past '>'
	body  htmlRange
}

// htmlAttr is one attribute; start and end bound its value with the quotes excluded.
type htmlAttr struct {
	name     string
	value    string
	start    int
	end      int
	hasValue bool
}

// rawTextElements hold text up to their own end tag, so a '<' inside them does not start a tag.
var rawTextElements = map[string]bool{
	"script": true, "style": true, "textarea": true, "title": true,
}

// next returns the next start tag, skipping text, comments, declarations, and end tags.
// It remembers where </head> starts, which is where a stylesheet link the build adds belongs.
func (s *htmlScanner) next() (htmlTag, bool) {
	for {
		tokenType := s.z.Next()
		raw := s.z.Raw()
		start := s.offset
		s.offset += len(raw)
		if tokenType == html.ErrorToken {
			return htmlTag{}, false
		}
		if tokenType == html.EndTagToken {
			if s.headEnd == 0 && isEndTag(raw, "head") {
				s.headEnd = start
			}
			continue
		}
		if tokenType != html.StartTagToken && tokenType != html.SelfClosingTagToken {
			continue
		}
		tag := parseTag(raw, start)
		if !rawTextElements[tag.name] {
			return tag, true
		}
		// A raw text element reports its body as the next token; an empty one reports its end tag, which the scan ignores.
		body := s.z.Next()
		raw = s.z.Raw()
		if body == html.TextToken {
			tag.body = htmlRange{start: s.offset, end: s.offset + len(raw)}
			tag.text = string(raw)
		}
		s.offset += len(raw)
		return tag, true
	}
}

// parseTag reads one start tag out of its raw source text,
// which the tokenizer guarantees starts at '<' and ends at '>'.
// Attribute values are unescaped so they can be resolved as file names,
// while the recorded range still points at the bytes as written.
func parseTag(raw []byte, start int) htmlTag {
	tag := htmlTag{start: start, end: start + len(raw)}
	i := 1
	for i < len(raw) && isTagNameByte(raw[i]) {
		i++
	}
	tag.name = strings.ToLower(string(raw[1:i]))
	for i < len(raw) {
		for i < len(raw) && isSpaceByte(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] == '>' {
			break
		}
		if raw[i] == '/' {
			i++
			continue
		}
		nameStart := i
		for i < len(raw) && !isSpaceByte(raw[i]) && raw[i] != '=' && raw[i] != '>' && raw[i] != '/' {
			i++
		}
		if i == nameStart {
			// A stray byte; skip it so the scan cannot stall.
			i++
			continue
		}
		attr := htmlAttr{name: strings.ToLower(string(raw[nameStart:i])), start: -1, end: -1}
		j := i
		for j < len(raw) && isSpaceByte(raw[j]) {
			j++
		}
		if j < len(raw) && raw[j] == '=' {
			j++
			for j < len(raw) && isSpaceByte(raw[j]) {
				j++
			}
			attr.hasValue = true
			if j < len(raw) && (raw[j] == '"' || raw[j] == '\'') {
				quote := raw[j]
				j++
				valueStart := j
				for j < len(raw) && raw[j] != quote {
					j++
				}
				attr.value, attr.start, attr.end = html.UnescapeString(string(raw[valueStart:j])), start+valueStart, start+j
				if j < len(raw) {
					j++
				}
			} else {
				valueStart := j
				for j < len(raw) && !isSpaceByte(raw[j]) && raw[j] != '>' {
					j++
				}
				attr.value, attr.start, attr.end = html.UnescapeString(string(raw[valueStart:j])), start+valueStart, start+j
			}
			i = j
		}
		tag.attrs = append(tag.attrs, attr)
	}
	return tag
}

// attr returns the named attribute; names are matched lowercased.
func (t htmlTag) attr(name string) (htmlAttr, bool) {
	for _, attr := range t.attrs {
		if attr.name == name {
			return attr, true
		}
	}
	return htmlAttr{}, false
}

// attrValue returns an attribute value, or "" when the attribute is absent or bare.
func (t htmlTag) attrValue(name string) string {
	attr, _ := t.attr(name)
	return attr.value
}

func isTagNameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == ':'
}

// isEndTag reports whether an end tag token names the given element, ignoring case and whitespace.
// The slash of "</name>" sits where a start tag would put its name, so it is skipped too.
func isEndTag(raw []byte, name string) bool {
	i := 1
	for i < len(raw) && (isSpaceByte(raw[i]) || raw[i] == '/') {
		i++
	}
	j := i
	for j < len(raw) && isTagNameByte(raw[j]) {
		j++
	}
	return strings.EqualFold(string(raw[i:j]), name)
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}
