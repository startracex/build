package asset

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/startracex/properpack/pkg/modpath"
)

func TestIsSource(t *testing.T) {
	accepted := []string{"a/index.ts", "a/index.tsx", "a/index.mts", "a/index.cts", "a/index.js", "a/index.jsx", "a/index.mjs", "a/index.cjs", "a/index.json"}
	for _, path := range accepted {
		if !IsSource(path) {
			t.Errorf("IsSource(%q) should be true", path)
		}
	}
	rejected := []string{"a/index.css", "a/index.html", "a/index.txt", "a/index"}
	for _, path := range rejected {
		if IsSource(path) {
			t.Errorf("IsSource(%q) should be false", path)
		}
	}
}

func TestSupportedSource(t *testing.T) {
	if !SupportedSource("a/index.ts") {
		t.Error("SupportedSource should accept .ts")
	}
	if !SupportedSource("a/style.css") {
		t.Error("SupportedSource should accept .css")
	}
	if SupportedSource("a/archive.xyz") {
		t.Error("SupportedSource should reject an unknown extension")
	}
}

func TestJavascriptOutputAbs(t *testing.T) {
	if got := modpath.JavascriptOutputAbs("a/index.ts"); got != "a/index.js" {
		t.Errorf("JavascriptOutputAbs = %q", got)
	}
	if got := modpath.JavascriptOutputAbs("a/index.css"); got != "a/index.css" {
		t.Errorf("JavascriptOutputAbs for css = %q", got)
	}
}

// The emitted name and the [hash] placeholder come from one digest of the content,
// so a pattern has to render the same bytes the built-in name was derived from.
func TestOneDigestNamesFileAndPlaceholder(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "icon.svg")
	body := []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")
	if err := os.WriteFile(abs, body, 0o644); err != nil {
		t.Fatal(err)
	}
	unit, err := Load(nil, abs, URL, "")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if want := "icon-" + digest[:8] + ".svg"; unit.OutRel != want {
		t.Errorf("OutRel = %q, want %q", unit.OutRel, want)
	}
	// The short form is what the built-in name uses; asking for the full digest has to agree with it.
	if want := "static/icon-" + digest[:8] + ".svg"; unit.OutPath("static/[name]-[hash].[ext]") != want {
		t.Errorf("OutPath = %q, want %q", unit.OutPath("static/[name]-[hash].[ext]"), want)
	}
	if want := "static/icon-" + digest + ".svg"; unit.OutPath("static/[name]-[hash:64].[ext]") != want {
		t.Errorf("OutPath with [hash:64] = %q, want %q", unit.OutPath("static/[name]-[hash:64].[ext]"), want)
	}
}
