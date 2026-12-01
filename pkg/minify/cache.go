package minify

import (
	"sync"

	"github.com/startracex/properpack/pkg/sourcemap"
)

// Cache shares results between calls that minify the same text,
// which is what a build that writes one directory per target produces.
// A nil Cache minifies without sharing.
type Cache struct {
	mu      sync.Mutex
	results map[cacheKey]Result
}

// cacheKey identifies the work: minify is a pure function of the text and its options.
// The file name only names the map, so a shared result is retargeted to the caller's file.
type cacheKey struct {
	src  string
	opts Options
}

// NewCache returns an empty cache.
func NewCache() *Cache {
	return &Cache{results: map[cacheKey]Result{}}
}

// Minify returns the result for src, reusing an earlier one when the text and options match.
func (c *Cache) Minify(fileName, src string, opts Options) (Result, error) {
	if c == nil {
		return Minify(fileName, src, opts)
	}
	key := cacheKey{src: src, opts: opts}
	c.mu.Lock()
	cached, hit := c.results[key]
	c.mu.Unlock()
	if hit {
		res := Result{Code: cached.Code}
		if cloned := cached.Map.Clone(); cloned != nil {
			// The map names the file it was minified from, so it points at this one instead.
			res.Map = sourcemap.RetargetSourceMap(cloned, "", fileName, "", "", "")
		}
		return res, nil
	}
	res, err := Minify(fileName, src, opts)
	if err != nil {
		return Result{}, err
	}
	// The cache keeps its own copy, so the caller composing with the returned map
	// never writes the state the next hit clones.
	stored := res
	stored.Map = res.Map.Clone()
	c.mu.Lock()
	c.results[key] = stored
	c.mu.Unlock()
	return res, nil
}
