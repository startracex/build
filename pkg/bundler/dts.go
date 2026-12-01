package bundler

import (
	"fmt"
	"strings"

	"github.com/startracex/properpack/pkg/dts"
	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/resolve"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/tspath"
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

// parseTypeScript parses TypeScript or TSX source for declaration rewrites,
// falling back to a fixed name when the path cannot be rooted.
func parseTypeScript(src, path string) *ast.SourceFile {
	kind := core.ScriptKindTS
	if modpath.HasExt(path, ".tsx") {
		kind = core.ScriptKindTSX
	}
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(path)
	if !ok {
		rooted = tspath.RootedFilePathFromNormalized("/file.ts")
	}
	return parseRooted(rooted, src, kind)
}

func rewriteRelativeSpecifiers(src, fromAbs string, b *emitter, typescript bool) (string, error) {
	var file *ast.SourceFile
	if typescript {
		file = parseTypeScript(src, fromAbs)
	} else {
		file = jsedit.ParseEmittedJS(src)
	}
	if file.Statements == nil {
		return src, nil
	}
	var edits []sourcemap.Edit
	for _, stmt := range file.Statements.Nodes {
		for _, specNode := range specifierNodes(stmt) {
			spec := specifierText(specNode)
			if spec == "" {
				continue
			}
			resolved, external, err := b.resolve(fromAbs, spec)
			if err != nil || external {
				continue
			}
			if typescript && !b.rewriteDeclarationSpecifier(resolved) {
				continue
			}
			next := b.outputSpecifier(fromAbs, resolved)
			edits = append(edits, sourcemap.Edit{
				Start: jsedit.TokenStart(src, specNode),
				End:   specNode.End(),
				Text:  quoteJS(next),
			})
		}
		jsedit.WalkImportCalls(stmt, func(arg *ast.Node) {
			spec := arg.Text()
			if spec == "" {
				return
			}
			resolved, external, err := b.resolve(fromAbs, spec)
			if err != nil || external || (typescript && !b.rewriteDeclarationSpecifier(resolved)) {
				return
			}
			edits = append(edits, sourcemap.Edit{
				Start: jsedit.TokenStart(src, arg),
				End:   arg.End(),
				Text:  quoteJS(b.outputSpecifier(fromAbs, resolved)),
			})
		})
		jsedit.WalkRequires(stmt, func(arg *ast.Node) {
			spec := arg.Text()
			if spec == "" {
				return
			}
			resolved, external, err := b.resolve(fromAbs, spec)
			if err != nil || external || (typescript && !b.rewriteDeclarationSpecifier(resolved)) {
				return
			}
			edits = append(edits, sourcemap.Edit{
				Start: jsedit.TokenStart(src, arg),
				End:   arg.End(),
				Text:  quoteJS(b.outputSpecifier(fromAbs, resolved)),
			})
		})
	}
	if len(edits) == 0 {
		return src, nil
	}
	return sourcemap.ApplyEdits(src, edits)
}

func specifierNodes(stmt *ast.Node) []*ast.Node {
	switch stmt.Kind {
	case ast.KindImportDeclaration, ast.KindJSImportDeclaration:
		spec := stmt.AsImportDeclaration().ModuleSpecifier
		if spec == nil {
			return nil
		}
		return []*ast.Node{spec}
	case ast.KindExportDeclaration:
		spec := stmt.AsExportDeclaration().ModuleSpecifier
		if spec == nil {
			return nil
		}
		return []*ast.Node{spec}
	default:
		return nil
	}
}

// rewriteDeclarationSpecifier keeps package specifiers and unemitted files:
// consumers resolve types from their own node_modules.
func (b *emitter) rewriteDeclarationSpecifier(resolved string) bool {
	if isPackagePath(resolved) {
		return false
	}
	return b.outputPaths[modpath.ModuleID(resolved)] != ""
}

func isPackagePath(abs string) bool {
	_, ok := modpath.NodeModulesRel(abs)
	return ok
}

func (b *emitter) outputSpecifier(fromAbs, toAbs string) string {
	if len(b.outputPaths) == 0 {
		return relativeOutputSpecifier(fromAbs, toAbs)
	}
	fromOut := b.outputPaths[modpath.ModuleID(fromAbs)]
	toOut := b.outputPaths[modpath.ModuleID(toAbs)]
	if fromOut == "" || toOut == "" {
		return relativeOutputSpecifier(fromAbs, toAbs)
	}
	rel, err := filepath.Rel(filepath.Dir(fromOut), toOut)
	if err != nil {
		return relativeOutputSpecifier(fromAbs, toAbs)
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, ".") {
		rel = "./" + rel
	}
	return rel
}

func relativeOutputSpecifier(fromAbs, toAbs string) string {
	fromOut := modpath.JavascriptOutputAbs(fromAbs)
	toOut := modpath.JavascriptOutputAbs(toAbs)
	rel, err := filepath.Rel(filepath.Dir(fromOut), toOut)
	if err != nil {
		rel = filepath.Base(toOut)
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, ".") {
		rel = "./" + rel
	}
	return rel
}

func quoteJS(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}
