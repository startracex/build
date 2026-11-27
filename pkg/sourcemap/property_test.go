package sourcemap

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/startracex/build/pkg/jsedit"
)

// TestEncodeDecodeRoundTrip pins the codec on arbitrary point sets: every field, including the one-field segments that mark generated-only code, must survive an encode/decode cycle.
func TestEncodeDecodeRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 22))
	for iter := range 500 {
		var points []mapPointCol
		line, col := 0, 0
		srcLine, srcCol := 0, 0
		for n := 1 + rng.IntN(30); n > 0; n-- {
			if rng.IntN(3) == 0 {
				line += 1 + rng.IntN(3)
				col = 0
			} else {
				col += 1 + rng.IntN(40)
			}
			p := mapPointCol{genLine: line, genCol: col, source: -1}
			if rng.IntN(4) != 0 {
				srcLine += rng.IntN(5) - 2
				srcCol += rng.IntN(20) - 10
				p.source, p.srcLine, p.srcCol = rng.IntN(3), srcLine, srcCol
			}
			points = append(points, p)
		}
		got := decodeAllPoints(encodeMappingsCol(points))
		if len(got) != len(points) {
			t.Fatalf("iter %d: %d points in, %d out\n%+v", iter, len(points), len(got), points)
		}
		for i := range points {
			if got[i] != points[i] {
				t.Fatalf("iter %d point %d = %+v, want %+v\nin: %+v", iter, i, got[i], points[i], points)
			}
		}
	}
}

// naiveOffset maps an offset through edits without any of the streaming shortcuts.
func naiveOffset(src string, edits []jsedit.Edit, off int) (int, bool) {
	delta := 0
	for _, e := range edits {
		if off < e.Start {
			break
		}
		if off < e.End {
			if e.Text == "" {
				return 0, false
			}
			return e.Start + delta, true
		}
		delta += len(e.Text) - (e.End - e.Start)
		if off == e.End && deletedTrailer(src, e) {
			return 0, false
		}
	}
	return off + delta, true
}

// TestRemapEditsMatchesReference checks the streaming remap against a naive reference:
// build the edited text, map every segment's position by hand, and compare the re-encoded result.
// The alphabet mixes ASCII, BMP and astral runes so the UTF-16 column handling is exercised.
func TestRemapEditsMatchesReference(t *testing.T) {
	alphabet := []string{"x", "y", ";", "中", "𝄞"}
	rng := rand.New(rand.NewPCG(7, 8))
	for iter := range 300 {
		lines := 1 + rng.IntN(12)
		var src strings.Builder
		for i := range lines {
			for n := rng.IntN(6); n > 0; n-- {
				src.WriteString(alphabet[rng.IntN(len(alphabet))])
			}
			src.WriteString(";")
			if i < lines-1 {
				src.WriteString("\n")
			}
		}
		text := src.String()

		// Non-overlapping edits at increasing offsets, sometimes inserting a newline.
		// Boundaries sit on rune starts, as every edit producer emits token or statement ranges, never half a rune.
		var bounds []int
		for i := 0; i < len(text); {
			bounds = append(bounds, i)
			_, size := utf8.DecodeRuneInString(text[i:])
			i += size
		}
		bounds = append(bounds, len(text))
		var edits []jsedit.Edit
		k := 0
		for n := rng.IntN(4); n > 0 && k < len(bounds)-1; n-- {
			k += rng.IntN(3)
			if k >= len(bounds)-1 {
				break
			}
			start := bounds[k]
			endIdx := k
			if rng.IntN(2) == 0 {
				endIdx = min(k+1+rng.IntN(2), len(bounds)-1)
			}
			insert := []string{"", "y", "y;", "\n", "z\nw", "中", "𝄞;"}[rng.IntN(7)]
			edits = append(edits, jsedit.Edit{Start: start, End: bounds[endIdx], Text: insert})
			k = endIdx + 1
		}
		if len(edits) == 0 {
			continue
		}

		// A map whose points sit on every rune boundary of every line, with the UTF-16 column the source map format uses.
		// Boundaries keep the points ordered by offset, as a real map is.
		type refPoint struct {
			line, byteCol int
			point         mapPointCol
		}
		var points []mapPointCol
		var refs []refPoint
		for line, content := range strings.Split(text, "\n") {
			col, byteCol := 0, 0
			refs = append(refs, refPoint{line: line, byteCol: 0, point: mapPointCol{genLine: line, genCol: 0, source: 0, srcLine: line, srcCol: 0}})
			points = append(points, mapPointCol{genLine: line, genCol: 0, source: 0, srcLine: line, srcCol: 0})
			for i := 0; i < len(content); {
				r, size := utf8.DecodeRuneInString(content[i:])
				i += size
				byteCol += size
				col += utf16.RuneLen(r)
				p := mapPointCol{genLine: line, genCol: col, source: 0, srcLine: line, srcCol: col}
				points = append(points, p)
				refs = append(refs, refPoint{line: line, byteCol: byteCol, point: p})
			}
		}
		m := testMap("out.js", "in.ts", "src", points)
		out := RemapEdits(m, text, edits)
		got := decodeAllPoints(mustMappings(t, out.JSON()))

		newText, err := jsedit.ApplyEdits(text, append([]jsedit.Edit(nil), edits...))
		if err != nil {
			t.Fatalf("iter %d: reference apply failed: %v", iter, err)
		}
		newStarts := lineStartOffsetsForTest(newText)
		oldStarts := lineStartOffsetsForTest(text)

		var want []mapPointCol
		seen := map[[2]int]bool{}
		for _, ref := range refs {
			off := oldStarts[ref.line] + ref.byteCol
			newOff, keep := naiveOffset(text, edits, off)
			if !keep {
				continue
			}
			line := lineForTest(newStarts, newOff)
			col := utf16ColumnForTest(newText, newStarts[line], newOff)
			if seen[[2]int{line, col}] {
				continue
			}
			seen[[2]int{line, col}] = true
			want = append(want, mapPointCol{genLine: line, genCol: col, source: 0, srcLine: ref.point.srcLine, srcCol: ref.point.srcCol})
		}
		if len(got) != len(want) {
			t.Fatalf("iter %d: %d segments, want %d\ntext=%q\nedits=%+v\ngot=%+v\nwant=%+v", iter, len(got), len(want), text, edits, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("iter %d segment %d = %+v, want %+v\ntext=%q\nedits=%+v", iter, i, got[i], want[i], text, edits)
			}
		}
	}
}

// TestOffsetColumnsRoundTrip checks that a positive and a negative shift cancel out.
func TestOffsetColumnsRoundTrip(t *testing.T) {
	m := testMap("out.js", "in.ts", "src", []mapPointCol{
		{genLine: 0, genCol: 3, source: 0, srcLine: 0, srcCol: 1},
		{genLine: 0, genCol: 9, source: 0, srcLine: 0, srcCol: 4},
		{genLine: 1, genCol: 0, source: -1},
		{genLine: 1, genCol: 6, source: 0, srcLine: 3, srcCol: 2},
	})
	shifted := OffsetColumns(OffsetColumns(m, 5), -5)
	got := decodeAllPoints(mustMappings(t, shifted.JSON()))
	want := decodeAllPoints(mustMappings(t, m.JSON()))
	if len(got) != len(want) {
		t.Fatalf("points = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("point %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// lineStartOffsetsForTest is the straightforward line index the streaming code replaces.
func lineStartOffsetsForTest(src string) []int {
	starts := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// lineForTest finds the line holding off with a linear scan, the slow way.
func lineForTest(starts []int, off int) int {
	line := 0
	for line+1 < len(starts) && starts[line+1] <= off {
		line++
	}
	return line
}

// utf16ColumnForTest counts UTF-16 code units between a line start and off.
func utf16ColumnForTest(src string, lineStart, off int) int {
	col := 0
	for i := lineStart; i < off && i < len(src); {
		r, size := utf8.DecodeRuneInString(src[i:])
		i += size
		if r == '\n' {
			col = 0
			continue
		}
		col += utf16.RuneLen(r)
	}
	return col
}
