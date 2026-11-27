package sourcemap

import "testing"

// TestApplyEditsSortsInPlace pins the contract callers rely on: edits may arrive unordered, and the
// list is sorted before use so the same slice can be handed to a map transform afterwards.
func TestApplyEditsSortsInPlace(t *testing.T) {
	edits := []Edit{{Start: 4, End: 6, Text: "Z"}, {Start: 0, End: 1, Text: "A"}}
	out, err := ApplyEdits("abcdef", edits)
	if err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	if out != "AbcdZ" {
		t.Fatalf("out = %q, want %q", out, "AbcdZ")
	}
	if edits[0].Start != 0 || edits[1].Start != 4 {
		t.Fatalf("edits were not sorted in place: %+v", edits)
	}
}

func TestApplyEditsRejectsMalformedLists(t *testing.T) {
	cases := []struct {
		name  string
		src   string
		edits []Edit
	}{
		{"past end", "abc", []Edit{{Start: 2, End: 9}}},
		{"backwards", "abc", []Edit{{Start: 2, End: 1}}},
		{"overlap", "abcd", []Edit{{Start: 1, End: 3}, {Start: 2, End: 4}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if out, err := ApplyEdits(c.src, c.edits); err == nil {
				t.Fatalf("no error for %+v, out = %q", c.edits, out)
			}
		})
	}
}
