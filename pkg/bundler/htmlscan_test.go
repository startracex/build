package bundler

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// TestHTMLScannerSpans covers the cases a naive scan gets wrong: a '>' inside a quoted value,
// an unquoted value, a bare attribute, and a '<' inside a raw text body.
func TestHTMLScannerSpans(t *testing.T) {
	src := `<!doctype html><div title="a > b" data-x=plain hidden>` +
		`<script>if (a < b) { c() }</script>` +
		`<img src='x.png'>` +
		`<!-- <img src="no.png"> -->` +
		`<p>5 < 6</p>`
	scan := newHTMLScanner(src)
	var tags []htmlTag
	for {
		tag, ok := scan.next()
		if !ok {
			break
		}
		tags = append(tags, tag)
	}
	var names []string
	for _, tag := range tags {
		names = append(names, tag.name)
	}
	want := []string{"div", "script", "img", "p"}
	if len(names) != len(want) {
		t.Fatalf("tags = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("tags = %v, want %v", names, want)
		}
	}

	div := tags[0]
	if got := div.attrValue("title"); got != "a > b" {
		t.Fatalf("title = %q", got)
	}
	if got := div.attrValue("data-x"); got != "plain" {
		t.Fatalf("data-x = %q", got)
	}
	if attr, ok := div.attr("hidden"); !ok || attr.hasValue {
		t.Fatalf("hidden = %+v, want a bare attribute", attr)
	}

	if got := tags[1].text; got != "if (a < b) { c() }" {
		t.Fatalf("script body = %q", got)
	}

	img, ok := tags[2].attr("src")
	if !ok || src[img.start:img.end] != "x.png" {
		t.Fatalf("src span = %q", src[img.start:img.end])
	}
}

// TestHTMLTokenizerTilesSource checks the invariant the offsets rest on:
// every byte of the page belongs to exactly one token's Raw,
// so adding up its length yields real offsets.
func TestHTMLTokenizerTilesSource(t *testing.T) {
	src := "<!doctype html>\n<!-- c --><div title=\"a > b\" data-x=plain hidden>" +
		"<script>if (a < b) { c() }</script><textarea>&lt;x&gt;</textarea>" +
		"<p>5 < 6 &amp; 中文</p><img src='x.png'>"
	z := html.NewTokenizer(strings.NewReader(src))
	var got strings.Builder
	for {
		tokenType := z.Next()
		if tokenType == html.ErrorToken {
			break
		}
		got.Write(z.Raw())
	}
	if got.String() != src {
		t.Fatalf("tokens do not tile the source:/n got %q\nwant %q", got.String(), src)
	}
}

// TestHTMLScannerUnescapesAttributeValues keeps the two views apart:
// the value resolves as the browser sees it, while the range still points at the bytes as written.
func TestHTMLScannerUnescapesAttributeValues(t *testing.T) {
	src := `<img src="./a&amp;b.png">`
	scan := newHTMLScanner(src)
	tag, ok := scan.next()
	if !ok {
		t.Fatal("no tag found")
	}
	attr, ok := tag.attr("src")
	if !ok {
		t.Fatal("no src attribute")
	}
	if attr.value != "./a&b.png" {
		t.Fatalf("value = %q, want the unescaped name", attr.value)
	}
	if got := src[attr.start:attr.end]; got != "./a&amp;b.png" {
		t.Fatalf("span = %q, want the bytes as written", got)
	}
}
