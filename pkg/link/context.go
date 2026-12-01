package link

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/treeshake"
	"github.com/startracex/tsgo/pkg/ast"
)

type linkContext struct {
	opts Options
}

// chunkSpec returns the specifier from the current output file to a target chunk;
// both paths are relative to the output root, so a subdirectory entry uses "..",
// and an empty LinkingChunk means the current file is at the root.
func (c *linkContext) chunkSpec(target string) string {
	rel := target
	if base := c.opts.LinkingChunk; base != "" {
		if dir := filepath.Dir(base); dir != "" {
			if r, err := filepath.Rel(dir, target); err == nil {
				rel = r
			}
		}
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, ".") {
		rel = "./" + rel
	}
	return rel
}

// parse returns the parse tree of one module, through the caller's cache when it supplied one.
// Linking only reads a tree, so a tree built for an earlier Link call serves this one too.
func (c *linkContext) parse(id, src string) *ast.SourceFile {
	if c.opts.ParseCache != nil {
		return c.opts.ParseCache.Parse(id, src)
	}
	return jsedit.ParseEmittedJS(src)
}

// cjsFormat reports whether the output is a script (CommonJS or its IIFE/UMD wrappers).
func (c *linkContext) cjsFormat() bool {
	switch c.opts.Format {
	case "cjs", "iife", "umd":
		return true
	default:
		return false
	}
}

func (c *linkContext) resolve(importer, spec string) (resolved string, external bool, err error) {
	if c.opts.Resolver == nil {
		return "", false, fmt.Errorf("link: no resolver")
	}
	return c.opts.Resolver.Resolve(importer, spec)
}

// sideEffectsFree reports whether a module can be dropped from a side-effect-only import,
// through the caller's cache when one is supplied.
func (c *linkContext) sideEffectsFree(file string) bool {
	if c.opts.Cache != nil {
		return c.opts.Cache.sideEffectsFree(c.opts.FS, file)
	}
	return treeshake.ModuleSideEffectsFree(c.opts.FS, file)
}

func (c *linkContext) chunkRel(moduleID string) string {
	if c.opts.Chunks == nil {
		return ""
	}
	rel, ok := c.opts.Chunks.ChunkPath(moduleID)
	if !ok {
		return ""
	}
	return rel
}

func (c *linkContext) splitDynamicImport(moduleID string) (string, bool) {
	if c.opts.Chunks == nil {
		return "", false
	}
	rel, ok := c.opts.Chunks.ChunkPath(moduleID)
	if !ok || rel == "" || rel == c.opts.LinkingChunk {
		return "", false
	}
	return fmt.Sprintf("import(%s)", strconv.Quote(c.chunkSpec(rel))), true
}
