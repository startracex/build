package bundler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/startracex/build/pkg/asset"
	"github.com/startracex/build/pkg/cache"
	"github.com/startracex/build/pkg/define"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/link"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/output"
	"github.com/startracex/build/pkg/resolve"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/build/pkg/wrap"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/vfs"
	"github.com/startracex/wangpkg/pkg/concurrent"
)

func preferredLoadFormat(outputs []OutputOptions) Format {
	for _, out := range outputs {
		switch out.Format {
		case FormatESM, FormatIIFE, FormatUMD:
			return FormatESM
		}
	}
	return FormatCJS
}

// effectiveRootDir prefers Options.RootDir, then tsconfig rootDir, then the deepest directory shared by entries.
func effectiveRootDir(opts Options, cwd string) string {
	if opts.RootDir != "" {
		if abs, err := modpath.AbsPath(cwd, opts.RootDir); err == nil {
			return abs
		}
	}
	if opts.CompilerOptions != nil && opts.CompilerOptions.RootDir != "" {
		return filepath.ToSlash(opts.CompilerOptions.RootDir.AsString())
	}
	return ""
}

// newTranspileCache resolves dir against cwd so virtual builds keep cache entries in their own tree.
func newTranspileCache(fs vfs.FS, cwd, dir string) *cache.TranspileCache {
	if dir == "" {
		return nil
	}
	abs, err := modpath.AbsPath(cwd, dir)
	if err != nil {
		return nil
	}
	return cache.NewTranspileCache(fs, abs)
}

// transformKeyFor fingerprints transform plugins plus define/drop; other plugins cannot rewrite text.
func transformKeyFor(opts Options) string {
	names := make([]string, 0, len(opts.Plugins))
	for _, p := range opts.Plugins {
		if p.Transform != nil {
			names = append(names, p.Name)
		}
	}
	return transformCacheKey(names, opts.Define, opts.Drop)
}

func transformCacheKey(pluginNames []string, define map[string]string, drop []string) string {
	h := sha256.New()
	if err := transformCacheKeyWrite(h, pluginNames, define, drop); err != nil {
		// Fallback hashing keeps the key distinct even if the impossible encoding error occurs.
		h = sha256.New()
		_, _ = fmt.Fprintf(h, "%#v|%#v|%#v", pluginNames, define, drop)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

func transformCacheKeyWrite(w io.Writer, pluginNames []string, define map[string]string, drop []string) error {
	names := append([]string(nil), pluginNames...)
	sort.Strings(names)
	drops := make([]string, 0, len(drop))
	for _, d := range drop {
		drops = append(drops, strings.ToLower(strings.TrimSpace(d)))
	}
	sort.Strings(drops)
	return json.MarshalWrite(w, struct {
		Plugins []string          `json:"plugins"`
		Define  map[string]string `json:"define"`
		Drop    []string          `json:"drop"`
	}{names, define, drops}, json.Deterministic(true))
}

func loadGraph(ctx context.Context, opts Options, outputs []OutputOptions) (*bundler, []string, error) {
	cwd := opts.CWD
	if cwd == "" {
		// A wasm build has no working directory; the caller supplies CWD there.
		cwd, _ = os.Getwd()
	}
	// Paths are compared as slash-separated vfs paths, so normalize cwd once here.
	cwd = filepath.ToSlash(cwd)
	roots, err := opts.absRoots(cwd)
	if err != nil {
		return nil, nil, err
	}
	// An .html entry stands for the modules its tags load, so the pages never reach the module loader.
	entries, err := expandHTMLEntries(opts.FS, roots)
	if err != nil {
		return nil, nil, err
	}
	roots = entries.roots
	rootDir := effectiveRootDir(opts, cwd)
	if rootDir == "" && len(entries.pages) > 0 {
		// A page anchors the layout: dist/index.html and dist/main.js, not dist/src/index.html.
		rootDir = filepath.Dir(entries.pages[0].path)
	}
	if err := define.Validate(opts.Define, opts.Drop); err != nil {
		return nil, nil, err
	}
	outMode, err := normalizeMode(opts.Mode)
	if err != nil && opts.Mode == "" && len(entries.pages) > 0 {
		// A page only makes sense as a website, so an unset mode resolves to app for one.
		outMode, err = ModeApp, nil
	}
	if err != nil {
		return nil, nil, err
	}
	loadFormat := preferredLoadFormat(outputs)
	if err := validateBuildOutputs(outputs, outMode, roots); err != nil {
		return nil, nil, err
	}
	// A page anchors a website, so its output takes the asset layout instead of mirroring source paths.
	applyWebDefaults(outputs, outMode, len(entries.pages) > 0)
	entry := roots[0]
	resolution := core.ModuleKindESNext
	if loadFormat == FormatCJS {
		resolution = core.ModuleKindCommonJS
	}
	transpileCache := newTranspileCache(opts.FS, cwd, opts.CacheDir)
	compilerOpts := opts.compilerOptions()
	workers := resolveConcurrency(opts.Concurrency)
	b := &bundler{
		ctx:          ctx,
		opts:         opts,
		loadFormat:   loadFormat,
		outMode:      outMode,
		mode:         resolution,
		fs:           opts.FS,
		cwd:          cwd,
		rootDir:      rootDir,
		concurrency:  workers,
		loading:      concurrent.NewMap[string, struct{}](0),
		units:        concurrent.NewMap[string, *unit](0),
		assets:       concurrent.NewMap[string, *asset.Unit](0),
		assetLoads:   concurrent.NewMap[string, *assetLoad](0),
		sourceMap:    anySourceMap(outputs, compilerOpts),
		compilerOpts: compilerOpts,
		cache:        transpileCache,
		pages:        entries.pages,
		linkCache:    &link.Cache{},
	}
	// Both graph views and the declaration emit are derived from the loaded units alone, so they are
	// evaluated on first use and read-only afterwards; an emit stage can ask for them without writing
	// to the bundler.
	b.graph = graphCache{
		deps:       sync.OnceValue(b.collectStaticDeps),
		asyncEdges: sync.OnceValue(b.collectAsyncEdges),
	}
	b.types = sync.OnceValue(b.collectDeclarations)
	b.walk = newWorkGroup(ctx, workers)
	if b.walk != nil {
		b.walk.Context = ctx
	}
	if b.cache != nil {
		// Transform settings are fixed per build, so fingerprint them once.
		b.transformKey = transformKeyFor(opts)
	}
	res, err := resolve.New(resolve.Config{
		Alias:           opts.Alias,
		External:        opts.External,
		Format:          string(loadFormat),
		LibBuild:        outMode == ModeLib && !opts.BundleNodeModules,
		EntryDir:        filepath.Dir(entry),
		Conditions:      opts.Conditions,
		Mode:            resolution,
		CompilerOptions: b.compilerOpts,
		BaseURL:         opts.BaseURL,
		ResolveHook:     combineResolveHook(ctx, opts.Plugins, opts.Resolve),
		OnAsset:         b.onAsset,
		FS:              b.fs,
		CWD:             b.cwd,
	})
	if err != nil {
		return nil, nil, err
	}
	b.res = res
	for _, root := range roots {
		var err error
		if text, inline := entries.inline[root]; inline {
			err = b.loadVirtual(root, text)
		} else {
			err = b.load(root)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	// Join the walk before anything reads the graph: every module and its dependencies are registered
	// by the time this returns, and b.walk is spent afterwards.
	if b.walk != nil {
		err := b.walk.Wait()
		b.walk = nil
		if err != nil {
			return nil, nil, err
		}
	}
	// Plugin transforms ran during load, so only the define/drop rewrite remains.
	if err := b.rewriteDefines(); err != nil {
		return nil, nil, err
	}
	return b, roots, nil
}

// rewriteDefines applies the define/drop rewrite, which parses and folds each module on its own, so
// modules are rewritten on bounded workers. Ids are sorted first, so a sequential build fails in a
// fixed order and a concurrent one does not depend on map iteration.
func (b *bundler) rewriteDefines() error {
	var ids []string
	for id, unit := range b.units.Iterator() {
		if unit.asset {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return parallel(b.ctx, b.concurrency, len(ids), func(i int) error {
		id := ids[i]
		unit := b.unit(id)
		rewritten, stages, err := define.ApplyDefineDrop(unit.code, b.opts.Define, b.opts.Drop)
		if err != nil {
			return err
		}
		next := *unit
		next.code = rewritten
		if len(stages) > 0 {
			if next.verbatim && next.jsMap.IsZero() {
				// A verbatim module maps line to line, so stages move it with the rewritten text.
				next.jsMap = sourcemap.IdentitySourceMap("", "", next.source, "", "")
			}
			// Each define/drop stage shifts the map until it describes the emitted module again.
			next.jsMap = remapStages(next.jsMap, stages)
			next.file = nil
		}
		// The loaded unit is replaced rather than edited, so a reader never sees a half-rewritten module.
		b.units.Set(id, &next)
		return nil
	})
}

// remapStages applies the define/drop edit stages to a module source map.
func remapStages(mapData *sourcemap.Map, stages []define.Stage) *sourcemap.Map {
	if mapData.IsZero() {
		return mapData
	}
	for _, stage := range stages {
		mapData = sourcemap.RemapEdits(mapData, stage.Source, stage.Edits)
	}
	return mapData
}

func validateBuildOutputs(outputs []OutputOptions, outMode Mode, roots []string) error {
	for _, out := range outputs {
		if err := validateDepsDir(out.DepsDir); err != nil {
			return err
		}
		if err := output.ValidateOutputPaths(out.OutFile, out.OutDir); err != nil {
			return err
		}
		if outMode == ModeApp {
			switch {
			case out.OutFile != "":
				if len(roots) != 1 {
					return fmt.Errorf("single-file output requires one entry")
				}
			case len(roots) > 1 && (out.Format == FormatIIFE || out.Format == FormatUMD):
				return fmt.Errorf("iife/umd output supports a single entry only")
			}
		}
		if (out.Format == FormatIIFE || out.Format == FormatUMD) && strings.TrimSpace(out.Name) == "" {
			return fmt.Errorf("iife/umd output requires --global-name")
		}
	}
	return nil
}

// validateDepsDir keeps bundled dependencies inside the output directory.
func validateDepsDir(depsDir string) error {
	if depsDir == "" {
		return nil
	}
	cleaned := path.Clean(filepath.ToSlash(depsDir))
	if cleaned == "." || cleaned == ".." || path.IsAbs(cleaned) ||
		strings.HasPrefix(cleaned, "../") || strings.ContainsAny(cleaned, ":\\") {
		return fmt.Errorf("deps dir must be a relative directory inside the output: %q", depsDir)
	}
	return nil
}

// emit produces one output. Every stage works through the emitter, which owns the mutable state, so
// the bundler itself is read-only while outputs are produced.
func (e *emitter) emit(roots []string) (*Result, error) {
	var result *Result
	var err error
	switch {
	case e.outMode == ModeLib:
		result, err = e.emitLibrary(roots[0])
	case e.output.OutDir != "":
		result, err = e.emitSplit(roots)
	default:
		result, err = e.emitBundle(roots[0])
	}
	if err != nil {
		return nil, err
	}
	if result.Manifest == nil {
		result.Manifest = map[string]string{}
	}
	return result, nil
}

// emitBundle links one entry into a single file and wraps it in the requested format. IIFE and UMD
// link as CommonJS first, since their wrapper supplies the module scope.
func (e *emitter) emitBundle(entry string) (*Result, error) {
	emitFmt := e.output.Format
	linkFmt := emitFmt
	if linkFmt == FormatIIFE || linkFmt == FormatUMD {
		linkFmt = FormatCJS
	}
	js, linkedMaps, err := e.linkModules(linkContext{format: linkFmt}, modpath.ModuleID(entry), nil)
	if err != nil {
		return nil, err
	}
	linked := js
	js = wrap.WrapFormat(js, string(emitFmt), e.output.Name)
	return e.appResult(entry, js, linked, linkedMaps, emitFmt)
}
