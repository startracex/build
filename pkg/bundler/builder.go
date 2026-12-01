package bundler

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/startracex/properpack/pkg/plugin"
)

// Builder keeps one configuration and the graph its last build produced,
// so a build can run again without starting over.
// A rebuild parses and transpiles only the modules whose text changed;
// the rest come from the previous graph and are walked again through their recorded dependencies,
// after which every output is linked and emitted as usual.
type Builder struct {
	mu   sync.Mutex
	opts Options
	// graph is what the last successful build produced; the next rebuild reuses its units.
	graph *bundler
	// last is what the last attempt built, even when it failed,
	// so a watcher can keep polling the files that build was reading.
	last *bundler
}

// NewBuilder prepares a configuration for repeated builds.
// Plugins run their Init hook here, once, so a rebuild does not re-apply it.
func NewBuilder(ctx context.Context, opts Options) (*Builder, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts, err := plugin.RunInit(opts.Plugins, ctx, opts)
	if err != nil {
		return nil, err
	}
	if _, err := opts.normalizedOutputs(); err != nil {
		return nil, err
	}
	return &Builder{opts: opts}, nil
}

// Rebuild emits every output of the current files.
// The first call loads the whole graph; a later one reads each input again
// and keeps the module the last build transpiled when the text is unchanged.
// After an error the previous graph is kept for reuse, so the next call tries again from the same baseline.
func (b *Builder) Rebuild(ctx context.Context) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	outputs, err := b.opts.normalizedOutputs()
	if err != nil {
		return nil, err
	}
	graph, roots, err := loadGraphWith(ctx, b.opts, outputs, b.graph)
	if graph != nil {
		b.last = graph
	}
	if err != nil {
		return nil, err
	}
	result, err := graph.produce(outputs, roots)
	if err != nil {
		return nil, err
	}
	b.graph = graph
	return result.finishResult(nil)
}

// Inputs lists the files the last build read, which is what a watcher has to poll.
// A failed build still lists what it managed to read, so fixing one of those files triggers the next try.
// Assets appear once per import form, as the same file may be read as a URL and as raw text.
func (b *Builder) Inputs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, path)
	}
	for id := range b.last.inputs.Iterator() {
		path, _, _ := strings.Cut(id, "?")
		add(path)
	}
	// A page is read before any module, so it is a build input even though no module stands for it.
	for _, page := range b.last.pages {
		add(page.path)
	}
	sort.Strings(out)
	return out
}
