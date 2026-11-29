package sourcemap

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

// TestCloneIsIndependent guards the copy a shared map needs: retargeting a clone leaves the original alone.
func TestCloneIsIndependent(t *testing.T) {
	original, err := ParseMap(`{"version":3,"sources":["a.ts"],"mappings":"AAAA"}`)
	if err != nil || original.IsZero() {
		t.Fatalf("parse: %v", err)
	}
	clone := original.Clone()
	if clone == original {
		t.Fatal("Clone returned the same map")
	}
	retargeted := RetargetSourceMap(clone, "", "b.js", "", "", "")
	if text := original.JSON(); !strings.Contains(text, "a.ts") {
		t.Fatalf("the original changed: %s", text)
	}
	if text := retargeted.JSON(); !strings.Contains(text, "b.js") {
		t.Fatalf("the clone kept the old source: %s", text)
	}
	var zero *Map
	if zero.Clone() != nil {
		t.Fatal("a missing map should clone to nil")
	}
}

// TestEncodeMappingsColKeepsUnmappedSegments guards segments that mark generated-only code:
// they have one field and must not be re-encoded as mapped segments with source -1.
func TestEncodeMappingsColKeepsUnmappedSegments(t *testing.T) {
	mappings := "AAAA,E"
	points := decodeAllPoints(mappings)
	if len(points) != 2 || points[1].source != -1 {
		t.Fatalf("decode = %+v", points)
	}
	if got := encodeMappingsCol(points); got != mappings {
		t.Fatalf("round trip = %q, want %q", got, mappings)
	}
	m := testMap("out.js", "in.ts", "src", points)
	shifted := OffsetColumns(m, 5)
	got := decodeAllPoints(mustMappings(t, shifted.JSON()))
	if len(got) != 2 {
		t.Fatalf("points = %+v", got)
	}
	if got[0].genCol != 5 || got[1].genCol != 7 || got[1].source != -1 {
		t.Fatalf("shifted = %+v", got)
	}
}

// TestRemapEditsKeepsUnmappedSegments guards the same encoding through RemapEdits.
func TestRemapEditsKeepsUnmappedSegments(t *testing.T) {
	m := testMap("out.js", "in.ts", "src", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
		{genLine: 0, genCol: 4, source: -1},
		{genLine: 1, genCol: 0, source: 0, srcLine: 1, srcCol: 0},
	})
	out := RemapEdits(m, "abcd\nwxyz\n", []Edit{{Start: 0, End: 0, Text: "XX"}})
	got := decodeAllPoints(mustMappings(t, out.JSON()))
	want := []mapPointCol{
		{genLine: 0, genCol: 2, source: 0, srcLine: 0, srcCol: 0},
		{genLine: 0, genCol: 6, source: -1},
		{genLine: 1, genCol: 0, source: 0, srcLine: 1, srcCol: 0},
	}
	for i, p := range got {
		if i >= len(want) || p != want[i] {
			t.Fatalf("point %d = %+v, want %+v", i, p, want[i])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("points = %+v", got)
	}
}

// TestIndexMapIsNotRewritten guards an index map (sections) against a transform that cannot apply to it:
// the spec allows mappings or sections, never both,
// so inventing a top-level mappings here would make every consumer read the empty regular map and drop the sections.
func TestIndexMapIsNotRewritten(t *testing.T) {
	text := `{"version":3,"sections":[{"offset":{"line":0,"column":0},"map":{"version":3,"sources":["a.ts"],"mappings":"AAAA"}}]}`
	m, err := ParseMap(text)
	if err != nil {
		t.Fatal(err)
	}
	got := OffsetLines(m, 1).JSON()
	var raw map[string]any
	if err := json.Unmarshal([]byte(got), &raw); err != nil {
		t.Fatalf("map is not JSON: %v\n%s", err, got)
	}
	if _, ok := raw["mappings"]; ok {
		t.Fatalf("a top-level mappings was invented beside sections: %s", got)
	}
	if _, ok := raw["sections"]; !ok {
		t.Fatalf("sections lost: %s", got)
	}
}

// TestRemapEditsPreservesMapFields guards that a mappings-only rewrite keeps sourceRoot,
// and never invents a null names array.
func TestRemapEditsPreservesMapFields(t *testing.T) {
	text := `{"version":3,"file":"out.js","sourceRoot":"root","sources":["in.ts"],"mappings":"AAAA","sourcesContent":["src"]}`
	m, err := ParseMap(text)
	if err != nil {
		t.Fatal(err)
	}
	out := RemapEdits(m, "abcd\n", []Edit{{Start: 0, End: 0, Text: "XX"}})
	var raw map[string]any
	if err := json.Unmarshal([]byte(out.JSON()), &raw); err != nil {
		t.Fatalf("map is not JSON: %v\n%s", err, out.JSON())
	}
	if raw["sourceRoot"] != "root" || raw["file"] != "out.js" {
		t.Fatalf("fields lost: %s", out.JSON())
	}
	if _, ok := raw["names"]; ok {
		t.Fatalf("names was invented: %s", out.JSON())
	}
	if got := mustMappings(t, out.JSON()); got != "EAAA" {
		t.Fatalf("mappings = %q", got)
	}
}

// TestDropLeadingLinesKeepsState guards re-encoding after dropping lines:
// source deltas stay relative to the dropped prefix, and unmapped segments survive.
func TestDropLeadingLinesKeepsState(t *testing.T) {
	m := testMap("out.js", "in.ts", "src", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
		{genLine: 1, genCol: 0, source: -1},
		{genLine: 1, genCol: 4, source: 0, srcLine: 5, srcCol: 2},
		{genLine: 2, genCol: 0, source: 0, srcLine: 6, srcCol: 0},
	})
	out := DropLeadingLines(m, 1)
	got := decodeAllPoints(mustMappings(t, out.JSON()))
	want := []mapPointCol{
		{genLine: 0, genCol: 0, source: -1},
		{genLine: 0, genCol: 4, source: 0, srcLine: 5, srcCol: 2},
		{genLine: 1, genCol: 0, source: 0, srcLine: 6, srcCol: 0},
	}
	if len(got) != len(want) {
		t.Fatalf("points = %+v", got)
	}
	for i, p := range got {
		if p != want[i] {
			t.Fatalf("point %d = %+v, want %+v", i, p, want[i])
		}
	}
}

// TestOffsetLinesIgnoresNonPositiveShift guards the shift guard: a negative line count used to panic.
func TestOffsetLinesIgnoresNonPositiveShift(t *testing.T) {
	m := testMap("out.js", "in.ts", "src", []mapPointCol{{genLine: 0, genCol: 0, source: 0}})
	if out := OffsetLines(m, -1); out != m {
		t.Fatalf("negative shift changed the map: %s", out.JSON())
	}
	out := OffsetLines(m, 2)
	if got := mustMappings(t, out.JSON()); !strings.HasPrefix(got, ";;") {
		t.Fatalf("mappings = %q", got)
	}
}

// TestParseMapValidation guards the cheap validation path for absent, invalid, and non-object maps.
func TestParseMapValidation(t *testing.T) {
	if m, err := ParseMap("  \n"); m != nil || err != nil {
		t.Fatalf("empty map = %v, %v", m, err)
	}
	if _, err := ParseMap("{"); err == nil {
		t.Fatal("invalid JSON was accepted")
	}
	if _, err := ParseMap("[]"); err == nil {
		t.Fatal("non-object map was accepted")
	}
	m, err := ParseMap(` { "version": 3, "mappings": "AAAA" } `)
	if err != nil || m.IsZero() {
		t.Fatalf("map = %v, %v", m, err)
	}
}

// TestOffsetLinesKeepsUnrelatedJSON guards the fast path that splices only the mappings string.
func TestOffsetLinesKeepsUnrelatedJSON(t *testing.T) {
	text := "{\n  \"version\": 3,\n  \"sourceRoot\": \"root\",\n  \"sources\": [\"in.ts\"],\n  \"mappings\": \"AAAA\"\n}"
	m, err := ParseMap(text)
	if err != nil {
		t.Fatal(err)
	}
	out := OffsetLines(m, 1)
	got := out.JSON()
	if !strings.Contains(got, `"mappings": ";AAAA"`) || !strings.Contains(got, `"sourceRoot": "root"`) {
		t.Fatalf("spliced map = %s", got)
	}
}

// TestMappingsSpliceIgnoresStringValues guards the JSON scanner:
// a value that reads "mappings" is not a key,
// and the fast path still splices without re-encoding other content.
func TestMappingsSpliceIgnoresStringValues(t *testing.T) {
	text := "{\n  \"file\": \"mappings\",\n  \"mappings\": \"AAAA\",\n  \"sourcesContent\": [\"<\"]\n}"
	m, err := ParseMap(text)
	if err != nil {
		t.Fatal(err)
	}
	got := OffsetLines(m, 1).JSON()
	if !strings.Contains(got, `"mappings": ";AAAA"`) {
		t.Fatalf("mappings not spliced: %s", got)
	}
	// The full rewrite path would escape '<' as \u003c; keeping it proves the splice path ran.
	if !strings.Contains(got, `"<"`) {
		t.Fatalf("map content was re-encoded: %s", got)
	}
}

// TestMappingsSpliceFallsBackForEscapes guards a mappings value written with JSON escapes.
func TestMappingsSpliceFallsBackForEscapes(t *testing.T) {
	m, err := ParseMap(`{"version":3,"mappings":"AA\u0041A"}`)
	if err != nil {
		t.Fatal(err)
	}
	got := mustMappings(t, OffsetLines(m, 1).JSON())
	if got != ";AAAA" {
		t.Fatalf("mappings = %q", got)
	}
}

// TestComposeColumns guards the column adjustment when chaining a transform map onto a transpile map.
func TestComposeColumns(t *testing.T) {
	outerPoints := []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 5, srcCol: 3},
		{genLine: 0, genCol: 8, source: 0, srcLine: 5, srcCol: 10},
	}
	outerJSON, err := json.Marshal(map[string]any{
		"version":        3,
		"file":           "out.js",
		"sourceRoot":     "root",
		"sources":        []string{"in.ts"},
		"sourcesContent": []string{"src"},
		"mappings":       encodeMappingsCol(outerPoints),
	})
	if err != nil {
		t.Fatal(err)
	}
	outer, err := ParseMap(string(outerJSON))
	if err != nil {
		t.Fatal(err)
	}
	inner := testMap("", "gen.js", "intermediate", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
		{genLine: 0, genCol: 10, source: 0, srcLine: 0, srcCol: 10},
	})
	out := Compose(outer, inner, "")
	got := decodeAllPoints(mustMappings(t, out.JSON()))
	want := []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 5, srcCol: 3},
		{genLine: 0, genCol: 10, source: 0, srcLine: 5, srcCol: 12},
	}
	for i, p := range got {
		if i >= len(want) || p != want[i] {
			t.Fatalf("point %d = %+v, want %+v", i, p, want[i])
		}
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(out.JSON()), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["file"] != "out.js" || raw["sourceRoot"] != "root" {
		t.Fatalf("inherited fields = %v", raw)
	}
	sources, _ := raw["sources"].([]any)
	if len(sources) != 1 || sources[0] != "in.ts" {
		t.Fatalf("sources = %v", sources)
	}
	contents, _ := raw["sourcesContent"].([]any)
	if len(contents) != 1 || contents[0] != "src" {
		t.Fatalf("sourcesContent = %v", contents)
	}
}

// TestComposeLinkedSections guards the linked map:
// marker lines are skipped and identity lines follow the module source in order.
func TestComposeLinkedSections(t *testing.T) {
	js := "// a.ts\na1();\n\n// b.ts\nb1();\n"
	m := ComposeLinked(nil, js, "bundle.js", []ModuleMap{
		{Display: "a.ts", Original: "a1();\n"},
		{Display: "b.ts", Original: "b1();\n"},
	})
	points := decodeAllPoints(mustMappings(t, m.JSON()))
	want := []mapPointCol{
		{genLine: 1, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
		{genLine: 2, genCol: 0, source: 0, srcLine: 1, srcCol: 0},
		{genLine: 4, genCol: 0, source: 1, srcLine: 0, srcCol: 0},
		{genLine: 5, genCol: 0, source: 1, srcLine: 1, srcCol: 0},
	}
	if len(points) != len(want) {
		t.Fatalf("points = %+v", points)
	}
	for i, p := range points {
		if p != want[i] {
			t.Fatalf("point %d = %+v, want %+v", i, p, want[i])
		}
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(m.JSON()), &raw); err != nil {
		t.Fatal(err)
	}
	sources, _ := raw["sources"].([]any)
	if len(sources) != 2 || sources[0] != "a.ts" || sources[1] != "b.ts" {
		t.Fatalf("sources = %v", sources)
	}
}

// TestAppSourceMapSkipsMarkerLines guards that a linker marker does not claim a mapping of its own.
func TestAppSourceMapSkipsMarkerLines(t *testing.T) {
	m := AppSourceMap(nil, "// a.ts\nconst a = 1;\n", "out.js")
	points := decodeAllPoints(mustMappings(t, m.JSON()))
	if len(points) == 0 || points[0].genLine != 1 || points[0].srcLine != 0 {
		t.Fatalf("points = %+v", points)
	}
	for _, p := range points {
		if p.genLine == 0 {
			t.Fatalf("marker line was mapped: %+v", points)
		}
	}
}

// TestMalformedMappingsDoNotHang guards decoding of invalid mapping text.
func TestMalformedMappingsDoNotHang(t *testing.T) {
	if points := decodeAllPoints("!!!;;,"); len(points) != 0 {
		t.Fatalf("points = %+v", points)
	}
	m := newMap(`{"version":3,"mappings":"!!!"}`)
	out := OffsetColumns(m, 2)
	if got := mustMappings(t, out.JSON()); got != "!!!" {
		t.Fatalf("malformed mappings changed: %q", got)
	}
}

// TestComposeKeepsGeneratedOnlySegments guards that generated-only positions stay unmapped,
// instead of being claimed by an earlier segment.
func TestComposeKeepsGeneratedOnlySegments(t *testing.T) {
	outer := testMap("out.js", "in.ts", "src", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
	})
	inner := testMap("", "gen.js", "intermediate", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
		{genLine: 0, genCol: 4, source: -1},
	})
	out := Compose(outer, inner, "")
	got := decodeAllPoints(mustMappings(t, out.JSON()))
	want := []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
		{genLine: 0, genCol: 4, source: -1},
	}
	if len(got) != len(want) {
		t.Fatalf("points = %+v", got)
	}
	for i, p := range got {
		if p != want[i] {
			t.Fatalf("point %d = %+v, want %+v", i, p, want[i])
		}
	}
}

// TestComposeFallsBackForNullContent guards that a null sourcesContent entry uses the fallback text.
func TestComposeFallsBackForNullContent(t *testing.T) {
	outer, err := ParseMap(`{"version":3,"sources":["in.ts"],"sourcesContent":[null],"mappings":"AAAA"}`)
	if err != nil {
		t.Fatal(err)
	}
	inner := testMap("", "gen.js", "", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
	})
	out := Compose(outer, inner, "fallback")
	var raw map[string]any
	if err := json.Unmarshal([]byte(out.JSON()), &raw); err != nil {
		t.Fatal(err)
	}
	contents, _ := raw["sourcesContent"].([]any)
	if len(contents) != 1 || contents[0] != "fallback" {
		t.Fatalf("sourcesContent = %v", contents)
	}
}

func BenchmarkDecodeAllPoints(b *testing.B) {
	var sb strings.Builder
	for i := range 2000 {
		if i > 0 {
			sb.WriteByte(';')
		}
		sb.WriteString("AAAA,IAAIA,CAACC")
	}
	mappings := sb.String()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(decodeAllPoints(mappings)) == 0 {
			b.Fatal("no points")
		}
	}
}

func BenchmarkRemapEdits(b *testing.B) {
	var sb strings.Builder
	for i := range 2000 {
		if i > 0 {
			sb.WriteByte(';')
		}
		sb.WriteString("AAAA,IAAIA,CAACC")
	}
	m := newMap(`{"version":3,"sources":["in.ts"],"mappings":"` + sb.String() + `"}`)
	src := strings.Repeat("line();\n", 2000)
	edits := make([]Edit, 0, 200)
	for i := range 200 {
		edits = append(edits, Edit{Start: i * 80, End: i*80 + 8})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := RemapEdits(m, src, edits); out.IsZero() {
			b.Fatal("empty map")
		}
	}
}

func BenchmarkOffsetColumns(b *testing.B) {
	var sb strings.Builder
	for i := range 2000 {
		if i > 0 {
			sb.WriteByte(';')
		}
		sb.WriteString("AAAA,IAAIA,CAACC")
	}
	m := newMap(`{"version":3,"sources":["in.ts"],"mappings":"` + sb.String() + `"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := OffsetColumns(m, 2); out.IsZero() {
			b.Fatal("empty map")
		}
	}
}
