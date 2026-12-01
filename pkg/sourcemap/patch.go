package sourcemap

import (
	"encoding/json/v2"
	"strings"
)

// mappingsSpan returns the byte range of the top-level "mappings" string content, without quotes.
// ok is false on unexpected JSON structure or escaped values requiring prior caller decoding.
func mappingsSpan(text string) (start, end int, ok bool) {
	depth := 0
	for i := 0; i < len(text); {
		switch text[i] {
		case '{', '[':
			depth++
			i++
		case '}', ']':
			depth--
			i++
		case '"':
			strStart, strEnd, next, escaped := scanJSONString(text, i)
			if !escaped && depth == 1 && text[strStart:strEnd] == "mappings" {
				value := skipSpace(text, next)
				if value < len(text) && text[value] == ':' {
					value = skipSpace(text, value+1)
					if value >= len(text) || text[value] != '"' {
						return 0, 0, false
					}
					vs, ve, _, valueEscaped := scanJSONString(text, value)
					if valueEscaped {
						return 0, 0, false
					}
					return vs, ve, true
				}
			}
			i = next
		default:
			i++
		}
	}
	return 0, 0, false
}

// scanJSONString scans the JSON string starting at text[i] (a quote) and returns the content range,
// the index after the closing quote, and whether any escape sequence was present.
func scanJSONString(text string, i int) (start, end, next int, escaped bool) {
	start = i + 1
	for j := start; j < len(text); {
		switch text[j] {
		case '\\':
			escaped = true
			j += 2
		case '"':
			return start, j, j + 1, escaped
		default:
			j++
		}
	}
	return 0, 0, len(text), true
}

func skipSpace(text string, i int) int {
	for i < len(text) {
		switch text[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// transformMappings replaces the mappings value with fn's result while leaving every other byte of the document intact.
// ok is false when the text cannot be patched directly, so the caller can fall back.
func transformMappings(m *Map, fn func(string) string) (*Map, bool) {
	if m.fields == nil && !m.split {
		return nil, false
	}
	current := m.mappingsText()
	next := fn(current)
	if next == current {
		return m, true
	}
	// Mappings are base64 plus ';' and ','; anything else needs the JSON encoder.
	if m.fields == nil && strings.ContainsAny(next, "\"\\\n\r") {
		return nil, false
	}
	return m.withMappings(next), true
}

// transformOrRewrite applies a mappings transform,
// falling back to decoding and re-encoding the whole map for input text the fast path cannot splice.
func transformOrRewrite(m *Map, fn func(string) string) *Map {
	if out, ok := transformMappings(m, fn); ok {
		return out
	}
	var raw map[string]any
	if json.Unmarshal([]byte(m.JSON()), &raw) != nil {
		return m
	}
	mappings, ok := raw["mappings"].(string)
	if !ok {
		// An index map (sections) carries no top-level mappings, and the spec allows one or the other,
		// never both: writing a mappings key here would leave the sections unread by every consumer.
		// Such a map is passed through as written rather than shifted.
		return m
	}
	raw["mappings"] = fn(mappings)
	buf, err := marshalMap(raw)
	if err != nil {
		return m
	}
	return newMap(string(buf))
}
