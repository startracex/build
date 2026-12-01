package link

import (
	"fmt"
	"slices"
	"sync"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/properpack/pkg/treeshake"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/vfs"
)

// Resolver maps a specifier imported from importer to a bundle path; external reports a path left unbundled.
type Resolver interface {
	Resolve(importer, spec string) (path string, external bool, err error)
}

// ChunkTable maps module ids to emitted chunk paths for code splitting.
type ChunkTable interface {
	ChunkPath(moduleID string) (rel string, ok bool)
}

// Module is one unit in the link graph.
type Module struct {
	ID    string // slash path id
	Code  string
	Path  string // os path if needed
	JSMap *sourcemap.Map
}

// Cache memoizes what linking derives from the file system.
// A split build links one file per chunk from the same graph,
// and the package.json fields that decide side-effect pruning cannot change while it runs,
// so one lookup serves every file. The zero value is ready to use.
type Cache struct {
	// sideEffects maps a directory to the nearest package.json above it,
	// so a graph spread over one tree reads each package.json once instead of once per module.
	sideEffects sync.Map // directory -> treeshake.SideEffectsField
}

// ParseCache keeps one parse tree per module, keyed by the text it was parsed from.
// Linking builds its declarations from a tree and never changes one,
// so a graph linked again — a second output format, or a rebuild after a change elsewhere —
// reads the tree it already has instead of parsing every module again.
// An entry is replaced when a module's text changes, so the cache holds at most one tree per id.
// It is safe for concurrent use, and the zero value is ready to use.
type ParseCache struct {
	mu   sync.Mutex
	tree map[string]parseEntry
}

type parseEntry struct {
	src  string
	file *ast.SourceFile
}

// Parse returns the tree for the text of one module, building it on a miss.
func (c *ParseCache) Parse(id, src string) *ast.SourceFile {
	if c == nil {
		return jsedit.ParseEmittedJS(src)
	}
	c.mu.Lock()
	if entry, ok := c.tree[id]; ok && entry.src == src {
		c.mu.Unlock()
		return entry.file
	}
	c.mu.Unlock()
	// The parse runs outside the lock; two callers racing on one id both parse and either tree serves.
	file := jsedit.ParseEmittedJS(src)
	c.mu.Lock()
	if c.tree == nil {
		c.tree = make(map[string]parseEntry)
	}
	c.tree[id] = parseEntry{src: src, file: file}
	c.mu.Unlock()
	return file
}

// sideEffectsFree reports whether a module can be dropped from a side-effect-only import.
// Files in one directory share the lookup, since the walk starts there;
// the answer itself is per file, because a "sideEffects" array names individual paths.
func (c *Cache) sideEffectsFree(fs vfs.FS, file string) bool {
	dir := filepath.Dir(file)
	cached, ok := c.sideEffects.Load(dir)
	if !ok {
		field := treeshake.FindSideEffectsField(fs, dir)
		cached, _ = c.sideEffects.LoadOrStore(dir, field)
	}
	return cached.(treeshake.SideEffectsField).Free(file)
}

// Options configure a Link call.
type Options struct {
	Format string // "esm", "cjs", "iife", or "umd"; empty means "esm" and iife/umd render as cjs
	// LinkingChunk is the output-relative path of the chunk being linked; empty puts it at the root.
	LinkingChunk string
	Chunks       ChunkTable
	Resolver     Resolver
	// Cache reuses the file-system lookups of a graph across Link calls; nil repeats them.
	Cache *Cache
	// ParseCache reuses the parse tree of each module across Link calls; nil parses every call.
	ParseCache *ParseCache
	// PreserveExports lists module ids whose public exports stay live even off-entry (used for shared chunks).
	PreserveExports []string
	// CWD resolves relative display paths; empty falls back to the deepest common directory of the linked modules.
	CWD string
	// RootDir overrides the base for relative display paths.
	RootDir string
	// FS reads the package.json files that decide side-effect pruning; nil uses the OS file system.
	FS vfs.FS
	// SourceMap builds the per-module maps. A build that emits none skips the remapping work.
	SourceMap bool
}

// Result is the linked script plus per-module maps remapped through linker edits.
type Result struct {
	// Maps maps module id -> source map JSON for the rendered module body.
	Maps map[string]string
	Code string
}

// Link scope-hoists mods into one script or module body.
func Link(mods map[string]Module, entryID string, opts Options) (Result, error) {
	ctx := &linkContext{opts: opts}
	parsed := make(map[string]*esModule, len(mods))
	order := make([]string, 0, len(mods))
	for id, mod := range mods {
		em, err := parseLinkedModule(ctx, id, mod.Code, mod.Path)
		if err != nil {
			return Result{}, err
		}
		em.jsMap = mod.JSMap
		em.effectsFree = ctx.sideEffectsFree(em.osPath())
		parsed[id] = em
		order = append(order, id)
	}
	slices.Sort(order)
	entry := parsed[entryID]
	if entry == nil {
		return Result{}, fmt.Errorf("missing entry module %q", entryID)
	}
	if err := markLive(parsed, entry); err != nil {
		return Result{}, err
	}
	for _, id := range opts.PreserveExports {
		m := parsed[id]
		if m == nil {
			continue
		}
		// A shared module contributes its side effects to the chunk that owns it.
		if err := m.instantiate(parsed); err != nil {
			return Result{}, err
		}
		names, err := m.publicNames(parsed, newCycleSet())
		if err != nil {
			return Result{}, err
		}
		for _, name := range names {
			if err := markExport(parsed, m, name, newCycleSet()); err != nil {
				return Result{}, err
			}
		}
	}
	names := &namer{used: map[string]int{}, taken: map[string]struct{}{}}
	helper := ""
	if anyCJSDynamicMap(parsed) {
		helper = names.take("__commonJS")
	}
	if err := assignNames(parsed, order, names); err != nil {
		return Result{}, err
	}
	format := opts.Format
	if format == "" {
		format = "esm"
	}
	if format == "iife" || format == "umd" {
		format = "cjs"
	}
	code := renderLinked(parsed, order, entry, format, helper, opts.CWD, opts.RootDir, opts.PreserveExports, opts.SourceMap)
	maps := make(map[string]string, len(parsed))
	if opts.SourceMap {
		for id, m := range parsed {
			if !m.linkedMap.IsZero() {
				maps[id] = m.linkedMap.JSON()
			}
		}
	}
	return Result{Code: code, Maps: maps}, nil
}
