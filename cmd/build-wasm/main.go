//go:build js && wasm

package main

import (
	"context"
	"fmt"
	"io/fs"
	"syscall/js"
	"time"

	"github.com/startracex/build/pkg/bundler"
	"github.com/startracex/build/pkg/compileropts"
	"github.com/startracex/build/pkg/minify"
	"github.com/startracex/build/pkg/plugin"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/build/pkg/transform"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
)

type jsFileInfo struct {
	modified time.Time
	name     string
	size     int64
	dir      bool
}

func (f *jsFileInfo) Name() string       { return f.name }
func (f *jsFileInfo) Size() int64        { return f.size }
func (f *jsFileInfo) Mode() fs.FileMode  { return 0 }
func (f *jsFileInfo) ModTime() time.Time { return f.modified }
func (f *jsFileInfo) IsDir() bool        { return f.dir }
func (f *jsFileInfo) Sys() any           { return nil }

// jsFS adapts a JS filesystem,
// defaulting missing methods to neutral answers so adapters need only build-relevant operations.
type jsFS struct {
	obj             js.Value
	caseSensitivity tspath.CaseSensitivity
}

func (f *jsFS) call(name string, args ...any) (js.Value, error) {
	fn := f.obj.Get(name)
	if fn.IsUndefined() || fn.IsNull() || fn.Type() != js.TypeFunction {
		return js.Undefined(), fmt.Errorf("fs.%s is not a function", name)
	}
	return callJS(fn, args...)
}

// callJS invokes a JS function and turns a thrown value into a Go error.
func callJS(fn js.Value, args ...any) (result js.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			if jsErr, ok := r.(js.Error); ok {
				err = fmt.Errorf("%s", jsErr.Value.Get("message").String())
				return
			}
			err = fmt.Errorf("%v", r)
		}
	}()
	result = fn.Invoke(args...)
	return result, nil
}

func (f *jsFS) CaseSensitivity() tspath.CaseSensitivity { return f.caseSensitivity }

func (f *jsFS) FileExists(path tspath.RootedFilePath) bool {
	v, err := f.call("fileExists", path.AsString())
	return err == nil && v.Bool()
}

func (f *jsFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	v, err := f.call("directoryExists", path.AsString())
	return err == nil && v.Bool()
}

func (f *jsFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	v, err := f.call("readFile", path.AsString())
	if err != nil || v.IsUndefined() || v.IsNull() {
		return "", false
	}
	if v.Type() == js.TypeString {
		text := v.String()
		return text, text != ""
	}
	if v.Type() == js.TypeObject {
		buf := make([]byte, v.Get("length").Int())
		js.CopyBytesToGo(buf, v)
		return string(buf), true
	}
	return "", false
}

func (f *jsFS) WriteFile(path tspath.RootedFilePath, data string) error {
	_, err := f.call("writeFile", path.AsString(), data)
	return err
}

func (f *jsFS) AppendFile(path tspath.RootedFilePath, data string) error {
	_, err := f.call("appendFile", path.AsString(), data)
	return err
}

func (f *jsFS) Remove(path tspath.RootedPath) error {
	_, err := f.call("remove", path.AsString())
	return err
}

func (f *jsFS) Chtimes(path tspath.RootedPath, aTime, mTime time.Time) error {
	return nil
}

func (f *jsFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	v, err := f.call("entries", path.AsString())
	var entries vfs.Entries
	if err != nil || v.IsUndefined() || v.IsNull() {
		return entries
	}
	entries.Files = stringArray(v.Get("files"))
	entries.Directories = stringArray(v.Get("directories"))
	if symlinks := v.Get("symlinks"); symlinks.Type() == js.TypeObject {
		entries.Symlinks = map[string]struct{}{}
		for _, name := range stringArray(js.Global().Get("Object").Call("keys", symlinks)) {
			entries.Symlinks[name] = struct{}{}
		}
	}
	return entries
}

func (f *jsFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	v, err := f.call("stat", path.AsString())
	if err != nil || v.IsUndefined() || v.IsNull() {
		return nil
	}
	info := &jsFileInfo{
		name:     stringField(v, "name"),
		size:     int64(numberField(v, "size")),
		dir:      boolField(v, "isDirectory"),
		modified: time.UnixMilli(int64(numberField(v, "mtimeMs"))),
	}
	if info.name == "" {
		info.name = tspath.GetBaseFileName(path.AsString())
	}
	return info
}

func (f *jsFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	v, err := f.call("realpath", path.AsString())
	if err != nil || v.IsUndefined() || v.IsNull() || v.Type() != js.TypeString {
		return path
	}
	resolved, ok := tspath.TryRootedPathFromAbsolute(v.String())
	if !ok {
		return path
	}
	return resolved
}

func stringValue(v js.Value) string {
	if v.IsUndefined() || v.IsNull() {
		return ""
	}
	return v.String()
}

func stringField(obj js.Value, key string) string {
	return stringValue(obj.Get(key))
}

func boolField(obj js.Value, key string) bool {
	v := obj.Get(key)
	return !v.IsUndefined() && !v.IsNull() && v.Bool()
}

func numberField(obj js.Value, key string) float64 {
	v := obj.Get(key)
	if v.IsUndefined() || v.IsNull() {
		return 0
	}
	return v.Float()
}

func stringArray(v js.Value) []string {
	if v.IsUndefined() || v.IsNull() || v.Type() != js.TypeObject {
		return nil
	}
	out := make([]string, 0, v.Length())
	for i := range v.Length() {
		out = append(out, v.Index(i).String())
	}
	return out
}

func objectStringMap(v js.Value) map[string]string {
	if v.IsUndefined() || v.IsNull() || v.Type() != js.TypeObject {
		return nil
	}
	keys := js.Global().Get("Object").Call("keys", v)
	out := make(map[string]string, keys.Length())
	for i := range keys.Length() {
		key := keys.Index(i).String()
		out[key] = v.Get(key).String()
	}
	return out
}

func boolFieldOrNil(obj js.Value, key string) *bool {
	v := obj.Get(key)
	if v.IsUndefined() || v.IsNull() {
		return nil
	}
	b := v.Bool()
	return &b
}

func optionsFromJS(value js.Value) (bundler.Options, error) {
	opts := bundler.Options{
		Entries:    stringArray(value.Get("entries")),
		Mode:       bundler.Mode(stringField(value, "mode")),
		RootDir:    stringField(value, "rootDir"),
		External:   stringArray(value.Get("external")),
		Bundle:     boolField(value, "bundle"),
		Conditions: stringArray(value.Get("conditions")),
		Define:     objectStringMap(value.Get("define")),
		Drop:       stringArray(value.Get("drop")),
		Alias:      objectStringMap(value.Get("alias")),
		CacheDir:   stringField(value, "cacheDir"),
		CWD:        stringField(value, "cwd"),
		Minify:     boolField(value, "minify"),
	}

	if jsx := stringField(value, "jsx"); jsx != "" {
		mode, err := bundler.ParseJSX(jsx)
		if err != nil {
			return opts, err
		}
		opts.CompilerOptions = &core.CompilerOptions{Jsx: mode}
	}

	if outputs := value.Get("outputs"); !outputs.IsUndefined() && !outputs.IsNull() && outputs.Type() == js.TypeObject {
		for i := range outputs.Length() {
			item := outputs.Index(i)
			opts.Outputs = append(opts.Outputs, bundler.OutputOptions{
				Format:         bundler.Format(stringField(item, "format")),
				OutFile:        stringField(item, "outFile"),
				OutDir:         stringField(item, "outDir"),
				Name:           stringField(item, "name"),
				NameTemplate:   stringField(item, "nameTemplate"),
				EntryFileNames: stringField(item, "entryFileNames"),
				ChunkFileNames: stringField(item, "chunkFileNames"),
				AssetFileNames: stringField(item, "assetFileNames"),
				SourceMap:      boolFieldOrNil(item, "sourceMap"),
				Declaration:    boolFieldOrNil(item, "declaration"),
				DeclarationMap: boolFieldOrNil(item, "declarationMap"),
				Manifest:       boolField(item, "manifest"),
				PublicPath:     stringField(item, "publicPath"),
				ManualChunks:   objectStringMap(item.Get("manualChunks")),
				DepsDir:        stringField(item, "depsDir"),
			})
		}
	}

	if adapter := value.Get("fs"); !adapter.IsUndefined() && !adapter.IsNull() {
		sensitivity := tspath.CaseSensitive
		if stringField(adapter, "caseSensitivity") == "insensitive" {
			sensitivity = tspath.CaseInsensitive
		}
		opts.FS = &jsFS{obj: adapter, caseSensitivity: sensitivity}
	}
	plugins, err := pluginsFromJS(value.Get("plugins"))
	if err != nil {
		return opts, err
	}
	opts.Plugins = plugins
	return opts, nil
}

func pluginsFromJS(value js.Value) ([]plugin.Plugin, error) {
	if value.IsUndefined() || value.IsNull() || value.Type() != js.TypeObject {
		return nil, nil
	}
	plugins := make([]plugin.Plugin, 0, value.Length())
	for i := range value.Length() {
		item := value.Index(i)
		p := plugin.Plugin{Name: stringField(item, "name")}
		if fn, ok := hookFn(item, "resolve"); ok {
			p.Resolve = func(_ context.Context, source, importer string) (string, bool, bool, error) {
				v, err := callJS(fn, js.ValueOf(source), js.ValueOf(importer))
				if err != nil || v.IsUndefined() || v.IsNull() {
					return "", false, false, err
				}
				return stringField(v, "id"), boolField(v, "external"), boolField(v, "ok"), nil
			}
		}
		if fn, ok := hookFn(item, "load"); ok {
			p.Load = func(_ context.Context, id string) (string, bool, error) {
				v, err := callJS(fn, js.ValueOf(id))
				if err != nil || v.IsUndefined() || v.IsNull() {
					return "", false, err
				}
				return stringField(v, "code"), true, nil
			}
		}
		if fn, ok := hookFn(item, "transform"); ok {
			p.Transform = func(_ context.Context, code, id string) (string, *sourcemap.Map, error) {
				v, err := callJS(fn, js.ValueOf(code), js.ValueOf(id))
				if err != nil {
					return "", nil, err
				}
				if v.IsUndefined() || v.IsNull() {
					return code, nil, nil
				}
				m, err := sourcemap.ParseMap(stringField(v, "map"))
				if err != nil {
					return "", nil, err
				}
				return stringField(v, "code"), m, nil
			}
		}
		if fn, ok := hookFn(item, "generate"); ok {
			p.Generate = func(_ context.Context, files map[string]plugin.File) (map[string]plugin.File, error) {
				items := make(map[string]any, len(files))
				for key, file := range files {
					items[key] = map[string]any{
						"fileName": file.FileName,
						"data":     file.Data,
					}
				}
				v, err := callJS(fn, js.ValueOf(items))
				if err != nil {
					return nil, err
				}
				if v.IsUndefined() || v.IsNull() {
					return files, nil
				}
				keys := js.Global().Get("Object").Call("keys", v)
				out := make(map[string]plugin.File, keys.Length())
				for j := range keys.Length() {
					key := keys.Index(j).String()
					item := v.Get(key)
					out[key] = plugin.File{
						FileName: stringField(item, "fileName"),
						Data:     stringField(item, "data"),
					}
				}
				return out, nil
			}
		}
		plugins = append(plugins, p)
	}
	return plugins, nil
}

func hookFn(obj js.Value, name string) (js.Value, bool) {
	fn := obj.Get(name)
	if fn.IsUndefined() || fn.IsNull() || fn.Type() != js.TypeFunction {
		return js.Value{}, false
	}
	return fn, true
}

// runJSInitHooks applies each plugin's init before options are parsed.
// The returned object becomes the input for the later hooks and for the build.
func runJSInitHooks(value js.Value) (js.Value, error) {
	plugins := value.Get("plugins")
	if plugins.IsUndefined() || plugins.IsNull() || plugins.Type() != js.TypeObject {
		return value, nil
	}
	for i := range plugins.Length() {
		fn, ok := hookFn(plugins.Index(i), "init")
		if !ok {
			continue
		}
		next, err := callJS(fn, value)
		if err != nil {
			return value, err
		}
		if next.IsUndefined() || next.IsNull() {
			continue
		}
		if next.Type() != js.TypeObject {
			return value, fmt.Errorf("build: plugin init must return an options object or nothing")
		}
		value = next
	}
	return value, nil
}

func buildFunc(_ js.Value, args []js.Value) (out any) {
	defer func() {
		if r := recover(); r != nil {
			out = map[string]any{"error": fmt.Sprintf("build: %v", r)}
		}
	}()
	if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
		return map[string]any{"error": "build: missing options"}
	}
	input, err := runJSInitHooks(args[0])
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	opts, err := optionsFromJS(input)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	result, err := bundler.Generate(context.Background(), opts)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	files := make([]any, len(result.Files))
	for i, file := range result.Files {
		files[i] = map[string]any{"path": file.Path, "data": file.Data}
	}
	return map[string]any{
		"files":    files,
		"manifest": objectStringMapFromGo(result.Manifest),
		"sources":  objectStringMapFromGo(result.Sources),
		"entry":    result.JavaScript(),
	}
}

func objectStringMapFromGo(in map[string]string) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// transformFunc exposes the standalone transform package to JavaScript.
func transformFunc(_ js.Value, args []js.Value) (out any) {
	defer func() {
		if r := recover(); r != nil {
			out = map[string]any{"error": fmt.Sprintf("transform: %v", r)}
		}
	}()
	fileName := stringValue(args[0])
	source := ""
	if len(args) > 1 {
		source = stringValue(args[1])
	}
	compilerOptions := ""
	if len(args) > 2 {
		compilerOptions = stringValue(args[2])
	}
	opts, err := compileropts.ParseCompilerOptions(compilerOptions)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	result, err := transform.Transform(context.Background(), fileName, source, opts)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	outMap := map[string]any{"code": result.Code, "map": result.Map}
	if result.Declaration != "" {
		outMap["declaration"] = result.Declaration
	}
	if result.DeclarationMap != "" {
		outMap["declarationMap"] = result.DeclarationMap
	}
	return outMap
}

// minifyFunc shrinks one JavaScript module and returns its map back to the input.
func minifyFunc(_ js.Value, args []js.Value) (out any) {
	defer func() {
		if r := recover(); r != nil {
			out = map[string]any{"error": fmt.Sprintf("minify: %v", r)}
		}
	}()
	if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() || args[0].Type() != js.TypeString {
		return map[string]any{"error": "minify: file name must be a string"}
	}
	fileName := stringValue(args[0])
	code := ""
	if len(args) > 1 {
		code = stringValue(args[1])
	}
	options := js.Undefined()
	if len(args) > 2 {
		options = args[2]
	}
	opts := minify.Options{Compress: true, Mangle: true}
	if !options.IsUndefined() && !options.IsNull() {
		if v := boolFieldOrNil(options, "compress"); v != nil {
			opts.Compress = *v
		}
		if v := boolFieldOrNil(options, "mangle"); v != nil {
			opts.Mangle = *v
		}
		if v := boolFieldOrNil(options, "mangleTopLevel"); v != nil {
			opts.MangleTopLevel = *v
		}
	}
	result, err := minify.Minify(code, opts)
	if err != nil {
		return map[string]any{"error": fmt.Sprintf("minify %s: %v", fileName, err)}
	}
	return map[string]any{"code": result.Code, "map": result.Map.JSON()}
}

func main() {
	js.Global().Set("@startracex/build", map[string]any{
		"build":     js.FuncOf(buildFunc),
		"transform": js.FuncOf(transformFunc),
		"minify":    js.FuncOf(minifyFunc),
	})
	select {}
}
