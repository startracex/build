package link

import (
	"sort"
	"strings"

	"github.com/startracex/properpack/pkg/sourcemap"
)

// sanitizeEdits sorts edits and drops any that overlap an earlier one. A pruned declaration can contain rename edits;
// the removal wins, so the rendered module stays valid instead of losing every edit and the whole body.
func sanitizeEdits(edits []sourcemap.Edit) []sourcemap.Edit {
	if len(edits) == 0 {
		return nil
	}
	sorted := make([]sourcemap.Edit, len(edits))
	copy(sorted, edits)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Start != sorted[j].Start {
			return sorted[i].Start < sorted[j].Start
		}
		return sorted[i].End > sorted[j].End
	})
	out := sorted[:0]
	last := 0
	for _, e := range sorted {
		if e.Start < 0 || e.End < e.Start || e.Start < last {
			continue
		}
		out = append(out, e)
		last = e.End
	}
	return out
}

func applyEdits(src string, edits []sourcemap.Edit) string {
	return applySanitized(src, sanitizeEdits(edits))
}

// applySanitized writes src with clean, which sanitizeEdits already sorted and pruned.
// The caller that also needs the cleaned list for a source map passes it here
// instead of paying for a second copy and sort inside applyEdits.
func applySanitized(src string, clean []sourcemap.Edit) string {
	if len(clean) == 0 {
		return src
	}
	var b strings.Builder
	b.Grow(len(src) + len(clean)*8)
	last := 0
	for _, e := range clean {
		if e.End > len(src) {
			continue
		}
		b.WriteString(src[last:e.Start])
		b.WriteString(e.Text)
		last = e.End
	}
	b.WriteString(src[last:])
	return b.String()
}
