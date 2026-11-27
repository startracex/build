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

// TestApplyEditsKeepsInsertionOrder pins the contract that insertions at one offset apply in the order
// they were written, which is how a page gains a tag and an attribute at the same point. It also
// rejects a comparator that breaks ties by descending end, the way pkg/link does for its own edits.
func TestApplyEditsKeepsInsertionOrder(t *testing.T) {
	const n = 32
	edits := make([]Edit, 0, n)
	want := "xy"
	for i := 0; i < n; i++ {
		text := string(rune('A' + i))
		edits = append(edits, Edit{Start: 2, End: 2, Text: text})
		want += text
	}
	want += "z"
	out, err := ApplyEdits("xyz", edits)
	if err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	if out != want {
		t.Fatalf("out = %q, want %q", out, want)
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
