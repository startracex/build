package sourcemap

import "testing"

func TestBuildMapEmptyIsZero(t *testing.T) {
	if m := BuildMap([]string{"minify"}, nil); m != nil {
		t.Fatalf("BuildMap(nil) = %v, want nil", m)
	}
	if m := BuildMap([]string{"minify"}, []Point{}); m != nil {
		t.Fatalf("BuildMap(empty) = %v, want nil", m)
	}
}

// TestBuildMapRoundTripsPoints checks the document BuildMap writes: the sources name it was given,
// no sourcesContent, and segments that decode back to the positions it was handed.
func TestBuildMapRoundTripsPoints(t *testing.T) {
	points := []Point{
		{GenLine: 0, GenCol: 0, Source: 0, SrcLine: 0, SrcCol: 0},
		{GenLine: 0, GenCol: 5, Source: 0, SrcLine: 0, SrcCol: 7},
		{GenLine: 2, GenCol: 0, Source: 0, SrcLine: 1, SrcCol: 0},
		{GenLine: 2, GenCol: 9, Source: 0, SrcLine: 3, SrcCol: 2},
	}
	m := BuildMap([]string{"minify"}, points)
	if m == nil {
		t.Fatal("BuildMap returned nil")
	}
	got := decodeAllPoints(m.mappingsText())
	if len(got) != len(points) {
		t.Fatalf("decoded %d points, want %d", len(got), len(points))
	}
	for i, p := range points {
		if got[i] != (mapPointCol{genLine: p.GenLine, genCol: p.GenCol, source: p.Source, srcLine: p.SrcLine, srcCol: p.SrcCol}) {
			t.Fatalf("point %d = %+v, want %+v", i, got[i], p)
		}
	}
	d := m.decode("")
	if len(d.sources) != 1 || d.sources[0] != "minify" {
		t.Fatalf("sources = %v", d.sources)
	}
	if len(d.content) != 1 || d.content[0] != "" {
		t.Fatalf("content = %v, want one empty entry", d.content)
	}
}

// TestBuildMapUnmappedPoint covers a negative Source:
// generated code with no original position has to encode as a one-field segment,
// and the next mapped point must not inherit its column.
func TestBuildMapUnmappedPoint(t *testing.T) {
	m := BuildMap([]string{"src.ts"}, []Point{
		{GenLine: 0, GenCol: 0, Source: 0, SrcLine: 4, SrcCol: 2},
		{GenLine: 0, GenCol: 3, Source: -1},
		{GenLine: 0, GenCol: 8, Source: 0, SrcLine: 4, SrcCol: 9},
	})
	if m == nil {
		t.Fatal("BuildMap returned nil")
	}
	got := decodeAllPoints(m.mappingsText())
	want := []mapPointCol{
		{genLine: 0, genCol: 0, source: 0, srcLine: 4, srcCol: 2},
		{genLine: 0, genCol: 3, source: -1},
		{genLine: 0, genCol: 8, source: 0, srcLine: 4, srcCol: 9},
	}
	if len(got) != len(want) {
		t.Fatalf("decoded %d points, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("point %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
