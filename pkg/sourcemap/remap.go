package sourcemap

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/startracex/build/pkg/jsedit"
)

// RemapEdits rewrites generated positions in m after edits to genSource, the file the map describes.
// Points in a deleted range are dropped, points in a replaced range move to the replacement, and later points shift by the net byte delta.
func RemapEdits(m *Map, genSource string, edits []jsedit.Edit) *Map {
	if m.IsZero() || len(edits) == 0 {
		return m
	}
	sorted := make([]jsedit.Edit, len(edits))
	copy(sorted, edits)
	slices.SortFunc(sorted, func(a, b jsedit.Edit) int {
		if a.Start != b.Start {
			return cmp.Compare(a.Start, b.Start)
		}
		return cmp.Compare(a.End, b.End)
	})
	if !validEdits(genSource, sorted) {
		return m
	}
	// The edited text is never materialized: line starts and UTF-16 columns are derived from the gaps and the replacement strings, which avoids copying a whole file per pass.
	newStarts, pieces, ascii := newLineStarts(genSource, sorted)
	return transformOrRewrite(m, func(mappings string) string {
		return remapMappings(mappings, genSource, newStarts, pieces, ascii, sorted)
	})
}

// validEdits reports whether edits are ordered, non-overlapping, and inside src.
func validEdits(src string, edits []jsedit.Edit) bool {
	last := 0
	for _, e := range edits {
		if e.Start < last || e.End < e.Start || e.End > len(src) {
			return false
		}
		last = e.End
	}
	return true
}

// piece is a run of the edited text: text sits at byte offset at in the result.
type piece struct {
	at   int
	text string
}

// newLineStarts returns each line start offset of the edited text, its constituent pieces, and an ASCII flag.
// It scans edit gaps and replacement strings without constructing full text.
// Pieces are collected only when needed, avoiding allocations for the common ASCII case.
func newLineStarts(src string, edits []jsedit.Edit) (starts []int, pieces []piece, ascii bool) {
	starts = make([]int, 1, strings.Count(src, "\n")+1)
	ascii = true
	delta := 0
	prev := 0
	for _, e := range edits {
		starts, ascii = appendNewlines(starts, src[prev:e.Start], prev+delta, ascii)
		starts, ascii = appendNewlines(starts, e.Text, e.Start+delta, ascii)
		delta += len(e.Text) - (e.End - e.Start)
		prev = e.End
	}
	starts, ascii = appendNewlines(starts, src[prev:], prev+delta, ascii)
	if ascii {
		return starts, nil, true
	}
	pieces = make([]piece, 0, len(edits)*2+1)
	add := func(text string, at int) {
		if text != "" {
			pieces = append(pieces, piece{at: at, text: text})
		}
	}
	delta, prev = 0, 0
	for _, e := range edits {
		add(src[prev:e.Start], prev+delta)
		add(e.Text, e.Start+delta)
		delta += len(e.Text) - (e.End - e.Start)
		prev = e.End
	}
	add(src[prev:], prev+delta)
	return starts, pieces, false
}

// appendNewlines appends the offset after every newline in chunk, whose first byte sits at base, and reports whether chunk stays ASCII.
func appendNewlines(starts []int, chunk string, base int, ascii bool) ([]int, bool) {
	for i := 0; i < len(chunk); i++ {
		switch c := chunk[i]; {
		case c == '\n':
			starts = append(starts, base+i+1)
		case c >= utf8.RuneSelf:
			ascii = false
		}
	}
	return starts, ascii
}

// remapMappings decodes, maps, and re-encodes every segment in one pass. Edits are applied to non-decreasing generated offsets, so the edit cursor only moves forward.
func remapMappings(mappings, genSource string, newStarts []int, pieces []piece, ascii bool, edits []jsedit.Edit) string {
	buf := make([]byte, 0, len(mappings))
	cursor := editCursor{edits: edits, dropOff: -1}
	old := newLineCursor(genSource)
	cols := utf16Cursor{pieces: pieces}
	genLine, genCol := 0, 0
	srcIdx, srcLine, srcCol := 0, 0, 0
	outLine, lastGenCol := 0, 0
	lastSrc, lastLine, lastCol := 0, 0, 0
	first := true
	keptLine, keptCol := -1, -1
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
		hasSource := n >= 4
		if hasSource {
			srcIdx += vals[1]
			srcLine += vals[2]
			srcCol += vals[3]
		}
		off := old.offset(genLine, genCol)
		if off < 0 {
			continue
		}
		newOff, drop := cursor.mapOffset(genSource, off)
		if drop {
			continue
		}
		line := lineFromStarts(newStarts, newOff)
		// Mappings carry UTF-16 code unit columns, so a byte column is only right for ASCII text.
		col := newOff - newStarts[line]
		if !ascii {
			col = cols.column(newOff)
		}
		// Clamping a replaced region can put several points on one position; keeping the first preserves sorted mappings.
		if line == keptLine && col == keptCol {
			continue
		}
		keptLine, keptCol = line, col
		for outLine < line {
			buf = append(buf, ';')
			outLine++
			first = true
			lastGenCol = 0
		}
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = appendVLQ(buf, col-lastGenCol)
		lastGenCol = col
		if !hasSource {
			continue
		}
		buf = appendVLQ(buf, srcIdx-lastSrc)
		buf = appendVLQ(buf, srcLine-lastLine)
		buf = appendVLQ(buf, srcCol-lastCol)
		lastSrc, lastLine, lastCol = srcIdx, srcLine, srcCol
	}
	return string(buf)
}

// editCursor maps non-decreasing offsets through a sorted, non-overlapping edit list in one pass.
type editCursor struct {
	edits []jsedit.Edit
	delta int
	i     int
	// dropOff remembers an offset already reported as removed, so duplicates match.
	dropOff int
}

func (c *editCursor) mapOffset(src string, off int) (newOff int, drop bool) {
	if off == c.dropOff {
		return 0, true
	}
	for c.i < len(c.edits) {
		e := c.edits[c.i]
		if off < e.End {
			break
		}
		c.delta += len(e.Text) - (e.End - e.Start)
		c.i++
		if off == e.End && deletedTrailer(src, e) {
			// Such a point would land at the previous line's end and claim removed code.
			c.dropOff = off
			return 0, true
		}
	}
	if c.i < len(c.edits) && off >= c.edits[c.i].Start {
		// A deleted range has no code to point at; a replaced range keeps its mapping at the edit's position.
		if c.edits[c.i].Text == "" {
			return 0, true
		}
		return c.edits[c.i].Start + c.delta, false
	}
	return off + c.delta, false
}

// deletedTrailer reports whether e removes a whole statement, so a mapping at e.End belongs to the removed code.
func deletedTrailer(src string, e jsedit.Edit) bool {
	if e.Text != "" || e.End <= e.Start || e.End > len(src) {
		return false
	}
	switch src[e.End-1] {
	case ';', '}':
	default:
		return false
	}
	for i := e.End; i < len(src); i++ {
		switch src[i] {
		case ' ', '\t', '\r':
			continue
		case '\n':
			return true
		default:
			return false
		}
	}
	return true
}

// OffsetLines shifts every generated line in a source map by n (e.g. wrap preamble).
func OffsetLines(m *Map, n int) *Map {
	if m.IsZero() || n <= 0 {
		return m
	}
	prefix := strings.Repeat(";", n)
	return transformOrRewrite(m, func(mappings string) string {
		return prefix + mappings
	})
}

// DropLeadingLines removes the first n generated lines from a source map.
func DropLeadingLines(m *Map, n int) *Map {
	if m.IsZero() || n <= 0 {
		return m
	}
	return transformOrRewrite(m, func(mappings string) string {
		return dropLeadingMappings(mappings, n)
	})
}

// dropLeadingMappings re-encodes mappings without their first drop lines. The decoder state still advances through dropped lines because later deltas are relative to them.
func dropLeadingMappings(mappings string, drop int) string {
	buf := make([]byte, 0, len(mappings))
	genLine, genCol := 0, 0
	srcIdx, srcLine, srcCol := 0, 0, 0
	outLine, lastGenCol := 0, 0
	lastSrc, lastLine, lastCol := 0, 0, 0
	first := true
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
		hasSource := n >= 4
		if hasSource {
			srcIdx += vals[1]
			srcLine += vals[2]
			srcCol += vals[3]
		}
		if genLine < drop {
			continue
		}
		line := genLine - drop
		for outLine < line {
			buf = append(buf, ';')
			outLine++
			first = true
			lastGenCol = 0
		}
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = appendVLQ(buf, genCol-lastGenCol)
		lastGenCol = genCol
		if !hasSource {
			continue
		}
		buf = appendVLQ(buf, srcIdx-lastSrc)
		buf = appendVLQ(buf, srcLine-lastLine)
		buf = appendVLQ(buf, srcCol-lastCol)
		lastSrc, lastLine, lastCol = srcIdx, srcLine, srcCol
	}
	return string(buf)
}

// OffsetColumns shifts every generated column in m by n (wrap indent).
func OffsetColumns(m *Map, n int) *Map {
	if m.IsZero() || n == 0 {
		return m
	}
	if n > 0 {
		return transformOrRewrite(m, func(mappings string) string {
			return shiftColumns(mappings, n)
		})
	}
	return transformOrRewrite(m, func(mappings string) string {
		points := decodeAllPoints(mappings)
		for i := range points {
			points[i].genCol += n
			if points[i].genCol < 0 {
				points[i].genCol = 0
			}
		}
		return encodeMappingsCol(points)
	})
}

// shiftColumns adds n to every generated column. Only the first segment of each line is rewritten, because the rest encode deltas from it.
func shiftColumns(mappings string, n int) string {
	buf := make([]byte, 0, len(mappings)+8)
	lineStart := true
	for i := 0; i < len(mappings); {
		switch mappings[i] {
		case ';':
			buf = append(buf, ';')
			i++
			lineStart = true
			continue
		case ',':
			buf = append(buf, ',')
			i++
			continue
		}
		end := i
		for end < len(mappings) && mappings[end] != ',' && mappings[end] != ';' {
			end++
		}
		if !lineStart {
			buf = append(buf, mappings[i:end]...)
			i = end
			continue
		}
		lineStart = false
		value, after, ok := decodeVLQ(mappings, i)
		if !ok || after > end {
			// Malformed segment: copy it unchanged rather than corrupting the map.
			buf = append(buf, mappings[i:end]...)
			i = end
			continue
		}
		buf = appendVLQ(buf, value+n)
		buf = append(buf, mappings[after:end]...)
		i = end
	}
	return string(buf)
}

// lineCursor resolves a (line, UTF-16 column) pair to a byte offset by walking the text forward.
// Mappings are visited in increasing position order, so each byte is scanned once.
type lineCursor struct {
	src       string
	line      int
	lineStart int
	lineEnd   int
	col       int // UTF-16 column reached so far on this line
	byteCol   int // byte offset within the line that col refers to
	done      bool
}

// newLineCursor starts a cursor at the first line of src.
func newLineCursor(src string) lineCursor {
	return lineCursor{src: src, lineEnd: lineEndOf(src, 0)}
}

// offset returns the byte offset of line:col, or -1 when the source has no such line.
// col is a UTF-16 code unit column, as source maps use, so text before it may take more bytes.
func (c *lineCursor) offset(line, col int) int {
	if line < c.line {
		// A malformed map can step back; restart rather than report a wrong position.
		c.line, c.lineStart, c.done, c.col, c.byteCol = 0, 0, false, 0, 0
		c.lineEnd = lineEndOf(c.src, 0)
	}
	for c.line < line {
		if c.done {
			return -1
		}
		nl := strings.IndexByte(c.src[c.lineStart:], '\n')
		if nl < 0 {
			c.done = true
			return -1
		}
		c.lineStart += nl + 1
		c.line++
		c.lineEnd = lineEndOf(c.src, c.lineStart)
		c.col, c.byteCol = 0, 0
	}
	if col < c.col {
		c.col, c.byteCol = 0, 0
	}
	for c.col < col && c.lineStart+c.byteCol < c.lineEnd {
		b := c.src[c.lineStart+c.byteCol]
		if b < utf8.RuneSelf {
			c.col++
			c.byteCol++
			continue
		}
		r, size := utf8.DecodeRuneInString(c.src[c.lineStart+c.byteCol:])
		width := utf16.RuneLen(r)
		if c.col+width > col {
			// The column falls inside a surrogate pair; the nearest boundary is the answer.
			break
		}
		c.col += width
		c.byteCol += size
	}
	return c.lineStart + c.byteCol
}

// lineEndOf returns the offset of the newline ending the line at start, or len(src).
func lineEndOf(src string, start int) int {
	if nl := strings.IndexByte(src[start:], '\n'); nl >= 0 {
		return start + nl
	}
	return len(src)
}

// utf16Cursor converts a byte offset in the edited text to a UTF-16 column by walking the pieces
// that text is made of. Offsets arrive in increasing order, so each byte is scanned once.
type utf16Cursor struct {
	pieces []piece
	i      int
	pos    int // bytes of pieces[i] already counted
	at     int // last offset asked for
	col    int
}

func (c *utf16Cursor) column(off int) int {
	if off < c.at {
		// A malformed map can step back; restart rather than report a wrong column.
		c.i, c.pos, c.col = 0, 0, 0
	}
	c.at = off
	for c.i < len(c.pieces) {
		p := c.pieces[c.i]
		end := p.at + len(p.text)
		if off > end || (off == end && c.pos < len(p.text)) {
			c.col = addUnits(c.col, p.text[c.pos:])
			c.i++
			c.pos = 0
			continue
		}
		if off < p.at {
			return c.col
		}
		c.col = addUnits(c.col, p.text[c.pos:off-p.at])
		c.pos = off - p.at
		return c.col
	}
	return c.col
}

// addUnits adds the UTF-16 width of text to col, restarting the column at every newline.
func addUnits(col int, text string) int {
	for i := 0; i < len(text); {
		b := text[i]
		if b < utf8.RuneSelf {
			if b == '\n' {
				col = 0
			} else {
				col++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		col += utf16.RuneLen(r)
		i += size
	}
	return col
}

// lineFromStarts returns the index of the last line start at or before off.
func lineFromStarts(starts []int, off int) int {
	if off < 0 || len(starts) == 0 {
		return 0
	}
	lo, hi := 0, len(starts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if starts[mid] <= off {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}
