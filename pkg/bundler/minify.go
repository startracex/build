package bundler

import (
	"fmt"
	"strings"

	"github.com/startracex/build/pkg/css"
	"github.com/startracex/build/pkg/minify"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/sourcemap"
)

// minifyFiles shrinks every emitted JavaScript file and folds the shrink into its source map.
// Top-level names are private to each emitted file, so they are renamed as well.
func (b *bundler) minifyFiles(result *Result) error {
	if result == nil || !b.opts.Minify {
		return nil
	}
	maps := make(map[string]int, len(result.Files))
	for i, file := range result.Files {
		if strings.HasSuffix(file.Path, ".map") {
			maps[file.Path] = i
		}
	}
	for i := range result.Files {
		file := &result.Files[i]
		if modpath.LowerExt(file.Path) == ".css" {
			shrunk, err := css.Minify(file.Data)
			if err != nil {
				return fmt.Errorf("minify %s: %w", file.Path, err)
			}
			file.Data = shrunk
			continue
		}
		if !modpath.IsJavaScriptOutput(file.Path) {
			continue
		}
		code, trailer := splitSourceMappingURL(file.Data)
		res, err := minify.Minify(code, minify.Options{Compress: true, Mangle: true, MangleTopLevel: true})
		if err != nil {
			return fmt.Errorf("minify %s: %w", file.Path, err)
		}
		out := res.Code
		if trailer != "" {
			out = strings.TrimRight(out, "\n") + "\n" + trailer
		}
		// JavaScript() reports the entry text, which appResult kept as the same string.
		if result.entry == file.Data {
			result.entry = out
		}
		file.Data = out
		index, ok := maps[file.Path+".map"]
		if !ok || res.Map == nil {
			continue
		}
		previous, err := sourcemap.ParseMap(result.Files[index].Data)
		if err != nil || previous.IsZero() {
			continue
		}
		// The minify map goes from the emitted text to the linked text; the existing
		// map goes from there to the sources, so composing keeps one map for both.
		result.Files[index].Data = sourcemap.Compose(previous, res.Map, "").JSON()
	}
	return nil
}

// splitSourceMappingURL separates a trailing sourceMappingURL comment, which the
// minifier would drop as trivia, so it can be restored after shrinking.
func splitSourceMappingURL(code string) (body, trailer string) {
	const marker = "//# sourceMappingURL="
	index := strings.LastIndex(code, marker)
	if index < 0 {
		return code, ""
	}
	end := strings.IndexByte(code[index:], '\n')
	if end < 0 {
		return code[:index], code[index:]
	}
	return code[:index], code[index : index+end]
}
