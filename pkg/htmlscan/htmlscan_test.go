package htmlscan

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// TestScannerSpans covers the cases a naive scan gets wrong: a '>' inside a quoted value,
// an unquoted value, a bare attribute, and a '<' inside a raw text body.
func TestScannerSpans(t *testing.T) {
	src := `<!doctype html><div title="a > b" data-x=plain hidden>` +
		`<script>if (a < b) { c() }</script>` +
		`<img src='x.png'>` +
		`<!-- <img src="no.png"> -->` +
		`<p>5 < 6</p>`
	scan := New(src)
	var tags []Tag
	for {
		tag, ok := scan.Next()
		if !ok {
			break
		}
		tags = append(tags, tag)
	}
	var names []string
	for _, tag := range tags {
		names = append(names, tag.Name)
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
	if got := div.AttrValue("title"); got != "a > b" {
		t.Fatalf("title = %q", got)
	}
	if got := div.AttrValue("data-x"); got != "plain" {
		t.Fatalf("data-x = %q", got)
	}
	if attr, ok := div.Attr("hidden"); !ok || attr.HasValue {
		t.Fatalf("hidden = %+v, want a bare attribute", attr)
	}

	if got := tags[1].Text; got != "if (a < b) { c() }" {
		t.Fatalf("script body = %q", got)
	}

	img, ok := tags[2].Attr("src")
	if !ok || src[img.Start:img.End] != "x.png" {
		t.Fatalf("src span = %q", src[img.Start:img.End])
	}
}

// TestTokenizerTilesSource checks the invariant the offsets rest on:
// every byte of the page belongs to exactly one token's Raw,
// so adding up its length yields real offsets.
func TestTokenizerTilesSource(t *testing.T) {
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

// TestScannerUnescapesAttributeValues keeps the two views apart:
// the value resolves as the browser sees it, while the range still points at the bytes as written.
func TestScannerUnescapesAttributeValues(t *testing.T) {
	src := `<img src="./a&amp;b.png">`
	scan := New(src)
	tag, ok := scan.Next()
	if !ok {
		t.Fatal("no tag found")
	}
	attr, ok := tag.Attr("src")
	if !ok {
		t.Fatal("no src attribute")
	}
	if attr.Value != "./a&b.png" {
		t.Fatalf("value = %q, want the unescaped name", attr.Value)
	}
	if got := src[attr.Start:attr.End]; got != "./a&amp;b.png" {
		t.Fatalf("span = %q, want the bytes as written", got)
	}
}
