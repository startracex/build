package bundler

import (
	"fmt"

	"github.com/startracex/properpack/pkg/link"
	"github.com/startracex/properpack/pkg/sourcemap"
)

type linkResolver struct{ b *emitter }

func (r linkResolver) Resolve(importer, spec string) (string, bool, error) {
	return r.b.resolve(importer, spec)
}

type linkChunks struct{ b *emitter }

func (c linkChunks) ChunkPath(moduleID string) (rel string, ok bool) {
	if c.b == nil || c.b.chunkPaths == nil {
		return "", false
	}
	rel, ok = c.b.chunkPaths[moduleID]
	return rel, ok && rel != ""
}

// linkInput returns what one Link call consumes: every module as this output renders it.
// A split build links one file per chunk,
// so the text is rendered once per output rather than once per link.
func (e *emitter) linkInput() map[string]link.Module {
	if e.mods != nil {
		return e.mods
	}
	mods := make(map[string]link.Module, e.units.Len())
	for id, unit := range e.units.Iterator() {
		mods[id] = link.Module{ID: id, Code: e.assetModule(id, unit), JSMap: unit.jsMap}
	}
	e.mods = mods
	return mods
}

// internalModules narrows a link input to the modules one file contains.
// The entry and the preserved modules stay in the set even when the caller's list disagrees,
// since the linker has to find the module it starts from and the ones a chunk exports.
func internalModules(mods map[string]link.Module, internal map[string]bool, entryID string, preserve []string) map[string]link.Module {
	view := make(map[string]link.Module, len(internal)+len(preserve)+1)
	for id := range internal {
		if mod, ok := mods[id]; ok {
			view[id] = mod
		}
	}
	if mod, ok := mods[entryID]; ok {
		view[entryID] = mod
	}
	for _, id := range preserve {
		if mod, ok := mods[id]; ok {
			view[id] = mod
		}
	}
	return view
}

// linkModules emits one file from the graph. lc carries the format, the chunk path, and the modules
// this file holds, so the caller chooses them per call instead of the emitter holding them between calls.
// The per-module maps come back with the text rather than landing on the emitter,
// so two chunks can be linked at once.
func (e *emitter) linkModules(lc linkContext, entryID string, preserve []string) (string, map[string]*sourcemap.Map, error) {
	mods := e.linkInput()
	if lc.internal != nil {
		mods = internalModules(mods, lc.internal, entryID, preserve)
	}
	rootDir := e.rootDir
	if e.displayRoot != "" {
		rootDir = e.displayRoot
	}
	res, err := link.Link(mods, entryID, link.Options{
		Format:          string(lc.format),
		LinkingChunk:    lc.chunk,
		Chunks:          linkChunks{e},
		Resolver:        linkResolver{e},
		Cache:           e.linkCache,
		ParseCache:      e.parseCache,
		PreserveExports: preserve,
		CWD:             e.cwd,
		RootDir:         rootDir,
		FS:              e.fs,
		// An output without a map would discard it, so the linker skips building one.
		SourceMap: e.output.sourceMap(e.compilerOpts),
	})
	if err != nil {
		return "", nil, err
	}
	linkedMaps := make(map[string]*sourcemap.Map, len(res.Maps))
	for id, mapJSON := range res.Maps {
		m, err := sourcemap.ParseMap(mapJSON)
		if err != nil {
			return "", nil, fmt.Errorf("parse linked source map for %s: %w", id, err)
		}
		if !m.IsZero() {
			linkedMaps[id] = m
		}
	}
	return res.Code, linkedMaps, nil
}
