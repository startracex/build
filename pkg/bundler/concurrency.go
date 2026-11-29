package bundler

import (
	"context"
	"runtime"
	"sort"

	"github.com/startracex/build/pkg/asset"

	"github.com/startracex/wangpkg/pkg/concurrent"
	"golang.org/x/sync/semaphore"
)

// resolveConcurrency normalizes Options.Concurrency into a worker count of at least one.
// Zero asks for one worker per CPU, and a negative value turns parallelism off,
// which is what a caller debugging a build wants: every stage then runs inline in a fixed order.
func resolveConcurrency(n int) int {
	switch {
	case n > 0:
		return n
	case n < 0:
		return 1
	}
	if cpus := runtime.GOMAXPROCS(0); cpus > 0 {
		return cpus
	}
	return 1
}

// newWorkGroup returns a group that runs at most workers tasks at once and reports the first error.
// A nil result means the caller should run its loop inline instead.
func newWorkGroup(ctx context.Context, workers int) *concurrent.ErrGroup {
	if workers <= 1 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &concurrent.ErrGroup{Context: ctx, Weighted: semaphore.NewWeighted(int64(workers))}
}

// parallel runs fn for every index below n, at most workers at a time, and returns the first error.
// A canceled context stops the work rather than finishing it. A sequential build runs the loop inline,
// so failures surface in index order rather than at random.
func parallel(ctx context.Context, workers int, n int, fn func(i int) error) error {
	if workers <= 1 || n <= 1 {
		for i := range n {
			if err := ctxErr(ctx); err != nil {
				return err
			}
			if err := fn(i); err != nil {
				return err
			}
		}
		return nil
	}
	group := newWorkGroup(ctx, workers)
	for i := range n {
		group.Go(func() error { return fn(i) })
	}
	return group.Wait()
}

// ctxErr reports a canceled context, treating a nil one as never canceled.
func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// unit returns a loaded module, or nil when it is absent.
func (b *bundler) unit(id string) *unit {
	u, _ := b.units.Get(id)
	return u
}

// assetUnit returns a loaded asset, or nil when it is absent.
func (b *bundler) assetUnit(id string) *asset.Unit {
	au, _ := b.assets.Get(id)
	return au
}

// assetText returns the text of a URL asset,
// which the build shares between every output and page that writes the file.
// It is empty for a stylesheet, which is rewritten, and for a raw import,
// which is inlined into the module.
func (b *bundler) assetText(id string) string {
	u, _ := b.units.Get(id)
	if u == nil {
		return ""
	}
	return u.assetData
}

// unitIDs lists the loaded module ids in sorted order.
func (b *bundler) unitIDs() []string {
	ids := make([]string, 0, b.units.Len())
	for id := range b.units.Iterator() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
