package bundler

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/startracex/properpack/pkg/asset"
	"github.com/startracex/properpack/pkg/cache"
	"github.com/startracex/properpack/pkg/compileropts"
	"github.com/startracex/properpack/pkg/define"
	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/link"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/output"
	"github.com/startracex/properpack/pkg/plugin"
	"github.com/startracex/properpack/pkg/resolve"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/properpack/pkg/transform"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/binder"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/parser"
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
	// CompilerOptions holds tsconfig options affecting emit and resolution;
	// the bundler owns module kind, target defaults, JSX defaults, and source maps.
	CompilerOptions *core.CompilerOptions
	// Define replaces free identifiers and process.env.* while modules load, before any output is emitted.
	Define map[string]string
	// Resolve supplies the resolved file for a specifier; return ok=false to keep the built-in resolver.
	// Modules load on several workers, so it is called concurrently and must be safe for that.
	Resolve func(importer, specifier string) (resolved string, ok bool, err error)
	// BaseURL stands in for the removed tsconfig "baseUrl" option so old configs still resolve bare specifiers.
	BaseURL resolve.BaseURLFallback
	// FS reads sources, assets, and resolver probes; nil uses the OS file system, virtual builds supply their own.
	// It is read from several workers at once, so a supplied file system must be safe for concurrent use.
	FS vfs.FS
	// Mode selects app or lib layout.
	// It is required for a plain source entry, and defaults to app when an entry is an HTML page.
	Mode Mode
	// CacheDir stores content-hashed transpile results relative to CWD through FS; empty disables the cache.
	CacheDir string
	// DepsCacheDir caches transpiled modules under node_modules only; empty disables it.
	DepsCacheDir string
	// CWD resolves relative entry and display paths; a wasm build may need to supply it.
	CWD string
	// RootDir bases paths under the output directory;
	// it falls back to tsconfig rootDir, then the entries' deepest shared directory.
	RootDir string
	// Conditions appends package.json "exports" conditions; import/require, default, and module are always included.
	Conditions []string
	// Drop removes console.* calls and/or debugger statements ("console", "debugger").
	Drop []string
	// Minify shrinks every emitted JavaScript and CSS file, keeping JavaScript source maps aligned.
	Minify bool
	// Entries lists root files; the first is the primary entry, and library mode emits every root and its imported modules.
	Entries []string
	// External package names or specifiers are left as import/require calls.
	External []string
	// Outputs lists Rollup-style emit targets sharing one loaded module graph.
	Outputs []OutputOptions
	// Plugins run Init/Resolve/Load/Transform/Generate hooks; Init runs before normalization,
	// resolve/load take the first ok, and the remaining hooks chain in order.
	Plugins []plugin.Plugin
	// Bundle keeps bare package imports inside library-mode output.
	Bundle bool
	// Concurrency caps the workers used for loading modules, rewriting them, and minifying output.
	// Zero means one worker per CPU; a negative value or 1 runs every stage inline, in a fixed order.
	Concurrency int
}

// Bundle returns the entry JavaScript; use Generate to also get declarations and source maps.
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
	// Manifest maps each input path to the file the build emitted for it.
	Manifest map[string]string
	// Sources maps absolute source paths (slash separated) to emitted files.
	Sources map[string]string
	entry   string
	// Files is empty when Build delivered the files to its writer.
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

// OutputWriter receives one emitted file from Build.
type OutputWriter func(Output) error

// Generate reads Entries and returns the JavaScript, declarations, and source maps.
func Generate(ctx context.Context, opts Options) (*Result, error) {
	return build(ctx, opts, nil)
}

// Build builds and passes every emitted file to write instead of returning its contents.
// Generate still sees the complete file set; Result.Files is empty afterwards.
func Build(ctx context.Context, opts Options, write OutputWriter) (*Result, error) {
	if write == nil {
		return nil, errors.New("bundler: nil output writer")
	}
	return build(ctx, opts, write)
}

// InitPlugin wraps a typed configuration hook for Options.Plugins.
// plugin.Plugin cannot depend on this package, so Init carries the options as any.
func InitPlugin(fn func(ctx context.Context, opts Options) (Options, error)) plugin.Plugin {
	return plugin.Plugin{Init: func(ctx context.Context, value any) (any, error) {
		opts, ok := value.(Options)
		if !ok {
			return nil, fmt.Errorf("bundler: Init received %T, want bundler.Options", value)
		}
		return fn(ctx, opts)
	}}
}

func build(ctx context.Context, opts Options, write OutputWriter) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts, err := plugin.RunInit(opts.Plugins, ctx, opts)
	if err != nil {
		return nil, err
	}
	outputs, err := opts.normalizedOutputs()
	if err != nil {
		return nil, err
	}
	b, roots, err := loadGraph(ctx, opts, outputs)
	if err != nil {
		return nil, err
	}
	merged, err := b.produce(outputs, roots)
	if err != nil {
		return nil, err
	}
	return merged.finishResult(write)
}

// produce emits every output of the loaded graph and returns the whole file set.
// The graph is read-only here, so one loaded graph can produce its outputs again.
func (b *bundler) produce(outputs []OutputOptions, roots []string) (*Result, error) {
	state := newEmitState()
	merged := &Result{Manifest: map[string]string{}}
	mangleTopLevel := map[string]struct{}{}
	// manifestTarget defers one manifest write until the pages are emitted, so a page is listed in it.
	type manifestTarget struct {
		out      OutputOptions
		manifest map[string]string
		pages    bool
	}
	var manifests []manifestTarget
	// Outputs that shape the same files differ only by the directory they write to,
	// so the first one's files serve the rest instead of a second pass over the graph.
	emitted := map[contentShape]*emittedOutput{}
	for i, out := range outputs {
		key, shaped := out.contentShape(b.compilerOpts)
		var sub *Result
		if shaped {
			if prev, ok := emitted[key]; ok {
				if rebased, ok := rebaseResult(prev.result, prev.root, outputRootOf(out)); ok {
					sub = rebased
				}
			}
		}
		if sub == nil {
			var err error
			sub, err = b.emitOutput(state, out, roots)
			if err != nil {
				return nil, err
			}
		}
		if shaped {
			emitted[key] = &emittedOutput{result: sub, root: outputRootOf(out)}
		}
		if out.Manifest {
			manifests = append(manifests, manifestTarget{out: out, manifest: sub.Manifest, pages: i == 0})
		}
		for _, f := range sub.Files {
			if out.Format != FormatIIFE {
				mangleTopLevel[f.Path] = struct{}{}
			}
		}
		merged.Files = append(merged.Files, sub.Files...)
		if merged.entry == "" {
			merged.entry = sub.entry
		}
		maps.Copy(merged.Manifest, sub.Manifest)
	}
	// Pages describe the whole build rather than one output, so they are rendered once.
	base := b.newEmitter(state, outputs[0])
	// Pages join the file set before the hook runs, so a plugin can rewrite a page and the manifest lists it.
	if err := base.emitPages(merged); err != nil {
		return nil, err
	}
	base.merge()
	for _, target := range manifests {
		if target.pages {
			for _, page := range b.pages {
				target.manifest[filepath.ToSlash(page.path)] = base.sources[filepath.ToSlash(page.path)]
			}
		}
		for _, file := range manifestOutput(target.out, target.manifest) {
			file.Path = base.uniqueOutputPath(file.Path)
			merged.Files = append(merged.Files, file)
		}
	}
	merged.Sources = state.mergedSources()
	if err := b.minifyFiles(merged, mangleTopLevel, shareMinifyOutputs(outputs)); err != nil {
		return nil, err
	}
	if err := applyGenerate(b.opts.Plugins, b.ctx, merged); err != nil {
		return nil, err
	}
	return merged, nil
}

// emitOutput produces one output's files from the loaded graph.
func (b *bundler) emitOutput(state *emitState, out OutputOptions, roots []string) (*Result, error) {
	e := b.newEmitter(state, out)
	sub, err := e.emit(roots)
	if err != nil {
		return nil, err
	}
	// Only single-file output emits entry CSS here; split builds do it in emitSplit.
	// Entry CSS runs before the asset files so the URLs it rewrites are part of the emitted set.
	if b.outMode == ModeApp && out.OutDir == "" {
		for _, root := range roots {
			if err := e.emitEntryCSS(sub, out.OutFile, root); err != nil {
				return nil, err
			}
		}
	}
	// Assets carry this output's public path and name pattern, so each output writes its own copies.
	if err := e.emitAssetFiles(sub); err != nil {
		return nil, err
	}
	e.merge()
	return sub, nil
}

// finishResult converts paths for the host and delivers files when a writer is set.
func (result *Result) finishResult(write OutputWriter) (*Result, error) {
	if err := result.settleRepeats(); err != nil {
		return nil, err
	}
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

// settleRepeats keeps one copy of a file that more than one output produced.
// Outputs that share a directory and a name pattern render the same asset to the same path,
// and writing it twice is only wasted work.
// Two outputs that disagree about the bytes at a path cannot both be honored, though:
// the writer keeps whichever copy came last, so an output would lose its file without a word.
// The build reports that instead.
func (result *Result) settleRepeats() error {
	if len(result.Files) < 2 {
		return nil
	}
	at := make(map[string]int, len(result.Files))
	kept := result.Files[:0]
	for _, file := range result.Files {
		if first, ok := at[file.Path]; ok {
			if kept[first].Data == file.Data {
				continue
			}
			return fmt.Errorf("bundler: two outputs write different contents to %s", file.Path)
		}
		at[file.Path] = len(kept)
		kept = append(kept, file)
	}
	for i := len(kept); i < len(result.Files); i++ {
		result.Files[i] = Output{}
	}
	result.Files = kept
	return nil
}

// emittedOutput is one output's files, kept so a later output that shapes the same files can copy them.
type emittedOutput struct {
	result *Result
	root   string
}

// rebaseResult copies prev's files under another output's root.
// Two outputs that shape the same files differ only by where they write them,
// so the text and the relative paths are the same and only the directory changes.
// It reports false when a path lands outside the root, which a name pattern can ask for;
// the caller then emits that output itself.
func rebaseResult(prev *Result, from, to string) (*Result, bool) {
	if from == to {
		return &Result{Files: slices.Clone(prev.Files), Manifest: maps.Clone(prev.Manifest), entry: prev.entry}, true
	}
	files := make([]Output, len(prev.Files))
	for i, file := range prev.Files {
		path, ok := rebasePath(from, to, file.Path)
		if !ok {
			return nil, false
		}
		files[i] = Output{Path: path, Data: file.Data}
	}
	manifest := make(map[string]string, len(prev.Manifest))
	for src, out := range prev.Manifest {
		// A raw import leaves no file of its own, so its marker is not a path to move.
		if out == manifestInline {
			manifest[src] = out
			continue
		}
		path, ok := rebasePath(from, to, out)
		if !ok {
			return nil, false
		}
		manifest[src] = path
	}
	return &Result{Files: files, Manifest: manifest, entry: prev.entry}, true
}

// rebasePath moves p from one output root to another, keeping the relative path.
func rebasePath(from, to, p string) (string, bool) {
	if from != "" {
		rel, err := filepath.Rel(from, p)
		if err != nil || escapesRoot(rel) {
			return "", false
		}
		return filepath.Join(to, rel), true
	}
	// Without a root every path is already relative to the working directory.
	v := filepath.ToSlash(p)
	if v == "" || v == "." {
		return p, true
	}
	if filepath.IsAbs(v) || escapesRoot(v) {
		return "", false
	}
	return filepath.Join(to, v), true
}

// escapesRoot reports whether a relative path leaves the directory it starts from.
func escapesRoot(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, "../")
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
	return output.ContentHash(strings.Join(s, "\x00"))
}

// unit is one loaded module or asset.
type unit struct {
	file   *ast.SourceFile
	code   string
	dts    string
	jsMap  *sourcemap.Map
	source string
	// deps names the modules this one imports, so a rebuild can visit them without parsing it again.
	deps []string
	// defined marks a module the define/drop rewrite already ran on,
	// which a rebuild keeps instead of rewriting it twice.
	defined bool
	// assetData is an asset's bytes as a string,
	// converted once at load so every output and page that writes the file shares the copy.
	// It is empty for a module, whose text is in code.
	assetData string
	asset     bool
	// verbatim marks a module whose emit only reformatted the source, keeping its text and identity map.
	verbatim bool
}

// unit returns a loaded module, or nil when it is absent.
func (b *bundler) unit(id string) *unit {
	u, _ := b.units.Get(id)
	return u
}

// assetUnit returns a loaded asset, or nil when it is absent.
func (b *bundler) assetUnit(id string) *asset.Unit {
	au, _ := b.assets.Get(id)
	return au
}

// assetText returns the text of a URL asset,
// which the build shares between every output and page that writes the file.
// It is empty for a stylesheet, which is rewritten, and for a raw import,
// which is inlined into the module.
func (b *bundler) assetText(id string) string {
	u, _ := b.units.Get(id)
	if u == nil {
		return ""
	}
	return u.assetData
}

// unitIDs lists the loaded module ids in sorted order.
func (b *bundler) unitIDs() []string {
	ids := make([]string, 0, b.units.Len())
	for id := range b.units.Iterator() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// graphCache memoizes the resolved dependency graph.
// Both values are evaluated on first use and never written again,
// so a stage that needs them reads the bundler without changing it.
type graphCache struct {
	deps       func() map[string][]string
	asyncEdges func() map[string]map[string]bool
}

// bundler holds one loaded module graph.
// Every field is set before any output is emitted and left alone afterwards,
// so several outputs can read it at once.
type bundler struct {
	ctx          context.Context
	opts         Options
	fs           vfs.FS
	cwd          string
	rootDir      string
	outMode      Mode
	mode         core.ResolutionMode
	compilerOpts *core.CompilerOptions
	// sourceMap keeps maps from transpile when any output needs them; each output still decides whether to emit them.
	sourceMap bool
	// concurrency caps the workers; one means every stage runs inline.
	concurrency int
	// loadFormat is the module format the graph is parsed for; each output links to its own format.
	loadFormat Format
	cache      *cache.TranspileCache
	// depsCache serves node_modules modules and cache serves the rest.
	depsCache *cache.TranspileCache
	// redefine applies this build's define/drop rules, compiled once.
	redefine *define.Rewriter
	// prev is the graph a rebuild reuses unchanged modules from; it is nil once the walk is joined.
	prev *bundler
	// pages holds the parsed HTML entries, rendered once every module has an output path.
	pages []*htmlPage
	res   *resolve.Resolver
	// units and assets are written while the graph loads, which happens on several goroutines,
	// and read-only once the walk is joined.
	units  *concurrent.Map[string, *unit]
	assets *concurrent.Map[string, *asset.Unit]
	// loading names the modules a worker is currently loading, so a second request skips them.
	loading *concurrent.Map[string, struct{}]
	// assetLoads makes one read per asset: an asset has no dependencies,
	// so a second caller waits for the first instead of skipping it,
	// which keeps a page and a module from racing for one file.
	assetLoads *concurrent.Map[string, *assetLoad]
	// inputs names every file the walk read, including the ones a failed build stopped at,
	// so a watcher can poll them and a rebuild can start again from the same list.
	inputs *concurrent.Map[string, struct{}]
	// walk collects the module loads in flight; it is joined before any stage reads the graph.
	walk *concurrent.ErrGroup
	// linkCache reuses the file-system lookups linking makes,
	// which a split build would otherwise repeat for every file it links from the graph.
	linkCache *link.Cache
	// parseCache reuses module parse trees across outputs and rebuilds.
	parseCache *link.ParseCache
	// graph and types are evaluated on first use and read-only afterwards.
	graph graphCache
	types func() declared
}

// assetLoad carries the one read of an asset, so every caller sees its result.
type assetLoad struct {
	once sync.Once
	err  error
}

// declared is the types every module emits.
// The text depends on the sources and the compiler options alone,
// so one evaluation serves every output; whether an output keeps the map is its own choice.
type declared struct {
	byID map[string]declaration
	err  error
}

// emitState is what every output of a build contributes to: the emitted path of each source,
// the stylesheet each entry emitted, and the rendered names already taken. Outputs publish into it,
// so a later stage sees every file and no output depends on running before another.
type emitState struct {
	mu              sync.Mutex
	sources         map[string]string
	usedOutputPaths map[string]bool
	entryCSS        map[string]map[string]string
}

func newEmitState() *emitState {
	return &emitState{
		sources:         map[string]string{},
		usedOutputPaths: map[string]bool{},
		entryCSS:        map[string]map[string]string{},
	}
}

// snapshot copies the published state, so one output can read and extend it without holding the lock.
func (s *emitState) snapshot() (map[string]string, map[string]map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entryCSS := make(map[string]map[string]string, len(s.entryCSS))
	for root, css := range s.entryCSS {
		entryCSS[root] = maps.Clone(css)
	}
	return maps.Clone(s.sources), entryCSS
}

// publish adds what one output emitted. A source keeps the path the first output gave it,
// because a page is written under the first output's root and has to link to files beside it.
func (s *emitState) publish(sources map[string]string, entryCSS map[string]map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, value := range sources {
		if _, ok := s.sources[key]; !ok {
			s.sources[key] = value
		}
	}
	for root, css := range entryCSS {
		dst := s.entryCSS[root]
		if dst == nil {
			dst = map[string]string{}
			s.entryCSS[root] = dst
		}
		maps.Copy(dst, css)
	}
}

// mergedSources returns the emitted path of every source, which is what a finished build reports.
func (s *emitState) mergedSources() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.sources)
}

// reserve claims a rendered output name for the whole build,
// appending a counter when an earlier output already took it.
// Reserving on the shared state keeps two outputs from picking one name.
func (s *emitState) reserve(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.usedOutputPaths[path] {
		s.usedOutputPaths[path] = true
		return path
	}
	ext := modpath.Ext(path)
	stem := modpath.Stem(path)
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, i, ext)
		if !s.usedOutputPaths[candidate] {
			s.usedOutputPaths[candidate] = true
			return candidate
		}
	}
}

// declaration is one module's emitted types. It is kept beside the unit rather than on it,
// so an output that emits declarations never forces them on one that does not.
type declaration struct {
	text  string
	tsMap *sourcemap.Map
}

// emitter is one output's view of a build.
// An emit method reads the bundler and writes only to this struct or to the shared emitState,
// so outputs never change the graph or each other.
type emitter struct {
	*bundler
	state  *emitState
	output OutputOptions
	// chunkPaths maps module id -> relative chunk path, which a chunk import resolves through.
	chunkPaths map[string]string
	// outputPaths maps module id -> rendered output path so relative imports follow hashed names.
	outputPaths map[string]string
	// mods is the link input, rendered once for this output and reused by every chunk it links.
	mods map[string]link.Module
	// declarations holds the emitted types of each module, filled once when this output wants them.
	declarations map[string]declaration
	// sources and entryCSS are this output's own contributions, published by merge.
	sources  map[string]string
	entryCSS map[string]map[string]string
	// displayRoot is the base a split output names module sections from, fixed before its files link.
	displayRoot string
}

// newEmitter gives one output private copies of everything it may change and a handle on the state every output publishes into.
func (b *bundler) newEmitter(state *emitState, out OutputOptions) *emitter {
	sources, entryCSS := state.snapshot()
	return &emitter{
		bundler:      b,
		state:        state,
		output:       out,
		chunkPaths:   map[string]string{},
		outputPaths:  map[string]string{},
		declarations: map[string]declaration{},
		sources:      sources,
		entryCSS:     entryCSS,
	}
}

// merge publishes the files and rendered names this output contributed.
// Sources and stylesheets are keyed by source path, so outputs publish in any order.
func (e *emitter) merge() {
	e.state.publish(e.sources, e.entryCSS)
}

// linkContext is what one Link call needs beyond the graph:
// the module format, the chunk its imports resolve from, and which modules it reads as internal.
// Passing them keeps the emitter free of link-time state,
// so several chunks link without saving and restoring fields.
type linkContext struct {
	format Format
	chunk  string
	// internal names the modules this file contains; nil means all of them.
	internal map[string]bool
}

// claim marks a module as being loaded, returning false when a worker already owns it.
// Skipping an owned module is also what keeps an import cycle legal: the owner loads it either way,
// and the caller must never wait, since two cycles could then wait on each other forever.
func (b *bundler) claim(id string) bool {
	claimed := false
	b.loading.Take(id, func(_ struct{}, exists bool) (struct{}, bool) {
		claimed = !exists
		return struct{}{}, false
	})
	return claimed
}

// load schedules one module and, once it is parsed, the modules it imports.
// A sequential build recurses inline so failures surface in a stable order;
// otherwise the work joins b.walk, which the caller joins before any stage reads the graph.
func (b *bundler) load(path string) error {
	id := modpath.ModuleID(path)
	if !b.claim(id) {
		return nil
	}
	// A module another worker already finished needs no second pass,
	// which also keeps a plugin's load hook from running twice for one file.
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

// loadModule reads a module claimed by this worker and hands its text to processModule.
func (b *bundler) loadModule(id, path string) error {
	// An asset module is registered while the import that names it is resolved.
	// A rebuild reuses an unchanged importer without resolving again, so its assets come back here.
	if reused, err := b.reloadAsset(id); reused {
		return err
	}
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
		// The claim was made on the relative id; take the absolute one instead,
		// so two spellings of the same file cannot both load.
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
	b.inputs.Set(id, struct{}{})

	hookCtx := b.ctx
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
	// A rebuild keeps the module the last build transpiled when its text did not change.
	// Its dependencies are still walked, so the graph reaches exactly what the output needs.
	if b.keepsUnit(id, sourceText) {
		return b.reuseUnit(id)
	}
	return b.processModule(id, path, src, sourceText, loadedFromPlugin)
}

// loadVirtual registers a module whose text did not come from the file system,
// such as an inline <script type="module"> extracted from a page.
// Its path only has to look like the file it stands for.
func (b *bundler) loadVirtual(path, text string) error {
	id := modpath.ModuleID(path)
	if !b.claim(id) {
		return nil
	}
	if b.units.Has(id) {
		b.loading.Delete(id)
		return nil
	}
	load := func() error {
		if b.keepsUnit(id, text) {
			return b.reuseUnit(id)
		}
		return b.processModule(id, path, text, text, false)
	}
	if b.walk == nil {
		defer b.loading.Delete(id)
		return load()
	}
	b.walk.Go(func() error {
		defer b.loading.Delete(id)
		return load()
	})
	return nil
}

// keepsUnit reports whether the previous build already holds id, loaded from the same text.
func (b *bundler) keepsUnit(id, text string) bool {
	if b.prev == nil {
		return false
	}
	old, ok := b.prev.units.Get(id)
	return ok && !old.asset && old.source == text
}

// reuseUnit takes a module the previous build transpiled and walks its dependencies,
// which is the whole visit an unchanged module needs.
func (b *bundler) reuseUnit(id string) error {
	old, ok := b.prev.units.Get(id)
	if !ok {
		return fmt.Errorf("missing module %s", id)
	}
	b.units.Set(id, old)
	for _, dep := range old.deps {
		if err := b.load(dep); err != nil {
			return err
		}
	}
	return nil
}

// reloadAsset registers an asset module from the previous build again,
// reading the file it stands for so a changed asset is not carried over.
// It reports whether id was an asset the previous build loaded.
func (b *bundler) reloadAsset(id string) (bool, error) {
	if b.prev == nil {
		return false, nil
	}
	old, ok := b.prev.units.Get(id)
	if !ok || !old.asset {
		return false, nil
	}
	au, ok := b.prev.assets.Get(id)
	if !ok {
		return true, fmt.Errorf("missing asset %s", id)
	}
	return true, b.readAsset(id, au.Source, au.Kind)
}

// processModule parses, transpiles, transforms, and registers one module, then loads what it imports.
func (b *bundler) processModule(id, path, src, sourceText string, loadedFromPlugin bool) error {
	// A canceled build stops before the next module instead of parsing and emitting the whole graph.
	if err := ctxErr(b.ctx); err != nil {
		return err
	}
	parsePath := path
	if loadedFromPlugin && modpath.Ext(path) == "" {
		parsePath = path + ".js"
	}

	if modpath.LowerExt(path) == ".json" {
		if !jsontext.Value(src).IsValid() {
			return fmt.Errorf("%s: invalid JSON", path)
		}
		payload := strings.TrimSpace(src)
		if b.outMode != ModeLib || b.loadFormat == FormatESM {
			name := modpath.BaseStem(path)
			if !jsedit.IsIdentifierName(name) {
				name = "data"
			}
			text := "const " + name + " = " + payload + ";\nexport default " + name + ";\n"
			b.units.Set(id, &unit{code: text, source: sourceText, dts: "declare const " + name + ": any;\nexport default " + name + ";\n"})
			return nil
		}
		b.units.Set(id, &unit{code: "module.exports = " + payload + ";\n", source: sourceText})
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
	if b.outMode == ModeLib && b.loadFormat == FormatCJS {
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
	store := b.moduleCache(path)
	if store != nil {
		// The entry is the transpile result alone: plugins, define and drop rewrite the text after this point,
		// so they are not part of the key, and their input already reaches it as src or path.
		cacheKey = genCacheKey(path, src, emitOpts.Key())
		if ent, ok := store.Get(cacheKey); ok {
			js = ent.JS
			jsMap, err = sourcemap.ParseMap(ent.Map)
			if err != nil {
				return fmt.Errorf("parse cached source map for %s: %w", path, err)
			}
			cached = true
		}
	}
	if !cached {
		emitted, err := transform.Emit(b.ctx, path, src, emitOpts.CompilerOptions())
		if err != nil {
			return err
		}
		js = emitted.Code
		jsMap, err = sourcemap.ParseMap(emitted.Map)
		if err != nil {
			return fmt.Errorf("parse source map for %s: %w", path, err)
		}
		if store != nil && cacheKey != "" {
			store.Put(cacheKey, cache.Entry{JS: js, Map: jsMap.JSON()})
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
	// The dependencies are recorded on the unit, so a rebuild can walk them without parsing this module again.
	seen := make(map[string]bool, len(deps))
	unique := deps[:0]
	for _, dep := range deps {
		if seen[dep] {
			continue
		}
		seen[dep] = true
		unique = append(unique, dep)
	}
	b.units.Set(id, &unit{code: js, source: sourceText, jsMap: jsMap, file: file, verbatim: verbatim, deps: unique})

	// A concurrent build hands each dependency to the walk group, so a wide graph loads in parallel;
	// a sequential one recurses here, which also makes a cycle end when the claim is already held.
	for _, dep := range unique {
		if err := b.load(dep); err != nil {
			return err
		}
	}
	return nil
}

// moduleCache returns the cache that serves one module.
func (b *bundler) moduleCache(path string) *cache.TranspileCache {
	if b.depsCache != nil {
		if _, ok := modpath.NodeModulesRel(path); ok {
			return b.depsCache
		}
	}
	return b.cache
}

// verbatimModule returns source text only when emit is a pure reprint;
// downleveling, format changes, or removed comments make emit load-bearing.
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

// loadAsset reads one asset the graph references. The loaded unit holds no output setting,
// so a reference found while loading and one found while emitting reach the same entry.
// An asset has no dependencies,
// so a second caller waits for the first read rather than skipping it.
func (b *bundler) loadAsset(abs string, kind asset.Kind) error {
	id := asset.ModuleKey(abs, kind)
	if _, ok := b.assets.Get(id); ok {
		return nil
	}
	load := b.assetLoads.Take(id, func(old *assetLoad, ok bool) (*assetLoad, bool) {
		if ok {
			return old, false
		}
		return &assetLoad{}, false
	})
	load.once.Do(func() { load.err = b.readAsset(id, abs, kind) })
	return load.err
}

// readAsset performs the one read of an asset and registers it with the graph.
func (b *bundler) readAsset(id, abs string, kind asset.Kind) error {
	b.inputs.Set(id, struct{}{})
	au, err := asset.Load(b.fs, abs, kind, b.rootDir)
	if err != nil {
		return err
	}
	b.assets.Set(id, au)
	// The module text names a public path and an emitted file,
	// which belong to an output rather than to the asset;
	// emit renders it per output and only falls back to this default.
	u := &unit{code: au.JSModule("", ""), asset: true}
	// Only a URL asset is written out byte for byte, so only it needs the text form.
	// A stylesheet is rewritten and a raw import is inlined into the module,
	// and both would keep a copy nobody reads. The conversion happens once, here,
	// because every writer of the file wants a string:
	// doing it per output would hold one copy of the asset for each output.
	if au.Kind == asset.URL {
		u.assetData = string(au.Data)
	}
	b.units.Set(id, u)
	return nil
}

// assetModule returns the synthetic module an asset import resolves to under this output.
// A ?url import names the public path and the emitted file, so the text is rendered per output.
func (e *emitter) assetModule(id string, u *unit) string {
	if !u.asset {
		return u.code
	}
	au, ok := e.assets.Get(id)
	if !ok || au.Kind != asset.URL {
		return u.code
	}
	return au.JSModule(e.output.PublicPath, e.output.AssetFileNames)
}

// emitAssetFiles writes the assets the graph loaded. A stylesheet is rewritten first,
// since the URLs inside it name more assets, and only then is everything written.
func (b *emitter) emitAssetFiles(result *Result) error {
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
			result.Manifest[au.Source] = manifestInline
			continue
		}
		dest := filepath.Join(outRoot, filepath.FromSlash(au.OutPath(b.output.AssetFileNames)))
		result.Files = append(result.Files, Output{Path: dest, Data: b.assetText(id)})
		result.Manifest[au.Source] = dest
	}
	return nil
}

// outputRoot returns the directory outputs are written under.
func (b *emitter) outputRoot() string {
	return outputRootOf(b.output)
}

// manifestInline marks a source whose text was inlined into its importer rather than written out.
const manifestInline = "(inline)"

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
	hookCtx := b.ctx
	out, outMap, err := plugin.RunTransform(b.opts.Plugins, hookCtx, code, sourceText, id, mapData)
	if err != nil {
		return "", nil, false, err
	}
	// The run hands back the map it was given when no hook supplied one,
	// so an unchanged pointer means neither the text nor the map moved.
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
	return parseRooted(rooted, src, core.EnsureScriptKindFromFileName(rooted)), nil
}

// parseRooted parses src as the file rooted names, with the script kind the caller asks for.
func parseRooted(rooted tspath.RootedFilePath, src string, kind core.ScriptKind) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: rooted,
		PathKey:  tspath.CaseSensitive.PathKey(tspath.RootedPath(rooted)),
	}, src, kind)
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
	return compileropts.ErrorFromDiagnostics(path, src, diags)
}

// errorFromSyntaxDiagnostics ignores semantic diagnostics because JavaScript is transformed, not type checked.
func errorFromSyntaxDiagnostics(path, src string, diags []*ast.Diagnostic) error {
	return compileropts.ErrorFromDiagnosticsWhere(path, src, diags, func(d *ast.Diagnostic) bool {
		return d.Code() < 2000
	})
}

// transpileOptionsFor collects emit-affecting options;
// compileropts shares one definition for options and cache fingerprint.
func (b *bundler) transpileOptionsFor(moduleKind core.ModuleKind, sourceMap core.Tristate) compileropts.Transpile {
	return compileropts.NewTranspile(moduleKind, b.compilerOpts.Target, b.compilerOpts.Jsx, sourceMap, b.compilerOpts)
}

func (b *bundler) transpileCompilerOptions(moduleKind core.ModuleKind, sourceMap core.Tristate) *core.CompilerOptions {
	return b.transpileOptionsFor(moduleKind, sourceMap).CompilerOptions()
}

func combineResolveHook(ctx context.Context, plugins []plugin.Plugin, user func(importer, specifier string) (resolved string, ok bool, err error)) func(importer, spec string) (string, bool, bool, error) {
	hookCtx := ctx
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

// applyGenerate runs the hooks and installs their file set.
// The map key is the stable identity of a file; a hook renames it through FileName,
// and Sources and Manifest follow that rename by key.
func applyGenerate(plugins []plugin.Plugin, ctx context.Context, result *Result) error {
	if len(plugins) == 0 {
		return nil
	}
	files := make(map[string]plugin.File, len(result.Files))
	for _, f := range result.Files {
		files[f.Path] = plugin.File{FileName: f.Path, Data: f.Data}
	}
	out, err := plugin.RunGenerate(plugins, ctx, files)
	if err != nil {
		return err
	}
	renames := make(map[string]string, len(out))
	result.Files = result.Files[:0]
	for _, key := range slices.Sorted(maps.Keys(out)) {
		f := out[key]
		path := f.FileName
		if path == "" {
			path = key
		}
		if key != path {
			renames[key] = path
		}
		result.Files = append(result.Files, Output{Path: path, Data: f.Data})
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

func (b *bundler) unitPaths(entry string) []string {
	paths := []string{entry}
	for id := range b.units.Iterator() {
		paths = append(paths, filepath.FromSlash(id))
	}
	return paths
}
