package bundler

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/startracex/properpack/pkg/link"
)

// TestSharedChunkKeepsSideEffectImports guards an import with no bindings whose module moves into a shared chunk:
// the entry must load the chunk, not the specifier its source wrote.
func TestSharedChunkKeepsSideEffectImports(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.js"), "import \"./side.js\";\nexport const a = 1;\n")
	writeFile(t, filepath.Join(dir, "b.js"), "import \"./side.js\";\nexport const b = 2;\n")
	writeFile(t, filepath.Join(dir, "side.js"), "globalThis.__side = true;\nexport const marker = 1;\n")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "a.js"), filepath.Join(dir, "b.js")},
		Outputs: []OutputOptions{{OutDir: filepath.Join(dir, "dist"), Format: FormatESM}},
	})
	if err != nil {
		t.Fatal(err)
	}
	entry := ""
	for _, file := range result.Files {
		if filepath.Base(file.Path) == "a.js" {
			entry = file.Data
		}
	}
	if entry == "" {
		t.Fatalf("missing entry in %v", pathsOf(result.Files))
	}
	if strings.Contains(entry, `"./side.js"`) {
		t.Fatalf("entry kept the source specifier:\n%s", entry)
	}
	if !strings.Contains(entry, "chunks/shared-") {
		t.Fatalf("entry does not load the chunk holding the module:\n%s", entry)
	}
}

// TestSharedChunkExposesAllSharedModules guards a shared chunk whose root is not the only module:
// every shared module's body and exports must reach importers through the chunk.
func TestSharedChunkExposesAllSharedModules(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.js"), `import { vend } from "./vendor.js";
import { util } from "./util.js";
export const a = vend + "-" + util + "-a";
`)
	writeFile(t, filepath.Join(dir, "b.js"), `import { vend } from "./vendor.js";
import { util } from "./util.js";
export const b = vend + "-" + util + "-b";
`)
	writeFile(t, filepath.Join(dir, "vendor.js"), `export const vend = "VENDOR";`)
	writeFile(t, filepath.Join(dir, "util.js"), `export const util = "UTIL";`)
	out := filepath.Join(dir, "dist")
	result, err := Generate(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{filepath.Join(dir, "a.js"), filepath.Join(dir, "b.js")},
		Outputs: []OutputOptions{{OutDir: out, Format: FormatESM}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var entry string
	for _, file := range result.Files {
		writeFile(t, file.Path, file.Data)
		if filepath.Base(file.Path) == "a.js" {
			entry = file.Path
		}
	}
	if entry == "" {
		t.Fatalf("missing entry in %v", pathsOf(result.Files))
	}
	check := filepath.Join(dir, "check.mjs")
	writeFile(t, check, `import { pathToFileURL } from "node:url";
const m = await import(pathToFileURL(process.argv[2]).href);
console.log(JSON.stringify(m));
`)
	cmd := exec.Command("node", check, entry)
	cmd.Dir = dir
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, raw)
	}
	var got struct {
		A string `json:"a"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &got); err != nil {
		t.Fatalf("decode %q", raw)
	}
	if got.A != "VENDOR-UTIL-a" {
		t.Fatalf("shared chunk entry = %q", got.A)
	}
}

// TestInternalModulesKeepsEntryAndPreserve guards the link input of one split file:
// it holds the modules the file contains plus the entry and preserved ones the linker must find,
// so a module of another chunk is never parsed for a file that only imports it externally.
func TestInternalModulesKeepsEntryAndPreserve(t *testing.T) {
	mods := map[string]link.Module{
		"entry.js":     {ID: "entry.js"},
		"own.js":       {ID: "own.js"},
		"chunked.js":   {ID: "chunked.js"},
		"shared.js":    {ID: "shared.js"},
		"unknown.js":   {ID: "unknown.js"},
		"preserved.js": {ID: "preserved.js"},
	}
	// internal is a set: it names the modules this file contains, and the map value is unused.
	view := internalModules(mods, map[string]bool{"own.js": true}, "entry.js", []string{"preserved.js"})
	for _, id := range []string{"entry.js", "own.js", "preserved.js"} {
		if _, ok := view[id]; !ok {
			t.Fatalf("%s missing from the link input: %v", id, mapKeys(view))
		}
	}
	for _, id := range []string{"chunked.js", "shared.js", "unknown.js"} {
		if _, ok := view[id]; ok {
			t.Fatalf("%s should not be linked into this file: %v", id, mapKeys(view))
		}
	}
}

func mapKeys(mods map[string]link.Module) []string {
	out := make([]string, 0, len(mods))
	for id := range mods {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
