package bundler

import (
	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/tsgo/pkg/core"
)

// OutputOptions configures one emit target, like a Rollup output entry.
type OutputOptions struct {
	Format  Format
	OutFile string
	OutDir  string
	Name    string // global name for IIFE/UMD
	// NameTemplate marks OutFile as a full per-entry filename pattern.
	NameTemplate string
	// EntryFileNames is a filename pattern joined with OutDir.
	EntryFileNames string
	// ChunkFileNames is a filename pattern for split chunks.
	ChunkFileNames string
	// AssetFileNames is a filename pattern for emitted assets and CSS.
	AssetFileNames string
	// SourceMap writes .map files. Nil inherits CompilerOptions.SourceMap.
	SourceMap *bool
	// Declaration writes .d.ts files in library mode only. Nil inherits CompilerOptions.
	Declaration *bool
	// DeclarationMap writes .d.ts.map files when Declaration is on. Nil inherits CompilerOptions.DeclarationMap.
	DeclarationMap *bool
	// Manifest writes a JSON map of source assets to emitted paths.
	Manifest bool
	// PublicPath prefixes emitted asset URLs for ?url and file imports.
	PublicPath string
	// ManualChunks maps a module path substring to a chunk name under chunks/; app mode only.
	ManualChunks map[string]string
	// DepsDir moves bundled packages under this directory in library mode; empty keeps node_modules.
	DepsDir string
}

func (o OutputOptions) declaration(compilerOpts *core.CompilerOptions) bool {
	if o.Declaration != nil {
		return *o.Declaration
	}
	return compilerOpts != nil && (compilerOpts.Declaration == core.TSTrue || compilerOpts.Composite == core.TSTrue)
}

func (o OutputOptions) declarationMap(compilerOpts *core.CompilerOptions) bool {
	if !o.declaration(compilerOpts) {
		return false
	}
	if o.DeclarationMap != nil {
		return *o.DeclarationMap
	}
	return compilerOpts != nil && compilerOpts.DeclarationMap == core.TSTrue
}

func (o OutputOptions) sourceMap(compilerOpts *core.CompilerOptions) bool {
	if o.SourceMap != nil {
		return *o.SourceMap
	}
	return compilerOpts != nil && compilerOpts.SourceMap == core.TSTrue
}

// anySourceMap reports whether the graph must be transpiled with maps for at least one output.
func anySourceMap(outputs []OutputOptions, compilerOpts *core.CompilerOptions) bool {
	for _, out := range outputs {
		if out.sourceMap(compilerOpts) {
			return true
		}
	}
	return false
}

// outputRootOf returns the directory an output writes its files under.
func outputRootOf(out OutputOptions) string {
	if out.OutDir != "" {
		return out.OutDir
	}
	if out.OutFile != "" {
		return filepath.Dir(out.OutFile)
	}
	return ""
}

// minifyShape is the part of an output that decides the text a stage sees.
// Where the files land is left out, since two targets that differ only by directory emit the same text.
type minifyShape struct {
	format         Format
	name           string
	nameTemplate   string
	entryFileNames string
	chunkFileNames string
	assetFileNames string
	publicPath     string
	depsDir        string
}

// textShape returns the options that decide the bytes an output writes.
func (o OutputOptions) textShape() minifyShape {
	return minifyShape{
		format:         o.Format,
		name:           o.Name,
		nameTemplate:   o.NameTemplate,
		entryFileNames: o.EntryFileNames,
		chunkFileNames: o.ChunkFileNames,
		assetFileNames: o.AssetFileNames,
		publicPath:     o.PublicPath,
		depsDir:        o.DepsDir,
	}
}

// contentShape is what decides the bytes one output writes; where they land is left out,
// since two outputs of one shape differ only by the directory their files go to.
// A split output lays its files out differently from a single-file one, so the layout is part of it.
type contentShape struct {
	minifyShape
	split          bool
	outFileBase    string
	sourceMap      bool
	declaration    bool
	declarationMap bool
}

// contentShape reports the options that shape this output's files.
// A ManualChunks map decides which modules share a chunk and has no fixed order to compare,
// so an output that sets one never matches another.
func (o OutputOptions) contentShape(compilerOpts *core.CompilerOptions) (contentShape, bool) {
	if len(o.ManualChunks) > 0 {
		return contentShape{}, false
	}
	// The entry's file name reaches the text through the source map comment, so it is part of the shape.
	base := ""
	if o.OutFile != "" {
		base = filepath.Base(o.OutFile)
	}
	return contentShape{
		minifyShape:    o.textShape(),
		split:          o.OutDir != "",
		outFileBase:    base,
		sourceMap:      o.sourceMap(compilerOpts),
		declaration:    o.declaration(compilerOpts),
		declarationMap: o.declarationMap(compilerOpts),
	}, true
}

// The patterns a page-anchored app build falls back to, matching Vite's asset layout: entry scripts,
// split chunks, and assets all land under assets/ with a content hash, and the page rewrites its URLs.
const (
	webEntryFileNames = "assets/[name]-[hash].js"
	webChunkFileNames = "assets/[name]-[hash].js"
	webAssetFileNames = "assets/[name]-[hash].[ext]"
)

// applyWebDefaults fills the name patterns a page-anchored app build leaves unset.
// A page makes the build a website, so its output follows the layout Vite users expect;
// an explicit pattern still wins,
// and library output keeps its per-module paths because a library's file names are part of its interface.
func applyWebDefaults(outs []OutputOptions, mode Mode, hasPages bool) {
	if !hasPages || mode != ModeApp {
		return
	}
	for i := range outs {
		if outs[i].EntryFileNames == "" && outs[i].NameTemplate == "" {
			outs[i].EntryFileNames = webEntryFileNames
		}
		if outs[i].ChunkFileNames == "" {
			outs[i].ChunkFileNames = webChunkFileNames
		}
		if outs[i].AssetFileNames == "" {
			outs[i].AssetFileNames = webAssetFileNames
		}
	}
}

func (o Options) normalizedOutputs() ([]OutputOptions, error) {
	outs := append([]OutputOptions(nil), o.Outputs...)
	if len(outs) == 0 {
		outs = []OutputOptions{{}}
	}
	for i := range outs {
		format, err := normalizeFormat(outs[i].Format)
		if err != nil {
			return nil, err
		}
		outs[i].Format = format
	}
	return outs, nil
}
