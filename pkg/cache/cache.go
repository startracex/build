package cache

import (
	"encoding/json/v2"
	"os"
	"sync"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
)

// TranspileCache stores transpile results by content hash under dir, on fs when set or the OS file system otherwise.
type TranspileCache struct {
	fs   vfs.FS
	dir  string
	lock [lockStripes]sync.Mutex
}

// lockStripes shards the lock by key, so concurrent reads of different modules never queue:
// one lock for the whole cache would cap loading at a single core.
const lockStripes = 64

// Entry is one cached transpile result.
type Entry struct {
	JS  string `json:"js"`
	Map string `json:"map,omitempty"`
}

// NewTranspileCache returns a cache under dir, or nil when dir is empty.
// An injected fs caches in the build tree so a virtual or wasm build caches where it reads;
// nil uses the OS file system.
func NewTranspileCache(fs vfs.FS, dir string) *TranspileCache {
	if dir == "" {
		return nil
	}
	return &TranspileCache{dir: dir, fs: fs}
}

// stripe picks the lock for one key; a byte per key is enough to keep neighbours apart.
func (c *TranspileCache) stripe(key string) *sync.Mutex {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return &c.lock[h%lockStripes]
}

// Get loads a cache entry, decoding while it reads on the OS file system; a nil cache always misses.
func (c *TranspileCache) Get(key string) (Entry, bool) {
	if c == nil {
		return Entry{}, false
	}
	mu := c.stripe(key)
	mu.Lock()
	defer mu.Unlock()
	path := filepath.Join(c.dir, key+".json")
	if c.fs != nil {
		rooted, ok := tspath.TryRootedFilePathFromAbsolute(path)
		if !ok {
			return Entry{}, false
		}
		text, ok := c.fs.ReadFile(rooted)
		if !ok {
			return Entry{}, false
		}
		var ent Entry
		if json.Unmarshal([]byte(text), &ent) != nil || ent.JS == "" {
			return Entry{}, false
		}
		return ent, true
	}
	f, err := os.Open(filepath.Native(path))
	if err != nil {
		return Entry{}, false
	}
	defer f.Close()
	var ent Entry
	if json.UnmarshalRead(f, &ent) != nil || ent.JS == "" {
		return Entry{}, false
	}
	return ent, true
}

// Put stores a cache entry, encoding straight to the file on the OS file system; a nil cache drops it.
func (c *TranspileCache) Put(key string, ent Entry) {
	if c == nil {
		return
	}
	// The stripe keeps two writes of one key from interleaving; distinct keys never wait for each other.
	mu := c.stripe(key)
	mu.Lock()
	defer mu.Unlock()
	path := filepath.Join(c.dir, key+".json")
	if c.fs != nil {
		// WriteFile creates the directory of the entry when the fs supports it.
		rooted, ok := tspath.TryRootedFilePathFromAbsolute(path)
		if !ok {
			return
		}
		buf, err := json.Marshal(ent)
		if err != nil {
			return
		}
		if c.fs.WriteFile(rooted, string(buf)) != nil {
			_ = c.fs.Remove(tspath.RootedPath(rooted))
		}
		return
	}
	_ = os.MkdirAll(c.dir, 0o755)
	// Removing a partial entry keeps the cache directory clean; it would decode as a miss anyway.
	native := filepath.Native(path)
	f, err := os.OpenFile(native, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return
	}
	err = json.MarshalWrite(f, ent)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(native)
	}
}
