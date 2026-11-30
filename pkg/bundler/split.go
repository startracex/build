package bundler

import (
	"slices"
	"sort"
	"strings"

	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/jsedit"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/output"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/build/pkg/wrap"
	"github.com/startracex/tsgo/pkg/ast"
)

// emitSplit builds entry bundles plus shared/dynamic chunks;
// import() targets stay lazy and multi-entry modules are shared.
func (b *emitter) emitSplit(entries []string) (*Result, error) {
	graph := b.staticDeps()
	asyncEdges := b.dynamicImportEdges()

	entryIDs := make([]string, 0, len(entries))
	entrySync := map[string]map[string]bool{}
	for _, e := range entries {
		id := modpath.ModuleID(e)
		entryIDs = append(entryIDs, id)
		entrySync[id] = reach(graph, id)
	}

	// Modules reachable from multiple entries are shared.
	entryOwner := map[string]int{}
	for _, set := range entrySync {
		for id := range set {
			entryOwner[id]++
		}
	}
	sharedMods := map[string]bool{}
	for id, n := range entryOwner {
		if n > 1 {
			// Entry roots stay in their own entry files.
			isEntry := slices.Contains(entryIDs, id)
			if !isEntry {
				sharedMods[id] = true
			}
		}
	}

	syncAll := map[string]bool{}
	for _, set := range entrySync {
		for id := range set {
			syncAll[id] = true
		}
	}

	asyncRoots := map[string]bool{}
	for _, targets := range asyncEdges {
		for t := range targets {
			asyncRoots[t] = true
		}
	}

	asyncOnly := map[string]map[string]bool{}
	for root := range asyncRoots {
		set := reach(graph, root)
		only := map[string]bool{root: true}
		for id := range set {
			if !syncAll[id] {
				only[id] = true
			}
		}
		asyncOnly[root] = only
	}

	ownerCount := map[string]int{}
	for _, set := range asyncOnly {
		for id := range set {
			ownerCount[id]++
		}
	}
	for id, n := range ownerCount {
		if n > 1 {
			sharedMods[id] = true
		}
	}

	var plans []chunkPlan

	// Manual chunk assignments override automatic placement.
	manualGroups := map[string][]string{}
	for id := range b.units.Iterator() {
		if name := b.manualChunkName(id); name != "" {
			rel := "chunks/" + name + ".js"
			b.chunkPaths[id] = rel
			delete(sharedMods, id)
			manualGroups[name] = append(manualGroups[name], id)
		}
	}
	manualNames := make([]string, 0, len(manualGroups))
	for name := range manualGroups {
		manualNames = append(manualNames, name)
	}
	sort.Strings(manualNames)
	for _, name := range manualNames {
		ids := manualGroups[name]
		sort.Strings(ids)
		rel := b.chunkOutputRel(name, name, ids, "chunks/"+name+".js")
		for _, id := range ids {
			b.chunkPaths[id] = rel
		}
		plans = append(plans, chunkPlan{rel: rel, entryID: ids[0], preserve: ids, manifestKey: rel})
	}

	if len(sharedMods) > 0 {
		sharedIDs := keysOf(sharedMods)
		sharedRel := b.chunkOutputRel("shared", "shared", sharedIDs, "chunks/shared-"+shortHash(sharedIDs)+".js")
		for id := range sharedMods {
			if _, ok := b.chunkPaths[id]; ok {
				continue
			}
			b.chunkPaths[id] = sharedRel
		}
		plans = append(plans, chunkPlan{rel: sharedRel, entryID: sharedIDs[0], preserve: sharedIDs, manifestKey: sharedRel})
	}

	asyncRootList := keysOf(asyncRoots)
	sort.Strings(asyncRootList)
	rootDir := b.rootDir
	if rootDir == "" {
		rootDir = modpath.DisplayRoot(b.cwd, entries)
	}
	for _, root := range asyncRootList {
		if _, ok := b.chunkPaths[root]; ok {
			continue
		}
		mods := map[string]bool{}
		for id := range asyncOnly[root] {
			if sharedMods[id] {
				continue
			}
			if _, ok := b.chunkPaths[id]; ok {
				continue
			}
			mods[id] = true
		}
		mods[root] = true
		chunkRel := b.chunkOutputRel(
			modpath.BaseStem(root),
			entryRelPath(rootDir, root),
			[]string{root},
			"chunks/"+chunkName(root)+".js",
		)
		for id := range mods {
			if !sharedMods[id] {
				if _, ok := b.chunkPaths[id]; ok {
					continue
				}
				b.chunkPaths[id] = chunkRel
			}
		}
		plans = append(plans, chunkPlan{rel: chunkRel, entryID: root, manifestKey: root})
	}

	// Every chunk is its own file, and what one chunk contains was settled above,
	// so the links run on bounded workers. The plan order still decides the file order,
	// whichever worker finishes first. The link input is rendered once here, before any worker starts:
	// it is the one memo the workers share,
	// and filling it on first use would let two of them write it at the same time.
	b.linkInput()
	// The linker names each module section from a root it derives from the modules it parses,
	// and a file that holds only part of the graph would narrow that root.
	// Fixing it here from the whole graph keeps every file of this output naming modules alike.
	b.displayRoot = b.rootDir
	if b.displayRoot == "" {
		b.displayRoot = modpath.DisplayRoot(b.cwd, b.graphPaths())
	}
	chunkJS, err := b.linkPlans(plans)
	if err != nil {
		return nil, err
	}
	var files []Output
	manifest := map[string]string{}
	for i, plan := range plans {
		out := filepath.Join(b.output.OutDir, filepath.FromSlash(plan.rel))
		files = append(files, Output{Path: out, Data: chunkJS[i]})
		manifest[plan.manifestKey] = out
	}

	entryPlans := make([]entryPlan, len(entries))
	for i, e := range entries {
		rel := filepath.Base(modpath.JavascriptOutputAbs(e))
		if r, err := filepath.Rel(rootDir, modpath.JavascriptOutputAbs(e)); err == nil {
			rel = filepath.ToSlash(r)
		}
		// Chunk imports resolve from the entry's output directory, which a name pattern can move;
		// hashing changes only the file name.
		entryRel, fullPath := b.renderedEntryRel(rel, b.output.Format, "")
		entryDir := filepath.Dir(entryRel)
		if fullPath {
			if r, err := filepath.Rel(b.output.OutDir, entryRel); err == nil {
				entryDir = filepath.Dir(r)
			}
		}
		chunk := "index.js"
		if entryDir != "" {
			chunk = entryDir + "/index.js"
		}
		entryPlans[i] = entryPlan{
			entry:    e,
			rel:      rel,
			chunk:    chunk,
			internal: b.entryModules(modpath.ModuleID(e), chunk, entrySync),
		}
	}
	entryFiles, err := b.linkEntries(entryPlans)
	if err != nil {
		return nil, err
	}

	var entryJS string
	entryOut := make(map[string]string, len(entries))
	for i, plan := range entryPlans {
		got := entryFiles[i]
		if got.mapData != "" {
			files = append(files, Output{Path: got.out + ".map", Data: got.mapData})
		}
		files = append(files, Output{Path: got.out, Data: got.js})
		entryOut[plan.entry] = got.out
		if i == 0 {
			entryJS = got.js
		}
		// An HTML page rewrites its script src from this table.
		b.sources[filepath.ToSlash(plan.entry)] = got.out
		manifest[plan.entry] = got.out
	}

	result := &Result{Files: files, Manifest: manifest, entry: entryJS}
	for _, e := range entries {
		if err := b.emitEntryCSS(result, entryOut[e], e); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// chunkPlan is one chunk file decided before any of them is linked.
type chunkPlan struct {
	rel         string
	entryID     string
	preserve    []string
	manifestKey string
}

// entryPlan is one entry file decided before any of them is linked.
type entryPlan struct {
	entry string
	rel   string
	chunk string
	// internal names the modules this entry file holds, which is what the linker parses for it.
	internal map[string]bool
}

// entryFile is the linked result of one entry.
type entryFile struct {
	out     string
	js      string
	mapData string
}

// linkPlans links every chunk, on bounded workers when the build is concurrent.
func (b *emitter) linkPlans(plans []chunkPlan) ([]string, error) {
	out := make([]string, len(plans))
	err := parallel(b.ctx, b.concurrency, len(plans), func(i int) error {
		js, err := b.linkChunk(plans[i].entryID, plans[i].rel, plans[i].preserve)
		if err != nil {
			return err
		}
		out[i] = js
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// linkEntries links and wraps every entry, on bounded workers when the build is concurrent.
func (b *emitter) linkEntries(plans []entryPlan) ([]entryFile, error) {
	out := make([]entryFile, len(plans))
	emitFmt := b.output.Format
	linkFmt := emitFmt
	if linkFmt == FormatIIFE || linkFmt == FormatUMD {
		linkFmt = FormatCJS
	}
	err := parallel(b.ctx, b.concurrency, len(plans), func(i int) error {
		plan := plans[i]
		linked, linkedMaps, err := b.linkModules(
			linkContext{format: linkFmt, chunk: plan.chunk, internal: plan.internal},
			modpath.ModuleID(plan.entry), nil,
		)
		if err != nil {
			return err
		}
		js := wrap.WrapFormat(linked, string(emitFmt), b.output.Name)
		out[i].out = b.entryOutputPath(plan.rel, emitFmt, js)
		if b.output.sourceMap(b.compilerOpts) {
			mapName := filepath.Base(out[i].out) + ".map"
			js = jsedit.AppendSourceMappingURL(js, mapName)
			mapData := b.composeAppSourceMap(linked, filepath.Base(out[i].out), linkedMaps)
			if emitFmt == FormatIIFE || emitFmt == FormatUMD {
				if n := sourcemap.LinesBeforeSourceComment(js); n > 0 {
					mapData = sourcemap.OffsetLines(mapData, n)
				}
				if indent := wrap.BodyIndentCols(string(emitFmt)); indent > 0 {
					mapData = sourcemap.OffsetColumns(mapData, indent)
				}
			}
			out[i].mapData = mapData.JSON()
		}
		out[i].js = js
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// entryOutputPath resolves a name template, EntryFileNames, or the rootDir-relative layout.
func (b *emitter) entryOutputPath(defaultRel string, format Format, js string) string {
	pattern := b.entryPattern()
	if pattern == "" {
		return filepath.Join(b.output.OutDir, filepath.FromSlash(defaultRel))
	}
	hash := ""
	if output.HasHashPlaceholder(pattern) {
		hash = output.ContentHash(js)
	}
	rel, fullPath := b.renderedEntryRel(defaultRel, format, hash)
	if fullPath {
		return rel
	}
	return filepath.Join(b.output.OutDir, filepath.FromSlash(rel))
}

// entryPattern prefers the full-path --out-file template over OutDir-joined EntryFileNames.
func (b *emitter) entryPattern() string {
	if b.output.NameTemplate != "" {
		return b.output.NameTemplate
	}
	return b.output.EntryFileNames
}

// renderedEntryRel renders an entry path without OutDir; fullPath marks a complete NameTemplate path.
func (b *emitter) renderedEntryRel(defaultRel string, format Format, hash string) (string, bool) {
	pattern := b.entryPattern()
	if pattern == "" {
		return defaultRel, false
	}
	rendered := output.RenderFileName(pattern, output.FileNameParts{
		Name:   modpath.BaseStem(defaultRel),
		Path:   modpath.Stem(filepath.ToSlash(defaultRel)),
		Ext:    modpath.Ext(defaultRel),
		Type:   "entry",
		Format: string(format),
		Hash:   hash,
	})
	return filepath.ToSlash(rendered), b.output.NameTemplate != ""
}

// chunkOutputRel returns an OutDir-relative chunk path, using the built-in layout when ChunkFileNames is empty.
func (b *emitter) chunkOutputRel(name, path string, mods []string, fallback string) string {
	if b.output.ChunkFileNames == "" {
		return fallback
	}
	hash := ""
	if output.HasHashPlaceholder(b.output.ChunkFileNames) {
		hash = shortHash(mods)
	}
	return filepath.ToSlash(output.RenderFileName(b.output.ChunkFileNames, output.FileNameParts{
		Name:   name,
		Path:   path,
		Ext:    ".js",
		Type:   "chunk",
		Format: string(FormatESM),
		Hash:   hash,
	}))
}

// entryRelPath returns the rootDir-relative entry path without extension for [path] patterns.
func entryRelPath(rootDir, abs string) string {
	p := modpath.JavascriptOutputAbs(abs)
	if r, err := filepath.Rel(rootDir, p); err == nil {
		return modpath.Stem(filepath.ToSlash(r))
	}
	return modpath.BaseStem(p)
}

// linkChunk links one chunk in the output's own format,
// which is what the entry that imports it expects;
// the chunk file itself is written without a wrapper.
func (b *emitter) linkChunk(entryID, chunkRel string, preserve []string) (string, error) {
	// A chunk file carries no source map of its own, so the per-module maps are dropped here.
	js, _, err := b.linkModules(
		linkContext{format: b.output.Format, chunk: chunkRel, internal: b.chunkModules(chunkRel)},
		entryID, preserve,
	)
	if err != nil {
		return "", err
	}
	return wrap.WrapFormat(js, string(FormatESM), ""), nil
}

// chunkModules lists the modules one chunk file contains.
// A module the build assigned elsewhere reaches this chunk as an external import,
// so parsing its body would be work no output of this file reflects.
func (b *emitter) chunkModules(rel string) map[string]bool {
	ids := make(map[string]bool, len(b.chunkPaths))
	for id, at := range b.chunkPaths {
		if at == rel {
			ids[id] = true
		}
	}
	return ids
}

// entryModules lists the modules one entry file contains: what the entry reaches,
// except the modules the build put in a chunk.
func (b *emitter) entryModules(entryID, chunk string, reached map[string]map[string]bool) map[string]bool {
	set := reached[entryID]
	ids := make(map[string]bool, len(set))
	for id := range set {
		if at, ok := b.chunkPaths[id]; !ok || at == chunk {
			ids[id] = true
		}
	}
	return ids
}

// graphPaths lists every loaded module as a path, which is what the display root is derived from.
func (b *bundler) graphPaths() []string {
	paths := make([]string, 0, b.units.Len())
	for id := range b.units.Iterator() {
		paths = append(paths, filepath.FromSlash(id))
	}
	return paths
}

// staticDeps maps each module to the modules it imports. The graph is resolved once per build,
// since chunking and CSS both ask for it, and both are read-only afterwards.
func (b *emitter) staticDeps() map[string][]string {
	return b.graph.deps()
}

// dynamicImportEdges lists import() targets; require() is synchronous and must not become a chunk root.
func (b *emitter) dynamicImportEdges() map[string]map[string]bool {
	return b.graph.asyncEdges()
}

// collectStaticDeps resolves every module's imports once.
// Parsing and resolving are independent per module,
// so a concurrent build spreads them over workers.
func (b *bundler) collectStaticDeps() map[string][]string {
	ids := b.unitIDs()
	out := make(map[string][]string, len(ids))
	resolved := make([][]string, len(ids))
	_ = parallel(b.ctx, b.concurrency, len(ids), func(i int) error {
		id := ids[i]
		unit := b.unit(id)
		file := unit.file
		if file == nil {
			file = jsedit.ParseEmittedJS(unit.code)
		}
		for _, spec := range specifiers(file) {
			target, external, err := b.resolve(filepath.FromSlash(id), spec)
			if err != nil || external || target == "" {
				continue
			}
			dep := modpath.ModuleID(target)
			if !b.units.Has(dep) {
				// A chunk must not point at a module that was never loaded, which has no entry module.
				continue
			}
			resolved[i] = append(resolved[i], dep)
		}
		return nil
	})
	for i, id := range ids {
		if len(resolved[i]) > 0 {
			out[id] = resolved[i]
		}
	}
	return out
}

// collectAsyncEdges lists the import() targets of every module.
func (b *bundler) collectAsyncEdges() map[string]map[string]bool {
	ids := b.unitIDs()
	edges := make(map[string]map[string]bool, len(ids))
	found := make([]map[string]bool, len(ids))
	_ = parallel(b.ctx, b.concurrency, len(ids), func(i int) error {
		id := ids[i]
		unit := b.unit(id)
		file := unit.file
		if file == nil {
			file = jsedit.ParseEmittedJS(unit.code)
		}
		if file.Statements == nil {
			return nil
		}
		ast.ForEachDynamicImportOrRequireCall(file, true, false, func(node *ast.Node, argument *ast.Expression) bool {
			if argument == nil || !isImportCall(node) {
				return false
			}
			spec := argument.Text()
			if spec == "" {
				return false
			}
			target, external, err := b.resolve(filepath.FromSlash(id), spec)
			if err != nil || external || target == "" {
				return false
			}
			dep := modpath.ModuleID(target)
			if !b.units.Has(dep) {
				return false
			}
			if found[i] == nil {
				found[i] = map[string]bool{}
			}
			found[i][dep] = true
			return false
		})
		return nil
	})
	for i, id := range ids {
		if len(found[i]) > 0 {
			edges[id] = found[i]
		}
	}
	return edges
}

// isImportCall reports whether node is an import() call rather than require().
func isImportCall(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindCallExpression {
		return false
	}
	callee := node.AsCallExpression().Expression
	return callee != nil && callee.Kind == ast.KindImportKeyword
}

func reach(graph map[string][]string, start string) map[string]bool {
	seen := map[string]bool{}
	stack := []string{start}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		for _, d := range graph[n] {
			if !seen[d] {
				stack = append(stack, d)
			}
		}
	}
	return seen
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func shortHash(parts []string) string {
	return output.ContentHash(strings.Join(parts, "\x00"))[:output.DefaultHashLength]
}

func (b *emitter) manualChunkName(moduleID string) string {
	if b == nil || len(b.output.ManualChunks) == 0 {
		return ""
	}
	bestKey, bestName := "", ""
	for key, name := range b.output.ManualChunks {
		if key == "" || name == "" {
			continue
		}
		if strings.Contains(moduleID, key) && len(key) > len(bestKey) {
			bestKey, bestName = key, name
		}
	}
	if bestName == "" {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, bestName)
}

func chunkName(moduleID string) string {
	base := modpath.BaseStem(moduleID)
	base = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, base)
	return base + "-" + shortHash([]string{moduleID})
}
