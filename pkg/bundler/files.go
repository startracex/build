package bundler

import (
	"fmt"
	"strings"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/output"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/properpack/pkg/transform"
	"github.com/startracex/properpack/pkg/wrap"
	"github.com/startracex/tsgo/pkg/core"
)

func normalizeMode(mode Mode) (Mode, error) {
	switch mode {
	case ModeApp:
		return ModeApp, nil
	case ModeLib:
		return ModeLib, nil
	default:
		return "", fmt.Errorf("unsupported mode %q (use %s or %s)", mode, ModeApp, ModeLib)
	}
}

func (o Options) compilerOptions() *core.CompilerOptions {
	opts := &core.CompilerOptions{}
	if o.CompilerOptions != nil {
		opts = o.CompilerOptions.Clone()
	}
	if opts.Target == core.ScriptTargetNone {
		opts.Target = core.ScriptTargetESNext
	}
	if opts.Jsx == core.JsxEmitNone {
		opts.Jsx = core.JsxEmitReact
	}
	return opts
}

func (b *bundler) declarationText(path, src string) (string, error) {
	opts := b.transpileCompilerOptions(core.ModuleKindESNext, core.TSFalse)
	// A declaration file carries no implementation, so it never needs a helper.
	opts.ImportHelpers = core.TSFalse
	opts.NoEmitHelpers = core.TSFalse
	out, diags, err := transform.Declarations(b.ctx, path, src, opts)
	if err != nil {
		return "", err
	}
	text := out.Declaration
	if strings.TrimSpace(text) == "" {
		if modpath.IsJavaScriptSource(path) {
			if err := errorFromSyntaxDiagnostics(path, src, diags); err != nil {
				return "", err
			}
		} else if err := errorFromDiagnostics(path, src, diags); err != nil {
			return "", err
		}
		return "", nil
	}
	return text, nil
}

func (b *emitter) appResult(entry, js, linked string, linkedMaps map[string]*sourcemap.Map, emitFmt Format) (*Result, error) {
	jsName := b.output.OutFile
	if jsName == "" {
		jsName = "bundle.js"
	}
	if b.output.NameTemplate != "" {
		name := modpath.BaseStem(entry)
		hash := ""
		if output.HasHashPlaceholder(b.output.NameTemplate) {
			hash = output.ContentHash(js)
		}
		ext := modpath.Ext(jsName)
		if ext == "" {
			ext = ".js"
		}
		jsName = output.RenderFileName(b.output.NameTemplate, output.FileNameParts{
			Name:   name,
			Path:   name,
			Ext:    ext,
			Type:   "entry",
			Format: string(emitFmt),
			Hash:   hash,
		})
	}
	b.sources[filepath.ToSlash(filepath.FromSlash(entry))] = jsName
	if b.output.sourceMap(b.compilerOpts) {
		js = jsedit.AppendSourceMappingURL(js, filepath.Base(jsName)+".map")
	}
	files := []Output{{Path: jsName, Data: js}}
	if b.output.sourceMap(b.compilerOpts) {
		linkSrc := linked
		if linkSrc == "" {
			linkSrc = js
		}
		mapData := b.composeAppSourceMap(linkSrc, filepath.Base(jsName), linkedMaps)
		if emitFmt == FormatIIFE || emitFmt == FormatUMD {
			if n := sourcemap.LinesBeforeSourceComment(js); n > 0 {
				mapData = sourcemap.OffsetLines(mapData, n)
			}
			if indent := wrap.BodyIndentCols(string(emitFmt)); indent > 0 {
				mapData = sourcemap.OffsetColumns(mapData, indent)
			}
		}
		files = append(files, Output{Path: jsName + ".map", Data: mapData.JSON()})
	}
	return &Result{Files: files, entry: js}, nil
}

// composeAppSourceMap composes the emitted text back to its sources.
// linkedMaps is the result of the link that produced js,
// passed in rather than read from the emitter so callers can compose while another chunk is still linking.
func (b *emitter) composeAppSourceMap(js, file string, linkedMaps map[string]*sourcemap.Map) *sourcemap.Map {
	var paths []string
	for id := range b.units.Iterator() {
		paths = append(paths, filepath.FromSlash(id))
	}
	root := ""
	if b.rootDir != "" {
		root = b.rootDir
	} else {
		root = modpath.DisplayRoot(b.cwd, paths)
	}
	var mods []sourcemap.ModuleMap
	for id, unit := range b.units.Iterator() {
		if unit.asset {
			continue
		}
		abs := filepath.FromSlash(id)
		display := modpath.DisplayRel(root, abs)
		jsMap := unit.jsMap
		if linkedMaps != nil {
			if remapped, ok := linkedMaps[id]; ok && !remapped.IsZero() {
				jsMap = remapped
			}
		}
		mods = append(mods, sourcemap.ModuleMap{
			Display:  display,
			Original: unit.source,
			JSMap:    jsMap,
		})
	}
	return sourcemap.ComposeLinked(b.fs, js, file, mods)
}
