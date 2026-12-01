package sourcemap

import (
	"encoding/json/v2"
	"testing"
)

// TestFieldEditsDoNotShareState guards the copy-on-write contract:
// two outputs retarget the same module map, so an edit must never leak into the map it started from.
func TestFieldEditsDoNotShareState(t *testing.T) {
	base := testMap("out.js", "in.ts", "src", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
	})
	// Paths stay relative so the expectations hold on both Windows and Unix.
	first := RetargetSourceMap(base, "a.js", "in.ts", "src", "dist/a", "src/in.ts")
	second := RetargetSourceMap(base, "b.js", "in.ts", "src", "dist/a/b", "src/in.ts")
	if got := mapField(t, first, "file"); got != "a.js" {
		t.Fatalf("first file = %v", got)
	}
	if got := mapField(t, second, "file"); got != "b.js" {
		t.Fatalf("second file = %v", got)
	}
	if got := mapField(t, base, "file"); got != "out.js" {
		t.Fatalf("base map was mutated: %v", got)
	}
	if got := mapSources(t, first); len(got) != 1 || got[0] != "../../src/in.ts" {
		t.Fatalf("first sources = %v", got)
	}
	// A relative rewrite mutates the decoded sources list, which is shared until copied.
	rel := RelativizeSourceMap(first, "a.js", "dist", "")
	if got := mapSources(t, rel); len(got) != 1 || got[0] != "../../../src/in.ts" {
		t.Fatalf("sources = %v", got)
	}
	if got := mapSources(t, first); len(got) != 1 || got[0] != "../../src/in.ts" {
		t.Fatalf("first map was mutated: %v", got)
	}
	// The base still carries its own source name, not the retargeted one.
	if got := mapSources(t, base); len(got) != 1 || got[0] != "in.ts" {
		t.Fatalf("base sources = %v", got)
	}
}

// TestMappingsEditAfterFieldEdit guards that a mappings transform still works,
// once a map has switched to its decoded field form.
func TestMappingsEditAfterFieldEdit(t *testing.T) {
	base := testMap("out.js", "in.ts", "src", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
	})
	m := RetargetSourceMap(base, "out.js", "in.ts", "src", "", "")
	m = OffsetLines(m, 1)
	m = OffsetColumns(m, 2)
	if got := mustMappings(t, m.JSON()); got != ";EAAA" {
		t.Fatalf("mappings = %q", got)
	}
	if got := mapField(t, m, "file"); got != "out.js" {
		t.Fatalf("file = %v", got)
	}
}

// TestApplySourceMapConfigDropsContent guards the inlineSources switch, which deletes the field.
func TestApplySourceMapConfigDropsContent(t *testing.T) {
	base := testMap("out.js", "in.ts", "src", []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 0, srcCol: 0},
	})
	without := ApplySourceMapConfig(base, "root", false, "src")
	if _, ok := mapFields(t, without)["sourcesContent"]; ok {
		t.Fatalf("sourcesContent survived inlineSources=false: %s", without.JSON())
	}
	if got := mapField(t, without, "sourceRoot"); got != "root" {
		t.Fatalf("sourceRoot = %v", got)
	}
	// The source map it came from keeps its content.
	if got, ok := mapFields(t, base)["sourcesContent"]; !ok || got == nil {
		t.Fatalf("base lost sourcesContent: %s", base.JSON())
	}
	with := ApplySourceMapConfig(without, "", true, "filled")
	contents, _ := mapFields(t, with)["sourcesContent"].([]any)
	if len(contents) != 1 || contents[0] != "filled" {
		t.Fatalf("sourcesContent = %v", contents)
	}
}

// TestFieldEditKeepsUnknownKeys guards why the decoded form is an open object rather than a struct:
// a map written by another tool carries keys this package never reads,
// and re-encoding has to carry them through untouched.
// A struct would silently drop every one of them.
func TestFieldEditKeepsUnknownKeys(t *testing.T) {
	text := `{"version":3,"file":"out.js","sources":["in.ts"],"names":[],"mappings":"AAAA",` +
		`"x_google_ignoreList":[0],"debugId":"abc","ignoreList":[0],"custom":{"nested":[1,2]}}`
	m, err := ParseMap(text)
	if err != nil {
		t.Fatal(err)
	}
	// A field edit is what forces the decode/re-encode path, so this is where a struct would lose them.
	fields := mapFields(t, RetargetSourceMap(m, "a.js", "in.ts", "src", "", ""))
	for _, key := range []string{"x_google_ignoreList", "debugId", "ignoreList", "custom"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("%s was dropped: %v", key, fields)
		}
	}
	if got := fields["debugId"]; got != "abc" {
		t.Fatalf("debugId = %v", got)
	}
	// A value the package does not understand keeps its shape, nesting included.
	custom, _ := fields["custom"].(map[string]any)
	nested, _ := custom["nested"].([]any)
	if len(nested) != 2 {
		t.Fatalf("custom = %v", fields["custom"])
	}
}

func mapFields(t *testing.T, m *Map) map[string]any {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(m.JSON()), &raw); err != nil {
		t.Fatalf("map is not JSON: %v\n%s", err, m.JSON())
	}
	return raw
}

func mapField(t *testing.T, m *Map, key string) any {
	t.Helper()
	return mapFields(t, m)[key]
}

func mapSources(t *testing.T, m *Map) []string {
	t.Helper()
	list, _ := mapFields(t, m)["sources"].([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		name, _ := item.(string)
		out = append(out, name)
	}
	return out
}
