package asset

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/output"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
)

// Kind classifies how an import is treated at emit time. None means the path is not an asset.
type Kind int

const (
	None Kind = iota
	Raw
	URL
	CSS
)

// Unit is one loaded asset module. It holds only what the source file decides,
// so a single unit serves every output of a build;
// the emitted name and the URL an importer sees are rendered per output by OutPath and JSModule.
type Unit struct {
	Kind Kind
	// OutRel is the emit path under the built-in layout, which depends on the content alone.
	OutRel string
	// Rel is the source-relative name the output path is rendered from,
	// kept so a caller that rewrites the content can render the name again with a hash of the text it actually writes.
	Rel    string
	Source string // absolute source path
	Text   string // decoded content, kept only for Raw imports
	Data   []byte // file content as read; every kind emits from it
	// hash is the content hash an AssetFileNames pattern substitutes.
	hash string
}

// OutPath returns the emit path one output gives this asset.
// An empty pattern keeps the built-in name, which no output can change;
// only URL assets carry a content hash in it.
func (u *Unit) OutPath(assetFileNames string) string {
	if assetFileNames == "" {
		return u.OutRel
	}
	hash := ""
	if output.HasHashPlaceholder(assetFileNames) {
		hash = u.hash
	}
	return filepath.ToSlash(output.RenderFileName(assetFileNames, output.FileNameParts{
		Name: modpath.BaseStem(u.Rel),
		Path: modpath.Stem(u.Rel),
		Ext:  modpath.Ext(u.Rel),
		Type: "asset",
		Hash: hash,
	}))
}

// JSModule returns the synthetic module an importer of this asset receives.
// A ?url import carries the public path and the emitted name,
// so its text differs between outputs even though the unit does not.
func (u *Unit) JSModule(publicPath, assetFileNames string) string {
	switch u.Kind {
	case Raw:
		return "export default " + strconv.Quote(u.Text) + ";\n"
	case CSS:
		return "export {};\n"
	default:
		return "export default " + strconv.Quote(JoinPublicPath(publicPath, u.OutPath(assetFileNames))) + ";\n"
	}
}

// Query holds ?raw / ?url flags from an import specifier.
type Query struct {
	Path  string
	Query string
	Raw   bool
	URL   bool
}

// ParseQuery splits a specifier into path and import-query flags.
func ParseQuery(spec string) Query {
	base, q, ok := strings.Cut(spec, "?")
	if !ok {
		return Query{Path: spec}
	}
	iq := Query{Path: base, Query: q}
	for part := range strings.SplitSeq(q, "&") {
		switch part {
		case "raw":
			iq.Raw = true
		case "url":
			iq.URL = true
		}
	}
	return iq
}

// ModuleKey is the graph id for an asset, including ?raw / ?url so one file can be imported under different kinds.
func ModuleKey(abs string, kind Kind) string {
	id := tspath.NormalizeSlashes(abs)
	switch kind {
	case Raw:
		return id + "?raw"
	case URL:
		return id + "?url"
	default:
		return id
	}
}

// KindForPath picks an asset kind from query flags and file extension.
func KindForPath(abs string, q Query) (Kind, bool) {
	ext := modpath.LowerExt(abs)
	switch {
	case q.Raw:
		return Raw, true
	case q.URL:
		return URL, true
	case ext == ".css", ext == ".scss", ext == ".sass", ext == ".less":
		return CSS, true
	case IsExt(ext):
		return URL, true
	default:
		return None, false
	}
}

// IsExt reports whether ext, with its dot, names a known static asset; a page counts,
// since an imported page is copied like any other asset.
func IsExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".css", ".scss", ".sass", ".less",
		".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif",
		".woff", ".woff2", ".ttf", ".eot",
		".txt", ".md", ".svgz", ".html", ".htm":
		return true
	default:
		return false
	}
}

// JoinPublicPath joins public URL prefix with a relative asset path.
func JoinPublicPath(public, rel string) string {
	rel = path.Clean(strings.ReplaceAll(rel, "\\", "/"))
	if public == "" {
		return "./" + strings.TrimPrefix(rel, "./")
	}
	if strings.HasSuffix(public, "/") {
		return public + strings.TrimPrefix(rel, "/")
	}
	return public + "/" + strings.TrimPrefix(rel, "/")
}

// Load reads an asset through fs and returns the unit. A nil fs reads the OS file system.
// The unit holds no output setting: OutPath and JSModule render one output's view of it.
func Load(fs vfs.FS, abs string, kind Kind, rootDir string) (*Unit, error) {
	data, err := modpath.ReadFile(fs, abs)
	if err != nil {
		return nil, fmt.Errorf("read asset %s: %w", abs, err)
	}
	rel := tspath.GetBaseFileName(abs)
	if rootDir != "" && tspath.PathIsAbsolute(rootDir) == tspath.PathIsAbsolute(abs) {
		if r := tspath.GetRelativePathFromDirectory(rootDir, abs, tspath.CaseSensitive); !strings.HasPrefix(r, "..") {
			rel = r
		}
	}
	rel = tspath.NormalizeSlashes(rel)
	if kind != Raw && kind != CSS {
		// An unknown kind reaches emit as a URL, which is the only form that names a file.
		kind = URL
	}
	// One digest serves both the emitted name and the [hash] placeholder.
	// Hashing the bytes directly also keeps a large asset from being copied into a string just to be read.
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	outRel := rel
	if kind == URL {
		outRel = hashedRel(rel, digest)
	}
	au := &Unit{
		Kind:   kind,
		Source: abs,
		Data:   data,
		OutRel: outRel,
		Rel:    rel,
		hash:   digest,
	}
	if kind == Raw {
		au.Text = string(data)
	}
	return au, nil
}

// ManifestPath returns the path for manifest.json beside bundle output.
func ManifestPath(outDir, outFile string) string {
	if outDir != "" {
		return filepath.Join(outDir, "manifest.json")
	}
	if outFile != "" {
		return filepath.Join(filepath.Dir(outFile), "manifest.json")
	}
	return "manifest.json"
}

func hashedRel(rel, digest string) string {
	hash := digest
	// The built-in name carries the same length [hash] expands to, so both spellings agree.
	if len(hash) > output.DefaultHashLength {
		hash = hash[:output.DefaultHashLength]
	}
	ext := modpath.Ext(rel)
	stem := modpath.Stem(rel)
	if stem == "" {
		stem = "asset"
	}
	return stem + "-" + hash + ext
}

// SourceExtensions lists the extensions the build accepts as input.
var SourceExtensions = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts", ".json"}

// IsSource reports whether path names a file the build accepts as input.
func IsSource(path string) bool {
	return modpath.HasAnyExt(path, SourceExtensions...)
}

// SupportedSource reports whether path can be loaded as source or asset.
func SupportedSource(path string) bool {
	if IsSource(path) {
		return true
	}
	return IsExt(modpath.LowerExt(path))
}
