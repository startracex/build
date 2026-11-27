package sourcemap

import (
	"cmp"
	"encoding/json/v2"
	"slices"
	"strings"
)

const base64Chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

// vlqIndex maps an ASCII base64 digit to its 6-bit value; -1 marks a byte that is not a digit.
var vlqIndex = func() [128]int8 {
	var table [128]int8
	for i := range table {
		table[i] = -1
	}
	for i := range len(base64Chars) {
		table[base64Chars[i]] = int8(i)
	}
	return table
}()

// decodeVLQ decodes one base64 VLQ value starting at i and returns the index of the first byte that is not part of it.
// A separator byte is left in place; ok is false when no digit was found.
func decodeVLQ(s string, i int) (value, next int, ok bool) {
	shift := 0
	for i < len(s) {
		c := s[i]
		if c >= 128 || vlqIndex[c] < 0 {
			break
		}
		digit := vlqIndex[c]
		i++
		value |= int(digit&31) << shift
		shift += 5
		ok = true
		if digit&32 == 0 {
			break
		}
	}
	// The low bit holds the sign: an odd value is negative.
	if value&1 != 0 {
		return -(value >> 1), i, ok
	}
	return value >> 1, i, ok
}

// appendVLQ appends the base64 VLQ encoding of n to dst.
func appendVLQ(dst []byte, n int) []byte {
	value := n
	if value < 0 {
		value = (-value << 1) | 1
	} else {
		value <<= 1
	}
	for {
		digit := byte(value & 31)
		value >>= 5
		if value > 0 {
			digit |= 32
		}
		dst = append(dst, base64Chars[digit])
		if value == 0 {
			return dst
		}
	}
}

// vlq returns the base64 VLQ encoding of n.
func vlq(n int) string {
	return string(appendVLQ(nil, n))
}

// scanSegment decodes one mapping segment at i: up to five VLQ values, leaving i at the following separator.
// n reports how many values were decoded.
func scanSegment(s string, i int) (vals [5]int, n, next int) {
	for n < 5 && i < len(s) {
		value, after, ok := decodeVLQ(s, i)
		if !ok {
			// Malformed bytes end this segment; skip to the next separator so scanning advances.
			for i < len(s) && s[i] != ',' && s[i] != ';' {
				i++
			}
			return vals, n, i
		}
		vals[n] = value
		n++
		i = after
		if i >= len(s) || s[i] == ',' || s[i] == ';' {
			break
		}
	}
	for i < len(s) && s[i] != ',' && s[i] != ';' {
		i++
	}
	return vals, n, i
}

type seg struct {
	genCol, srcIdx, srcLine, srcCol int
}

type mapPoint struct {
	genLine int
	source  int
	srcLine int
}

type mapPointCol struct {
	genLine, genCol, source, srcLine, srcCol int
}

// encodeMappings encodes line-level points, which always start at column 0 of their line.
func encodeMappings(points []mapPoint) string {
	buf := make([]byte, 0, len(points)*5)
	lastSrc, lastLine, lastCol := 0, 0, 0
	line := 0
	first := true
	for _, p := range points {
		for line < p.genLine {
			buf = append(buf, ';')
			line++
			first = true
		}
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = appendVLQ(buf, 0)
		buf = appendVLQ(buf, p.source-lastSrc)
		buf = appendVLQ(buf, p.srcLine-lastLine)
		buf = appendVLQ(buf, 0-lastCol)
		lastSrc, lastLine, lastCol = p.source, p.srcLine, 0
	}
	return string(buf)
}

// encodeMappingsCol encodes segment points. A point with a negative source index is emitted as a
// one-field segment, which marks generated code with no original position.
func encodeMappingsCol(points []mapPointCol) string {
	buf := make([]byte, 0, len(points)*6)
	line := 0
	first := true
	lastGenCol, lastSrc, lastLine, lastCol := 0, 0, 0, 0
	for _, p := range points {
		for line < p.genLine {
			buf = append(buf, ';')
			line++
			first = true
			lastGenCol = 0
		}
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = appendVLQ(buf, p.genCol-lastGenCol)
		lastGenCol = p.genCol
		if p.source < 0 {
			continue
		}
		buf = appendVLQ(buf, p.source-lastSrc)
		buf = appendVLQ(buf, p.srcLine-lastLine)
		buf = appendVLQ(buf, p.srcCol-lastCol)
		lastSrc, lastLine, lastCol = p.source, p.srcLine, p.srcCol
	}
	return string(buf)
}

// decodeAllPoints decodes every mapping segment, keeping unmapped segments with source -1.
func decodeAllPoints(mappings string) []mapPointCol {
	// A line holds at most one segment per comma plus one, so commas plus lines bounds the
	// count and keeps the slice from growing, which is most of this function's cost.
	points := make([]mapPointCol, 0, strings.Count(mappings, ",")+strings.Count(mappings, ";")+1)
	genLine, genCol := 0, 0
	srcIdx, srcLine, srcCol := 0, 0, 0
	for i := 0; i < len(mappings); {
		switch mappings[i] {
		case ';':
			genLine++
			genCol = 0
			i++
			continue
		case ',':
			i++
			continue
		}
		vals, n, next := scanSegment(mappings, i)
		i = next
		if n == 0 {
			continue
		}
		genCol += vals[0]
		p := mapPointCol{genLine: genLine, genCol: genCol, source: -1}
		if n >= 4 {
			srcIdx += vals[1]
			srcLine += vals[2]
			srcCol += vals[3]
			p.source, p.srcLine, p.srcCol = srcIdx, srcLine, srcCol
		}
		points = append(points, p)
	}
	return points
}

// hasSegments reports whether any generated line of the map has segments.
func hasSegments(m *decodedMap) bool {
	for _, segs := range m.segs {
		if len(segs) > 0 {
			return true
		}
	}
	return false
}

type decodedMap struct {
	// segs holds the segments of each generated line in column order.
	segs       [][]seg
	content    []string
	sources    []string
	file       string
	sourceRoot string
}

func decodeMap(mapJSON, fallbackContent string) *decodedMap {
	var raw struct {
		File           string    `json:"file"`
		SourceRoot     string    `json:"sourceRoot"`
		Sources        []string  `json:"sources"`
		SourcesContent []*string `json:"sourcesContent"`
		Mappings       string    `json:"mappings"`
	}
	if json.Unmarshal([]byte(mapJSON), &raw) != nil {
		return nil
	}
	d := &decodedMap{
		sources:    raw.Sources,
		file:       raw.File,
		sourceRoot: raw.SourceRoot,
		segs:       make([][]seg, strings.Count(raw.Mappings, ";")+1),
	}
	d.content = make([]string, len(raw.Sources))
	for i := range raw.Sources {
		// A null or missing entry means the map carries no text for this source.
		if i < len(raw.SourcesContent) && raw.SourcesContent[i] != nil {
			d.content[i] = *raw.SourcesContent[i]
			continue
		}
		d.content[i] = fallbackContent
	}
	genLine, genCol := 0, 0
	srcIdx, srcLine, srcCol := 0, 0, 0
	outOfOrder := make([]bool, len(d.segs))
	for i := 0; i < len(raw.Mappings); {
		switch raw.Mappings[i] {
		case ';':
			genLine++
			genCol = 0
			i++
			continue
		case ',':
			i++
			continue
		}
		vals, n, next := scanSegment(raw.Mappings, i)
		i = next
		if n == 0 {
			continue
		}
		genCol += vals[0]
		s := seg{genCol: genCol, srcIdx: -1}
		if n >= 4 {
			srcIdx += vals[1]
			srcLine += vals[2]
			srcCol += vals[3]
			s.srcIdx, s.srcLine, s.srcCol = srcIdx, srcLine, srcCol
		}
		if prev := d.segs[genLine]; len(prev) > 0 && prev[len(prev)-1].genCol > s.genCol {
			outOfOrder[genLine] = true
		}
		d.segs[genLine] = append(d.segs[genLine], s)
	}
	for line := range outOfOrder {
		if outOfOrder[line] {
			slices.SortFunc(d.segs[line], func(a, b seg) int { return cmp.Compare(a.genCol, b.genCol) })
		}
	}
	return d
}
