package bundler

import (
	"sort"
	"strings"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/output"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/properpack/pkg/wrap"
	"github.com/startracex/tsgo/pkg/core"
)

func (b *emitter) emitLibrary(entry string) (*Result, error) {
	if err := b.attachDeclarations(); err != nil {
		return nil, err
	}
	root := modpath.DisplayRoot(b.cwd, b.unitPaths(entry))
	if b.rootDir != "" {
		root = b.rootDir
	}
	// tsconfig options that change map contents but not mapping positions.
	var mapSourceRoot string
	inlineSources := false
	if b.compilerOpts != nil {
		mapSourceRoot = b.compilerOpts.SourceRoot.AsString()
		inlineSources = b.compilerOpts.InlineSources == core.TSTrue
	}
	ids := make([]string, 0, b.units.Len())
	for id := range b.units.Iterator() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	pattern := b.output.NameTemplate
	fullPathPattern := pattern != ""
	if !fullPathPattern {
		pattern = b.output.EntryFileNames
	}
	templated := pattern != ""
	hasHash := templated && output.HasHashPlaceholder(pattern)
	b.outputPaths = make(map[string]string, b.units.Len())
	for _, id := range ids {
		unit := b.unit(id)
		abs := filepath.FromSlash(id)
		jsRel := libraryOutputRel(root, abs, b.output.DepsDir)
		outPath := jsRel
		if b.output.OutDir != "" {
			outPath = filepath.Join(b.output.OutDir, filepath.FromSlash(jsRel))
		}
		if templated {
			name := modpath.BaseStem(jsRel)
			pathValue := modpath.Stem(filepath.ToSlash(jsRel))
			hash := ""
			if hasHash {
				hash = output.ContentHash(unit.code)
			}
			rendered := output.RenderFileName(pattern, output.FileNameParts{
				Name:   name,
				Path:   pathValue,
				Ext:    modpath.Ext(jsRel),
				Type:   "entry",
				Format: string(b.output.Format),
				Hash:   hash,
			})
			outPath = rendered
			if !fullPathPattern {
				outPath = filepath.Join(b.output.OutDir, filepath.FromSlash(rendered))
			}
		}
		b.outputPaths[id] = b.uniqueOutputPath(outPath)
	}
	var files []Output
	var entryJS string
	for _, id := range ids {
		unit := b.unit(id)
		abs := filepath.FromSlash(id)
		js, err := rewriteRelativeSpecifiers(b.assetModule(id, unit), abs, b, false)
		if err != nil {
			return nil, err
		}
		wrapLines := 0
		if b.output.Format == FormatESM && wrap.IsCommonJS(js) {
			js = wrap.CommonJSForESM(js)
			wrapLines = wrap.CommonJSWrapLines
		}
		jsPath := b.outputPaths[id]
		// mapDir holds emitted .map files; tsc writes sources relative to it, so src + build yields "../src/index.ts".
		mapDir := filepath.Dir(jsPath)
		if !filepath.IsAbs(mapDir) {
			mapDir = filepath.Join(b.cwd, mapDir)
		}
		mapName := filepath.Base(jsPath) + ".map"
		hasMap := b.output.sourceMap(b.compilerOpts) && (!unit.jsMap.IsZero() || unit.verbatim)
		if hasMap {
			js = jsedit.AppendSourceMappingURL(js, mapName)
		}
		files = append(files, Output{Path: jsPath, Data: js})
		b.sources[filepath.ToSlash(abs)] = jsPath
		if modpath.ModuleID(abs) == modpath.ModuleID(entry) {
			entryJS = js
		}
		if hasMap {
			fallback := modpath.DisplayRel(root, abs)
			mapData := sourcemap.IdentitySourceMap(filepath.Base(jsPath), fallback, unit.source, mapDir, abs)
			if !unit.jsMap.IsZero() {
				mapData = sourcemap.RetargetSourceMap(unit.jsMap, filepath.Base(jsPath), fallback, unit.source, mapDir, abs)
			}
			if wrapLines > 0 {
				mapData = sourcemap.OffsetLines(mapData, wrapLines)
			}
			mapData = sourcemap.ApplySourceMapConfig(mapData, mapSourceRoot, inlineSources, unit.source)
			files = append(files, Output{Path: jsPath + ".map", Data: mapData.JSON()})
		}
		decl := b.declarations[id]
		if b.output.declaration(b.compilerOpts) && strings.TrimSpace(decl.text) != "" {
			dts, err := rewriteRelativeSpecifiers(decl.text, abs, b, true)
			if err != nil {
				return nil, err
			}
			dtsPath := modpath.ReplaceExt(jsPath, ".d.ts")
			mapName := filepath.Base(dtsPath) + ".map"
			if b.output.declarationMap(b.compilerOpts) && !decl.tsMap.IsZero() {
				dts = jsedit.ReplaceSourceMappingURL(dts, mapName)
			}
			files = append(files, Output{Path: dtsPath, Data: dts})
			if b.output.declarationMap(b.compilerOpts) && !decl.tsMap.IsZero() {
				mapData := sourcemap.RelativizeSourceMap(decl.tsMap, filepath.Base(dtsPath), mapDir, root)
				mapData = sourcemap.ApplySourceMapConfig(mapData, mapSourceRoot, inlineSources, unit.source)
				files = append(files, Output{Path: dtsPath + ".map", Data: mapData.JSON()})
			}
		}
	}
	if entryJS == "" {
		for _, file := range files {
			if modpath.IsJavaScriptOutput(file.Path) {
				entryJS = file.Data
				break
			}
		}
	}
	return &Result{Files: files, entry: entryJS}, nil
}

// libraryOutputRel returns an output path that cannot escape OutDir;
// dependencies use depsDir and the path below node_modules to hide pnpm layout.
func libraryOutputRel(root, abs, depsDir string) string {
	jsAbs := modpath.JavascriptOutputAbs(abs)
	// Dependencies go through depsDir even when the root contains node_modules, to avoid leaking pnpm store paths.
	if pkgRel, inDeps := modpath.NodeModulesRel(jsAbs); inDeps {
		if depsDir != "" {
			return depsDir + "/" + pkgRel
		}
		return "node_modules/" + pkgRel
	}
	rel := modpath.DisplayRel(root, jsAbs)
	if !strings.HasPrefix(rel, "..") {
		return rel
	}
	return filepath.Base(filepath.ToSlash(jsAbs))
}

// uniqueOutputPath claims a rendered name for this output,
// deferring to the build-wide set so two outputs never take one path.
func (b *emitter) uniqueOutputPath(path string) string {
	return b.state.reserve(path)
}
