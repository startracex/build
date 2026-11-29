package bundler

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/startracex/build/pkg/asset"
	"github.com/startracex/build/pkg/css"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/modpath"
	"github.com/startracex/build/pkg/output"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/vfs"
)

// htmlPage is one HTML entry: its source text plus the references the build rewrites.
// The document is never re-serialized; only the byte ranges of the URLs change, so formatting,
// attribute order, quoting, and everything the build does not own survive untouched.
type htmlPage struct {
	path string
	src  string
	refs []htmlRef
	// styles are the <style> bodies, which are CSS the build rewrites in place.
	styles []htmlStyle
	// headEnd is where </head> starts, or 0 when the page closes the head implicitly.
	// A stylesheet the page's scripts imported is linked there,
	// the way Vite appends the tag it injects.
	headEnd int
}

// htmlStyle is one <style> body: the CSS text and the range it occupies in the page source.
type htmlStyle struct {
	body htmlRange
	text string
}

// refKind tells emitPages how to resolve a reference.
type refKind int

const (
	// refScript is a <script src> whose target became a module entry.
	refScript refKind = iota
	// refInline is a <script type="module"> body extracted to a module of its own.
	refInline
	// refStyle is a <link rel="stylesheet"> emitted as its own stylesheet with its URLs rewritten.
	refStyle
	// refAsset is any other local URL in a tag the build owns.
	refAsset
	// refSrcset is a comma separated list of asset URLs.
	refSrcset
)

// htmlRef is one URL in the page source, located by the byte range of its value.
type htmlRef struct {
	value string
	abs   string
	id    string
	text  string
	attr  string
	// start and end bound the attribute value inside the page source, quotes excluded.
	start, end int
	// body bounds the inline module source, and insertAt is where its src attribute goes.
	body     htmlRange
	insertAt int
	items    []srcsetItem
	kind     refKind
}

// srcsetItem is one "url descriptor" pair from a srcset attribute.
type srcsetItem struct {
	url  string
	desc string
	abs  string
}

// htmlRange is a byte range in the page source.
type htmlRange struct {
	start, end int
}

// htmlEntries is what the .html entries expand to: the pages themselves and the modules their tags load.
type htmlEntries struct {
	pages  []*htmlPage
	roots  []string
	inline map[string]string
}

// HasPageEntries reports whether any entry is an HTML page. A page is a website,
// so app layout is the only sensible default for it:
// library layout would emit one file per module and leave the page's script importing its siblings.
func HasPageEntries(entries []string) bool {
	for _, entry := range entries {
		if ext := modpath.LowerExt(entry); ext == ".html" || ext == ".htm" {
			return true
		}
	}
	return false
}

// expandHTMLEntries splits .html entries into pages and module roots, keeping the first-seen order.
// Repeated pages and repeated references collapse to one entry, so a script shared by two pages emits once.
func expandHTMLEntries(fs vfs.FS, roots []string) (*htmlEntries, error) {
	out := &htmlEntries{inline: map[string]string{}}
	seenPage := map[string]bool{}
	seenRoot := map[string]bool{}
	for _, root := range roots {
		if ext := modpath.LowerExt(root); ext != ".html" && ext != ".htm" {
			out.addRoot(root, seenRoot)
			continue
		}
		if seenPage[root] {
			continue
		}
		seenPage[root] = true
		page, err := parseHTMLPage(fs, root)
		if err != nil {
			return nil, err
		}
		out.pages = append(out.pages, page)
		for _, ref := range page.refs {
			if ref.kind != refScript && ref.kind != refInline {
				continue
			}
			if !out.addRoot(ref.id, seenRoot) {
				continue
			}
			if ref.kind == refInline {
				out.inline[ref.id] = ref.text
			}
		}
	}
	if len(out.pages) > 0 && len(out.roots) == 0 {
		return nil, fmt.Errorf("%s loads no script; add a <script src> or an inline <script type=\"module\">", out.pages[0].path)
	}
	return out, nil
}

func (e *htmlEntries) addRoot(id string, seen map[string]bool) bool {
	if seen[id] {
		return false
	}
	seen[id] = true
	e.roots = append(e.roots, id)
	return true
}

// parseHTMLPage reads one page and locates every reference the build rewrites.
func parseHTMLPage(fs vfs.FS, pagePath string) (*htmlPage, error) {
	data, err := modpath.ReadFile(fs, pagePath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", pagePath, err)
	}
	page := &htmlPage{path: pagePath, src: string(data)}
	dir := filepath.Dir(pagePath)
	inline := 0
	scan := newHTMLScanner(page.src)
	for {
		tag, ok := scan.next()
		if !ok {
			break
		}
		switch tag.name {
		case "script":
			ref, err := scriptRef(fs, pagePath, dir, tag, &inline)
			if err != nil {
				return nil, err
			}
			if ref != nil {
				page.refs = append(page.refs, *ref)
			}
		case "link":
			page.refs = append(page.refs, linkRefs(dir, tag)...)
		case "style":
			if styleIsCSS(tag) && strings.TrimSpace(tag.text) != "" {
				page.styles = append(page.styles, htmlStyle{body: tag.body, text: tag.text})
			}
		default:
			page.refs = append(page.refs, assetRefs(dir, tag)...)
		}
	}
	page.headEnd = scan.headEnd
	return page, nil
}

// styleIsCSS reports whether a <style> tag holds plain CSS rather than a preprocessor block.
func styleIsCSS(tag htmlTag) bool {
	switch strings.ToLower(strings.TrimSpace(tag.attrValue("type"))) {
	case "", "text/css":
		return true
	}
	return false
}

// scriptRef reports the module a script tag loads, or nil when the tag is not JavaScript the build owns.
// An inline module becomes a virtual file beside the page so it bundles like any other entry.
func scriptRef(fs vfs.FS, pagePath, dir string, tag htmlTag, inline *int) (*htmlRef, error) {
	js, module := scriptKind(tag)
	if !js {
		return nil, nil
	}
	if src, ok := tag.attr("src"); ok && src.value != "" {
		if externalReference(src.value) {
			return nil, nil
		}
		abs := htmlSourcePath(dir, src.value)
		if !asset.IsSource(abs) {
			return nil, fmt.Errorf("%s: <script src=%q> is not a module the build can read", pagePath, src.value)
		}
		return &htmlRef{
			kind: refScript, attr: "src", value: src.value, abs: abs,
			id: modpath.ModuleID(abs), start: src.start, end: src.end,
		}, nil
	}
	if !module {
		// A classic inline script runs in the page's global scope, which bundling would change.
		return nil, nil
	}
	if strings.TrimSpace(tag.text) == "" {
		return nil, nil
	}
	path := inlineScriptPath(fs, pagePath, *inline)
	*inline = *inline + 1
	return &htmlRef{
		kind: refInline, id: modpath.ModuleID(path), text: tag.text,
		insertAt: tag.end - 1, body: tag.body,
	}, nil
}

// linkRefs reports the URL a link tag loads: a stylesheet is copied, anything else is an asset.
func linkRefs(dir string, tag htmlTag) []htmlRef {
	href, ok := tag.attr("href")
	if !ok || href.value == "" || externalReference(href.value) {
		return nil
	}
	kind := refAsset
	if rel, _ := tag.attr("rel"); strings.Contains(strings.ToLower(rel.value), "stylesheet") {
		kind = refStyle
	}
	return []htmlRef{{
		kind: kind, attr: "href", value: href.value, abs: htmlSourcePath(dir, href.value),
		start: href.start, end: href.end,
	}}
}

// assetAttrs lists the tags and attributes that point at a file the build emits,
// matching the set Vite rewrites so a copied page keeps working once the assets are hashed.
var assetAttrs = map[string][]string{
	"img":    {"src", "srcset"},
	"source": {"src", "srcset"},
	"video":  {"src", "poster"},
	"image":  {"href", "xlink:href"},
	"use":    {"href", "xlink:href"},
}

// assetRefs reports the local URLs in a tag that the build copies to the output.
func assetRefs(dir string, tag htmlTag) []htmlRef {
	var refs []htmlRef
	for _, name := range assetAttrs[tag.name] {
		attr, ok := tag.attr(name)
		if !ok || attr.value == "" || externalReference(attr.value) {
			continue
		}
		ref := htmlRef{attr: name, value: attr.value, start: attr.start, end: attr.end}
		if name == "srcset" {
			ref.kind = refSrcset
			ref.items = parseSrcset(dir, attr.value)
		} else {
			ref.kind = refAsset
			ref.abs = htmlSourcePath(dir, attr.value)
		}
		refs = append(refs, ref)
	}
	return refs
}

// parseSrcset splits "url descriptor, url descriptor" and resolves the local URLs.
func parseSrcset(dir, value string) []srcsetItem {
	var items []srcsetItem
	for part := range strings.SplitSeq(value, ",") {
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		item := srcsetItem{url: fields[0], desc: strings.Join(fields[1:], " ")}
		if !externalReference(item.url) {
			item.abs = htmlSourcePath(dir, item.url)
		}
		items = append(items, item)
	}
	return items
}

// scriptKind reports whether a script tag is JavaScript and whether it runs as a module.
func scriptKind(tag htmlTag) (js, module bool) {
	switch strings.ToLower(strings.TrimSpace(tag.attrValue("type"))) {
	case "":
		return true, false
	case "module":
		return true, true
	case "text/javascript", "application/javascript", "text/ecmascript", "application/ecmascript":
		return true, false
	default:
		// importmap, application/json, text/template, and speculationrules are data, not modules.
		return false, false
	}
}

// inlineScriptPath names an extracted inline module after its page, so src/index.html yields src/index.0.js.
// A real file at the candidate name wins, which keeps the virtual path from shadowing a module on disk.
func inlineScriptPath(fs vfs.FS, pagePath string, n int) string {
	dir := filepath.Dir(pagePath)
	stem := modpath.BaseStem(pagePath)
	for {
		candidate := filepath.Join(dir, stem+"."+strconv.Itoa(n)+".js")
		if _, err := modpath.ReadFile(fs, candidate); err != nil {
			return candidate
		}
		n++
	}
}

// htmlSourcePath resolves a tag URL against the page directory.
func htmlSourcePath(dir, ref string) string {
	ref = strings.ReplaceAll(ref, "\\", "/")
	if i := strings.IndexAny(ref, "?#"); i >= 0 {
		ref = ref[:i]
	}
	return filepath.Clean(filepath.Join(dir, filepath.FromSlash(ref)))
}

// externalReference reports a URL the build must not touch: a fragment, another origin, a data URL, or a public path.
func externalReference(ref string) bool {
	if ref == "" || strings.HasPrefix(ref, "#") || strings.HasPrefix(ref, "/") {
		return true
	}
	// A scheme such as data:, mailto:, or https: means the build does not own the target.
	if i := strings.IndexByte(ref, ':'); i > 0 && !strings.ContainsAny(ref[:i], "/\\") {
		return true
	}
	return false
}

// emitPages renders every page into the file set, once the modules its tags load have an output path.
// Pages join result.Files here so Generate sees them and the manifest lists them.
func (b *emitter) emitPages(result *Result) error {
	if len(b.pages) == 0 {
		return nil
	}
	if result.Manifest == nil {
		result.Manifest = map[string]string{}
	}
	outRoot := b.output.OutDir
	if outRoot == "" && b.output.OutFile != "" {
		outRoot = filepath.Dir(b.output.OutFile)
	}
	write := &pageWriter{b: b, result: result, outRoot: outRoot, emitted: map[string]bool{}}
	for _, file := range result.Files {
		write.emitted[file.Path] = true
	}
	for _, page := range b.pages {
		out := filepath.Join(outRoot, b.pageRel(page.path))
		edits, err := write.pageEdits(page, filepath.Dir(out))
		if err != nil {
			return err
		}
		text, err := sourcemap.ApplyEdits(page.src, edits)
		if err != nil {
			return fmt.Errorf("%s: %w", page.path, err)
		}
		result.Files = append(result.Files, Output{Path: out, Data: text})
		result.Manifest[filepath.ToSlash(page.path)] = out
		b.sources[filepath.ToSlash(page.path)] = out
	}
	return nil
}

// pageWriter emits the files a page references and remembers what is already in the output.
type pageWriter struct {
	b       *emitter
	result  *Result
	emitted map[string]bool
	outRoot string
}

// pageEdits resolves every reference on one page to the edits that point it at the output.
func (w *pageWriter) pageEdits(page *htmlPage, dir string) ([]sourcemap.Edit, error) {
	var edits []sourcemap.Edit
	var links []string
	linked := map[string]bool{}
	for _, ref := range page.refs {
		switch ref.kind {
		case refScript, refInline:
			target := w.b.sources[ref.id]
			if target == "" {
				return nil, fmt.Errorf("%s: no output for %s", page.path, ref.id)
			}
			url := relativeURL(dir, target)
			if ref.kind == refInline {
				// The body became a file, so the tag keeps its attributes and gains a src.
				edits = append(edits,
					sourcemap.Edit{Start: ref.insertAt, End: ref.insertAt, Text: " src=" + quoteAttr(url)},
					sourcemap.Edit{Start: ref.body.start, End: ref.body.end})
			} else {
				edits = append(edits, sourcemap.Edit{Start: ref.start, End: ref.end, Text: escapeAttrValue(url)})
			}
			// A stylesheet the entry imported has no tag of its own, so the page has to carry one.
			if css := w.entryCSS(ref.id); css != "" && !linked[css] {
				linked[css] = true
				links = append(links, relativeURL(dir, css))
			}
		case refStyle:
			out, err := w.asset(ref.abs, asset.CSS)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", page.path, err)
			}
			edits = append(edits, sourcemap.Edit{Start: ref.start, End: ref.end, Text: escapeAttrValue(relativeURL(dir, out))})
		case refAsset:
			out, err := w.asset(ref.abs, asset.URL)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", page.path, err)
			}
			edits = append(edits, sourcemap.Edit{Start: ref.start, End: ref.end, Text: escapeAttrValue(relativeURL(dir, out))})
		case refSrcset:
			parts := make([]string, 0, len(ref.items))
			for _, item := range ref.items {
				url := escapeAttrValue(item.url)
				if item.abs != "" {
					out, err := w.asset(item.abs, asset.URL)
					if err != nil {
						return nil, fmt.Errorf("%s: %w", page.path, err)
					}
					url = escapeAttrValue(relativeURL(dir, out))
				}
				if item.desc != "" {
					url += " " + item.desc
				}
				parts = append(parts, url)
			}
			edits = append(edits, sourcemap.Edit{Start: ref.start, End: ref.end, Text: strings.Join(parts, ", ")})
		}
	}
	if err := w.styleEdits(page, dir, &edits); err != nil {
		return nil, err
	}
	edits = append(edits, linkEdits(page, links)...)
	return edits, nil
}

// styleEdits rewrites each <style> body:
// a local @import is inlined and every URL the build owns is pointed at its emitted copy,
// so an inline block keeps working after the page moves.
func (w *pageWriter) styleEdits(page *htmlPage, dir string, edits *[]sourcemap.Edit) error {
	for _, block := range page.styles {
		// The page writer emits the files itself, since it runs after the asset pass.
		text, err := w.b.processCSS(block.text, page.path, filepath.Join(dir, "style.css"), map[string]bool{}, w.urlResolver(dir))
		if err != nil {
			return fmt.Errorf("%s: <style>: %w", page.path, err)
		}
		if w.b.opts.Minify {
			if shrunk, err := css.Minify(text); err == nil {
				text = shrunk
			}
		}
		*edits = append(*edits, sourcemap.Edit{Start: block.body.start, End: block.body.end, Text: text})
	}
	return nil
}

// entryCSS returns the stylesheet emitted for an app entry, or "" when its modules import no CSS.
func (w *pageWriter) entryCSS(id string) string {
	return w.b.entryCSS[w.b.outputRoot()][id]
}

// linkEdits puts the stylesheet links before </head>.
// A page that closes its head on a line of its own keeps that layout,
// and a page written on one line gets the tags straight before the close tag.
func linkEdits(page *htmlPage, urls []string) []sourcemap.Edit {
	if len(urls) == 0 || page.headEnd <= 0 {
		return nil
	}
	var tags strings.Builder
	for _, url := range urls {
		tags.WriteString(`<link rel="stylesheet" href="` + escapeAttrValue(url) + `">`)
	}
	lineStart := strings.LastIndexByte(page.src[:page.headEnd], '\n') + 1
	indent := page.src[lineStart:page.headEnd]
	if strings.TrimLeft(indent, " \t") == "" {
		return []sourcemap.Edit{{Start: lineStart, End: lineStart, Text: indent + tags.String() + "\n"}}
	}
	return []sourcemap.Edit{{Start: page.headEnd, End: page.headEnd, Text: tags.String()}}
}

// asset copies one file the page references and returns its output path, emitting it once.
// A stylesheet is rewritten rather than copied, so the URLs inside it survive the move.
func (w *pageWriter) asset(abs string, kind asset.Kind) (string, error) {
	if kind == asset.CSS {
		return w.style(abs)
	}
	unit, err := w.load(abs, kind)
	if err != nil {
		return "", err
	}
	out := filepath.Join(w.outRoot, filepath.FromSlash(unit.OutPath(w.b.output.AssetFileNames)))
	if !w.emitted[out] {
		w.result.Files = append(w.result.Files, Output{Path: out, Data: w.b.assetText(asset.ModuleKey(abs, kind))})
		w.result.Manifest[filepath.ToSlash(unit.Source)] = out
		w.emitted[out] = true
	}
	return out, nil
}

// load returns one asset through the graph,
// so a file both a module and a page reference is read once and emitted under one name.
func (w *pageWriter) load(abs string, kind asset.Kind) (*asset.Unit, error) {
	if err := w.b.loadAsset(abs, kind); err != nil {
		return nil, err
	}
	if unit := w.b.assetUnit(asset.ModuleKey(abs, kind)); unit != nil {
		return unit, nil
	}
	return nil, fmt.Errorf("%s: asset was not loaded", abs)
}

// style writes a stylesheet the page links,
// rewriting its URLs for its own output location and emitting the files those URLs name.
func (w *pageWriter) style(abs string) (string, error) {
	unit, err := w.load(abs, asset.CSS)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(w.outRoot, filepath.FromSlash(filepath.Dir(unit.OutRel)))
	if w.b.output.AssetFileNames != "" {
		// The pattern carries a hash, so the directory is read from it before the text is final.
		dir = filepath.Dir(w.b.stylePatternName(unit.Rel, "", w.outRoot))
	}
	seen := map[string]bool{modpath.ModuleID(unit.Source): true}
	text, err := w.b.processCSS(string(unit.Data), unit.Source, filepath.Join(dir, "style.css"), seen, w.urlResolver(dir))
	if err != nil {
		return "", err
	}
	out := filepath.Join(w.outRoot, filepath.FromSlash(unit.OutRel))
	if w.b.output.AssetFileNames != "" {
		out = w.b.stylePatternName(unit.Rel, output.ContentHash(text), w.outRoot)
	}
	if !w.emitted[out] {
		w.result.Files = append(w.result.Files, Output{Path: out, Data: text})
		w.result.Manifest[filepath.ToSlash(unit.Source)] = out
		w.emitted[out] = true
	}
	return out, nil
}

// urlResolver emits the file one stylesheet URL names and returns the URL to reach it from dir.
func (w *pageWriter) urlResolver(dir string) styleResolver {
	return func(abs, suffix string) (string, error) {
		unit, err := w.load(abs, asset.URL)
		if err != nil {
			return "", err
		}
		outRel := unit.OutPath(w.b.output.AssetFileNames)
		if w.b.output.PublicPath != "" {
			return asset.JoinPublicPath(w.b.output.PublicPath, outRel) + suffix, nil
		}
		out := filepath.Join(w.outRoot, filepath.FromSlash(outRel))
		if !w.emitted[out] {
			w.result.Files = append(w.result.Files, Output{Path: out, Data: w.b.assetText(asset.ModuleKey(abs, asset.URL))})
			w.result.Manifest[filepath.ToSlash(unit.Source)] = out
			w.emitted[out] = true
		}
		return relativeURL(dir, out) + suffix, nil
	}
}

// pageRel returns the output-relative path of a page, falling back to its base name outside the root.
func (b *bundler) pageRel(path string) string {
	root := b.rootDir
	if root == "" {
		root = filepath.Dir(path)
	}
	if rel, err := filepath.Rel(root, path); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return rel
	}
	return filepath.Base(path)
}

// relativeURL links to from a file in fromDir, always with a leading ./ so it reads as relative.
func relativeURL(fromDir, to string) string {
	rel, err := filepath.Rel(fromDir, to)
	if err != nil {
		return filepath.ToSlash(to)
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, ".") {
		rel = "./" + rel
	}
	return rel
}

// quoteAttr wraps a URL for an attribute value the build inserts itself.
func quoteAttr(value string) string {
	return `"` + escapeAttrValue(value) + `"`
}

// escapeAttrValue keeps a generated URL from ending an attribute or starting a character reference.
func escapeAttrValue(value string) string {
	return strings.NewReplacer(`&`, "&amp;", `"`, "&quot;", `'`, "&#39;").Replace(value)
}
