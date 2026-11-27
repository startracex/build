package sourcemap

import (
	"strconv"
	"strings"
	"testing"

	"github.com/startracex/build/pkg/jsedit"
)

// benchModules builds n module maps that resemble a linked bundle: each module has a
// short map over a source of a few hundred bytes.
func benchModules(n int) (js string, mods []ModuleMap) {
	var b strings.Builder
	mods = make([]ModuleMap, 0, n)
	for i := range n {
		display := "mod" + strconv.Itoa(i) + ".ts"
		var source strings.Builder
		points := make([]mapPointCol, 0, 20)
		b.WriteString("// " + display + "\n")
		for line := range 20 {
			text := "const value" + strconv.Itoa(line) + " = compute(" + strconv.Itoa(line) + ");\n"
			source.WriteString(text)
			b.WriteString(text)
			points = append(points, mapPointCol{genLine: line, genCol: 0, source: 0, srcLine: line, srcCol: 0})
		}
		mods = append(mods, ModuleMap{
			Display:  display,
			Original: source.String(),
			JSMap:    testMap("", display, source.String(), points),
		})
	}
	return b.String(), mods
}

// BenchmarkComposeLinked measures the linked-bundle map, which decodes every module map once.
func BenchmarkComposeLinked(b *testing.B) {
	js, mods := benchModules(200)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if m := ComposeLinked(nil, js, "bundle.js", mods); m.IsZero() {
			b.Fatal("empty map")
		}
	}
}

// BenchmarkTransformChain measures the per-module field edits a library build applies to one map.
func BenchmarkTransformChain(b *testing.B) {
	content := strings.Repeat("const value = compute(1);\n", 400)
	points := make([]mapPointCol, 0, 400)
	for line := range 400 {
		points = append(points, mapPointCol{genLine: line, genCol: 0, source: 0, srcLine: line, srcCol: 0})
	}
	base := testMap("out.js", "in.ts", content, points)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m := OffsetLines(base, 2)
		m = OffsetColumns(m, 4)
		m = RetargetSourceMap(m, "out.js", "in.ts", content, "dist", "/src/in.ts")
		m = ApplySourceMapConfig(m, "", true, content)
		if m.IsZero() {
			b.Fatal("empty map")
		}
	}
}

// BenchmarkRemapBigFile measures one minify pass over a large file: the whole-file copy is what
// RemapEdits used to build for every pass.
func BenchmarkRemapBigFile(b *testing.B) {
	var src strings.Builder
	var mappings strings.Builder
	for line := range 20000 {
		src.WriteString("const value" + strconv.Itoa(line) + " = compute(" + strconv.Itoa(line) + ");\n")
		if line > 0 {
			mappings.WriteByte(';')
		}
		mappings.WriteString("AAAA")
	}
	m := newMap(`{"version":3,"sources":["in.ts"],"mappings":"` + mappings.String() + `"}`)
	gen := src.String()
	edits := make([]jsedit.Edit, 0, 2000)
	for i := range 2000 {
		start := i * 200
		edits = append(edits, jsedit.Edit{Start: start, End: start + 5, Text: "let"})
	}
	b.SetBytes(int64(len(gen)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := RemapEdits(m, gen, edits); out.IsZero() {
			b.Fatal("empty map")
		}
	}
}
