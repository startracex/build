package bundler

import (
	"strings"

	"github.com/startracex/build/pkg/asset"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/output"
)

// emitEntryCSS writes one concatenated stylesheet beside the entry JS output.
func (b *bundler) emitEntryCSS(result *Result, jsOut, entryAbs string) {
	if b.outMode != ModeApp {
		return
	}
	css, sources := b.cssForEntry(entryAbs)
	if css == "" {
		return
	}
	cssPath := jsOut
	if b.output.AssetFileNames != "" {
		root := b.rootDir
		if root == "" {
			root = modpath.DisplayRoot(b.cwd, []string{entryAbs})
		}
		rel := entryRelPath(root, entryAbs)
		hash := ""
		if output.HasHashPlaceholder(b.output.AssetFileNames) {
			hash = output.ContentHash(css)
		}
		rendered := output.RenderFileName(b.output.AssetFileNames, output.FileNameParts{
			Name:   modpath.BaseStem(rel),
			Path:   rel,
			Ext:    ".css",
			Type:   "asset",
			Format: string(b.format),
			Hash:   hash,
		})
		// A single-file output still owns the directory it writes to, so the pattern is relative to it.
		outRoot := b.output.OutDir
		if outRoot == "" && b.output.OutFile != "" {
			outRoot = filepath.Dir(b.output.OutFile)
		}
		cssPath = filepath.Join(outRoot, filepath.FromSlash(rendered))
	} else {
		if cssPath == "" {
			base := filepath.Base(modpath.JavascriptOutputAbs(entryAbs))
			if b.output.OutDir != "" {
				cssPath = filepath.Join(b.output.OutDir, base)
			} else {
				cssPath = base
			}
		}
		cssPath = modpath.ReplaceExt(cssPath, ".css")
	}
	result.Files = append(result.Files, Output{Path: cssPath, Data: css})
	if result.Manifest == nil {
		result.Manifest = map[string]string{}
	}
	for src := range sources {
		result.Manifest[src] = cssPath
	}
	if b.entryCSS[b.output.OutDir] == nil {
		b.entryCSS[b.output.OutDir] = map[string]string{}
	}
	b.entryCSS[b.output.OutDir][modpath.ModuleID(entryAbs)] = cssPath
}

func (b *bundler) cssForEntry(entryAbs string) (string, map[string]bool) {
	graph := b.staticDeps()
	reached := reach(graph, modpath.ModuleID(entryAbs))
	ids := keysOf(reached)
	var parts []string
	sources := map[string]bool{}
	for _, id := range ids {
		au := b.assets[id]
		if au == nil || au.Kind != asset.CSS {
			continue
		}
		parts = append(parts, string(au.Data))
		sources[au.Source] = true
	}
	return strings.Join(parts, "\n"), sources
}
