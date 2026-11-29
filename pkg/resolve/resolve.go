package resolve

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"strings"
	"sync"

	"github.com/startracex/build/pkg/asset"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/tsgo/pkg/collections"
	"github.com/startracex/tsgo/pkg/core"
	tsmodule "github.com/startracex/tsgo/pkg/module"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
	"github.com/startracex/tsgo/pkg/vfs/osvfs"
	"github.com/startracex/wangpkg/pkg/concurrent"
	"github.com/startracex/wangpkg/pkg/pathutil"
)

// nodeBuiltins are Node's core modules,
// kept external so the bundle imports them instead of searching for a same-named package.
var nodeBuiltins = map[string]struct{}{
	"assert": {}, "assert/strict": {}, "async_hooks": {}, "buffer": {},
	"child_process": {}, "cluster": {}, "console": {}, "constants": {},
	"crypto": {}, "dgram": {}, "diagnostics_channel": {}, "dns": {},
	"dns/promises": {}, "domain": {}, "events": {}, "fs": {}, "fs/promises": {},
	"http": {}, "http2": {}, "https": {}, "inspector": {}, "inspector/promises": {},
	"module": {}, "net": {}, "os": {}, "path": {}, "path/posix": {}, "path/win32": {},
	"perf_hooks": {}, "process": {}, "punycode": {}, "querystring": {},
	"readline": {}, "readline/promises": {}, "repl": {}, "stream": {},
	"stream/consumers": {}, "stream/promises": {}, "stream/web": {},
	"string_decoder": {}, "timers": {}, "timers/promises": {}, "tls": {},
	"trace_events": {}, "tty": {}, "url": {}, "util": {}, "util/types": {},
	"v8": {}, "vm": {}, "wasi": {}, "worker_threads": {}, "zlib": {},
}

// Config holds resolver options supplied by the bundler.
type Config struct {
	// Alias maps an import prefix to a path; the longest matching prefix wins.
	Alias map[string]string
	// CompilerOptions carries the tsconfig options affecting resolution: "moduleResolution" and "paths".
	CompilerOptions *core.CompilerOptions
	OnAsset         func(abs string, q asset.Query) error
	ResolveHook     func(importer, spec string) (path string, external bool, ok bool, err error)
	// FS reads the files the resolver probes. Nil uses the OS file system.
	FS vfs.FS
	// Mode is the resolution mode tsgo uses for the import graph.
	Mode core.ResolutionMode
	// BaseURL stands in for the removed tsconfig "baseUrl" so bare specifiers still resolve as in TypeScript 5;
	// it is kept apart from user mappings so library mode treats bare package imports as external.
	BaseURL BaseURLFallback
	// CWD resolves relative paths; empty falls back to the process working directory.
	CWD string
	// EntryDir is the directory of the entry file. Resolution starts here.
	EntryDir string
	Format   string // "esm", "cjs", ...
	// Conditions are extra package.json "exports" conditions, used as given with no platform-specific condition added.
	Conditions []string
	External   []string
	LibBuild   bool // library mode: bare package imports are external
}

// BaseURLFallback describes the project root standing in for the removed tsconfig "baseUrl" option.
type BaseURLFallback struct {
	// Directory is the project root bare specifiers fall back to.
	Directory tspath.RootedDirectoryPath
	// CaseSensitivity compares path components.
	CaseSensitivity tspath.CaseSensitivity
}

// IsZero reports whether the fallback is unset.
func (f BaseURLFallback) IsZero() bool {
	return f.Directory == ""
}

// Resolver resolves import specifiers using tsgo's bundler resolver.
type Resolver struct {
	fs   *realpathFS
	res  *tsmodule.DefaultResolver
	mode core.ResolutionMode
	// externals is written by whichever worker resolves a specifier, so it is guarded.
	mu        sync.Mutex
	externals map[string]struct{}
	cwd       string
	cfg       Config
	// compiled memoizes the file-system lookup behind a specifier.
	// Resolution runs on every worker and a split build asks again for each chunk,
	// so the same lookup would otherwise repeat.
	compiled *concurrent.Map[compileKey, compileResult]
	// requests memoizes a whole resolution. Loading, chunk planning,
	// and linking each ask for the same import again,
	// and without a resolve hook the answer depends only on the file system.
	requests *concurrent.Map[requestKey, requestResult]
	// packages memoizes the nearest package.json for a package name, which is another directory walk.
	packages *concurrent.Map[packageKey, packageResult]
}

// requestKey identifies one resolution request as a caller makes it.
type requestKey struct {
	importer string
	spec     string
}

type requestResult struct {
	path     string
	external bool
	err      error
}

// compileKey identifies one compiler resolution:
// the same specifier from the same importer always reads the same files while a build runs.
type compileKey struct {
	importer string
	spec     string
}

type compileResult struct {
	abs      string
	resolved bool
	err      error
}

type packageKey struct {
	dir  string
	name string
}

type packageResult struct {
	dir  string
	meta packageMeta
	ok   bool
}

type resolutionHost struct {
	fs  vfs.FS
	dir tspath.RootedDirectoryPath
}

func (h resolutionHost) FS() vfs.FS { return h.fs }

func (h resolutionHost) GetCurrentDirectory() tspath.RootedDirectoryPath { return h.dir }

// New constructs a Resolver rooted at Config.EntryDir.
func New(cfg Config) (*Resolver, error) {
	dir, err := modpath.AbsPath(cfg.CWD, cfg.EntryDir)
	if err != nil {
		return nil, err
	}
	rooted := tspath.RootedDirectoryPathFromAbsolute(dir)
	base := cfg.FS
	native := base == nil
	if native {
		base = osvfs.FS()
	}
	fs := newRealpathFS(base, native)
	res := tsmodule.NewResolver(tsmodule.ResolverOptions{
		Host:            resolutionHost{fs: fs, dir: rooted},
		CompilerOptions: resolutionCompilerOptions(cfg.Conditions, cfg.CompilerOptions, cfg.BaseURL),
	})
	return &Resolver{
		res:       res,
		fs:        fs,
		cwd:       filepath.ToSlash(cfg.CWD),
		mode:      cfg.Mode,
		cfg:       cfg,
		externals: map[string]struct{}{},
		compiled:  concurrent.NewMap[compileKey, compileResult](0),
		requests:  concurrent.NewMap[requestKey, requestResult](0),
		packages:  concurrent.NewMap[packageKey, packageResult](0),
	}, nil
}

// resolutionCompilerOptions honours tsconfig options that steer resolution and keeps bundler defaults otherwise;
// Config.Conditions is used as given, with no platform condition added and no change to the resolution kind.
func resolutionCompilerOptions(conditions []string, src *core.CompilerOptions, baseURL BaseURLFallback) *core.CompilerOptions {
	opts := &core.CompilerOptions{
		Module:                     core.ModuleKindESNext,
		ModuleResolution:           core.ModuleResolutionKindBundler,
		AllowJs:                    core.TSTrue,
		AllowImportingTsExtensions: core.TSTrue,
		NoDtsResolution:            core.TSTrue,
		ResolveJsonModule:          core.TSTrue,
		ResolvePackageJsonExports:  core.TSTrue,
		ResolvePackageJsonImports:  core.TSTrue,
		CustomConditions:           ExportConditions(conditions),
	}
	if src != nil {
		opts.Paths = WithPathsFallback(src.Paths, baseURL, src.PathsBasePath)
		opts.PathsBasePath = src.PathsBasePath
		if kind := NormalizeModuleResolution(src.ModuleResolution); kind != core.ModuleResolutionKindUnknown {
			opts.ModuleResolution = kind
		}
	}
	return opts
}

// WithPathsFallback adds a "*" mapping standing in for the removed "baseUrl" option,
// sending bare specifiers to the project root as TypeScript 5 did;
// user mappings keep priority so explicit aliases still win.
func WithPathsFallback(paths *collections.OrderedMap[string, []string], baseURL BaseURLFallback, basePath tspath.RootedDirectoryPath) *collections.OrderedMap[string, []string] {
	if baseURL.IsZero() {
		return paths
	}
	result := collections.NewOrderedMapWithSizeHint[string, []string](paths.Size() + 1)
	if paths != nil {
		for key, values := range paths.Entries() {
			result.Set(key, values)
		}
	}
	if !result.Has("*") {
		target := baseURL.Directory.ResolveFile("*")
		result.Set("*", []string{RelativeTo(target, basePath, baseURL.CaseSensitivity)})
	}
	return result
}

// RelativeTo returns target relative to basePath, falling back to target itself when they cannot be related.
func RelativeTo(target tspath.RootedFilePath, basePath tspath.RootedDirectoryPath, caseSensitivity tspath.CaseSensitivity) string {
	if basePath == "" {
		return target.AsString()
	}
	relative, ok := caseSensitivity.RelativePathFromPath(basePath, target.AsPath())
	if !ok {
		return target.AsString()
	}
	return relative.AsString()
}

// NormalizeModuleResolution maps a tsconfig "moduleResolution" value to a tsgo kind;
// removed "classic" and "node10" kinds fall back to "bundler".
func NormalizeModuleResolution(kind core.ModuleResolutionKind) core.ModuleResolutionKind {
	switch kind {
	case core.ModuleResolutionKindNode16, core.ModuleResolutionKindNodeNext, core.ModuleResolutionKindBundler:
		return kind
	case core.ModuleResolutionKindUnknown:
		return core.ModuleResolutionKindBundler
	default:
		// "classic" and "node10" were removed in TS7; their deprecated enum values fall into the default branch.
		return core.ModuleResolutionKindBundler
	}
}

// Resolve returns the absolute file for spec imported by importer, or marks it external when it stays unbundled.
func (r *Resolver) Resolve(importer, spec string) (resolved string, external bool, err error) {
	// A resolve hook can answer differently for the same request,
	// so only a build without one is memoized; the compiler lookup underneath is cached either way.
	if r.cfg.ResolveHook != nil {
		return r.resolveSpec(importer, spec, true)
	}
	key := requestKey{importer: importer, spec: spec}
	if cached, ok := r.requests.Get(key); ok {
		return cached.path, cached.external, cached.err
	}
	resolved, external, err = r.resolveSpec(importer, spec, true)
	// Two workers may resolve one request at once; both read the same files, so either answer stands.
	r.requests.Set(key, requestResult{path: resolved, external: external, err: err})
	return resolved, external, err
}

func (r *Resolver) resolveSpec(importer, spec string, allowModuleField bool) (string, bool, error) {
	iq := asset.ParseQuery(spec)
	specPath := iq.Path
	if aliased, ok := applyAlias(r.cfg.Alias, specPath); ok {
		specPath = aliased
		if strings.HasPrefix(specPath, ".") || filepath.IsAbs(specPath) {
			joined := specPath
			if !filepath.IsAbs(joined) {
				joined = filepath.Join(filepath.Dir(importer), filepath.FromSlash(specPath))
			}
			abs, err := modpath.AbsFile(r.fs, r.cwd, joined)
			if err == nil {
				id, err := r.assetResolved(abs, iq)
				if err != nil {
					return "", false, err
				}
				return id, false, nil
			}
		}
	}
	if r.cfg.ResolveHook != nil {
		path, external, ok, hookErr := r.cfg.ResolveHook(importer, specPath)
		if hookErr != nil {
			return "", false, hookErr
		}
		if ok {
			if external {
				name := path
				if name == "" {
					name = specPath
				}
				r.NoteExternal(name)
				return "", true, nil
			}
			abs, err := modpath.AbsFile(r.fs, r.cwd, path)
			if err != nil {
				// A hook may name a virtual file the injected FS does not report; keep the cleaned path.
				abs, err = modpath.AbsPath(r.cwd, path)
				if err != nil {
					return "", false, fmt.Errorf("resolve %q from %s: %w", spec, importer, err)
				}
			}
			id, err := r.assetResolved(abs, iq)
			if err != nil {
				return "", false, err
			}
			return id, false, nil
		}
	}
	if err := unsupportedSpecifier(specPath); err != nil {
		return "", false, err
	}
	if isExternalSpecifier(specPath) || r.isListedExternal(specPath) {
		r.NoteExternal(specPath)
		return "", true, nil
	}
	if r.cfg.LibBuild && !r.cfg.BaseURL.IsZero() && !r.matchesPathsAlias(specPath) {
		if _, _, ok := packageSpecifier(specPath); ok {
			// Library mode leaves bare package imports external, but the project root fallback may point at a local file;
			// give it a chance first.
			abs, resolved, err := r.resolveWithCompiler(importer, specPath)
			if err != nil {
				return "", false, err
			}
			if resolved && !isPackageFile(abs) {
				id, err := r.assetResolved(abs, iq)
				if err != nil {
					return "", false, err
				}
				return id, false, nil
			}
			r.NoteExternal(specPath)
			return "", true, nil
		}
	}
	if r.IsUserExternal(specPath) {
		r.NoteExternal(specPath)
		return "", true, nil
	}
	if pathutil.IsPathLike(specPath) {
		candidate := specPath
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(filepath.Dir(importer), filepath.FromSlash(specPath))
		}
		// Only an import that names an asset has to exist on disk here;
		// everything else goes to the compiler resolver, which probes extensions.
		// Asking the file system first would stat every relative module import for an answer the extension already gives.
		if iq.Raw || iq.URL || asset.IsExt(modpath.LowerExt(candidate)) {
			if abs, err := modpath.AbsFile(r.fs, r.cwd, candidate); err == nil {
				id, err := r.assetResolved(abs, iq)
				if err != nil {
					return "", false, err
				}
				return id, false, nil
			}
		}
	}
	if allowModuleField && r.cfg.Format == "esm" {
		if chosen, ok, err := r.preferModuleField(importer, specPath); err != nil || ok {
			return chosen, false, err
		}
	}
	abs, resolved, err := r.resolveWithCompiler(importer, specPath)
	if err != nil {
		return "", false, err
	}
	if !resolved {
		return "", false, fmt.Errorf("cannot resolve %q imported by %s%s", specPath, importer, r.missingEntryHint(specPath, importer))
	}
	id, err := r.assetResolved(abs, iq)
	if err != nil {
		return "", false, err
	}
	return id, false, nil
}

func (r *Resolver) assetResolved(abs string, iq asset.Query) (string, error) {
	kind, ok := asset.KindForPath(abs, iq)
	if !ok {
		return abs, nil
	}
	if r.cfg.OnAsset != nil {
		if err := r.cfg.OnAsset(abs, iq); err != nil {
			return "", err
		}
	}
	return asset.ModuleKey(abs, kind), nil
}

func (r *Resolver) resolveWithCompiler(importer, spec string) (string, bool, error) {
	key := compileKey{importer: importer, spec: spec}
	if cached, ok := r.compiled.Get(key); ok {
		return cached.abs, cached.resolved, cached.err
	}
	abs, resolved, err := r.lookupWithCompiler(importer, spec)
	// Two workers may resolve the same key at once; both read the same files, so either answer stands.
	r.compiled.Set(key, compileResult{abs: abs, resolved: resolved, err: err})
	return abs, resolved, err
}

// lookupWithCompiler asks the TypeScript resolver, which probes candidate files on the real file system.
func (r *Resolver) lookupWithCompiler(importer, spec string) (string, bool, error) {
	containing, ok := tspath.TryRootedFilePathFromAbsolute(importer)
	if !ok {
		return "", false, fmt.Errorf("invalid importer path %s", importer)
	}
	resolved, _, err := r.res.ResolveModuleName(spec, containing, r.mode, nil)
	if err != nil {
		return "", false, err
	}
	if resolved == nil || !resolved.IsResolved() {
		return "", false, nil
	}
	// Later reads use this path as the module id,
	// so it must not cross a reparse point the file system refuses to traverse.
	raw := r.fs.realNative(filepath.FromSlash(resolved.ResolvedFileName.AsString()))
	abs, err := modpath.AbsFile(r.fs, r.cwd, raw)
	if err != nil {
		return "", false, fmt.Errorf("cannot resolve %q imported by %s: %w", spec, importer, err)
	}
	if strings.HasSuffix(strings.ToLower(abs), ".d.ts") {
		return "", false, fmt.Errorf("%q imported by %s resolved to declaration file %s", spec, importer, abs)
	}
	if err := unsupportedSpecifier(abs); err != nil {
		return "", false, err
	}
	return abs, true, nil
}

func (r *Resolver) preferModuleField(importer, spec string) (string, bool, error) {
	name, sub, ok := packageSpecifier(spec)
	if !ok || sub != "" {
		return "", false, nil
	}
	dir, meta, ok := r.findPackageMetaAt(filepath.Dir(importer), name)
	if !ok || meta.hasExports() || meta.Module == "" {
		return "", false, nil
	}
	rel := meta.Module
	if !strings.HasPrefix(rel, ".") {
		rel = "./" + rel
	}
	chosen, external, err := r.resolveSpec(filepath.Join(dir, "package.json"), filepath.ToSlash(rel), false)
	if err != nil || external || chosen == "" {
		return "", false, err
	}
	return chosen, true, nil
}

// NoteExternal records a specifier as external. Resolution runs on several workers, so the set is guarded.
func (r *Resolver) NoteExternal(spec string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.externals == nil {
		r.externals = map[string]struct{}{}
	}
	r.externals[spec] = struct{}{}
}

// IsUserExternal reports whether spec is listed in Config.External or is external in lib mode.
func (r *Resolver) IsUserExternal(spec string) bool {
	if _, _, ok := packageSpecifier(spec); !ok {
		return false
	}
	if r.isListedExternal(spec) {
		return true
	}
	if r.cfg.LibBuild {
		// A tsconfig "paths" alias points at a local file, so it is not a package import and stays in the bundle.
		if r.matchesPathsAlias(spec) {
			return false
		}
		return true
	}
	return false
}

// isListedExternal reports whether spec is listed in Config.External.
func (r *Resolver) isListedExternal(spec string) bool {
	name, _, ok := packageSpecifier(spec)
	if !ok {
		return false
	}
	for _, ext := range r.cfg.External {
		if spec == ext || name == ext || strings.HasPrefix(spec, ext+"/") {
			return true
		}
	}
	return false
}

// matchesPathsAlias reports whether spec matches a tsconfig "paths" pattern,
// resolving to a local file instead of a package.
func (r *Resolver) matchesPathsAlias(spec string) bool {
	if r.cfg.CompilerOptions == nil {
		return false
	}
	paths := r.cfg.CompilerOptions.Paths
	if paths == nil || paths.Size() == 0 {
		return false
	}
	for pattern := range paths.Keys() {
		if matchPathPattern(pattern, spec) {
			return true
		}
	}
	return false
}

// matchPathPattern reports whether spec matches a tsconfig "paths" pattern holding at most one "*" wildcard.
func matchPathPattern(pattern, spec string) bool {
	before, after, ok := strings.Cut(pattern, "*")
	if !ok {
		return pattern == spec
	}
	prefix, suffix := before, after
	if !strings.HasPrefix(spec, prefix) || !strings.HasSuffix(spec, suffix) {
		return false
	}
	return len(spec) >= len(prefix)+len(suffix)
}

// Externals returns a copy of the specifiers marked external during resolution.
func (r *Resolver) Externals() map[string]struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]struct{}, len(r.externals))
	maps.Copy(out, r.externals)
	return out
}

func applyAlias(alias map[string]string, spec string) (string, bool) {
	if len(alias) == 0 {
		return "", false
	}
	bestKey := ""
	bestVal := ""
	for key, val := range alias {
		if key == "" {
			continue
		}
		if spec == key || strings.HasPrefix(spec, key+"/") {
			if len(key) > len(bestKey) {
				bestKey, bestVal = key, val
			}
		}
	}
	if bestKey == "" {
		return "", false
	}
	rest := strings.TrimPrefix(spec, bestKey)
	rest = strings.TrimPrefix(rest, "/")
	val := filepath.ToSlash(bestVal)
	if rest == "" {
		return val, true
	}
	if strings.HasSuffix(val, "/") {
		return val + rest, true
	}
	return val + "/" + rest, true
}

// ExportConditions builds CustomConditions for tsgo resolution, which applies import, require, and default itself.
func ExportConditions(extra []string) []string {
	out := []string{"module"}
	seen := map[string]bool{"module": true, "import": true, "require": true, "default": true}
	for _, condition := range extra {
		if condition == "" || seen[condition] {
			continue
		}
		seen[condition] = true
		out = append(out, condition)
	}
	return out
}

func isExternalSpecifier(spec string) bool {
	if strings.HasPrefix(spec, "node:") {
		return true
	}
	_, ok := nodeBuiltins[spec]
	return ok
}

// isPackageFile reports whether path points into a package folder, i.e. a dependency rather than the project itself.
func isPackageFile(path string) bool {
	_, ok := modpath.NodeModulesRel(path)
	return ok
}

func packageSpecifier(spec string) (name, sub string, ok bool) {
	// A path or a builtin names something other than an installed package.
	if spec == "" || pathutil.IsPathLike(spec) || strings.HasPrefix(spec, "node:") {
		return "", "", false
	}
	if strings.HasPrefix(spec, "#") {
		return "", "", false
	}
	if strings.Contains(spec, ":") {
		return "", "", false
	}
	parts := strings.Split(spec, "/")
	if strings.HasPrefix(spec, "@") {
		if len(parts) < 2 || parts[1] == "" {
			return "", "", false
		}
		return parts[0] + "/" + parts[1], strings.Join(parts[2:], "/"), true
	}
	if parts[0] == "" {
		return "", "", false
	}
	return parts[0], strings.Join(parts[1:], "/"), true
}

type packageMeta struct {
	Exports jsontext.Value `json:"exports"`
	Module  string         `json:"module"`
	Main    string         `json:"main"`
}

// entryTarget returns the file a package publishes for its root specifier.
// It reads the "." export under the import/default conditions, then "module", then "main".
func (m packageMeta) entryTarget() string {
	if m.hasExports() {
		var value any
		if json.Unmarshal(m.Exports, &value) == nil {
			if target := exportTarget(value, true); target != "" {
				return target
			}
		}
	}
	if m.Module != "" {
		return m.Module
	}
	return m.Main
}

// exportTarget walks an "exports" value for the root target. root is true only at the top,
// where a "." key holds the subpath map that would otherwise be mistaken for a condition.
func exportTarget(value any, root bool) string {
	switch v := value.(type) {
	case string:
		return v
	case []any:
		for _, item := range v {
			if target := exportTarget(item, false); target != "" {
				return target
			}
		}
	case map[string]any:
		if root {
			if sub, ok := v["."]; ok {
				return exportTarget(sub, false)
			}
		}
		for _, condition := range []string{"import", "module", "default", "require"} {
			if next, ok := v[condition]; ok {
				return exportTarget(next, false)
			}
		}
	}
	return ""
}

// missingEntryHint explains the usual cause of a bare specifier that does not resolve:
// the package is installed, but the file its exports or main field names is not,
// as with a workspace package whose build output has not been produced yet.
func (r *Resolver) missingEntryHint(spec, importer string) string {
	name, _, ok := packageSpecifier(spec)
	if !ok {
		return ""
	}
	dir, meta, ok := r.findPackageMetaAt(filepath.Dir(importer), name)
	if !ok {
		return ""
	}
	target := meta.entryTarget()
	if target == "" {
		return ""
	}
	if _, err := modpath.ReadFile(r.fs, filepath.Join(dir, filepath.FromSlash(target))); err == nil {
		return ""
	}
	return fmt.Sprintf(" (%s publishes %q, which does not exist; build the package first)", name, target)
}

func (m packageMeta) hasExports() bool {
	body := bytes.TrimSpace(m.Exports)
	return len(body) > 0 && !bytes.Equal(body, []byte("null")) && !bytes.Equal(body, []byte("false"))
}

func findPackageMeta(fs vfs.FS, dir, name string) (string, packageMeta, bool) {
	// UpDir yields dir and every directory above it, which is the order a package lookup searches.
	for current := range pathutil.UpDir(dir, filepath.Dir) {
		pkgJSON := filepath.Join(current, "node_modules", filepath.FromSlash(name), "package.json")
		raw, err := modpath.ReadFile(fs, pkgJSON)
		if err != nil {
			continue
		}
		var meta packageMeta
		if json.Unmarshal(raw, &meta) != nil {
			return "", packageMeta{}, false
		}
		return filepath.Dir(pkgJSON), meta, true
	}
	return "", packageMeta{}, false
}

// findPackageMetaAt memoizes the package lookup for one directory and package name.
// The walk reads a package.json per ancestor, and every specifier of a package repeats it.
func (r *Resolver) findPackageMetaAt(dir, name string) (string, packageMeta, bool) {
	key := packageKey{dir: dir, name: name}
	if cached, ok := r.packages.Get(key); ok {
		return cached.dir, cached.meta, cached.ok
	}
	gotDir, meta, ok := findPackageMeta(r.fs, dir, name)
	r.packages.Set(key, packageResult{dir: gotDir, meta: meta, ok: ok})
	return gotDir, meta, ok
}

func unsupportedSpecifier(spec string) error {
	return nil
}
