package sourcemap

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"

	"github.com/startracex/build/pkg/asset"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/tsgo/pkg/vfs"
)

// marshalMap encodes a map with the v1 encoder's settings: sorted keys, escaped HTML/JS chars, and invalid UTF-8 replaced with U+FFFD.
// Matching that escaping keeps output byte-stable since maps embed file contents.
func marshalMap(v any) ([]byte, error) {
	return json.Marshal(v,
		json.Deterministic(true),
		jsontext.EscapeForHTML(true),
		jsontext.EscapeForJS(true),
		jsontext.AllowInvalidUTF8(true),
	)
}

// AppSourceMap builds a line-level map from linker source comments, reading marked sources through fs to fill sourcesContent.
// A nil fs reads the OS file system.
func AppSourceMap(fs vfs.FS, js, file string) *Map {
	var sources []string
	index := map[string]int{}
	contents := map[string]string{}
	points := make([]mapPoint, 0, strings.Count(js, "\n")+1)
	current := -1
	srcLine := 0
	genLine := 0
	for line := range strings.SplitSeq(js, "\n") {
		if name, ok := sourceComment(line); ok {
			n, seen := index[name]
			if !seen {
				n = len(sources)
				index[name] = n
				sources = append(sources, name)
				contents[name] = readIfExists(fs, name)
			}
			current = n
			srcLine = 0
			genLine++
			continue
		}
		if current < 0 {
			genLine++
			continue
		}
		points = append(points, mapPoint{genLine: genLine, source: current, srcLine: srcLine})
		srcLine++
		genLine++
	}
	content := make([]string, len(sources))
	for i, name := range sources {
		content[i] = contents[name]
	}
	raw := map[string]any{
		"version":        3,
		"file":           file,
		"sources":        nonNil(sources),
		"names":          []string{},
		"mappings":       encodeMappings(points),
		"sourcesContent": content,
	}
	buf, err := marshalMap(raw)
	if err != nil {
		return newMap("{}")
	}
	return newMap(string(buf))
}

// LinesBeforeSourceComment counts generated lines before the first linker // path marker.
func LinesBeforeSourceComment(js string) int {
	line := 0
	for len(js) > 0 {
		nl := strings.IndexByte(js, '\n')
		text := js
		if nl >= 0 {
			text = js[:nl]
			js = js[nl+1:]
		} else {
			js = ""
		}
		if _, ok := sourceComment(text); ok {
			return line
		}
		line++
	}
	return 0
}

func sourceComment(line string) (string, bool) {
	trim := strings.TrimSpace(line)
	name, ok := strings.CutPrefix(trim, "// ")
	if !ok {
		return "", false
	}
	if asset.IsSource(name) {
		return filepath.ToSlash(name), true
	}
	return "", false
}

func readIfExists(fs vfs.FS, path string) string {
	buf, err := modpath.ReadFile(fs, filepath.FromSlash(path))
	if err != nil {
		return ""
	}
	return string(buf)
}

// nonNil encodes an absent list as [] rather than null, which source map consumers may reject.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// sourceMapSource returns the path stored for source relative to outputDir (holding the emitted .map), matching tsc.
// A source under src with a map under build becomes "../src/index.ts", not "index.ts" relative to the source root.
func sourceMapSource(outputDir, source string) string {
	if outputDir == "" {
		return filepath.ToSlash(source)
	}
	rel, err := filepath.Rel(outputDir, source)
	if err != nil || rel == "." {
		return filepath.Base(source)
	}
	return filepath.ToSlash(rel)
}

// RetargetSourceMap rewrites file/sources for a per-module map.
// An empty outputDir keeps sourceName as given for callers that have not resolved the output location.
func RetargetSourceMap(m *Map, fileName, sourceName, sourceContent, outputDir, sourceAbs string) *Map {
	if m.IsZero() {
		return nil
	}
	name := sourceName
	if outputDir != "" && sourceAbs != "" {
		name = sourceMapSource(outputDir, sourceAbs)
	}
	return withFields(m, func(fields map[string]any) {
		fields["file"] = fileName
		fields["sourceRoot"] = ""
		// Lists are written as []any, the shape decoding produces, so a later field edit (RelativizeSourceMap) finds them with the same type assertion.
		fields["sources"] = []any{name}
		fields["sourcesContent"] = []any{sourceContent}
	})
}

// IdentitySourceMap maps every generated line to the same source line for unchanged output, such as a verbatim module.
// outputDir/sourceAbs, when set, place the source relative to the emitted map.
func IdentitySourceMap(file, sourceName, sourceContent, outputDir, sourceAbs string) *Map {
	lines := strings.Count(sourceContent, "\n") + 1
	buf := make([]byte, 0, lines*5-1)
	for i := range lines {
		if i > 0 {
			buf = append(buf, ';')
		}
		buf = appendVLQ(buf, 0)
		buf = appendVLQ(buf, 0)
		buf = appendVLQ(buf, min(i, 1))
		buf = appendVLQ(buf, 0)
	}
	name := sourceName
	if outputDir != "" && sourceAbs != "" {
		name = sourceMapSource(outputDir, sourceAbs)
	}
	raw := map[string]any{
		"version":        3,
		"file":           file,
		"sourceRoot":     "",
		"sources":        []string{name},
		"names":          []string{},
		"mappings":       string(buf),
		"sourcesContent": []string{sourceContent},
	}
	out, err := marshalMap(raw)
	if err != nil {
		return newMap("{}")
	}
	return newMap(string(out))
}

// RelativizeSourceMap rewrites sources relative to outputDir (holding the emitted .map), matching tsc.
// Relative input sources resolve against sourceBase first; absolute sources are used as-is.
// sourceRoot here is NOT the tsconfig field, which ApplySourceMapConfig applies.
func RelativizeSourceMap(m *Map, fileName, outputDir, sourceBase string) *Map {
	if m.IsZero() {
		return nil
	}
	return withFields(m, func(fields map[string]any) {
		fields["file"] = fileName
		sources, _ := fields["sources"].([]any)
		if sources == nil {
			return
		}
		// The decoded list is shared with the map this one was copied from, so it is copied
		// before being rewritten.
		rewritten := make([]any, len(sources))
		copy(rewritten, sources)
		for i, source := range rewritten {
			name, _ := source.(string)
			if name == "" {
				continue
			}
			abs := filepath.FromSlash(name)
			if !filepath.IsAbs(abs) && sourceBase != "" {
				abs = filepath.Join(sourceBase, abs)
			}
			rewritten[i] = sourceMapSource(outputDir, abs)
		}
		fields["sources"] = rewritten
	})
}

// ApplySourceMapConfig finalizes a map with tsconfig options that change contents but not mapping positions.
// sourceRoot is written verbatim (tsc does not resolve it).
// inlineSources false removes sourcesContent to match tsc; true fills it from sourceContent when absent.
func ApplySourceMapConfig(m *Map, sourceRoot string, inlineSources bool, sourceContent string) *Map {
	if m.IsZero() {
		return nil
	}
	return withFields(m, func(fields map[string]any) {
		fields["sourceRoot"] = sourceRoot
		if inlineSources {
			if content, ok := fields["sourcesContent"].([]any); !ok || len(content) == 0 {
				fields["sourcesContent"] = []any{sourceContent}
			}
		} else {
			delete(fields, "sourcesContent")
		}
	})
}
