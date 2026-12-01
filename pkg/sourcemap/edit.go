package sourcemap

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Edit is a byte-range replacement in a generated file.
// The same edits drive both the rewritten text and its map,
// so the type and the rules for a valid list live here:
// ApplyEdits builds the new text and RemapEdits moves the mappings,
// and both reject the same malformed lists.
type Edit struct {
	Start int
	End   int
	Text  string
}

// ApplyEdits applies ordered, non-overlapping edits to src. The list is sorted in place first,
// so callers may pass edits in any order; malformed ranges are an error.
// Ties keep their written order, so two insertions at one offset both land,
// in the order the caller appended them.
func ApplyEdits(src string, edits []Edit) (string, error) {
	slices.SortStableFunc(edits, func(a, b Edit) int {
		if a.Start != b.Start {
			return cmp.Compare(a.Start, b.Start)
		}
		return cmp.Compare(a.End, b.End)
	})
	if i := invalidEdit(src, edits); i >= 0 {
		return "", fmt.Errorf("sourcemap: invalid edit range %d:%d", edits[i].Start, edits[i].End)
	}
	var b strings.Builder
	b.Grow(len(src) + len(edits)*16)
	last := 0
	for _, e := range edits {
		b.WriteString(src[last:e.Start])
		b.WriteString(e.Text)
		last = e.End
	}
	b.WriteString(src[last:])
	return b.String(), nil
}

// invalidEdit returns the index of the first edit that is out of order, overlapping, or outside src,
// or -1 when every edit can be applied.
func invalidEdit(src string, edits []Edit) int {
	last := 0
	for i, e := range edits {
		if e.Start < last || e.End < e.Start || e.End > len(src) {
			return i
		}
		last = e.End
	}
	return -1
}
