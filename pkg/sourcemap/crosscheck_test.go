package sourcemap

import (
	"math/rand/v2"
	"testing"

	tssm "github.com/startracex/tsgo/pkg/sourcemap"
)

// TestMappingsMatchTSGoDecoder reads our encoded mappings with the decoder the TypeScript compiler ships,
// so the segment layout cannot drift from the implementation that consumes our maps.
func TestMappingsMatchTSGoDecoder(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for iter := range 200 {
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
				// A real map never points before the start of a file; tsgo's decoder rejects it.
				srcLine = max(srcLine+rng.IntN(5)-2, 0)
				srcCol = max(srcCol+rng.IntN(20)-10, 0)
				p.source, p.srcLine, p.srcCol = rng.IntN(3), srcLine, srcCol
			}
			points = append(points, p)
		}

		decoder := tssm.DecodeMappings(encodeMappingsCol(points))
		var got []mapPointCol
		for {
			m, done := decoder.Next()
			if done {
				break
			}
			p := mapPointCol{genLine: m.GeneratedLine, genCol: int(m.GeneratedCharacter), source: -1}
			if m.IsSourceMapping() {
				p.source = int(m.SourceIndex)
				p.srcLine = m.SourceLine
				p.srcCol = int(m.SourceCharacter)
			}
			got = append(got, p)
		}
		if err := decoder.Error(); err != nil {
			t.Fatalf("iter %d: tsgo decoder failed: %v", iter, err)
		}
		if len(got) != len(points) {
			t.Fatalf("iter %d: %d segments decoded, want %d\n%+v", iter, len(got), len(points), points)
		}
		for i, want := range points {
			// The decoder reports missing source fields as -1; ours leaves them zero.
			if want.source < 0 {
				want.srcLine, want.srcCol = 0, 0
			}
			if got[i] != want {
				t.Fatalf("iter %d segment %d = %+v, want %+v\nmappings=%q", iter, i, got[i], want, encodeMappingsCol(points))
			}
		}
	}
}
