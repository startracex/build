package plugin

import (
	"context"

	"github.com/startracex/build/pkg/sourcemap"
)

// HookCtx carries context into plugin hooks.
type HookCtx struct {
	Context context.Context
}

// File is one emitted output file passed to GenerateBundle hooks. The map key
// is the stable identity of the file and stays the original output name.
type File struct {
	// FileName is the final output path. Empty means the map key; set it to
	// rename the output, and Result.Sources and Result.Manifest follow the new name.
	FileName string
	Data     string
}

// Plugin groups optional build hooks. Nil function fields are skipped.
// A build loads modules on several workers, so Resolve, Load, and Transform are called concurrently
// and must be safe for concurrent use; GenerateBundle runs once, after every file is emitted.
type Plugin struct {
	GenerateBundle func(ctx HookCtx, files map[string]File) (map[string]File, error)
	Load           func(ctx HookCtx, id string) (code string, ok bool, err error)
	Resolve        func(ctx HookCtx, source, importer string) (id string, external bool, ok bool, err error)
	Transform      func(ctx HookCtx, code, id string) (codeOut string, mapOut *sourcemap.Map, err error)
	Name           string
}

// RunResolve calls Resolve on each plugin; the first ok result wins.
func RunResolve(plugins []Plugin, ctx HookCtx, source, importer string) (id string, external bool, ok bool, err error) {
	for _, p := range plugins {
		if p.Resolve == nil {
			continue
		}
		id, external, ok, err = p.Resolve(ctx, source, importer)
		if err != nil || ok {
			return
		}
	}
	return "", false, false, nil
}

// RunLoad calls Load on each plugin; the first ok result wins.
func RunLoad(plugins []Plugin, ctx HookCtx, id string) (code string, ok bool, err error) {
	for _, p := range plugins {
		if p.Load == nil {
			continue
		}
		code, ok, err = p.Load(ctx, id)
		if err != nil || ok {
			return
		}
	}
	return "", false, nil
}

// RunTransform runs Transform in order, chaining each returned map onto the previous one and onto prev, the map that already describes code.
// The result maps the final text back to the original source, so the caller can use it as is rather than composing again.
func RunTransform(plugins []Plugin, ctx HookCtx, code, sourceText, id string, prev *sourcemap.Map) (string, *sourcemap.Map, error) {
	currentMap := prev
	for _, p := range plugins {
		if p.Transform == nil {
			continue
		}
		out, nextMap, err := p.Transform(ctx, code, id)
		if err != nil {
			return "", nil, err
		}
		if !nextMap.IsZero() {
			currentMap = sourcemap.Compose(currentMap, nextMap, sourceText)
		}
		code = out
	}
	return code, currentMap, nil
}

// RunGenerateBundle runs GenerateBundle on every plugin that defines it, in order.
func RunGenerateBundle(plugins []Plugin, ctx HookCtx, files map[string]File) (map[string]File, error) {
	var err error
	for _, p := range plugins {
		if p.GenerateBundle == nil {
			continue
		}
		files, err = p.GenerateBundle(ctx, files)
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}
