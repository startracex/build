package plugin

import (
	"context"
	"fmt"

	"github.com/startracex/build/pkg/sourcemap"
)

// File is one emitted output file passed to Generate hooks. The map key
// is the stable identity of the file and stays the original output name.
type File struct {
	// FileName is the final output path. Empty means the map key; set it to
	// rename the output, and Result.Sources and Result.Manifest follow the new name.
	FileName string
	Data     string
}

// Plugin groups optional build hooks. Nil function fields are skipped.
// Init and Generate run once: Init before options are normalized, Generate after every file is
// emitted. Resolve, Load, and Transform run on several workers and must be safe for concurrent use.
type Plugin struct {
	Init      func(ctx context.Context, options any) (any, error)
	Generate  func(ctx context.Context, files map[string]File) (map[string]File, error)
	Load      func(ctx context.Context, id string) (code string, ok bool, err error)
	Resolve   func(ctx context.Context, source, importer string) (id string, external bool, ok bool, err error)
	Transform func(ctx context.Context, code, id string) (codeOut string, mapOut *sourcemap.Map, err error)
	Name      string
}

// RunInit calls Init on each plugin in order. A nil return keeps the current
// options; every non-nil return must have the same type as the input.
func RunInit[T any](plugins []Plugin, ctx context.Context, options T) (T, error) {
	current := options
	for _, p := range plugins {
		if p.Init == nil {
			continue
		}
		next, err := p.Init(ctx, current)
		if err != nil {
			return current, err
		}
		if next == nil {
			continue
		}
		value, ok := next.(T)
		if !ok {
			return current, fmt.Errorf("plugin: Init returned %T, want %T", next, current)
		}
		current = value
	}
	return current, nil
}

// RunResolve calls Resolve on each plugin; the first ok result wins.
func RunResolve(plugins []Plugin, ctx context.Context, source, importer string) (id string, external bool, ok bool, err error) {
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
func RunLoad(plugins []Plugin, ctx context.Context, id string) (code string, ok bool, err error) {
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
func RunTransform(plugins []Plugin, ctx context.Context, code, sourceText, id string, prev *sourcemap.Map) (string, *sourcemap.Map, error) {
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

// RunGenerate runs Generate on every plugin that defines it, in order.
func RunGenerate(plugins []Plugin, ctx context.Context, files map[string]File) (map[string]File, error) {
	var err error
	for _, p := range plugins {
		if p.Generate == nil {
			continue
		}
		files, err = p.Generate(ctx, files)
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}
