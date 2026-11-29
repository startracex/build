package bundler

import (
	"fmt"
	"strings"

	"github.com/startracex/build/pkg/dts"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/jsedit"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/resolve"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/core"
)

// attachDeclarations gives this output the types its modules emit.
// The text is produced once for the whole build and kept beside the units rather than on them,
// so an output that emits declarations never changes the graph another output reads.
func (b *emitter) attachDeclarations() error {
	if !b.output.declaration(b.compilerOpts) {
		return nil
	}
	got := b.types()
	if got.err != nil {
		return got.err
	}
	b.declarations = got.byID
	return nil
}

// collectDeclarations emits the types of every module through the checker's program emit,
// falling back to single-file transpile. Maps are always produced,
// since whether one is kept is an output's choice;
// the sourceMappingURL comment is stripped because each output adds its own.
func (b *bundler) collectDeclarations() declared {
	var absPaths []string
	for id := range b.units.Iterator() {
		abs := filepath.FromSlash(id)
		if modpath.IsTypeScript(abs) {
			absPaths = append(absPaths, abs)
		}
	}
	compilerOpts := b.compilerOpts.Clone()
	compilerOpts.DeclarationMap = core.TSTrue
	checked, err := dts.EmitProgram(b.ctx, absPaths, dts.Options{
		CustomConditions: resolve.ExportConditions(b.opts.Conditions),
		CompilerOptions:  compilerOpts,
		BaseURL:          b.opts.BaseURL,
		FS:               b.fs,
		CWD:              b.cwd,
		RootDir:          b.rootDir,
	})
	if err != nil {
		return declared{err: err}
	}
	byID := make(map[string]declaration, len(absPaths))
	for id, unit := range b.units.Iterator() {
		abs := filepath.FromSlash(id)
		if got, ok := checked[dts.Key(abs)]; ok && strings.TrimSpace(got.Text) != "" {
			tsMap, err := sourcemap.ParseMap(got.SourceMap)
			if err != nil {
				return declared{err: fmt.Errorf("parse declaration map for %s: %w", abs, err)}
			}
			byID[id] = declaration{text: jsedit.StripSourceMappingComment(got.Text), tsMap: tsMap}
			continue
		}
		if unit.dts != "" {
			// A JSON module carries the declaration the loader wrote for it.
			byID[id] = declaration{text: unit.dts}
			continue
		}
		if !modpath.IsTypeScript(abs) {
			continue
		}
		text, err := b.declarationText(abs, unit.source)
		if err != nil {
			return declared{err: err}
		}
		byID[id] = declaration{text: text}
	}
	return declared{byID: byID}
}
