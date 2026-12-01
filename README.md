# build

A bundler for JavaScript and TypeScript. It resolves imports the way a project does, transpiles with [tsgo](https://github.com/startracex/tsgo), and emits ESM, CJS, IIFE, or UMD. Source maps and declarations follow `tsconfig.json`, off unless enabled. Library: `pkg/bundler`. CLI: `cmd/build`.

## Install

Requires Go 1.27 or newer.

```bash
GOPROXY=direct go install github.com/startracex/build/cmd/build@latest
```

## Usage

With no arguments, `build` reads `tsconfig.json` like `tsc`. `-p` takes that file or its directory. Flags may appear before or after entries.

```bash
build                                             # tsconfig.json, one file per module
build -o dist/app.mjs src/index.ts                # one bundle
build -o dist/index.js --format esm --format cjs src/index.ts
build --out-dir dist --mode app src/index.ts      # one bundle per entry, with chunks
```

`--mode` chooses the layout:

- `lib` (default): one file per module; bare package imports stay external.
- `app`: one bundle per entry; packages are inlined and `import()` targets become chunks. Inferred for HTML entries and single-file output.

Multiple `--out-file` / `--out-dir` and `--format` flags pair from the right. `-o` and `--out-dir` cannot be combined on one output.

Directory output uses `--entry-file-names`, `--chunk-file-names`, and `--asset-file-names`. Name patterns accept `[name]`, `[path]`, `[ext]`, `[type]` (`entry`, `chunk`, or `asset`), `[format]`, `[hash]`, and `[hash:N]`.

An `.html` entry is supported: local `<script src>` and inline `<script type="module">` become bundles, linked stylesheets and referenced assets are emitted with hashed names, and only those URLs in the page are rewritten.

## Options

Compiler options that affect output come from `tsconfig.json` and are never overridden by flags. Every multi-word flag also accepts a camelCase alias (`--rootDir` for `--root-dir`).

| Flag                                                             | Meaning                                                                         |
| ---------------------------------------------------------------- | ------------------------------------------------------------------------------- |
| `--out-file`                                                     | Single-file output path, repeatable. A pattern emits one file per module.       |
| `--out-dir`                                                      | Output directory, repeatable.                                                   |
| `--project`                                                      | `tsconfig.json` file or directory.                                              |
| arguments                                                        | Entry files (including `.html`), directories, or globs.                         |
| `--format`                                                       | `esm`, `cjs`, `iife`, or `umd`, repeatable.                                     |
| `--global-name`                                                  | Required for `iife` / `umd`.                                                    |
| `--mode`                                                         | `app` or `lib`; inferred when omitted.                                          |
| `--entry-file-names`, `--chunk-file-names`, `--asset-file-names` | Name patterns for entries, split chunks, and assets.                            |
| `--root-dir`                                                     | Base directory for paths under the output dir.                                  |
| `--alias`                                                        | Specifier prefix mapping `from=to`, repeatable.                                 |
| `--external`                                                     | Leave a package unbundled, repeatable.                                          |
| `--bundle`, `--deps-dir`                                         | Bundle packages in library output; `--deps-dir` sets their directory.           |
| `--define`, `--drop`                                             | Replace a free reference `KEY=EXPR`; remove `console` / `debugger`. Repeatable. |
| `--minify`                                                       | Drop trivia, compress, and rename local bindings in emitted JavaScript and CSS. |
| `--map`, `--dts`                                                 | Write source maps and declarations.                                             |
| `--conditions`                                                   | Extra `package.json` `"exports"` conditions, repeatable.                        |
| `--concurrency`                                                  | Worker count (`-j`); `0` uses one per CPU, `1` runs inline.                     |
| `--manifest`, `--public-path`                                    | Write `manifest.json`; prefix asset URLs.                                       |
| `--watch`                                                        | Rebuild when a file the last build read changes.                                |

## Imports

| Import              | Behavior                                                                                  |
| ------------------- | ----------------------------------------------------------------------------------------- |
| `./x.txt?raw`       | Default export is the file text.                                                          |
| `./x.png?url`       | File is copied with a content hash in its name; default export is the URL.                |
| `./x.css`           | App: concatenated into one stylesheet per entry. Lib: copied. URLs are rewritten in both. |
| Other static assets | Treated like `?url`.                                                                      |

Local `@import` rules are inlined recursively, and only URLs the build owns change. Preprocessors, CSS Modules, and PostCSS are not supported.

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
})
```

`Build` returns the files in `Result.Files`. Pass a writer as the third argument to write each file without keeping it in memory; `Generate` still sees the complete file set. `Options.CompilerOptions` carries parsed tsconfig options.

## Develop

```bash
GOPROXY=direct go test ./...
```
