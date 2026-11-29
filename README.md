# build

`build` bundles a JavaScript or TypeScript program. It resolves imports the way a project does, transpiles TypeScript and TSX with [tsgo](https://github.com/startracex/tsgo), and writes ECMAScript modules, CommonJS, IIFE, or UMD. Source maps and declarations follow TypeScript: they are off unless `tsconfig.json` or a flag turns them on.

The library lives in `pkg/bundler`. The command is `cmd/build`.

## Install

Go 1.27 or newer is required.

```bash
GOPROXY=direct go install github.com/startracex/build/cmd/build@latest
```

`GOPROXY=direct` fetches `github.com/startracex/tsgo` from its repository when the module proxy is stale.

## Usage

With no input files, `build` looks for `tsconfig.json` the way `tsc` does. `-p` accepts that file, or a directory that contains it. The build emits one JavaScript file per module unless an output path is given. Options may come before or after the entries.

```bash
build
build --project tsconfig.json
```

### Single bundle

```bash
build -o dist/app.mjs src/index.ts
```

Both `-o`/`--out-file` and `--out-dir` are repeatable; the tsc-style `--outFile`/`--outDir` are accepted as aliases. With a single explicit path and several `--format` values, that path is used as a base and the extension is derived per format:

```bash
build -o dist/index.js --format esm --format cjs src/index.ts
```

```bash
build --format iife --global-name App -o dist/app.js src/index.ts
```

`[name]` is the entry or module base name, `[path]` is the module path relative to `rootDir` (or the common source directory) without extension, `[ext]` is the extension without the dot, `[type]` is `entry`, `chunk`, or `asset`, and `[format]` is the output format. `[hash]` is a SHA-256 digest of the emitted content; use `[hash:N]` to keep the first `N` characters (default `8`). When two modules render to the same path, the later one gets a `-2`, `-3`, … suffix before the extension. Relative imports are rewritten to the final filenames, including renamed ones. A templated `-o` allows multiple entries and emits one file per module (library mode):

```bash
build -o 'dist/[name].cjs' --format cjs src/
build -o 'dist/[name].[hash:8].js' src/
```

For directory outputs, use the independent `--entry-file-names` flag; the pattern is joined with `--out-dir`. It names entry files in both library and split app output:

```bash
build --out-dir dist --entry-file-names '[name].[hash:8].js' src/
build --out-dir dist --entry-file-names '[path].js' src/
```

Split app output also accepts `--chunk-file-names` for dynamic, shared, and manual chunks, and `--asset-file-names` for `?url` assets and entry CSS. Chunk imports are rewritten relative to the importing file, so a pattern may put entries and chunks in different directories:

```bash
build --mode app --out-dir dist \
  --entry-file-names 'entries/[name].[hash:8].[ext]' \
  --chunk-file-names 'js/[name]-[hash:8].[ext]' \
  --asset-file-names 'media/[name]-[hash:8].[ext]' src/index.ts
```

`[type]` expands to `entry`, `chunk`, or `asset`, so one shape can categorize every emitted file:

```bash
build --mode app --out-dir dist \
  --entry-file-names '[type]/[name].[ext]' \
  --chunk-file-names '[type]/[name]-[hash:8].[ext]' \
  --asset-file-names '[type]/[name]-[hash:8].[ext]' src/index.ts
# dist/entry/index.js, dist/chunk/lazy-xxxxxxxx.js, dist/asset/note-xxxxxxxx.txt
```

Without a placeholder, `-o` still requires exactly one entry.

### HTML entry

An `.html` file can be an entry, from the CLI or from `Options.Entries`. The page is scanned for the references the build owns, and the output is that source with **only those URLs replaced**: doctype case, quoting, self-closing tags, indentation, and comments come through byte for byte, the way Vite's `transformIndexHtml` hands back the page it was given.

- `<script src>` pointing at a local source file is bundled as a JavaScript entry. A `src` the build cannot read fails the build instead of leaving a path that will not exist in the output.
- `<script type="module">` with an inline body is extracted to a virtual module named after the page, so its imports resolve and the tag keeps a `src` (`index.html` yields `assets/index.0-xxxxxxxx.js`).
- `<link rel="stylesheet" href>` is copied to the output. Any other `<link href>`, plus `img[src|srcset]`, `source[src|srcset]`, `video[src|poster]`, `image[href|xlink:href]`, and `use[href|xlink:href]`, is copied as a hashed asset — the same attribute set Vite rewrites.
- CSS a script imports has no tag of its own, so the build adds `<link rel="stylesheet">` before `</head>`. A page that closes its head on a line of its own keeps that layout; one written as a single line gets the tag straight before the close tag.
- External URLs, root-relative URLs (`/...`), `data:`/`mailto:` and other schemes, and non-JavaScript `type`s (`importmap`, `application/json`, `text/template`) are left alone. A classic inline `<script>` stays inline, because bundling it would move it out of the page's global scope.

A file that both a module imports and a page references is emitted once, under one name.

Pages and the files they reference are deduplicated: two pages sharing a script or a stylesheet emit it once. The page itself joins `Result.Files` before `Generate` runs, so a plugin can rewrite it and `--manifest` lists it.

```bash
build --out-dir dist index.html
```

The HTML directory is used as the default root for emitted paths, unless `rootDir` is set in `tsconfig.json` or `--root-dir` is passed.

A page makes the build a website, so app output takes Vite's asset layout: entry scripts, split chunks, and assets all land under `assets/` with a content hash, and the page's URLs are rewritten to match. Pass `--entry-file-names`, `--chunk-file-names`, or `--asset-file-names` to override any of the three.

An HTML entry implies app mode, so `--mode` is optional here:

```bash
# one bundle per script, in the asset directory: dist/index.html + dist/assets/app-xxxxxxxx.js
build --out-dir dist index.html
# one file per module, if you really want the library layout behind a page
build --out-dir dist --mode lib index.html
```

A page imported from a module is a plain asset, not an entry: the build emits a hashed copy and yields its URL, and `?raw` yields the text.

```js
import page from "./page.html"; // "./page-1a2b3c4d.html"
```

### Output alignment

Output paths and `--format` are paired from the right: the last path takes the last format, and so on. Missing entries are filled in automatically instead of requiring one flag per output:

- Missing formats use `esm`, or the format inferred from tsconfig `module`.
- Missing paths are derived from the fallback base (tsconfig `outDir`, otherwise the first explicit path) with the per-format extension or subdirectory.
- Explicit paths are kept as written whenever more than one path is supplied.

```bash
# dist/a -> esm, dist/b -> cjs
build --out-dir dist/a --out-dir dist/b --format esm --format cjs src/index.ts

# dist/b -> cjs, dist/a -> esm (missing format filled on the left)
build --out-dir dist/a --out-dir dist/b --format cjs src/index.ts

# dist/a/cjs (derived), dist/a -> esm, dist/b -> cjs
build --out-dir dist/a --out-dir dist/b --format cjs --format esm --format cjs src/index.ts
```

`--out-file` and `--out-dir` remain mutually exclusive. Single-file output still requires exactly one entry.

### Library / multi-entry / split

```bash
# library (default): one file per module
build --out-dir dist src/index.ts
build --out-dir dist --format esm --format cjs "src/**/*.ts"
build --out-dir dist a.ts b.ts
# app: one bundle per entry, modules shared by several entries → chunks/shared-*.js
build --mode app --out-dir dist src/index.ts a.ts b.ts
# app: import() targets → chunks/*.js
build --mode app --out-dir dist src/index.ts
```

`--mode` picks the output layout: `app` writes one bundle per entry and inlines package imports, `lib` writes one file per module and leaves package imports external. It is inferred when omitted: an HTML entry is `app`, `--out-file` with a single entry is `app`, and everything else is `lib`. The flag still matters for a plain source entry, which can go either way — a script that a page loads later, or a demo, wants `app`, while a package wants `lib`.

Splitting follows the mode. In `app` mode with `--out-dir` every `import()` target becomes its own chunk, so the dynamic import stays lazy; modules shared by several entries go to `chunks/shared-*.js`. In `lib` mode nothing is split and `import()` stays a real dynamic import of the emitted file. The one exception is `app` mode with `--out-file`: a single file cannot hold chunks, so the `import()` target is inlined into the bundle.

Passing files on the command line without `-p` ignores `tsconfig.json`. With `-p`, explicit files are used as the entries while compiler options are read from that `tsconfig.json`.

Bundled packages (`--bundle`) are written one file per module, like the rest of the library output. By default they keep a `node_modules/<package>/...` layout, using the innermost `node_modules` so a pnpm store path (`node_modules/.pnpm/<pkg>@<version>/node_modules/<pkg>/...`) does not leak. `--deps-dir` groups them under another directory:

```bash
# dist/vendor/<package>/... instead of dist/node_modules/<package>/...
build --out-dir dist --bundle --deps-dir vendor src/index.ts
# flatten every file into one directory (duplicate stems get -2, -3, ...)
build --out-dir dist --bundle --entry-file-names '[name].js' src/index.ts
```

Leaving a package external (`--external pkg`) or using `--mode app`, which inlines packages into the entry bundle, avoids per-module dependency files entirely.

### Verbatim JavaScript

A JavaScript module whose emit would only reprint it keeps its original text. Already-minified packages therefore stay minified, comments stay, and tree shaking still applies: only the live statements are kept, and the text around them is untouched.

The original text is used only when the emit changes nothing. A downleveled syntax for the tsconfig `target`, a CommonJS conversion, a JSX transform, or `removeComments` all make the emitted text load-bearing, and then it is used instead.

### tsconfig compiler options

The compiler options that change the output are read from `tsconfig.json`. They are never overridden by a flag.

| Option | Effect |
| --- | --- |
| `module`, `target`, `jsx` | Output format, emit target, and JSX transform. |
| `experimentalDecorators`, `emitDecoratorMetadata` | Legacy decorator transform and `__metadata` calls. |
| `importHelpers`, `noEmitHelpers` | Import the emit helpers from `tslib` instead of inlining them. |
| `useDefineForClassFields` | Native class fields (`true`) or constructor assignment (`false`). |
| `verbatimModuleSyntax` | Keeps import and export statements exactly as written. |
| `jsxFactory`, `jsxFragmentFactory`, `jsxImportSource` | Custom JSX factory, fragment factory, and runtime package. |
| `baseUrl`, `paths` | Resolve aliased specifiers to local files. TypeScript 7 removed `baseUrl`, so it is translated into the equivalent `paths` mappings and a project root for bare specifiers. |
| `moduleResolution` | `node16`, `nodenext`, or `bundler` resolution of `package.json` `"exports"`. |
| `strict` family, `lib`, `types` | Type checking and inference behind the emitted declarations. |
| `customConditions` | Extra `package.json` `"exports"` conditions. |
| `removeComments`, `preserveConstEnums`, `newLine` | Output shape of the emitted JavaScript. |

Every multi-word flag also accepts a camelCase alias (for example `--rootDir` for `--root-dir`); the table lists them.

| Flag | Meaning |
| --- | --- |
| `-o`, `--out-file`, `--outFile` | Single-file bundle path (repeatable). Supports `[name]`, `[path]`, `[format]`, `[hash]`, and `[hash:N]` placeholders; with a placeholder, several modules emit one file per module. |
| `-d`, `--out-dir`, `--outDir` | Directory for per-module or split output (repeatable). |
| `--entry-file-names` | Filename pattern for entry files in `--out-dir` output: `[name]`, `[path]`, `[ext]`, `[type]`, `[format]`, `[hash]`, `[hash:N]`. Ignored with `--out-file`. Defaults to `assets/[name]-[hash].js` in a page build. |
| `--chunk-file-names` | Filename pattern for split chunks (dynamic, shared, manual): same placeholders with `[type]` = `chunk`; defaults to the `chunks/` layout, or to `assets/` in a page build. |
| `--asset-file-names` | Filename pattern for emitted `?url` assets and entry CSS: `[name]`, `[path]`, `[ext]`, `[type]` = `asset`, `[hash]`, `[hash:N]`; defaults to the source-relative path with a content hash, or to `assets/[name]-[hash].[ext]` in a page build. |
| `-r`, `--root-dir` | Base directory for paths written under the output dir. Defaults to tsconfig `rootDir`, then the common source directory. |
| arguments | Entry files (including `.html`), directories, or globs. Directories are expanded to supported source files (excluding `node_modules` and `.d.ts`). |
| `-p`, `--project` | `tsconfig.json` file or directory. |
| `--format` | `esm`, `cjs`, `iife`, or `umd`. Repeatable; paired with output paths from the right. |
| `--global-name` | Required for `iife` / `umd`. |
| `--jsx` | `react`, `react-jsx`, `react-jsxdev`, `preserve`, or `react-native`. `preserve` and `react-native` keep JSX syntax in the output. |
| `--external` | Leave a package unbundled (repeatable). |
| `--mode` | Output layout: `app` (one bundle per entry, packages inlined, `import()` split into chunks, no `.d.ts`) or `lib` (one file per module, packages external by default, nothing split). Inferred when omitted: an HTML entry or a single `--out-file` entry is `app`, everything else is `lib`. |
| `--bundle` | Bundle bare package imports in library output instead of leaving them external. |
| `--deps-dir` | Directory for bundled packages in library output. Empty keeps `node_modules/<package>/...`; `--deps-dir vendor` writes `vendor/<package>/...`. |
| `--conditions` | Extra `package.json` `"exports"` conditions (repeatable). They are used as given; the resolver never adds a platform-specific condition or changes `moduleResolution`. |
| `--alias` | Specifier prefix mapping `from=to` (repeatable). |
| `--define` | Replace a free reference `KEY=EXPR` (repeatable). Keys are identifiers or dotted chains (`process.env.NODE_ENV`); values must be one JavaScript expression. |
| `--drop` | `console` and/or `debugger` (repeatable). |
| `--minify` | Shrink every emitted JavaScript file: drop trivia, compress, and rename local bindings. |
| `--map` | Write source maps (alias `--sourcemap`); with `--dts` also writes `.d.ts.map`. |
| `--dts` | Write `.d.ts` for per-module output. |
| `--cache-dir` | Cache transpile results (key includes plugins/define/drop). |
| `--concurrency` | Workers for loading, rewriting, and minifying (alias `-j`). `0` uses one per CPU; `1` runs every stage inline, in a fixed order. |
| `--manifest` | Write `manifest.json` for emitted assets. |
| `--public-path` | URL prefix for `?url` / file assets. |

## Modules and assets

| Import | Behavior |
| --- | --- |
| `./x.txt?raw` | Default export is the file text. |
| `./x.png?url` | File copied with content hash in the name; default export is the URL. |
| `./x.css` | App: CSS modules reachable from an entry are concatenated into one stylesheet per entry, and a page links it. Lib: files are copied. Both are rewritten first — see [CSS](#css). |
| Other static assets | Treated like `?url` (hashed). |

### CSS

A stylesheet is parsed with [`tdewolff/parse`](https://github.com/tdewolff/parse), and only the URLs the build owns change: every other byte stays as written, the way the HTML entry keeps its source.

- `url(...)` pointing at a local file is emitted as a hashed asset and rewritten relative to the stylesheet's own output location. Remote URLs, root-relative `/...` paths, `#fragments`, and `data:` URLs are left alone; a `?query` or `#fragment` on a local URL survives the rewrite.
- A local `@import` is inlined, recursively, with the `@charset` of the imported file dropped. A condition becomes the matching wrapper, outermost first: `layer(base)` → `@layer base { }`, `supports(...)` → `@supports (...) { }`, anything else → `@media ... { }`. A remote import is left as written.
- The concatenation follows the module's import order, not file names, so a later import still wins the cascade.
- `--minify` shrinks the emitted stylesheet, and every `<style>` body in a page, with [`tdewolff/minify`](https://github.com/tdewolff/minify).
- The same treatment applies to a `<link rel="stylesheet">` a page carries and to each `<style>` body, whose `url()` and `@import` resolve from the page's directory.

A local `@import` that cannot be read, or one that loops, fails the build rather than leaving a URL the output cannot resolve.

Not done here: preprocessors (`.scss`, `.sass`, `.less` are copied, not compiled), CSS Modules (`.module.css` is not scoped), PostCSS configs, and inlining small assets as data URLs.

### App multi-entry and splitting

- Single entry + `--out-file`: one linked file (IIFE/UMD need `--global-name`). The `import()` target is inlined into it, since a single file cannot hold chunks.
- App mode + `--out-dir`: one bundle per entry; modules shared by several entries go to `chunks/shared-*.js`, and every `import()` target goes to `chunks/*.js`. An HTML entry replaces those defaults with the `assets/` layout described above.
- Library mode (`--out-dir`) leaves bare package imports external by default; `--bundle` emits package files as regular modules instead.
- `Options.ManualChunks` can force modules into named chunks by path substring.
- IIFE/UMD: single entry only.

### Tree shaking

App linking marks live bindings and drops unused pure declarations, including:

- Unused functions, pure inits, pure classes
- `/*#__PURE__*/` / `/*@__PURE__*/` and known-pure `Object.*` callees
- **Property-level**: unused keys on non-escaping object literals (including across `import { obj }` + `obj.keep`)
- `package.json` `"sideEffects": false` or string array / glob
- Shared-chunk exports via `PreserveExports`

Dynamic CJS factories (`__commonJS`) keep the factory body; static CJS shape analysis still shakes unused named bindings. Library mode does not cross-file-shake unused exports.

### Concurrency

Modules load on a bounded set of workers: a module hands its dependencies to the pool as soon as it is parsed, so a wide import graph is transpiled in parallel. Two later stages reuse the pool — the define/drop rewrite, which parses every module again, and minification, which is per emitted file.

`--concurrency N` sets the worker count. `0` (the default) uses one per CPU, and `1` turns parallelism off: every stage then runs inline in a fixed order, which is what you want when a plugin misbehaves or a build has to be stepped through.

Each module is loaded once no matter how many modules import it, and a cycle ends at the module a worker already owns. `Init` runs once before options are normalized; `Resolve`, `Load`, and `Transform` hooks are called from several goroutines and must be safe for concurrent use; `Generate` still runs once, after the last file is emitted.

The output does not depend on the worker count: parallelism changes the schedule, not the bytes.

### Plugins

`Options.Plugins` (`pkg/plugin`): `Init`, `Resolve`, `Load`, `Transform`, `Generate`.

Order: **Init → option normalization → transpile → Transform → define/drop (with branch fold) → link/wrap → source maps → pages → Minify → Generate**.

`Init` runs once on the incoming `Options` before normalization, so it can add entries or outputs, change `External`/`Define`/`Alias`, or swap `FS`. Go callers can use `bundler.InitPlugin` for a typed hook; the underlying `plugin.Plugin.Init` receives `any` because `pkg/plugin` cannot depend on `pkg/bundler`. Returning `nil` keeps the current options, and the plugin list in the returned options is the one used by every later hook.

`Generate` sees every emitted file, HTML pages included, after JS and CSS have been minified, so a hook can rewrite a page in the same pass as the scripts it loads. It receives and returns a map keyed by output path; the key is the stable identity of a file. Set `File.FileName` to rename or hash a file, and `Result.Sources` and `Result.Manifest` follow the new name even when the hook also rewrote the file's text. A file added by a hook uses its map key as the name unless it sets `FileName`.

### Define and drop

`--define` and `--drop` are AST edits over each module, not text replacement:

- A define key is replaced only where it is a free reference. Property names (`obj.__DEV__`), strings, comments, declaration names, and identifiers a local binding shadows are left alone. Dotted keys match the whole property chain, and the longest key wins.
- Every value is parsed before the build: an empty value, a statement, or invalid syntax fails with the key name instead of reaching the output. Values that are not a primary expression are parenthesized where they are substituted.
- `drop=console` removes `console.*` calls and drops their arguments' side effects; `drop=debugger` removes `debugger` statements. A call in a statement position disappears, one inside an expression becomes `void 0` (so the surrounding expression still evaluates to `undefined`). A removed statement in a single-statement slot, such as `if (x) console.log(y)`, becomes `{}`, and a deletion that would join the next line through automatic semicolon insertion keeps a `;`.
- Constant branches are folded after the replacement, one nesting level per pass: `if (false)`, `if (true)`, `false && x`, `true || x`. A folded branch keeps its statements at their original offsets, so the body's mappings survive; a multi-statement body stays inside a plain block to preserve indentation and scope.

### Minify

`--minify` runs after linking, on the emitted text of every JavaScript file (`Options.Minify` in the library API). It is a small terser-style pipeline over the TypeScript parser, not a text transform:

- **Print**: the token stream is reprinted without trivia. String, regular-expression, and template contents are copied byte for byte, so an escape or a regex class can never be mangled. A space is kept only where two tokens would otherwise merge (`a+ +b`, `a/ /re/`, `1 .toString()`), and a `;` is added wherever a line break was the only thing ending a statement.
- **Compress**: unreachable statements, `debugger`, empty statements, and unwrapped blocks are dropped; adjacent `var`/`let`/`const` runs are merged; constant branches, arithmetic, string concatenation, and bitwise operators are folded; `true` becomes `!0`, `1000` becomes `1e3`, `0.5` becomes `.5`, and quotes are re-chosen to the shorter form. A fold that would lose a side effect is never taken.
- **Declarations**: a `const` nothing ever assigns becomes `let`, which saves two bytes and keeps the same temporal dead zone. A binding that is assigned, incremented, or used as a destructuring target keeps `const`, and so does the declaration list that holds it. Module-scope declarations keep `const` because that is the shape the file publishes, matching oxc-minify; terser and esbuild keep `const` everywhere.
- **Mangle**: function- and block-scoped bindings are renamed through a base54 sequence (`a..z A..Z $ _`, then `aa`, `ba`, ...), most-referenced first. Exported and imported names, shorthand property keys (`{a}` becomes `{a:x}`), and destructuring keys keep the spelling the outside world sees. `--minify` also renames module-scope bindings, leaving only the names an `export` or an `import` spells out; a file that uses `with` or a direct `eval` is left alone entirely.

Source maps stay usable: the minified map is composed with the map the linker produced, so a position in the minified file still resolves to the original source, and a `//# sourceMappingURL` comment survives.

### Source maps

`--map` composes per-module transpile maps with linker sections; IIFE/UMD wrap offsets are applied. Every define/drop edit stage is applied to the module map before composition: deleted ranges lose their mappings, replaced ranges keep theirs at the replacement position, and later positions shift with the text. Declaration source maps are written when `--dts` and `--map` are both explicitly enabled. When only one of them is passed, or neither is passed, `sourceMap`, `declaration`, and `declarationMap` keep their `tsconfig.json` values.

## Library API

```go
result, err := bundler.Build(ctx, bundler.Options{
  Mode:    bundler.ModeApp,
  Entries: []string{"src/index.ts"},
  Outputs: []bundler.OutputOptions{
    {Format: bundler.FormatESM, OutFile: "dist/index.mjs"},
    {Format: bundler.FormatCJS, OutFile: "dist/index.cjs"},
  },
  Alias:  map[string]string{"@": "./src"},
  Define: map[string]string{"__DEV__": "false"},
  Drop:   []string{"console"},
})
```

`Options.Mode` is required: `bundler.ModeApp` writes one bundle per entry, `bundler.ModeLib` writes one file per module and leaves bare package imports external.

`BuildTo` is the write-oriented counterpart: it passes every file to a callback instead of returning all contents in `Result.Files`, so a host can write and release each file. `Generate` still receives the complete set.

```go
_, err := bundler.BuildTo(ctx, opts, func(file bundler.Output) error {
  if err := os.MkdirAll(filepath.Dir(file.Path), 0o755); err != nil {
    return err
  }
  return os.WriteFile(file.Path, []byte(file.Data), 0o644)
})
```

Public entry: `github.com/startracex/build/pkg/bundler`. Sibling packages under `pkg/`: `plugin`, `resolve`, `asset`, `link`, `treeshake`, `define`, `cache`, `wrap`, `sourcemap`, `dts`, `modpath`, `jsedit`, `output`.

The tsconfig compiler options are passed through `Options`, so no flag can override them:

```go
result, err := bundler.Build(context.Background(), bundler.Options{
  Entries:         []string{"src/index.ts"},
  CompilerOptions: compilerOptions, // parsed from tsconfig.json
})
```

## Not supported

- Full Rollup plugin surface (`renderChunk`, watch hooks, …)
- `import.meta.url` / `import.meta.env` rewriting
- CSS Modules / PostCSS / Sass / Less compilation / style injection into JS (app CSS is concatenated; `?url` assets are content-hashed)
- `modulepreload` links for an entry chunk's static imports
- Dynamic CJS factories (`__commonJS`) keep the whole factory body
- Type-checking a single-file app bundle (library declarations use the checker)
- Module Federation
- Cross-file unused export removal in library mode
- External plugin loading from the CLI (API plugins only)

## Develop

```bash
GOPROXY=direct go test ./...
```
