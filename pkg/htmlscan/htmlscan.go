package htmlscan

import (
	"strings"

	"golang.org/x/net/html"
)

// Scanner walks a page with x/net/html's tokenizer and reports the start tags the caller may rewrite.
// Each tag comes with the byte range it occupies. The tokenizer owns the state machine: comments,
// doctypes, bogus comments, raw text bodies, and character references.
// That state machine is what a hand-written scan gets wrong. The tokenizer does not report offsets,
// but Raw is the exact source slice for each token. The tokens tile the input,
// so adding up their lengths recovers the offsets.
type Scanner struct {
	z      *html.Tokenizer
	offset int
	// HeadEnd is where </head> starts, or 0 when the page has no explicit head close tag.
	HeadEnd int
}

// New starts a scan over one page source.
func New(src string) *Scanner {
	return &Scanner{z: html.NewTokenizer(strings.NewReader(src))}
}

// Tag is one start tag with the byte ranges of its attributes.
type Tag struct {
	Name string
	// Attrs holds the attributes in source order.
	Attrs []Attr
	// Text is the raw body of a script, style, textarea, or title element.
	Text   string
	Start  int // offset of '<'
	End    int // offset just past '>'
	Body   Range
}

// Attr is one attribute; Start and End bound its value with the quotes excluded.
type Attr struct {
	Name     string
	Value    string
	Start    int
	End      int
	HasValue bool
}

// Range is a byte range in the page source.
type Range struct {
	Start int
	End   int
}

// rawTextElements hold text up to their own end tag, so a '<' inside them does not start a tag.
var rawTextElements = map[string]bool{
	"script": true, "style": true, "textarea": true, "title": true,
}

// Next returns the next start tag, skipping text, comments, declarations, and end tags.
// It remembers where </head> starts, which is where a stylesheet link the caller adds belongs.
func (s *Scanner) Next() (Tag, bool) {
	for {
		tokenType := s.z.Next()
		raw := s.z.Raw()
		start := s.offset
		s.offset += len(raw)
		if tokenType == html.ErrorToken {
			return Tag{}, false
		}
		if tokenType == html.EndTagToken {
			if s.HeadEnd == 0 && isEndTag(raw, "head") {
				s.HeadEnd = start
			}
			continue
		}
		if tokenType != html.StartTagToken && tokenType != html.SelfClosingTagToken {
			continue
		}
		tag := parseTag(raw, start)
		if !rawTextElements[tag.Name] {
			return tag, true
		}
		// A raw text element reports its body as the next token; an empty one reports its end tag, which the scan ignores.
		body := s.z.Next()
		raw = s.z.Raw()
		if body == html.TextToken {
			tag.Body = Range{Start: s.offset, End: s.offset + len(raw)}
			tag.Text = string(raw)
		}
		s.offset += len(raw)
		return tag, true
	}
}

// parseTag reads one start tag out of its raw source text,
// which the tokenizer guarantees starts at '<' and ends at '>'.
// Attribute values are unescaped so they can be resolved as file names,
// while the recorded range still points at the bytes as written.
func parseTag(raw []byte, start int) Tag {
	tag := Tag{Start: start, End: start + len(raw)}
	i := 1
	for i < len(raw) && isTagNameByte(raw[i]) {
		i++
	}
	tag.Name = strings.ToLower(string(raw[1:i]))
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
		attr := Attr{Name: strings.ToLower(string(raw[nameStart:i])), Start: -1, End: -1}
		j := i
		for j < len(raw) && isSpaceByte(raw[j]) {
			j++
		}
		if j < len(raw) && raw[j] == '=' {
			j++
			for j < len(raw) && isSpaceByte(raw[j]) {
				j++
			}
			attr.HasValue = true
			if j < len(raw) && (raw[j] == '"' || raw[j] == '\'') {
				quote := raw[j]
				j++
				valueStart := j
				for j < len(raw) && raw[j] != quote {
					j++
				}
				attr.Value, attr.Start, attr.End = html.UnescapeString(string(raw[valueStart:j])), start+valueStart, start+j
				if j < len(raw) {
					j++
				}
			} else {
				valueStart := j
				for j < len(raw) && !isSpaceByte(raw[j]) && raw[j] != '>' {
					j++
				}
				attr.Value, attr.Start, attr.End = html.UnescapeString(string(raw[valueStart:j])), start+valueStart, start+j
			}
			i = j
		}
		tag.Attrs = append(tag.Attrs, attr)
	}
	return tag
}

// Attr returns the named attribute; names are matched lowercased.
func (t Tag) Attr(name string) (Attr, bool) {
	for _, attr := range t.Attrs {
		if attr.Name == name {
			return attr, true
		}
	}
	return Attr{}, false
}

// AttrValue returns an attribute value, or "" when the attribute is absent or bare.
func (t Tag) AttrValue(name string) string {
	attr, _ := t.Attr(name)
	return attr.Value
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
