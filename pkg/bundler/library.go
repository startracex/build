package bundler

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/jsedit"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/output"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/core"
)

func (b *bundler) emitLibrary(entry string) (*Result, error) {
	if err := b.attachDeclarations(); err != nil {
		return nil, err
	}
	root := modpath.DisplayRoot(b.cwd, unitPaths(b, entry))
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
				Format: string(b.format),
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
		js, err := rewriteRelativeSpecifiers(unit.code, abs, b, false)
		if err != nil {
			return nil, err
		}
		wrapLines := 0
		if b.format == FormatESM && isCommonJSSource(js) {
			js = wrapCommonJSForESM(js)
			wrapLines = cjsWrapLines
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
			js = strings.TrimRight(js, "\n") + "\n//# sourceMappingURL=" + mapName + "\n"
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
		if b.output.declaration(b.compilerOpts) && strings.TrimSpace(unit.dts) != "" {
			dts, err := rewriteRelativeSpecifiers(unit.dts, abs, b, true)
			if err != nil {
				return nil, err
			}
			dtsPath := modpath.ReplaceExt(jsPath, ".d.ts")
			mapName := filepath.Base(dtsPath) + ".map"
			if b.output.declarationMap(b.compilerOpts) && !unit.dtsMap.IsZero() {
				dts = strings.TrimRight(jsedit.StripSourceMappingComment(dts), "\n") + "\n//# sourceMappingURL=" + mapName + "\n"
			}
			files = append(files, Output{Path: dtsPath, Data: dts})
			if b.output.declarationMap(b.compilerOpts) && !unit.dtsMap.IsZero() {
				mapData := sourcemap.RelativizeSourceMap(unit.dtsMap, filepath.Base(dtsPath), mapDir, root)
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

var esmStatement = regexp.MustCompile(`(?m)^\s*(?:import\s|export\s|export\s*\{)`)

func isCommonJSSource(code string) bool {
	if esmStatement.MatchString(code) {
		return false
	}
	return strings.Contains(code, "module.exports") || strings.Contains(code, "exports.")
}

// cjsWrapLines counts wrapper lines added before the module body so its source map stays aligned.
const cjsWrapLines = 2

func wrapCommonJSForESM(code string) string {
	return "const __cjs_module = { exports: {} };\n" +
		"(function (module, exports) {\n" + code + "\n})(__cjs_module, __cjs_module.exports);\n" +
		"const __cjs_default = __cjs_module.exports;\n" +
		"export default __cjs_default;\n"
}

// libraryOutputRel returns an output path that cannot escape OutDir; dependencies use depsDir and the path below node_modules to hide pnpm layout.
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

func (b *bundler) uniqueOutputPath(path string) string {
	if b.usedOutputPaths == nil {
		b.usedOutputPaths = map[string]bool{}
	}
	if !b.usedOutputPaths[path] {
		b.usedOutputPaths[path] = true
		return path
	}
	ext := modpath.Ext(path)
	stem := modpath.Stem(path)
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, i, ext)
		if !b.usedOutputPaths[candidate] {
			b.usedOutputPaths[candidate] = true
			return candidate
		}
	}
}
