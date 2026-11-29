package sourcemap

// Point is one generated position and the original position it came from. Source indexes Sources in
// the map; a negative value marks generated code with no original position, which encodes as a
// one-field segment.
type Point struct {
	GenLine int
	GenCol  int
	Source  int
	SrcLine int
	SrcCol  int
}

// BuildMap encodes points as a version 3 source map over sources. Points must arrive in generated
// order: lines ascending, and columns ascending within a line. The map carries no sourcesContent, so
// a consumer reads the text of each source from the file it names.
func BuildMap(sources []string, points []Point) *Map {
	if len(points) == 0 {
		return nil
	}
	segs := make([]mapPointCol, len(points))
	for i, p := range points {
		segs[i] = mapPointCol{
			genLine: p.GenLine,
			genCol:  p.GenCol,
			source:  p.Source,
			srcLine: p.SrcLine,
			srcCol:  p.SrcCol,
		}
	}
	buf, err := encodeMapJSON(sources, nil, encodeMappingsCol(segs), nil)
	if err != nil {
		return nil
	}
	return newMap(string(buf))
}

// encodeMapJSON assembles a version 3 map document from already-encoded mappings. contents is
// written only when non-nil, and extra adds top-level fields that only a caller knows, such as file
// or sourceRoot.
func encodeMapJSON(sources, contents []string, mappings string, extra map[string]any) ([]byte, error) {
	raw := make(map[string]any, 5+len(extra))
	raw["version"] = 3
	raw["sources"] = nonNil(sources)
	raw["names"] = []string{}
	raw["mappings"] = mappings
	if contents != nil {
		raw["sourcesContent"] = contents
	}
	for key, value := range extra {
		raw[key] = value
	}
	return marshalMap(raw)
}
