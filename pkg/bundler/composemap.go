package bundler

import (
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/sourcemap"
)

// composeAppSourceMap composes the emitted text back to its sources.
// linkedMaps is the result of the link that produced js,
// passed in rather than read from the emitter so callers can compose while another chunk is still linking.
func (b *emitter) composeAppSourceMap(js, file string, linkedMaps map[string]*sourcemap.Map) *sourcemap.Map {
	var paths []string
	for id := range b.units.Iterator() {
		paths = append(paths, filepath.FromSlash(id))
	}
	root := ""
	if b.rootDir != "" {
		root = b.rootDir
	} else {
		root = modpath.DisplayRoot(b.cwd, paths)
	}
	var mods []sourcemap.ModuleMap
	for id, unit := range b.units.Iterator() {
		if unit.asset {
			continue
		}
		abs := filepath.FromSlash(id)
		display := modpath.DisplayRel(root, abs)
		jsMap := unit.jsMap
		if linkedMaps != nil {
			if remapped, ok := linkedMaps[id]; ok && !remapped.IsZero() {
				jsMap = remapped
			}
		}
		mods = append(mods, sourcemap.ModuleMap{
			Display:  display,
			Original: unit.source,
			JSMap:    jsMap,
		})
	}
	return sourcemap.ComposeLinked(b.fs, js, file, mods)
}
