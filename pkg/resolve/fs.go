package resolve

import (
	"sync"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
)

// realpathFS retries a failed probe through the path's target:
// Windows refuses untrusted mount points,
// and a package manager can leave dependency directories as unreadable reparse points whose link target stays readable.
// A non-OS base FS does its own resolution, so Realpath answers instead.
type realpathFS struct {
	vfs.FS
	native bool
	cache  sync.Map // rooted path string -> tspath.RootedPath
	// dirs caches the canonical form of a directory. A reparse point is a directory,
	// so resolving one per directory serves every file under it,
	// while resolving per file walks every component again.
	dirs sync.Map // native directory -> canonical directory
}

func newRealpathFS(base vfs.FS, native bool) *realpathFS {
	return &realpathFS{FS: base, native: native}
}

// real reports the target of p and whether it differs from p.
func (f *realpathFS) real(p tspath.RootedPath) (tspath.RootedPath, bool) {
	key := p.AsString()
	if cached, ok := f.cache.Load(key); ok {
		target, _ := cached.(tspath.RootedPath)
		return target, target != p
	}
	target := p
	if !f.native {
		target = f.FS.Realpath(p)
		f.cache.Store(key, target)
		return target, target != p
	}
	// EvalSymlinks walks links one component at a time, succeeding where opening a handle to the whole path fails.
	if real, err := filepath.EvalSymlinks(filepath.FromSlash(key)); err == nil && real != "" {
		target = tspath.RootedPathFromAbsolute(filepath.ToSlash(real))
	}
	f.cache.Store(key, target)
	return target, target != p
}

// realNative returns the target of a native absolute path, or the path itself when unresolved.
// The directory is resolved through links and the file name is kept,
// because a reparse point the file system refuses to traverse is a directory:
// resolving one per directory costs far less than walking every component of every resolved file.
func (f *realpathFS) realNative(path string) string {
	dir, base := filepath.Dir(path), filepath.Base(path)
	canonical := f.realDir(dir)
	if canonical == dir {
		return path
	}
	return filepath.Join(canonical, base)
}

// realDir returns the canonical form of a directory, reading the file system once per directory.
func (f *realpathFS) realDir(dir string) string {
	key := filepath.ToSlash(dir)
	if cached, ok := f.dirs.Load(key); ok {
		canonical, _ := cached.(string)
		return canonical
	}
	canonical := dir
	if f.native {
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != "" {
			canonical = real
		}
	} else if rooted, ok := tspath.TryRootedPathFromAbsolute(key); ok {
		canonical = filepath.FromSlash(f.FS.Realpath(rooted).AsString())
	}
	f.dirs.Store(key, canonical)
	return canonical
}

func (f *realpathFS) FileExists(path tspath.RootedFilePath) bool {
	if f.FS.FileExists(path) {
		return true
	}
	if target, changed := f.real(tspath.RootedPath(path)); changed {
		return f.FS.FileExists(tspath.RootedFilePathFromPath(target))
	}
	return false
}

func (f *realpathFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if f.FS.DirectoryExists(path) {
		return true
	}
	if target, changed := f.real(tspath.RootedPath(path)); changed {
		return f.FS.DirectoryExists(tspath.RootedDirectoryPathFromPath(target))
	}
	return false
}

func (f *realpathFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if contents, ok := f.FS.ReadFile(path); ok {
		return contents, true
	}
	if target, changed := f.real(tspath.RootedPath(path)); changed {
		return f.FS.ReadFile(tspath.RootedFilePathFromPath(target))
	}
	return "", false
}

func (f *realpathFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	if info := f.FS.Stat(path); info != nil {
		return info
	}
	if target, changed := f.real(path); changed {
		return f.FS.Stat(target)
	}
	return nil
}

func (f *realpathFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	entries := f.FS.GetAccessibleEntries(path)
	if len(entries.Files) > 0 || len(entries.Directories) > 0 {
		return entries
	}
	if target, changed := f.real(tspath.RootedPath(path)); changed {
		return f.FS.GetAccessibleEntries(tspath.RootedDirectoryPathFromPath(target))
	}
	return entries
}
