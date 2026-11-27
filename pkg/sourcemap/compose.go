package sourcemap

import (
	"strings"

	"github.com/startracex/tsgo/pkg/vfs"
)

// ModuleMap is one module's transpile map plus original source text.
type ModuleMap struct {
	Display  string // path as written in "// file" linker comments
	Original string // original source content
	JSMap    *Map   // transpile source map (may be nil)
}

// Compose chains two source maps: inner maps current text to an intermediate one (a plugin transform), outer maps that to the original (the transpile).
// The result maps current text straight to the original, keeping a usable map after a plugin rewrite.
func Compose(outer, inner *Map, fallbackContent string) *Map {
	if outer.IsZero() || inner.IsZero() {
		return inner
	}
	outMap := outer.decode(fallbackContent)
	inMap := inner.decode(fallbackContent)
	if outMap == nil || inMap == nil {
		return inner
	}
	total := 0
	for _, segs := range inMap.segs {
		total += len(segs)
	}
	points := make([]mapPointCol, 0, total)
	var sources []string
	var contents []string
	mapped := 0
	// outerSource maps an outer source index to the composed index, or -1 when unused.
	outerSource := make([]int, len(outMap.sources))
	for i := range outerSource {
		outerSource[i] = -1
	}
	for line, segs := range inMap.segs {
		for _, s := range segs {
			if s.srcIdx < 0 || s.srcIdx >= len(inMap.sources) {
				points = append(points, mapPointCol{genLine: line, genCol: s.genCol, source: -1})
				continue
			}
			orig, ok := lookupSegment(outMap, s.srcLine, s.srcCol)
			if !ok || orig.srcIdx < 0 || orig.srcIdx >= len(outMap.sources) {
				// Mark the position generated-only rather than letting a later segment claim it.
				points = append(points, mapPointCol{genLine: line, genCol: s.genCol, source: -1})
				continue
			}
			out := outerSource[orig.srcIdx]
			if out < 0 {
				out = len(sources)
				outerSource[orig.srcIdx] = out
				sources = append(sources, outMap.sources[orig.srcIdx])
				contents = append(contents, outMap.content[orig.srcIdx])
			}
			points = append(points, mapPointCol{
				genLine: line,
				genCol:  s.genCol,
				source:  out,
				srcLine: orig.srcLine,
				// Carry the inner column offset into the outer segment. A plugin map that
				// disagrees with the transpile map can push this below zero, which no
				// consumer accepts, so it is clamped.
				srcCol: max(orig.srcCol+s.srcCol-orig.genCol, 0),
			})
			mapped++
		}
	}
	if mapped == 0 {
		return inner
	}
	raw := map[string]any{
		"version":        3,
		"sources":        nonNil(sources),
		"names":          []string{},
		"mappings":       encodeMappingsCol(points),
		"sourcesContent": contents,
	}
	if file := inMap.file; file != "" {
		raw["file"] = file
	} else if outMap.file != "" {
		raw["file"] = outMap.file
	}
	// The composed sources are the outer map's sources, so its sourceRoot still applies.
	if outMap.sourceRoot != "" {
		raw["sourceRoot"] = outMap.sourceRoot
	}
	buf, err := marshalMap(raw)
	if err != nil {
		return inner
	}
	return newMap(string(buf))
}

// lookupSegment returns the outer segment covering line:col: the last one starting at or before the column.
// Segments are decoded in column order, so a binary search avoids sorting a copy per lookup.
func lookupSegment(m *decodedMap, line, col int) (seg, bool) {
	if m == nil || line < 0 || line >= len(m.segs) {
		return seg{}, false
	}
	segs := m.segs[line]
	if len(segs) == 0 || segs[0].genCol > col {
		return seg{}, false
	}
	lo, hi := 0, len(segs)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if segs[mid].genCol <= col {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return segs[lo], true
}

// ComposeLinked builds a linked-output source map from per-module maps and "// path" section markers.
// Generated columns map to original columns when a transpile map exists, otherwise by line identity.
// A nil fs reads source contents from the OS file system.
func ComposeLinked(fs vfs.FS, js, fileName string, modules []ModuleMap) *Map {
	byDisplay := make(map[string]ModuleMap, len(modules)*2)
	for _, m := range modules {
		byDisplay[m.Display] = m
		byDisplay[strings.ReplaceAll(m.Display, "\\", "/")] = m
	}

	// Only the current section's map is kept decoded: a bundle can hold hundreds of modules, and their segments are needed for one section at a time.
	var currentMap *decodedMap
	// contentCache avoids re-reading a file for every line of a module without an original text.
	contentCache := map[string]string{}
	contentKnown := map[string]bool{}
	loadContent := func(display string) string {
		if contentKnown[display] {
			return contentCache[display]
		}
		text := ""
		if m, ok := byDisplay[display]; ok && m.Original != "" {
			text = m.Original
		} else {
			text = readIfExists(fs, display)
		}
		contentCache[display] = text
		contentKnown[display] = true
		return text
	}

	var sources []string
	index := map[string]int{}
	contents := map[string]string{}
	points := make([]mapPointCol, 0, strings.Count(js, "\n")+1)

	currentDisplay := ""
	sectionStart := 0
	srcLineInSection := 0

	flushIdentity := func(genLine int) {
		if currentDisplay == "" {
			return
		}
		srcName := currentDisplay
		si, seen := index[srcName]
		if !seen {
			si = len(sources)
			index[srcName] = si
			sources = append(sources, srcName)
			contents[srcName] = loadContent(srcName)
		}
		points = append(points, mapPointCol{genLine: genLine, genCol: 0, source: si, srcLine: srcLineInSection, srcCol: 0})
	}

	// sourceName picks the name a transpile map's source contributes to the bundle map. A map for one module describes that module, so its display path keeps the bundle's sources consistent.
	sourceName := func(dm *decodedMap, srcIdx int) string {
		if len(dm.sources) > 1 && srcIdx >= 0 && srcIdx < len(dm.sources) {
			return dm.sources[srcIdx]
		}
		return currentDisplay
	}

	genLine := 0
	for line := range strings.SplitSeq(js, "\n") {
		current := genLine
		genLine++
		if name, ok := sourceComment(line); ok {
			currentDisplay = name
			sectionStart = current + 1
			srcLineInSection = 0
			// The module's own map stays cached on the Map, so a repeated section reuses it.
			currentMap = nil
			if m, ok := byDisplay[name]; ok && !m.JSMap.IsZero() {
				if dm := m.JSMap.decode(m.Original); dm != nil && hasSegments(dm) {
					currentMap = dm
				}
			}
			continue
		}
		if currentDisplay == "" {
			continue
		}
		if currentMap != nil {
			// Map the generated line relative to the section using the transpile map's gen lines.
			rel := current - sectionStart
			if rel >= 0 && rel < len(currentMap.segs) && len(currentMap.segs[rel]) > 0 {
				for _, s := range currentMap.segs[rel] {
					srcName := sourceName(currentMap, s.srcIdx)
					srcContent, cached := contents[srcName]
					if !cached {
						if s.srcIdx >= 0 && s.srcIdx < len(currentMap.content) && len(currentMap.sources) > 1 {
							srcContent = currentMap.content[s.srcIdx]
						}
						if srcContent == "" {
							srcContent = loadContent(currentDisplay)
						}
						contents[srcName] = srcContent
					}
					si, seen := index[srcName]
					if !seen {
						si = len(sources)
						index[srcName] = si
						sources = append(sources, srcName)
					}
					points = append(points, mapPointCol{
						genLine: current, genCol: s.genCol, source: si, srcLine: s.srcLine, srcCol: s.srcCol,
					})
				}
				srcLineInSection++
				continue
			}
			// A line the module's map does not cover is generated code, not a source line.
			points = append(points, mapPointCol{genLine: current, genCol: 0, source: -1})
			continue
		}
		flushIdentity(current)
		srcLineInSection++
	}

	content := make([]string, len(sources))
	for i, name := range sources {
		content[i] = contents[name]
	}
	raw := map[string]any{
		"version":        3,
		"file":           fileName,
		"sources":        nonNil(sources),
		"names":          []string{},
		"mappings":       encodeMappingsCol(points),
		"sourcesContent": content,
	}
	buf, err := marshalMap(raw)
	if err != nil {
		return newMap("{}")
	}
	return newMap(string(buf))
}
