package bundler

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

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
