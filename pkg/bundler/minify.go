package bundler

import (
	"fmt"
	"strings"

	"github.com/startracex/properpack/pkg/css"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/minify"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/sourcemap"
)

// minifiedFile is what one worker produced for one emitted file.
// Nothing is written to the result until every worker is done, so the reads a worker makes stay valid.
type minifiedFile struct {
	code string
	// mapData replaces the .map file at mapAt when mapAt is not negative.
	mapData string
	mapAt   int
	// apply reports whether code replaces the file's own text.
	apply bool
	// entry marks the file whose text Result.entry also holds.
	entry bool
}

// shareMinifyOutputs reports whether two outputs could emit the same JavaScript.
// Without such a pair nothing can hit the cache, so the stage skips it rather than hashing every file.
func shareMinifyOutputs(outputs []OutputOptions) bool {
	seen := make(map[minifyShape]struct{}, len(outputs))
	for _, out := range outputs {
		shape := out.textShape()
		if _, ok := seen[shape]; ok {
			return true
		}
		seen[shape] = struct{}{}
	}
	return false
}

// minifyFiles shrinks every emitted JavaScript file and folds the shrink into its source map.
// Top-level names are private to each emitted file, so they are renamed as well.
// share enables the text cache, which only two outputs of the same shape can hit.
func (b *bundler) minifyFiles(result *Result, mangleTopLevel map[string]struct{}, share bool) error {
	if result == nil || !b.opts.Minify {
		return nil
	}
	maps := make(map[string]int, len(result.Files))
	for i, file := range result.Files {
		if strings.HasSuffix(file.Path, ".map") {
			maps[file.Path] = i
		}
	}
	// One build can emit the same text under two paths, as in a build that writes one directory per target.
	var cache *minify.Cache
	if share {
		cache = minify.NewCache()
	}
	out := make([]minifiedFile, len(result.Files))
	err := parallel(b.ctx, b.concurrency, len(result.Files), func(i int) error {
		file := &result.Files[i]
		out[i].mapAt = -1
		if modpath.LowerExt(file.Path) == ".css" {
			shrunk, err := css.Minify(file.Data)
			if err != nil {
				return fmt.Errorf("minify %s: %w", file.Path, err)
			}
			out[i].code, out[i].apply = shrunk, true
			return nil
		}
		if !modpath.IsJavaScriptOutput(file.Path) {
			return nil
		}
		code, trailer := jsedit.SplitSourceMappingComment(file.Data)
		// An IIFE declares its global name as a top-level var; renaming it would break consumers.
		// The wrapped body is function scoped and still mangled.
		_, mt := mangleTopLevel[file.Path]
		res, err := cache.Minify(file.Path, code, minify.Options{
			Compress:       true,
			Mangle:         true,
			MangleTopLevel: mt,
		})
		if err != nil {
			return fmt.Errorf("minify %s: %w", file.Path, err)
		}
		next := res.Code
		if trailer != "" {
			next = strings.TrimRight(next, "\n") + "\n" + trailer
		}
		// JavaScript() reports the entry text, which appResult kept as the same string.
		out[i].entry = result.entry == file.Data
		out[i].code, out[i].apply = next, true
		index, ok := maps[file.Path+".map"]
		if !ok || res.Map == nil {
			return nil
		}
		previous, err := sourcemap.ParseMap(result.Files[index].Data)
		if err != nil || previous.IsZero() {
			return nil
		}
		// The minify map goes from the emitted text to the linked text;
		// the existing map goes from there to the sources, so composing keeps one map for both.
		out[i].mapData, out[i].mapAt = sourcemap.Compose(previous, res.Map, "").JSON(), index
		return nil
	})
	if err != nil {
		return err
	}
	for i := range out {
		if out[i].apply {
			if out[i].entry {
				result.entry = out[i].code
			}
			result.Files[i].Data = out[i].code
		}
		if out[i].mapAt >= 0 {
			result.Files[out[i].mapAt].Data = out[i].mapData
		}
	}
	return nil
}
