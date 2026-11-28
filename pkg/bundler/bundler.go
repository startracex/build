// Package bundler builds a JavaScript or TypeScript program with tsgo and resolves imports through its bundler resolver.
// App mode links one bundle per entry; library mode emits one file per local module and leaves bare imports external.
// Externals stay as import/require calls, and source maps and declarations are off unless set, as in tsc.
// Options supports multiple outputs, Define/Drop, Alias, asset queries, CSS, HTML entries, a resolve hook, and a transpile cache.
// App mode with OutDir splits shared modules and import() targets into chunk files.
// Compiler options from tsconfig reach emit through Options.CompilerOptions.
// With Options.FS and Options.CWD, a build never uses the OS file system and can run on a virtual FS in wasm.
package bundler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/startracex/build/pkg/asset"
	"github.com/startracex/build/pkg/cache"
	"github.com/startracex/build/pkg/compileropts"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/jsedit"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/plugin"
	"github.com/startracex/build/pkg/resolve"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/binder"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/diagnostics"
	"github.com/startracex/tsgo/pkg/locale"
	"github.com/startracex/tsgo/pkg/parser"
	"github.com/startracex/tsgo/pkg/transpile"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
	"github.com/startracex/wangpkg/pkg/concurrent"
)

// Mode selects how output files are laid out.
type Mode string

const (
	// ModeApp writes one bundle per entry with inlined packages and no declarations.
	ModeApp Mode = "app"
	// ModeLib writes one file per local module and leaves bare package imports external.
	ModeLib Mode = "lib"
)

// Format selects the bundle's module format.
type Format string

const (
	// FormatESM emits import/export syntax; load it from .mjs or a "type":"module" package.
	FormatESM Format = "esm"
	// FormatCJS emits a script whose entry exports become module.exports under Node.
	FormatCJS Format = "cjs"
	// FormatIIFE wraps the bundle in an immediately-invoked function.
	FormatIIFE Format = "iife"
	// FormatUMD wraps the bundle in a Universal Module Definition.
	FormatUMD Format = "umd"
)

// JSX selects the JSX transform applied to .tsx and .jsx files.
type JSX string

const (
	// JSXReact is the default: it emits React.createElement without importing another package.
	JSXReact JSX = "react"
	// JSXAutomatic emits the react/jsx-runtime import, resolved and bundled like any dependency.
	JSXAutomatic JSX = "react-jsx"
	// JSXReactJSXDev emits the development react/jsx-dev-runtime import.
	JSXReactJSXDev JSX = "react-jsxdev"
	// JSXPreserve keeps JSX syntax in the emitted output.
	JSXPreserve JSX = "preserve"
	// JSXReactNative keeps JSX syntax like preserve, with React Native typing.
	JSXReactNative JSX = "react-native"
)

// Options configures a bundle.
type Options struct {
	// Alias maps import prefixes to filesystem paths (longest prefix wins).
	Alias map[string]string
	// CompilerOptions holds tsconfig options affecting emit and resolution; the bundler owns module kind, target defaults, JSX defaults, and source maps.
	CompilerOptions *core.CompilerOptions
	// Define replaces free identifiers / process.env.* at emit time.
	Define map[string]string
	// Resolve supplies the resolved file for a specifier; return ok=false to keep the built-in resolver.
	// Modules load on several workers, so it is called concurrently and must be safe for that.
	Resolve func(importer, specifier string) (resolved string, ok bool, err error)
	// BaseURL stands in for the removed tsconfig "baseUrl" option so old configs still resolve bare specifiers.
	BaseURL resolve.BaseURLFallback
	// FS reads sources, assets, and resolver probes; nil uses the OS file system, virtual builds supply their own.
	// It is read from several workers at once, so a supplied file system must be safe for concurrent use.
	FS vfs.FS
	// Mode selects app or lib layout. It is required for a plain source entry, and defaults to app when an entry is an HTML page.
	Mode Mode
	// CacheDir stores content-hashed transpile results relative to CWD through FS; empty disables the cache.
	CacheDir string
	// CWD resolves relative entry and display paths; a wasm build may need to supply it.
	CWD string
	// RootDir bases paths under the output directory; it falls back to tsconfig rootDir, then the entries' deepest shared directory.
	RootDir string
	// Conditions appends package.json "exports" conditions; import/require, default, and module are always included.
	Conditions []string
	// Drop removes console.* calls and/or debugger statements ("console", "debugger").
	Drop []string
	// Minify shrinks every emitted JavaScript file and keeps its source map aligned.
	Minify bool
	// Entries lists root files; the first is the primary entry, and library mode emits every root and its imported modules.
	Entries []string
	// External package names or specifiers are left as import/require calls.
	External []string
	// Outputs lists Rollup-style emit targets sharing one loaded module graph.
	Outputs []OutputOptions
	// Plugins run Resolve/Load/Transform/GenerateBundle hooks; resolve/load take the first ok, others chain.
	Plugins []plugin.Plugin
	// BundleNodeModules keeps bare package imports inside library-mode output.
	BundleNodeModules bool
	// Concurrency caps the workers used for loading modules, rewriting them, and minifying output.
	// Zero means one worker per CPU; a negative value or 1 runs every stage inline, in a fixed order.
	Concurrency int
}

// Bundle returns the entry JavaScript; use Build to get declarations and source maps too.
func Bundle(ctx context.Context, opts Options) (string, error) {
	result, err := Generate(ctx, opts)
	if err != nil {
		return "", err
	}
	return result.JavaScript(), nil
}

// Output is one file produced by a build.
type Output struct {
	Path string
	Data string
}

// Result reports the emitted files and the manifest/source mapping of a build.
type Result struct {
	Manifest map[string]string
	// Sources maps absolute source paths (slash separated) to emitted files.
	Sources map[string]string
	entry   string
	// Files is empty when BuildTo delivered the files to its writer.
	Files []Output
}

// JavaScript returns the entry JavaScript source.
func (r *Result) JavaScript() string {
	if r == nil {
		return ""
	}
	if r.entry != "" {
		return r.entry
	}
	for _, file := range r.Files {
		if modpath.IsJavaScriptOutput(file.Path) {
			return file.Data
		}
	}
	return ""
}

// OutputWriter receives one emitted file from BuildTo.
type OutputWriter func(Output) error

// Generate reads Entries and returns the JavaScript, declarations, and source maps.
func Generate(ctx context.Context, opts Options) (*Result, error) {
	return build(ctx, opts, nil)
}

// Build builds and passes every emitted file to write instead of returning its contents.
// GenerateBundle still sees the complete file set; Result.Files is empty afterwards.
func Build(ctx context.Context, opts Options, write OutputWriter) (*Result, error) {
	if write == nil {
		return nil, errors.New("bundler: nil output writer")
	}
	return build(ctx, opts, write)
}

func build(ctx context.Context, opts Options, write OutputWriter) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	outputs, err := opts.normalizedOutputs()
	if err != nil {
		return nil, err
	}
	b, roots, err := loadGraph(ctx, opts, outputs)
	if err != nil {
		return nil, err
	}
	b.usedOutputPaths = map[string]bool{}
	b.sources = map[string]string{}
	if len(outputs) == 1 {
		result, err := b.emitForFormat(outputs[0], roots)
		if err != nil {
			return nil, err
		}
		// Only single-file output emits entry CSS here; split builds do it in emitSplit. Entry CSS runs
		// before the asset files so the URLs it rewrites are part of the emitted set.
		if b.outMode == ModeApp && outputs[0].OutDir == "" {
			for _, root := range roots {
				if err := b.emitEntryCSS(result, outputs[0].OutFile, root); err != nil {
					return nil, err
				}
			}
		}
		if err := b.emitAssetFiles(result); err != nil {
			return nil, err
		}
		result.Sources = b.sources
		// Pages join the file set before the hook runs, so a plugin can rewrite a page and the manifest lists it.
		if err := b.emitPages(result); err != nil {
			return nil, err
		}
		if outputs[0].Manifest {
			result.Files = append(result.Files, manifestOutput(outputs[0], result.Manifest)...)
		}
		hookCtx := plugin.HookCtx{Context: ctx}
		var before []Output
		if len(opts.Plugins) > 0 {
			before = slices.Clone(result.Files)
		}
		if err := applyGenerateBundle(opts.Plugins, hookCtx, result); err != nil {
			return nil, err
		}
		remapRenamedOutputs(before, result)
		if err := b.minifyFiles(result); err != nil {
			return nil, err
		}
		return result.finishResult(write)
	}
	merged := &Result{Manifest: map[string]string{}, Sources: b.sources}
	// Manifest files are written after the pages so a page is listed in them.
	type manifestTarget struct {
		out      OutputOptions
		manifest map[string]string
		pages    bool
	}
	var manifests []manifestTarget
	for i, out := range outputs {
		sub, err := b.emitForFormat(out, roots)
		if err != nil {
			return nil, err
		}
		if b.outMode == ModeApp {
			for _, root := range roots {
				jsOut := out.OutFile
				if jsOut == "" && out.OutDir != "" {
					jsOut = filepath.Join(out.OutDir, filepath.Base(modpath.JavascriptOutputAbs(root)))
				}
				if err := b.emitEntryCSS(sub, jsOut, root); err != nil {
					return nil, err
				}
			}
		}
		merged.Files = append(merged.Files, sub.Files...)
		if out.Manifest {
			manifests = append(manifests, manifestTarget{out: out, manifest: sub.Manifest, pages: i == 0})
		}
		if merged.entry == "" {
			merged.entry = sub.entry
		}
		maps.Copy(merged.Manifest, sub.Manifest)
	}
	prevOutput := b.output
	b.output = outputs[0]
	err = b.emitAssetFiles(merged)
	if err == nil {
		err = b.emitPages(merged)
	}
	b.output = prevOutput
	if err != nil {
		return nil, err
	}
	for _, target := range manifests {
		if target.pages {
			for _, page := range b.pages {
				target.manifest[filepath.ToSlash(page.path)] = b.sources[filepath.ToSlash(page.path)]
			}
		}
		for _, file := range manifestOutput(target.out, target.manifest) {
			file.Path = b.uniqueOutputPath(file.Path)
			merged.Files = append(merged.Files, file)
		}
	}
	hookCtx := plugin.HookCtx{Context: ctx}
	var before []Output
	if len(opts.Plugins) > 0 {
		before = slices.Clone(merged.Files)
	}
	if err := applyGenerateBundle(opts.Plugins, hookCtx, merged); err != nil {
		return nil, err
	}
	remapRenamedOutputs(before, merged)
	if err := b.minifyFiles(merged); err != nil {
		return nil, err
	}
	return merged.finishResult(write)
}

// finishResult converts paths for the host and delivers files when a writer is set.
func (result *Result) finishResult(write OutputWriter) (*Result, error) {
	result.nativePaths()
	if write == nil {
		return result, nil
	}
	files := result.Files
	result.Files = nil
	for i := range files {
		file := files[i]
		files[i] = Output{}
		if err := write(file); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// nativePaths converts emitted slash paths to host separators for callers and os use.
func (result *Result) nativePaths() {
	if result == nil {
		return
	}
	for i := range result.Files {
		value := result.Files[i]
		if nv := filepath.Native(value.Path); nv != value.Path {
			value.Path = nv
		}
	}
	for key, value := range result.Manifest {
		if nv := filepath.Native(value); nv != value {
			result.Manifest[key] = value
		}
	}
	for key, value := range result.Sources {
		if nv := filepath.Native(value); nv != value {
			result.Sources[key] = value
		}
	}
}

func genCacheKey(s ...string) string {
	h := sha256.New()
	for i, v := range s {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(v))
	}
	return hex.EncodeToString(h.Sum(nil))
}

type unit struct {
	file   *ast.SourceFile
	code   string
	dts    string
	dtsMap *sourcemap.Map
	jsMap  *sourcemap.Map
	source string
	asset  bool
	json   bool
	// verbatim marks a module whose emit only reformatted the source, keeping its text and identity map.
	verbatim bool
}

type bundler struct {
	// assets, units, and loading are written while modules load, which happens on several goroutines.
	assets *concurrent.Map[string, *asset.Unit]
	cache  *cache.TranspileCache
	// chunkPaths maps module id -> relative chunk path for splitting.
	chunkPaths map[string]string
	// compilerOpts holds tsconfig options that affect emit and resolution.
	compilerOpts *core.CompilerOptions
	// linkedMaps are per-module source maps remapped through the last Link.
	linkedMaps map[string]*sourcemap.Map
	// loading names the modules a worker is currently loading, so a second request skips them.
	loading *concurrent.Map[string, struct{}]
	// outputPaths maps module id -> rendered output path so relative imports follow hashed names.
	outputPaths map[string]string
	// pages holds the parsed HTML entries, rendered once every module has an output path.
	pages []*htmlPage
	// entryCSS maps an output root to the stylesheet emitted for each app entry, so a page can link
	// the CSS its scripts imported.
	entryCSS map[string]map[string]string
	res      *resolve.Resolver
	// sources maps source paths to rendered output paths.
	sources map[string]string
	units   *concurrent.Map[string, *unit]
	// usedOutputPaths deduplicates rendered names across outputs deterministically.
	usedOutputPaths map[string]bool
	// walk collects the module loads in flight; it is joined before any stage reads the graph.
	walk *concurrent.ErrGroup
	// deps and asyncEdges memoize the resolved graph, which chunking and CSS both ask for.
	deps       map[string][]string
	asyncEdges map[string]map[string]bool
	ctx        context.Context
	// concurrency caps the workers; one means every stage runs inline.
	concurrency int
	format      Format
	// fs and cwd come from Options, defaulting to the OS file system and working directory.
	fs      vfs.FS
	mode    core.ResolutionMode
	outMode Mode
	cwd     string
	// linkingChunk is the chunk path currently being linked (empty for entry).
	linkingChunk string
	rootDir      string
	// transformKey fingerprints plugin transform settings once per build.
	transformKey string
	opts         Options
	output       OutputOptions
	// sourceMap keeps maps from transpile when any output needs them; each output still decides whether to emit them.
	sourceMap bool
}

// claim marks a module as being loaded, returning false when a worker already owns it. Skipping an
// owned module is also what keeps an import cycle legal: the owner loads it either way, and the
// caller must never wait, since two cycles could then wait on each other forever.
func (b *bundler) claim(id string) bool {
	claimed := false
	b.loading.Take(id, func(_ struct{}, exists bool) (struct{}, bool) {
		claimed = !exists
		return struct{}{}, false
	})
	return claimed
}

// load schedules one module and, once it is parsed, the modules it imports. A sequential build
// recurses inline so failures surface in a stable order; otherwise the work joins b.walk, which the
// caller joins before any stage reads the graph.
func (b *bundler) load(path string) error {
	id := modpath.ModuleID(path)
	if !b.claim(id) {
		return nil
	}
	// A module another worker already finished needs no second pass, which also keeps a plugin's
	// load hook from running twice for one file.
	if b.units.Has(id) {
		b.loading.Delete(id)
		return nil
	}
	if b.walk == nil {
		defer b.loading.Delete(id)
		return b.loadModule(id, path)
	}
	b.walk.Go(func() error {
		defer b.loading.Delete(id)
		return b.loadModule(id, path)
	})
	return nil
}

// loadModule reads and processes one module already claimed by this worker.
func (b *bundler) loadModule(id, path string) error {
	// Virtual asset ids (path?raw / path?url) are registered in onAsset.
	if strings.Contains(path, "?") {
		return fmt.Errorf("missing asset module %s", path)
	}
	abs, err := modpath.AbsPath(b.cwd, path)
	if err != nil {
		return err
	}
	path = abs
	if absID := modpath.ModuleID(path); absID != id {
		// The claim was made on the relative id; take the absolute one instead, so two spellings of
		// the same file cannot both load.
		b.loading.Delete(id)
		id = absID
		if !b.claim(id) {
			return nil
		}
		if b.units.Has(id) {
			b.loading.Delete(id)
			return nil
		}
	}

	hookCtx := plugin.HookCtx{Context: b.ctx}
	var src string
	var sourceText string
	loadedFromPlugin := false
	if code, ok, err := plugin.RunLoad(b.opts.Plugins, hookCtx, id); err != nil {
		return err
	} else if ok {
		src = code
		sourceText = code
		loadedFromPlugin = true
	} else {
		if !asset.SupportedSource(path) {
			return fmt.Errorf("unsupported module %s", path)
		}
		srcBytes, err := modpath.ReadFile(b.fs, path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		srcBytes = bytes.TrimPrefix(srcBytes, []byte{0xEF, 0xBB, 0xBF})
		src = string(srcBytes)
		sourceText = src
	}
	return b.processModule(id, path, src, sourceText, loadedFromPlugin)
}

// loadVirtual registers a module whose text did not come from the file system, such as an inline
// <script type="module"> extracted from a page. Its path only has to look like the file it stands for.
func (b *bundler) loadVirtual(path, text string) error {
	id := modpath.ModuleID(path)
	if !b.claim(id) {
		return nil
	}
	if b.units.Has(id) {
		b.loading.Delete(id)
		return nil
	}
	if b.walk == nil {
		defer b.loading.Delete(id)
		return b.processModule(id, path, text, text, false)
	}
	b.walk.Go(func() error {
		defer b.loading.Delete(id)
		return b.processModule(id, path, text, text, false)
	})
	return nil
}

// processModule parses, transpiles, transforms, and registers one module, then loads what it imports.
func (b *bundler) processModule(id, path, src, sourceText string, loadedFromPlugin bool) error {
	parsePath := path
	if loadedFromPlugin && modpath.Ext(path) == "" {
		parsePath = path + ".js"
	}

	if modpath.LowerExt(path) == ".json" {
		if !jsontext.Value(src).IsValid() {
			return fmt.Errorf("%s: invalid JSON", path)
		}
		payload := strings.TrimSpace(src)
		if b.outMode != ModeLib || b.format == FormatESM {
			name := modpath.BaseStem(path)
			if !jsedit.IsIdentifierName(name) {
				name = "data"
			}
			text := "const " + name + " = " + payload + ";\nexport default " + name + ";\n"
			b.units.Set(id, &unit{code: text, source: sourceText, json: true, dts: "declare const " + name + ": any;\nexport default " + name + ";\n"})
			return nil
		}
		b.units.Set(id, &unit{code: "module.exports = " + payload + ";\n", source: sourceText, json: true})
		return nil
	}

	file, err := parseSource(parsePath, src)
	if err != nil {
		return err
	}
	if err := errorFromDiagnostics(path, src, file.Diagnostics()); err != nil {
		return err
	}
	if modpath.IsJavaScriptSource(path) {
		if err := errorFromSyntaxDiagnostics(path, src, file.JSDiagnostics()); err != nil {
			return err
		}
	} else if err := errorFromDiagnostics(path, src, file.JSDiagnostics()); err != nil {
		return err
	}
	binder.BindSourceFile(file)
	if !modpath.IsJavaScriptSource(path) {
		if err := errorFromDiagnostics(path, src, file.BindDiagnostics()); err != nil {
			return err
		}
	}

	deps, err := b.depsFromSpecifiers(path, specifiers(file))
	if err != nil {
		return err
	}

	moduleKind := core.ModuleKindESNext
	if b.outMode == ModeLib && b.format == FormatCJS {
		moduleKind = core.ModuleKindCommonJS
	}
	sourceMapFlag := core.TSFalse
	if b.sourceMap {
		sourceMapFlag = core.TSTrue
	}
	emitOpts := b.transpileOptionsFor(moduleKind, sourceMapFlag)
	cacheKey := ""
	var js string
	var jsMap *sourcemap.Map
	cached := false
	if b.cache != nil {
		cacheKey = genCacheKey(path, src, emitOpts.Key(), b.transformKey)
		if ent, ok := b.cache.Get(cacheKey); ok {
			js = ent.JS
			jsMap, err = sourcemap.ParseMap(ent.Map)
			if err != nil {
				return fmt.Errorf("parse cached source map for %s: %w", path, err)
			}
			cached = true
		}
	}
	if !cached {
		out := transpile.TranspileModule(b.ctx, src, transpile.Options{
			FileName:          filepath.Base(path),
			CompilerOptions:   emitOpts.CompilerOptions(),
			ReportDiagnostics: true,
		})
		if out == nil {
			return fmt.Errorf("%s: transpile canceled", path)
		}
		if modpath.IsJavaScriptSource(path) {
			if err := errorFromSyntaxDiagnostics(path, src, out.Diagnostics); err != nil {
				return err
			}
		} else if err := errorFromDiagnostics(path, src, out.Diagnostics); err != nil {
			return err
		}
		js = jsedit.StripSourceMappingComment(jsedit.StripShebang(out.OutputText))
		jsMap, err = sourcemap.ParseMap(out.SourceMapText)
		if err != nil {
			return fmt.Errorf("parse source map for %s: %w", path, err)
		}
		if b.cache != nil && cacheKey != "" {
			b.cache.Put(cacheKey, cache.Entry{JS: js, Map: jsMap.JSON()})
		}
	}
	verbatim := false
	// Every later stage re-parses this text and trusts it, so a syntax error has to stop here;
	// the CommonJS library path below skips the verbatim check, not this one.
	emitted := jsedit.ParseEmittedJS(js)
	if err := errorFromDiagnostics(path, js, emitted.Diagnostics()); err != nil {
		return fmt.Errorf("parse emitted javascript: %w", err)
	}
	if b.outMode != ModeLib || moduleKind != core.ModuleKindCommonJS {
		// A CommonJS conversion makes the emitted text authoritative.
		if body, ok := b.verbatimModule(path, src, file, js, emitted); ok {
			// Keeping the source text preserves hand-minified code, comments, and formatting.
			js, jsMap, verbatim = body, nil, true
		}
	}

	// Plugins run before imports are collected, so plugin-added imports are bundled like any other.
	// A plugin map composes onto the transpile map to keep the module pointing at its source.
	js, jsMap, transformed, err := b.runTransform(id, sourceText, js, jsMap)
	if err != nil {
		return err
	}
	if transformed {
		// The text no longer matches the parsed AST or the source text.
		verbatim = false
		file = nil
	}
	specs, err := b.specifiersFromCode(path, js, transformed)
	if err != nil {
		return err
	}
	extra, err := b.depsFromSpecifiers(path, specs)
	if err != nil {
		return err
	}
	deps = append(deps, extra...)
	b.units.Set(id, &unit{code: js, source: sourceText, jsMap: jsMap, file: file, verbatim: verbatim})

	// A concurrent build hands each dependency to the walk group, so a wide graph loads in parallel;
	// a sequential one recurses here, which also makes a cycle end when the claim is already held.
	seen := make(map[string]bool, len(deps))
	for _, dep := range deps {
		if seen[dep] {
			continue
		}
		seen[dep] = true
		if err := b.load(dep); err != nil {
			return err
		}
	}
	return nil
}

// verbatimModule returns source text only when emit is a pure reprint; downleveling, format changes, or removed comments make emit load-bearing.
func (b *bundler) verbatimModule(path, src string, file *ast.SourceFile, emittedText string, emitted *ast.SourceFile) (string, bool) {
	if !modpath.IsJavaScriptSource(path) {
		return "", false
	}
	if b.compilerOpts != nil && b.compilerOpts.RemoveComments.IsTrue() {
		return "", false
	}
	body := jsedit.StripSourceMappingComment(src)
	if body == "" || strings.HasPrefix(body, "#!") {
		return "", false
	}
	parsed := file
	if body != src {
		parsed = jsedit.ParseEmittedJS(body)
		if len(parsed.Diagnostics()) > 0 {
			return "", false
		}
	}
	if !jsedit.SameTokens(body, parsed, emittedText, emitted) {
		return "", false
	}
	return body, true
}

func (b *bundler) resolve(importer, spec string) (resolved string, external bool, err error) {
	return b.res.Resolve(importer, spec)
}

func (b *bundler) onAsset(abs string, q asset.Query) error {
	kind, ok := asset.KindForPath(abs, q)
	if !ok {
		return nil
	}
	return b.loadAsset(abs, kind)
}

func (b *bundler) loadAsset(abs string, kind asset.Kind) error {
	id := asset.ModuleKey(abs, kind)
	if _, ok := b.assets.Get(id); ok {
		return nil
	}
	// Asset loading runs on whichever worker reaches the reference first, so the claim makes the
	// check-then-act above safe and keeps one file from being read twice.
	if !b.claim(id) {
		return nil
	}
	defer b.loading.Delete(id)
	if _, ok := b.assets.Get(id); ok {
		return nil
	}
	au, js, err := asset.Load(b.fs, abs, kind, b.rootDir, b.output.PublicPath, b.output.AssetFileNames)
	if err != nil {
		return err
	}
	b.assets.Set(id, au)
	b.units.Set(id, &unit{code: js, source: string(au.Data), asset: true, json: false})
	return nil
}

// emitAssetFiles writes the assets the graph loaded. A stylesheet is rewritten first, since the URLs
// inside it name more assets, and only then is everything written.
func (b *bundler) emitAssetFiles(result *Result) error {
	if result.Manifest == nil {
		result.Manifest = map[string]string{}
	}
	outRoot := b.outputRoot()
	if b.outMode != ModeApp {
		for _, id := range b.sortedAssetIDs() {
			if au := b.assetUnit(id); au.Kind == asset.CSS {
				if _, err := b.emitStyleFile(result, au, outRoot, b.styleURL(outRoot)); err != nil {
					return err
				}
			}
		}
	}
	// A second pass over a fresh key list, so the assets the stylesheets just registered are included.
	for _, id := range b.sortedAssetIDs() {
		au := b.assetUnit(id)
		if au.Kind == asset.CSS {
			// App mode concatenates the CSS into the entry stylesheet; the rest was written above.
			continue
		}
		if au.Kind == asset.Raw {
			result.Manifest[au.Source] = "(inline)"
			continue
		}
		dest := filepath.Join(outRoot, filepath.FromSlash(au.OutRel))
		result.Files = append(result.Files, Output{Path: dest, Data: string(au.Data)})
		result.Manifest[au.Source] = dest
	}
	return nil
}

// outputRoot returns the directory outputs are written under.
func (b *bundler) outputRoot() string {
	if b.output.OutDir != "" {
		return b.output.OutDir
	}
	if b.output.OutFile != "" {
		return filepath.Dir(b.output.OutFile)
	}
	return ""
}

func manifestOutput(out OutputOptions, manifest map[string]string) []Output {
	if len(manifest) == 0 {
		manifest = map[string]string{}
	}
	var buf bytes.Buffer
	if err := json.MarshalWrite(&buf, manifest, json.Deterministic(true), jsontext.WithIndent("  ")); err != nil {
		buf.Reset()
	}
	path := asset.ManifestPath(out.OutDir, out.OutFile)
	return []Output{{Path: path, Data: buf.String() + "\n"}}
}

// runTransform applies plugin transforms and reports whether the text changed.
// The chain composes onto the transpile map, so the module keeps pointing at its source.
func (b *bundler) runTransform(id, sourceText, code string, mapData *sourcemap.Map) (string, *sourcemap.Map, bool, error) {
	if len(b.opts.Plugins) == 0 {
		return code, mapData, false, nil
	}
	hookCtx := plugin.HookCtx{Context: b.ctx}
	out, outMap, err := plugin.RunTransform(b.opts.Plugins, hookCtx, code, sourceText, id, mapData)
	if err != nil {
		return "", nil, false, err
	}
	// The run hands back the map it was given when no hook supplied one, so an unchanged pointer means neither the text nor the map moved.
	if out == code && outMap == mapData {
		return code, mapData, false, nil
	}
	if mapData.IsZero() && !outMap.IsZero() {
		// A verbatim module has no transpile map, so only the file name needs retargeting.
		outMap = sourcemap.RetargetSourceMap(outMap, "", id, sourceText, "", "")
	}
	return out, outMap, out != code, nil
}

// specifiersFromCode lists emitted imports; plugin output is checked so a syntax error cannot silently drop imports.
func (b *bundler) specifiersFromCode(path, code string, strict bool) ([]string, error) {
	parsed := jsedit.ParseEmittedJS(code)
	if strict {
		if err := errorFromDiagnostics(path, code, parsed.Diagnostics()); err != nil {
			return nil, fmt.Errorf("parse plugin output: %w", err)
		}
	}
	return specifiers(parsed), nil
}

func (b *bundler) depsFromSpecifiers(importer string, specs []string) ([]string, error) {
	var deps []string
	seen := map[string]bool{}
	for _, spec := range specs {
		resolved, external, err := b.resolve(importer, spec)
		if err != nil {
			return nil, err
		}
		if external || seen[resolved] {
			continue
		}
		seen[resolved] = true
		deps = append(deps, resolved)
	}
	return deps, nil
}

func parseSource(path, src string) (*ast.SourceFile, error) {
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(path)
	if !ok {
		return nil, fmt.Errorf("invalid path %s", path)
	}
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: rooted,
		PathKey:  tspath.CaseSensitive.PathKey(tspath.RootedPath(rooted)),
	}, src, core.EnsureScriptKindFromFileName(rooted)), nil
}

func (o Options) absRoots(cwd string) ([]string, error) {
	raw := o.Entries
	if len(raw) == 0 {
		return nil, fmt.Errorf("missing entry file")
	}
	seen := map[string]bool{}
	var roots []string
	for _, path := range raw {
		abs, err := modpath.AbsPath(cwd, path)
		if err != nil {
			return nil, err
		}
		id := modpath.ModuleID(abs)
		if seen[id] {
			continue
		}
		seen[id] = true
		roots = append(roots, abs)
	}
	return roots, nil
}

func normalizeFormat(format Format) (Format, error) {
	switch format {
	case "", FormatESM:
		return FormatESM, nil
	case FormatCJS:
		return FormatCJS, nil
	case FormatIIFE:
		return FormatIIFE, nil
	case FormatUMD:
		return FormatUMD, nil
	default:
		return "", fmt.Errorf("unsupported format %q (use %s, %s, %s, or %s)", format, FormatESM, FormatCJS, FormatIIFE, FormatUMD)
	}
}

// ParseJSX maps the public jsx mode string to the compiler enum.
func ParseJSX(value string) (core.JsxEmit, error) {
	return jsxEmit(JSX(value))
}

func jsxEmit(mode JSX) (core.JsxEmit, error) {
	switch mode {
	case "", JSXReact:
		return core.JsxEmitReact, nil
	case JSXAutomatic:
		return core.JsxEmitReactJSX, nil
	case JSXReactJSXDev:
		return core.JsxEmitReactJSXDev, nil
	case JSXPreserve:
		return core.JsxEmitPreserve, nil
	case JSXReactNative:
		return core.JsxEmitReactNative, nil
	default:
		return core.JsxEmitNone, fmt.Errorf("unsupported jsx mode %q (use %s, %s, %s, %s, or %s)", mode, JSXReact, JSXAutomatic, JSXReactJSXDev, JSXPreserve, JSXReactNative)
	}
}

func errorFromDiagnostics(path, src string, diags []*ast.Diagnostic) error {
	return errorFromDiagnosticsFiltered(path, src, diags, nil)
}

// errorFromSyntaxDiagnostics ignores semantic diagnostics because JavaScript is transformed, not type checked.
func errorFromSyntaxDiagnostics(path, src string, diags []*ast.Diagnostic) error {
	return errorFromDiagnosticsFiltered(path, src, diags, func(d *ast.Diagnostic) bool {
		return d.Code() < 2000
	})
}

// transpileOptionsFor collects emit-affecting options; compileropts shares one definition for options and cache fingerprint.
func (b *bundler) transpileOptionsFor(moduleKind core.ModuleKind, sourceMap core.Tristate) compileropts.Transpile {
	return compileropts.NewTranspile(moduleKind, b.compilerOpts.Target, b.compilerOpts.Jsx, sourceMap, b.compilerOpts)
}

func (b *bundler) transpileCompilerOptions(moduleKind core.ModuleKind, sourceMap core.Tristate) *core.CompilerOptions {
	return b.transpileOptionsFor(moduleKind, sourceMap).CompilerOptions()
}

func errorFromDiagnosticsFiltered(path, src string, diags []*ast.Diagnostic, keep func(*ast.Diagnostic) bool) error {
	var b strings.Builder
	n := 0
	for _, d := range diags {
		if d == nil || d.Category() != diagnostics.CategoryError {
			continue
		}
		if keep != nil && !keep(d) {
			continue
		}
		if n > 0 {
			b.WriteByte('\n')
		}
		line, col := lineCol(src, d.Pos())
		fmt.Fprintf(&b, "%s:%d:%d: TS%d: %s", path, line, col, d.Code(), d.Localize(locale.Default))
		n++
	}
	if n == 0 {
		return nil
	}
	return fmt.Errorf("%s", b.String())
}

func lineCol(src string, pos int) (int, int) {
	if pos < 0 {
		pos = 0
	}
	if pos > len(src) {
		pos = len(src)
	}
	line, col := 1, 1
	for i := 0; i < pos; i++ {
		if src[i] == '\n' {
			line++
			col = 1
			continue
		}
		col++
	}
	return line, col
}

func combineResolveHook(ctx context.Context, plugins []plugin.Plugin, user func(importer, specifier string) (resolved string, ok bool, err error)) func(importer, spec string) (string, bool, bool, error) {
	hookCtx := plugin.HookCtx{Context: ctx}
	return func(importer, spec string) (string, bool, bool, error) {
		id, external, ok, err := plugin.RunResolve(plugins, hookCtx, spec, importer)
		if err != nil || ok {
			return id, external, ok, err
		}
		if user != nil {
			path, uok, uerr := user(importer, spec)
			return path, false, uok, uerr
		}
		return "", false, false, nil
	}
}

// remapRenamedOutputs points Sources and Manifest at the name a plugin gave a file it moved, so a hook
// that hashes or renames outputs leaves no stale path behind. Content is the only link left once the old
// name is gone, and a file whose text the hook also edited cannot be matched.
func remapRenamedOutputs(before []Output, result *Result) {
	if len(before) == 0 {
		return
	}
	present := make(map[string]bool, len(result.Files))
	byData := make(map[string]string, len(result.Files))
	for _, file := range result.Files {
		present[file.Path] = true
		if file.Data == "" {
			continue
		}
		if _, seen := byData[file.Data]; !seen {
			byData[file.Data] = file.Path
		}
	}
	renames := map[string]string{}
	for _, file := range before {
		if file.Data == "" || present[file.Path] {
			continue
		}
		if moved, ok := byData[file.Data]; ok && moved != file.Path {
			renames[file.Path] = moved
		}
	}
	if len(renames) == 0 {
		return
	}
	for key, value := range result.Sources {
		if moved, ok := renames[value]; ok {
			result.Sources[key] = moved
		}
	}
	for key, value := range result.Manifest {
		if moved, ok := renames[value]; ok {
			result.Manifest[key] = moved
		}
	}
}

func applyGenerateBundle(plugins []plugin.Plugin, ctx plugin.HookCtx, result *Result) error {
	if len(plugins) == 0 {
		return nil
	}
	files := make([]plugin.File, len(result.Files))
	for i, f := range result.Files {
		files[i] = plugin.File{Path: f.Path, Data: f.Data}
	}
	out, err := plugin.RunGenerateBundle(plugins, ctx, files)
	if err != nil {
		return err
	}
	result.Files = result.Files[:0]
	for _, f := range out {
		result.Files = append(result.Files, Output{Path: f.Path, Data: f.Data})
	}
	if result.entry != "" {
		for _, f := range result.Files {
			if modpath.IsJavaScriptOutput(f.Path) {
				result.entry = f.Data
				break
			}
		}
	}
	return nil
}

func unitPaths(b *bundler, entry string) []string {
	paths := []string{entry}
	for id := range b.units.Iterator() {
		paths = append(paths, filepath.FromSlash(id))
	}
	return paths
}
