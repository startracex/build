package minify

import (
	"encoding/json"
	"strings"

	"github.com/startracex/build/pkg/sourcemap"
)

// mapPoint records one emitted token: where it landed and where it came from.
type mapPoint struct {
	genLine int
	genCol  int
	srcLine int
	srcCol  int
}

// buildMap encodes points as a version 3 source map; the source name is a placeholder a caller retargets once it knows the file.
func buildMap(points []mapPoint) *sourcemap.Map {
	if len(points) == 0 {
		return nil
	}
	var b strings.Builder
	line := 0
	first := true
	lastGenCol, lastSrcLine, lastSrcCol := 0, 0, 0
	for _, p := range points {
		for line < p.genLine {
			b.WriteByte(';')
			line++
			first = true
			lastGenCol = 0
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		appendVLQ(&b, p.genCol-lastGenCol)
		appendVLQ(&b, 0)
		appendVLQ(&b, p.srcLine-lastSrcLine)
		appendVLQ(&b, p.srcCol-lastSrcCol)
		lastGenCol = p.genCol
		lastSrcLine = p.srcLine
		lastSrcCol = p.srcCol
	}
	raw := map[string]any{
		"version":        3,
		"sources":        []string{"minify"},
		"names":          []string{},
		"mappings":       b.String(),
		"sourcesContent": []any{nil},
	}
	buf, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	m, err := sourcemap.ParseMap(string(buf))
	if err != nil {
		return nil
	}
	return m
}

const base64Digits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

func appendVLQ(b *strings.Builder, value int) {
	if value < 0 {
		value = (-value << 1) | 1
	} else {
		value <<= 1
	}
	for {
		digit := value & 31
		value >>= 5
		if value > 0 {
			digit |= 32
		}
		b.WriteByte(base64Digits[digit])
		if value == 0 {
			break
		}
	}
}
