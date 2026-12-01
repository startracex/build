package sourcemap

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"strings"
)

// Map is a source map stored as JSON text with lazy decoding.
// It is split into pre-mappings text, mappings, and post-mappings text.
// Transforms only replace mappings, avoiding copying/re-encoding the usually large sourcesContent.
// text holds the full document for rare maps where mappings cannot be isolated.
// When fields other than mappings are edited, the decoded top object is cached,
// so chained edits decode/encode only once instead of per edit.
type Map struct {
	text     string
	head     string
	mappings string
	tail     string
	split    bool
	fields   map[string]any
	decoded  *decodedMap
	fallback string
}

// ParseMap validates map JSON; an empty string means no map.
func ParseMap(text string) (*Map, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("sourcemap: map JSON must be an object")
	}
	if !jsontext.Value([]byte(trimmed)).IsValid() {
		var raw map[string]any
		if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("sourcemap: invalid map JSON")
	}
	return newMap(text), nil
}

func newMap(text string) *Map {
	if text == "" {
		return nil
	}
	m := &Map{text: text}
	m.splitMappings()
	return m
}

// splitMappings records where the top-level mappings value sits,
// so transforms can splice it instead of re-encoding the document.
func (m *Map) splitMappings() {
	start, end, ok := mappingsSpan(m.text)
	if !ok {
		return
	}
	m.head, m.mappings, m.tail = m.text[:start], m.text[start:end], m.text[end:]
	m.text, m.split = "", true
}

// JSON returns the map as source map JSON, or an empty string when absent.
func (m *Map) JSON() string {
	if m == nil {
		return ""
	}
	if m.fields != nil {
		buf, err := marshalMap(m.fields)
		if err != nil {
			return ""
		}
		return string(buf)
	}
	if !m.split {
		return m.text
	}
	return m.head + m.mappings + m.tail
}

// IsZero reports whether the map is absent.
func (m *Map) IsZero() bool {
	return m == nil || (m.fields == nil && !m.split && m.text == "")
}

// Clone returns an independent copy with a decoded cache of its own.
// A map memoizes decoded segments on the receiver, so two workers that compose the same map
// would write those fields at once; each worker takes a clone instead.
func (m *Map) Clone() *Map {
	if m.IsZero() {
		return nil
	}
	clone := *m
	if m.fields != nil {
		clone.fields = cloneFields(m.fields)
	}
	clone.decoded, clone.fallback = nil, ""
	return &clone
}

// decode returns parsed segments, memoized on the receiver.
// Unlike a transform, it leaves the receiver content unchanged;
// the cache mirrors the text, so shared maps produce identical results, and each module map is decoded once per build.
func (m *Map) decode(fallback string) *decodedMap {
	if m.IsZero() {
		return nil
	}
	if m.decoded == nil || m.fallback != fallback {
		m.decoded = decodeMap(m.JSON(), fallback)
		m.fallback = fallback
	}
	return m.decoded
}

// withFields applies fn to a mutable copy of the top-level object.
// The receiver is never modified, so a map shared by several outputs stays reusable.
func withFields(m *Map, fn func(map[string]any)) *Map {
	fields, ok := m.fieldCopy()
	if !ok {
		return m
	}
	fn(fields)
	return &Map{fields: fields}
}

// fieldCopy returns an independent copy of the top-level object,
// reusing an already decoded one so a chain of edits pays for a single decode.
func (m *Map) fieldCopy() (map[string]any, bool) {
	if m.fields != nil {
		return cloneFields(m.fields), true
	}
	var fields map[string]any
	if json.Unmarshal([]byte(m.JSON()), &fields) != nil {
		return nil, false
	}
	return fields, true
}

func cloneFields(fields map[string]any) map[string]any {
	out := make(map[string]any, len(fields))
	maps.Copy(out, fields)
	return out
}

// mappingsText returns the mappings value, preferring the field view.
func (m *Map) mappingsText() string {
	if m.fields != nil {
		text, _ := m.fields["mappings"].(string)
		return text
	}
	return m.mappings
}

// withMappings returns a copy of the map with a replaced mappings value.
func (m *Map) withMappings(next string) *Map {
	if m.fields != nil {
		fields := cloneFields(m.fields)
		fields["mappings"] = next
		return &Map{fields: fields}
	}
	return &Map{head: m.head, mappings: next, tail: m.tail, split: true}
}
