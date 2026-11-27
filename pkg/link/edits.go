package link

import (
	"sort"
	"strings"

	"github.com/startracex/build/pkg/sourcemap"
)

// sanitizeEdits sorts edits and drops any that overlap an earlier one. A pruned declaration can
// contain rename edits; the removal wins so the rendered module stays valid instead of every edit
// being rejected and the whole module body disappearing.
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

// applyEdits applies sanitized edits to src.
func applyEdits(src string, edits []sourcemap.Edit) string {
	clean := sanitizeEdits(edits)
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
