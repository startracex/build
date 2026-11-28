package bundler

import (
	"fmt"

	"github.com/startracex/build/pkg/link"
	"github.com/startracex/build/pkg/sourcemap"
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

// linkInput returns what one Link call consumes: every module as this output renders it. A split
// build links one file per chunk, so the text is rendered once per output rather than once per link.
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

// linkModules emits one file from the graph. lc carries the format and the chunk path, so the caller
// chooses them per call instead of the emitter holding them between calls.
func (e *emitter) linkModules(lc linkContext, entryID string, preserve []string) (string, error) {
	res, err := link.Link(e.linkInput(), entryID, link.Options{
		Format:          string(lc.format),
		LinkingChunk:    lc.chunk,
		Chunks:          linkChunks{e},
		Resolver:        linkResolver{e},
		Cache:           e.linkCache,
		PreserveExports: preserve,
		CWD:             e.cwd,
		RootDir:         e.rootDir,
		FS:              e.fs,
	})
	if err != nil {
		return "", err
	}
	linkedMaps := make(map[string]*sourcemap.Map, len(res.Maps))
	for id, mapJSON := range res.Maps {
		m, err := sourcemap.ParseMap(mapJSON)
		if err != nil {
			return "", fmt.Errorf("parse linked source map for %s: %w", id, err)
		}
		if !m.IsZero() {
			linkedMaps[id] = m
		}
	}
	e.linkedMaps = linkedMaps
	return res.Code, nil
}
