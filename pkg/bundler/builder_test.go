package bundler

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/plugin"
	"github.com/startracex/properpack/pkg/sourcemap"
)

// filesOf maps each emitted path to its text, so two builds can be compared as a whole.
func filesOf(result *Result) map[string]string {
	files := make(map[string]string, len(result.Files))
	for _, file := range result.Files {
		files[filepath.ToSlash(file.Path)] = file.Data
	}
	return files
}

// hasFile reports whether an output path ends with name.
func hasFile(result *Result, name string) bool {
	for _, file := range result.Files {
		if strings.HasSuffix(filepath.ToSlash(file.Path), "/"+name) {
			return true
		}
	}
	return false
}

// countingPlugin records how often each module reached the transform hook,
// which is where a rebuild shows whether it kept the module or transpiled it again.
func countingPlugin(seen map[string]int) plugin.Plugin {
	var mu sync.Mutex
	return plugin.Plugin{Transform: func(_ context.Context, code, id string) (string, *sourcemap.Map, error) {
		mu.Lock()
		seen[id]++
		mu.Unlock()
		return code, nil, nil
	}}
}

// A rebuild keeps every module whose text did not change.
// Only the edited module is transformed again, and the rest of the file set stays as it was.
func TestRebuildKeepsUnchangedModules(t *testing.T) {
	dir := t.TempDir()
	dep := filepath.Join(dir, "dep.ts")
	writeFile(t, dep, "export const value = 1;\n")
	entry := filepath.Join(dir, "index.ts")
	writeFile(t, entry, `import { value } from "./dep";
export const doubled = value * 2;
`)
	seen := map[string]int{}
	builder, err := NewBuilder(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Outputs: []OutputOptions{{Format: FormatESM, OutDir: filepath.Join(dir, "dist")}},
		Plugins: []plugin.Plugin{countingPlugin(seen)},
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := builder.Rebuild(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entryID := modpath.ModuleID(entry)
	depID := modpath.ModuleID(dep)
	if seen[entryID] != 1 || seen[depID] != 1 {
		t.Fatalf("first build transformed %v, want one pass per module", seen)
	}

	second, err := builder.Rebuild(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if seen[entryID] != 1 || seen[depID] != 1 {
		t.Fatalf("rebuild without edits transformed again: %v", seen)
	}
	before, after := filesOf(first), filesOf(second)
	if len(before) != len(after) {
		t.Fatalf("rebuild without edits changed the file set:\n%v\n%v", pathsOf(first.Files), pathsOf(second.Files))
	}
	for path, data := range before {
		if after[path] != data {
			t.Fatalf("rebuild without edits changed %s", path)
		}
	}

	writeFile(t, dep, "export const value = 2;\n")
	third, err := builder.Rebuild(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if seen[depID] != 2 || seen[entryID] != 1 {
		t.Fatalf("edit transformed %v, want the edited module only", seen)
	}
	code := third.JavaScript()
	if !strings.Contains(code, "const value = 2;") || strings.Contains(code, "const value = 1;") {
		t.Fatalf("rebuild kept the old text:\n%s", code)
	}
}

// A rebuild walks the graph again, so a module nothing imports any more leaves the output.
func TestRebuildDropsUnreachableModules(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "dep.ts"), "export const value = 1;\n")
	writeFile(t, filepath.Join(dir, "other.ts"), "export const extra = 1;\n")
	entry := filepath.Join(dir, "index.ts")
	writeFile(t, entry, `export { value } from "./dep";
export { extra } from "./other";
`)
	builder, err := NewBuilder(context.Background(), Options{
		Mode:    ModeLib,
		Entries: []string{entry},
		Outputs: []OutputOptions{{Format: FormatESM, OutDir: filepath.Join(dir, "dist")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := builder.Rebuild(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !hasFile(first, "other.js") {
		t.Fatalf("first build missed a reachable module: %v", pathsOf(first.Files))
	}
	writeFile(t, entry, `export { value } from "./dep";
`)
	second, err := builder.Rebuild(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if hasFile(second, "other.js") {
		t.Fatalf("rebuild kept a module the entry no longer imports: %v", pathsOf(second.Files))
	}
	if !hasFile(second, "dep.js") {
		t.Fatalf("rebuild dropped a module the entry still imports: %v", pathsOf(second.Files))
	}
}

// A reused module does not resolve its imports again,
// so the asset it names has to be read on its own; an edited asset must reach the output.
func TestRebuildRefreshesAssets(t *testing.T) {
	dir := t.TempDir()
	icon := filepath.Join(dir, "icon.svg")
	writeFile(t, icon, `<svg id="first"/>`)
	entry := filepath.Join(dir, "index.ts")
	writeFile(t, entry, `import icon from "./icon.svg?url";
export const src = icon;
`)
	builder, err := NewBuilder(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Outputs: []OutputOptions{{Format: FormatESM, OutFile: filepath.Join(dir, "out.mjs")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := builder.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	writeFile(t, icon, `<svg id="second"/>`)
	result, err := builder.Rebuild(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var written []string
	for _, file := range result.Files {
		if strings.HasSuffix(file.Path, ".svg") {
			written = append(written, file.Data)
		}
	}
	if len(written) != 1 || !strings.Contains(written[0], "second") {
		t.Fatalf("asset files = %v, want the edited content", written)
	}
}

// A failed build still names what it read, so a watcher can retry once the broken file is fixed.
func TestBuilderInputsSurviveFailure(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "index.ts")
	writeFile(t, entry, "export const broken = ;\n")
	builder, err := NewBuilder(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Outputs: []OutputOptions{{Format: FormatESM, OutFile: filepath.Join(dir, "out.mjs")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := builder.Rebuild(context.Background()); err == nil {
		t.Fatal("a syntax error was accepted")
	}
	inputs := builder.Inputs()
	if len(inputs) == 0 {
		t.Fatal("a failed build reported no inputs to watch")
	}
	writeFile(t, entry, "export const fixed = 1;\n")
	if _, err := builder.Rebuild(context.Background()); err != nil {
		t.Fatalf("rebuild after the fix: %v", err)
	}
}

// Inputs names every file a rebuild has to poll, the asset among them.
func TestBuilderInputs(t *testing.T) {
	dir := t.TempDir()
	icon := filepath.Join(dir, "icon.svg")
	writeFile(t, icon, `<svg/>`)
	entry := filepath.Join(dir, "index.ts")
	writeFile(t, entry, `import icon from "./icon.svg?url";
export const src = icon;
`)
	builder, err := NewBuilder(context.Background(), Options{
		Mode:    ModeApp,
		Entries: []string{entry},
		Outputs: []OutputOptions{{Format: FormatESM, OutFile: filepath.Join(dir, "out.mjs")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := builder.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	inputs := builder.Inputs()
	want := []string{icon, entry}
	for _, path := range want {
		found := false
		for _, input := range inputs {
			if filepath.ToSlash(input) == filepath.ToSlash(path) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("inputs %v miss %s", inputs, path)
		}
	}
}
