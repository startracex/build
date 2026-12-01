package css

import (
	"strings"
	"testing"
)

// valueAt returns the source text a reference points at, quotes included.
func quotedAt(src string, ref Ref) string {
	if ref.Start > 0 && (src[ref.Start-1] == '"' || src[ref.Start-1] == '\'') {
		return src[ref.Start-1 : ref.End+1]
	}
	return src[ref.Start:ref.End]
}

func TestRefsFindsURLValues(t *testing.T) {
	src := `.a { background: url(img/a.png) no-repeat; }
.b { src: url( "f.woff2" ) format("woff2"); }
.c { background: url(logo.svg#icon); }
`
	refs := Refs(src)
	if len(refs) != 3 {
		t.Fatalf("refs = %d: %+v", len(refs), refs)
	}
	want := []struct{ value, quoted string }{
		{"img/a.png", "img/a.png"},
		{"f.woff2", `"f.woff2"`},
		{"logo.svg#icon", "logo.svg#icon"},
	}
	for i, w := range want {
		if refs[i].Kind != URL {
			t.Fatalf("ref %d kind = %v", i, refs[i].Kind)
		}
		if refs[i].Value != w.value {
			t.Fatalf("ref %d value = %q, want %q", i, refs[i].Value, w.value)
		}
		if got := quotedAt(src, refs[i]); got != w.quoted {
			t.Fatalf("ref %d range = %q, want %q", i, got, w.quoted)
		}
	}
}

func TestRefsFindsImports(t *testing.T) {
	src := `@charset "utf-8";
@import "./base.css";
@import 'theme.css' screen and (min-width: 40em);
@import url("https://fonts.example/x.css");
`
	refs := Refs(src)
	if len(refs) != 3 {
		t.Fatalf("refs = %d: %+v", len(refs), refs)
	}
	if refs[0].Value != "./base.css" || refs[0].Condition != "" {
		t.Fatalf("first import = %+v", refs[0])
	}
	if refs[1].Value != "theme.css" || refs[1].Condition != "screen and (min-width: 40em)" {
		t.Fatalf("second import = %+v", refs[1])
	}
	if refs[2].Value != "https://fonts.example/x.css" {
		t.Fatalf("third import = %+v", refs[2])
	}
	// The statement range covers the whole @import, so a caller can replace it with inlined text.
	stmt := src[refs[1].StmtStart:refs[1].StmtEnd]
	if !strings.HasPrefix(stmt, "@import") || !strings.HasSuffix(stmt, ";") {
		t.Fatalf("statement range = %q", stmt)
	}
}

// TestRefsSkipsWhatItCannotRewrite checks that a value needing escape handling is left alone,
// rather than rewritten into something the browser reads differently.
func TestRefsSkipsWhatItCannotRewrite(t *testing.T) {
	src := `.a { background: url(a\ b.png); }
.b { content: "not-a-url.png"; }
`
	if refs := Refs(src); len(refs) != 0 {
		t.Fatalf("refs = %+v", refs)
	}
}

func TestMinify(t *testing.T) {
	src := "/* comment */\nbody {\n  color: red;\n  margin: 0px 0px 0px 0px;\n}\n"
	got, err := Minify(src)
	if err != nil {
		t.Fatal(err)
	}
	if got != "body{color:red;margin:0}" {
		t.Fatalf("minified = %q", got)
	}
}

func TestSplitSuffix(t *testing.T) {
	cases := []struct{ in, path, suffix string }{
		{"a.png", "a.png", ""},
		{"a.png#icon", "a.png", "#icon"},
		{"a.png?v=1", "a.png", "?v=1"},
		{"a.png?v=1#x", "a.png", "?v=1#x"},
	}
	for _, c := range cases {
		if path, suffix := SplitSuffix(c.in); path != c.path || suffix != c.suffix {
			t.Fatalf("SplitSuffix(%q) = %q, %q", c.in, path, suffix)
		}
	}
}
