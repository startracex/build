package bundler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/startracex/build/pkg/asset"
	"github.com/startracex/build/pkg/css"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/output"
	"github.com/startracex/build/pkg/sourcemap"
)

// styleResolver maps one URL a stylesheet points at to the URL the output should carry.
type styleResolver func(abs, suffix string) (string, error)

// emitEntryCSS writes one concatenated stylesheet for an app entry.
// The text is rewritten before it is named, so a change to a URL inside it also changes its hash.
func (b *emitter) emitEntryCSS(result *Result, jsOut, entryAbs string) error {
	if b.outMode != ModeApp {
		return nil
	}
	outRoot := b.outputRoot()
	rel := entryRelPath(b.cssRoot(entryAbs), entryAbs)
	// The directory is fixed before the text, since the URLs inside depend on it; only the name waits.
	outPath := filepath.Join(b.styleDir(jsOut, rel, outRoot), "entry.css")
	text, sources, err := b.cssForEntry(entryAbs, outPath)
	if err != nil {
		return err
	}
	if text == "" {
		return nil
	}
	cssPath := b.stylePath(jsOut, rel, outRoot, text)
	result.Files = append(result.Files, Output{Path: cssPath, Data: text})
	if result.Manifest == nil {
		result.Manifest = map[string]string{}
	}
	for src := range sources {
		result.Manifest[src] = cssPath
	}
	if b.entryCSS[outRoot] == nil {
		b.entryCSS[outRoot] = map[string]string{}
	}
	b.entryCSS[outRoot][modpath.ModuleID(entryAbs)] = cssPath
	return nil
}

// emitStyleFile writes one stylesheet the build copied,
// rewriting the URLs it points at for its own output location.
// resolve emits or registers the files those URLs name.
func (b *emitter) emitStyleFile(result *Result, au *asset.Unit, outRoot string, resolve styleResolver) (string, error) {
	outPath := filepath.Join(outRoot, filepath.FromSlash(au.OutRel))
	if b.output.AssetFileNames != "" {
		// The pattern carries a hash, so the directory comes first and the name from the final text.
		outPath = filepath.Join(filepath.Dir(b.stylePatternName(au.Rel, "", outRoot)), "style.css")
	}
	seen := map[string]bool{modpath.ModuleID(au.Source): true}
	text, err := b.processCSS(string(au.Data), au.Source, outPath, seen, resolve)
	if err != nil {
		return "", err
	}
	if b.output.AssetFileNames != "" {
		outPath = b.stylePatternName(au.Rel, output.ContentHash(text), outRoot)
	}
	result.Files = append(result.Files, Output{Path: outPath, Data: text})
	if result.Manifest == nil {
		result.Manifest = map[string]string{}
	}
	result.Manifest[au.Source] = outPath
	return outPath, nil
}

// cssRoot returns the directory stylesheet names are rendered against.
func (b *emitter) cssRoot(entryAbs string) string {
	if b.rootDir != "" {
		return b.rootDir
	}
	return modpath.DisplayRoot(b.cwd, []string{entryAbs})
}

// styleDir returns the directory the entry stylesheet goes to, before its name is known.
func (b *emitter) styleDir(jsOut, rel, outRoot string) string {
	if b.output.AssetFileNames != "" {
		return filepath.Dir(b.stylePatternName(rel, "", outRoot))
	}
	if jsOut != "" {
		return filepath.Dir(jsOut)
	}
	return outRoot
}

// stylePath returns the entry stylesheet's path once its text, and so its hash, is final.
func (b *emitter) stylePath(jsOut, rel, outRoot, text string) string {
	if b.output.AssetFileNames != "" {
		return b.stylePatternName(rel, output.ContentHash(text), outRoot)
	}
	if jsOut == "" {
		jsOut = filepath.Join(outRoot, modpath.BaseStem(rel)+".js")
	}
	return modpath.ReplaceExt(jsOut, ".css")
}

// stylePatternName renders AssetFileNames for a stylesheet;
// hash may be empty when only the directory matters. The result is joined with the output root.
func (b *emitter) stylePatternName(rel, hash, outRoot string) string {
	rendered := output.RenderFileName(b.output.AssetFileNames, output.FileNameParts{
		Name:   modpath.BaseStem(rel),
		Path:   modpath.Stem(filepath.ToSlash(rel)),
		Ext:    ".css",
		Type:   "asset",
		Format: string(b.output.Format),
		Hash:   hash,
	})
	return filepath.Join(outRoot, filepath.FromSlash(rendered))
}

// cssForEntry concatenates the stylesheets an entry reaches, in the order the cascade expects,
// with every URL rewritten to resolve from outPath.
func (b *emitter) cssForEntry(entryAbs, outPath string) (string, map[string]bool, error) {
	parts := make([]string, 0, 4)
	sources := map[string]bool{}
	for _, id := range b.cssOrder(entryAbs) {
		au := b.assetUnit(id)
		if au == nil || au.Kind != asset.CSS {
			continue
		}
		seen := map[string]bool{modpath.ModuleID(au.Source): true}
		text, err := b.processCSS(string(au.Data), au.Source, outPath, seen, b.styleURL(filepath.Dir(outPath)))
		if err != nil {
			return "", nil, err
		}
		parts = append(parts, text)
		sources[au.Source] = true
	}
	return strings.Join(parts, "\n"), sources, nil
}

// cssOrder lists the stylesheets an entry reaches, dependencies first,
// following the import order of each module so a later import still wins the cascade.
func (b *emitter) cssOrder(entryAbs string) []string {
	graph := b.staticDeps()
	var order []string
	seen := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		for _, dep := range graph[id] {
			walk(dep)
		}
		if au := b.assetUnit(id); au != nil && au.Kind == asset.CSS {
			order = append(order, id)
		}
	}
	walk(modpath.ModuleID(entryAbs))
	return order
}

// processCSS rewrites one stylesheet: a local @import is replaced by the file it names,
// and every other URL the build owns is pointed at its emitted copy.
// Bytes outside those ranges are kept as written.
func (b *emitter) processCSS(src, srcPath, outPath string, seen map[string]bool, resolve styleResolver) (string, error) {
	refs := css.Refs(src)
	if len(refs) == 0 {
		return src, nil
	}
	dir := filepath.Dir(srcPath)
	edits := make([]sourcemap.Edit, 0, len(refs))
	for _, ref := range refs {
		target, suffix := css.SplitSuffix(ref.Value)
		if css.Remote(target) {
			continue
		}
		abs := filepath.Clean(filepath.Join(dir, filepath.FromSlash(target)))
		if ref.Kind == css.Import {
			text, err := b.inlineImport(abs, ref, srcPath, outPath, seen, resolve)
			if err != nil {
				return "", err
			}
			edits = append(edits, sourcemap.Edit{Start: ref.StmtStart, End: ref.StmtEnd, Text: text})
			continue
		}
		url, err := resolve(abs, suffix)
		if err != nil {
			return "", fmt.Errorf("%s: url(%s): %w", srcPath, ref.Value, err)
		}
		edits = append(edits, sourcemap.Edit{Start: ref.Start, End: ref.End, Text: url})
	}
	text, err := sourcemap.ApplyEdits(src, edits)
	if err != nil {
		return "", fmt.Errorf("%s: %w", srcPath, err)
	}
	return text, nil
}

// inlineImport replaces one @import statement with the stylesheet it names,
// wrapped in the at-rules its condition asks for.
// A local import that cannot be read fails the build,
// since the output would otherwise point at a file it never emitted.
func (b *emitter) inlineImport(abs string, ref css.Ref, srcPath, outPath string, seen map[string]bool, resolve styleResolver) (string, error) {
	id := modpath.ModuleID(abs)
	if seen[id] {
		return "", fmt.Errorf("%s: @import %q is circular", srcPath, ref.Value)
	}
	data, err := modpath.ReadFile(b.fs, abs)
	if err != nil {
		return "", fmt.Errorf("%s: @import %q: %w", srcPath, ref.Value, err)
	}
	seen[id] = true
	text, err := b.processCSS(string(data), abs, outPath, seen, resolve)
	// seen is a path stack, not a visited set: the same file may be imported twice by different rules.
	delete(seen, id)
	if err != nil {
		return "", err
	}
	return wrapImport(stripCharset(text), ref.Condition), nil
}

// styleURL returns a resolver that emits the file one stylesheet URL names and points at it from cssDir,
// or under the public path when one is set.
func (b *emitter) styleURL(cssDir string) styleResolver {
	return func(abs, suffix string) (string, error) {
		if err := b.loadAsset(abs, asset.URL); err != nil {
			return "", err
		}
		unit := b.assetUnit(asset.ModuleKey(abs, asset.URL))
		if unit == nil {
			return "", fmt.Errorf("no asset for %s", abs)
		}
		if b.output.PublicPath != "" {
			return asset.JoinPublicPath(b.output.PublicPath, unit.OutPath(b.output.AssetFileNames)) + suffix, nil
		}
		target := filepath.Join(b.outputRoot(), filepath.FromSlash(unit.OutPath(b.output.AssetFileNames)))
		return relativeURL(cssDir, target) + suffix, nil
	}
}

// wrapImport puts the at-rules an @import condition names around the inlined text: layer,
// then supports, then media, outermost first, the way the cascade reads them.
func wrapImport(text, condition string) string {
	open, count := importWrappers(condition)
	if count == 0 {
		return text
	}
	var out strings.Builder
	for _, at := range open {
		out.WriteString(at)
		out.WriteString("\n")
	}
	out.WriteString(text)
	if !strings.HasSuffix(text, "\n") {
		out.WriteString("\n")
	}
	out.WriteString(strings.Repeat("}\n", count))
	return out.String()
}

// importWrappers turns an @import condition into the at-rules that reproduce it, outermost first.
func importWrappers(condition string) ([]string, int) {
	var open []string
	rest := strings.TrimSpace(condition)
	if inner, tail, ok := takeCall(rest, "layer"); ok {
		open = append(open, "@layer "+inner+" {")
		rest = strings.TrimSpace(tail)
	}
	if inner, tail, ok := takeCall(rest, "supports"); ok {
		if !strings.HasPrefix(inner, "(") {
			inner = "(" + inner + ")"
		}
		open = append(open, "@supports "+inner+" {")
		rest = strings.TrimSpace(tail)
	}
	if rest != "" {
		open = append(open, "@media "+rest+" {")
	}
	return open, len(open)
}

// takeCall splits "name(inner) rest" into its parenthesized body and what follows.
func takeCall(s, name string) (string, string, bool) {
	if len(s) < len(name)+1 || !strings.EqualFold(s[:len(name)], name) || s[len(name)] != '(' {
		return "", s, false
	}
	depth := 0
	for i := len(name); i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[len(name)+1 : i]), s[i+1:], true
			}
		}
	}
	return "", s, false
}

// stripCharset drops @charset rules, which are only valid at the very start of a stylesheet.
func stripCharset(text string) string {
	for {
		trimmed := strings.TrimLeft(text, " \t\r\n\f")
		if !strings.HasPrefix(strings.ToLower(trimmed), "@charset") {
			return text
		}
		_, after, ok := strings.Cut(trimmed, ";")
		if !ok {
			return text
		}
		text = after
	}
}

// sortedAssetIDs lists loaded asset keys so output order stays deterministic.
func (b *emitter) sortedAssetIDs() []string {
	ids := make([]string, 0, b.assets.Len())
	for id := range b.assets.Iterator() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
