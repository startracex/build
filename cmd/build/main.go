package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/startracex/build/pkg/bundler"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/urfave/cli/v2"
)

func main() {
	if err := run(os.Args[1:], os.Stderr, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "build: %s\n", err)
		os.Exit(1)
	}
}

func run(args []string, stderr, stdout io.Writer) error {
	if stderr == nil {
		stderr = io.Discard
	}
	if stdout == nil {
		stdout = io.Discard
	}
	app := &cli.App{
		Name:  "build",
		Usage: "Bundle JavaScript and TypeScript",
		Description: "With no output path, build reads tsconfig.json and emits one file per module.\n" +
			"   --out-file writes bundles for a single entry; --out-dir writes per-module or split output.\n" +
			"   --mode app|lib selects the layout; it is inferred from the output path, and an HTML entry means app.\n" +
			"   Output paths and --format are repeatable and aligned from the right.",
		Flags: []cli.Flag{
			&cli.StringSliceFlag{Name: "out-file", Aliases: []string{"o", "outFile"}, Usage: "single-file bundle path (repeatable)"},
			&cli.StringSliceFlag{Name: "out-dir", Aliases: []string{"d", "outDir"}, Usage: "directory for per-module or split output (repeatable)"},
			&cli.StringFlag{Name: "entry-file-names", Aliases: []string{"n", "entryFileNames"}, Usage: "filename pattern for entry files ([name], [path], [ext], [type], [format], [hash], [hash:N])"},
			&cli.StringFlag{Name: "chunk-file-names", Aliases: []string{"chunkFileNames"}, Usage: "filename pattern for split chunks ([name], [path], [ext], [type], [format], [hash], [hash:N])"},
			&cli.StringFlag{Name: "asset-file-names", Aliases: []string{"assetFileNames"}, Usage: "filename pattern for emitted assets and CSS ([name], [path], [ext], [type], [hash], [hash:N])"},
			&cli.StringFlag{Name: "root-dir", Aliases: []string{"r", "rootDir"}, Usage: "base directory for paths written under the output directory"},
			&cli.StringFlag{Name: "project", Aliases: []string{"p"}, Usage: "tsconfig.json file or directory"},
			&cli.StringSliceFlag{Name: "format", Aliases: []string{"f"}, Usage: "output format: esm, cjs, iife, umd (repeatable)"},
			&cli.StringFlag{Name: "jsx", Usage: "JSX transform: react, react-jsx, react-jsxdev, preserve, or react-native"},
			&cli.StringFlag{Name: "global-name", Aliases: []string{"g", "globalName"}, Usage: "global variable name for iife/umd"},
			&cli.StringSliceFlag{Name: "conditions", Usage: "extra package.json exports conditions (repeatable)"},
			&cli.StringSliceFlag{Name: "alias", Usage: "import alias from=to (repeatable)"},
			&cli.StringSliceFlag{Name: "define", Usage: "replace a free reference KEY=EXPR (repeatable)"},
			&cli.StringSliceFlag{Name: "drop", Usage: "drop console calls or debugger statements (repeatable)"},
			&cli.BoolFlag{Name: "minify", Usage: "shrink emitted JavaScript: drop trivia, compress, and rename bindings"},
			&cli.BoolFlag{Name: "map", Usage: "write source maps; with --dts also writes .d.ts.map"},
			&cli.BoolFlag{Name: "dts", Usage: "write .d.ts files for per-module output"},
			&cli.StringSliceFlag{Name: "external", Usage: "package left unbundled (repeatable)"},
			&cli.StringFlag{Name: "mode", Usage: "output layout: app (one bundle per entry) or lib (one file per module)"},
			&cli.BoolFlag{Name: "bundle", Usage: "bundle bare package imports in library output"},
			&cli.StringFlag{Name: "deps-dir", Aliases: []string{"depsDir"}, Usage: "directory for bundled packages in library output (default node_modules)"},
			&cli.StringFlag{Name: "cache-dir", Aliases: []string{"cacheDir"}, Usage: "directory for transpile cache"},
			&cli.IntFlag{Name: "concurrency", Aliases: []string{"j"}, Usage: "workers for loading, rewriting, and minifying; 0 uses one per CPU, 1 runs every stage inline", Value: 0},
			&cli.BoolFlag{Name: "manifest", Usage: "write manifest.json of emitted assets"},
			&cli.StringFlag{Name: "public-path", Aliases: []string{"publicPath"}, Usage: "URL prefix for emitted assets"},
			&cli.BoolFlag{Name: "watch", Aliases: []string{"w"}, Usage: "rebuild when a file the last build read changes"},
		},
		Writer:         stdout,
		ErrWriter:      stderr,
		ExitErrHandler: func(*cli.Context, error) {},
		Action:         action,
	}
	return app.Run(append([]string{"build"}, hoistFlags(app.Flags, args)...))
}

// hoistFlags moves options ahead of the entries. The CLI stops reading options at the first entry,
// so "build index.html --out-dir dist" would otherwise take --out-dir for another entry.
// Options keep their order among themselves, and so do entries,
// which is what repeatable output paths rely on.
func hoistFlags(flags []cli.Flag, args []string) []string {
	valued := map[string]bool{}
	for _, flag := range flags {
		switch flag.(type) {
		case *cli.BoolFlag:
		default:
			for _, name := range flag.Names() {
				valued[name] = true
			}
		}
	}
	options := make([]string, 0, len(args))
	var entries []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			entries = append(entries, args[i+1:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			entries = append(entries, arg)
			continue
		}
		options = append(options, arg)
		name, carriesValue := optionName(arg)
		if !carriesValue && valued[name] && i+1 < len(args) {
			i++
			options = append(options, args[i])
		}
	}
	return append(options, entries...)
}

// optionName returns the name an option token refers to,
// and whether the token already carries its value as in "--out-dir=dist".
func optionName(arg string) (string, bool) {
	name := strings.TrimLeft(arg, "-")
	if before, _, ok := strings.Cut(name, "="); ok {
		return before, true
	}
	return name, false
}

// resolveMode reads --mode; an empty value keeps layout derived from output paths.
func resolveMode(value string) (bundler.Mode, error) {
	switch value {
	case "":
		return "", nil
	case string(bundler.ModeApp):
		return bundler.ModeApp, nil
	case string(bundler.ModeLib):
		return bundler.ModeLib, nil
	default:
		return "", fmt.Errorf("unsupported mode %q (use %s or %s)", value, bundler.ModeApp, bundler.ModeLib)
	}
}

// warnIgnoredFlags reports flags that the selected layout makes pointless.
func warnIgnoredFlags(c *cli.Context, opts *bundler.Options, out bundler.OutputOptions, declaration bool) {
	if opts.Mode != bundler.ModeApp {
		return
	}
	if opts.Bundle {
		fmt.Fprintln(c.App.ErrWriter, "build: warning: --bundle has no effect in app mode, package imports are bundled already")
	}
	if out.DepsDir != "" {
		fmt.Fprintln(c.App.ErrWriter, "build: warning: --deps-dir has no effect in app mode, packages are inlined into the bundle")
	}
	switch {
	case c.IsSet("dts"):
		fmt.Fprintln(c.App.ErrWriter, "build: warning: --dts has no effect in app mode, app output has no declarations")
	case declaration:
		fmt.Fprintln(c.App.ErrWriter, "build: warning: tsconfig declaration is ignored in app mode, app output has no declarations")
	}
}

func action(c *cli.Context) error {
	outfiles := c.StringSlice("out-file")
	outdirs := c.StringSlice("out-dir")
	if len(outfiles) > 0 && len(outdirs) > 0 {
		return errors.New("--out-file and --out-dir cannot both be set")
	}
	explicitMode, err := resolveMode(c.String("mode"))
	if err != nil {
		return err
	}
	entries, err := expandEntries(c.Args().Slice())
	if err != nil {
		return err
	}

	explicitFormats := c.StringSlice("format")
	formatSet := c.IsSet("format")
	alias := parseKV(c.StringSlice("alias"))
	define := parseKV(c.StringSlice("define"))
	baseOutput := bundler.OutputOptions{
		Format:         bundler.FormatESM,
		Name:           c.String("global-name"),
		EntryFileNames: c.String("entry-file-names"),
		ChunkFileNames: c.String("chunk-file-names"),
		AssetFileNames: c.String("asset-file-names"),
		Manifest:       c.Bool("manifest"),
		PublicPath:     c.String("public-path"),
		DepsDir:        c.String("deps-dir"),
	}
	base := bundler.Options{
		External:    c.StringSlice("external"),
		Bundle:      c.Bool("bundle"),
		Conditions:  c.StringSlice("conditions"),
		Alias:       alias,
		Define:      define,
		Drop:        c.StringSlice("drop"),
		Minify:      c.Bool("minify"),
		CacheDir:    c.String("cache-dir"),
		Concurrency: c.Int("concurrency"),
		RootDir:     c.String("root-dir"),

		Entries: entries}
	compilerOpts, err := applyTSConfig(c, &base, &baseOutput)
	if err != nil {
		return err
	}
	base.CompilerOptions = compilerOpts
	if base.CompilerOptions == nil {
		base.CompilerOptions = &core.CompilerOptions{}
	}
	// Ctrl+C cancels the build, so a long run stops instead of finishing every module.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if formatSet && len(explicitFormats) == 1 {
		baseOutput.Format = bundler.Format(explicitFormats[0])
	}
	if c.IsSet("jsx") {
		jsx, err := bundler.ParseJSX(c.String("jsx"))
		if err != nil {
			return err
		}
		base.CompilerOptions.Jsx = jsx
	}
	applyEmitFlags(c, &baseOutput)
	declaration := inheritedDeclaration(baseOutput, base.CompilerOptions)

	if len(outfiles) > 0 {
		baseOutput.EntryFileNames = ""
		templated := false
		for _, outfile := range outfiles {
			if templateOf(outfile) != "" {
				templated = true
				break
			}
		}
		entryCount := len(base.Entries)
		if entryCount == 0 {
			return errors.New("--out-file requires at least one entry")
		}
		if !templated && entryCount != 1 {
			return fmt.Errorf("--out-file requires a single entry, got %d", entryCount)
		}
		if len(outfiles) > 1 {
			cleaned, err := uniqueFiles(outfiles)
			if err != nil {
				return err
			}
			if len(cleaned) != len(outfiles) {
				return errors.New("duplicate --out-file paths")
			}
		}
		switch {
		case explicitMode == bundler.ModeApp:
			if entryCount != 1 {
				return errors.New("--mode app with --out-file needs a single entry; use --out-dir for several entries")
			}
			base.Mode = bundler.ModeApp
		case explicitMode == bundler.ModeLib:
			return errors.New("--mode lib needs --out-dir; --out-file writes a single bundle")
		case entryCount == 1:
			base.Mode = bundler.ModeApp
		default:
			base.Mode = bundler.ModeLib
		}
		plan, err := planOutputs(outputFile, outfiles, formatList(explicitFormats, formatSet, baseOutput.Format), baseOutput, "")
		if err != nil {
			return err
		}
		applyOutputPlan(&base, plan)
		warnIgnoredFlags(c, &base, baseOutput, declaration)
		return writeBuild(c, ctx, base)
	}

	switch explicitMode {
	case bundler.ModeApp:
		base.Mode = bundler.ModeApp
	case bundler.ModeLib:
		base.Mode = bundler.ModeLib
	default:
		// A page is a website; anything else stays a library unless --mode app says otherwise.
		if bundler.HasPageEntries(base.Entries) {
			base.Mode = bundler.ModeApp
		} else {
			base.Mode = bundler.ModeLib
		}
	}
	if baseOutput.EntryFileNames != "" && len(outdirs) == 0 && baseOutput.OutDir == "" {
		return errors.New("--entry-file-names requires --out-dir")
	}
	plan, err := planOutputs(outputDir, outdirs, formatList(explicitFormats, formatSet, baseOutput.Format), baseOutput, baseOutput.OutDir)
	if err != nil {
		return err
	}
	applyOutputPlan(&base, plan)
	if len(base.Entries) == 0 {
		return errors.New("tsconfig.json not found")
	}
	warnIgnoredFlags(c, &base, baseOutput, declaration)
	return writeBuild(c, ctx, base)
}

// applyEmitFlags records only flags the user set, so unset ones inherit tsconfig.
func applyEmitFlags(c *cli.Context, out *bundler.OutputOptions) {
	mapSet := c.IsSet("map")
	mapEnabled := c.Bool("map")
	dtsSet := c.IsSet("dts")
	dtsEnabled := c.Bool("dts")
	if mapSet {
		out.SourceMap = new(mapEnabled)
	}
	if dtsSet {
		out.Declaration = new(dtsEnabled)
	}
	if mapSet && dtsSet {
		out.DeclarationMap = new(mapEnabled && dtsEnabled)
	}
}

// inheritedDeclaration mirrors the bundler rule for warnings about ignored declarations.
func inheritedDeclaration(out bundler.OutputOptions, compilerOpts *core.CompilerOptions) bool {
	if out.Declaration != nil {
		return *out.Declaration
	}
	return compilerOpts != nil && (compilerOpts.Declaration == core.TSTrue || compilerOpts.Composite == core.TSTrue)
}

func formatList(explicit []string, set bool, fallback bundler.Format) []bundler.Format {
	if set && len(explicit) > 0 {
		list := make([]bundler.Format, len(explicit))
		for i, value := range explicit {
			list[i] = bundler.Format(value)
		}
		return list
	}
	return []bundler.Format{fallback}
}

func parseKV(pairs []string) map[string]string {
	out := map[string]string{}
	for _, p := range pairs {
		key, val, ok := strings.Cut(p, "=")
		if !ok || key == "" {
			continue
		}
		out[key] = val
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func writeBuild(c *cli.Context, ctx context.Context, opts bundler.Options) error {
	write := func(file bundler.Output) error {
		if dir := filepath.Dir(file.Path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := writeFileString(file.Path, file.Data); err != nil {
			return err
		}
		fmt.Fprintf(c.App.Writer, "wrote %s\n", file.Path)
		return nil
	}
	if c.Bool("watch") {
		return watchBuild(c, ctx, opts, write)
	}
	_, err := bundler.Build(ctx, opts, write)
	return err
}

// watchInterval is how often watchBuild looks for a change.
const watchInterval = 200 * time.Millisecond

// watchBuild builds once and then again whenever an input changes.
// It polls the files the last build read, so it needs no platform-specific notifications,
// and it keeps going after a failed build, since the next save is the fix.
func watchBuild(c *cli.Context, ctx context.Context, opts bundler.Options, write bundler.OutputWriter) error {
	builder, err := bundler.NewBuilder(ctx, opts)
	if err != nil {
		return err
	}
	rebuild := func() error {
		result, err := builder.Rebuild(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			fmt.Fprintf(c.App.ErrWriter, "build: %s\n", err)
			return nil
		}
		for _, file := range result.Files {
			if err := write(file); err != nil {
				return err
			}
		}
		return nil
	}
	if err := rebuild(); err != nil {
		return err
	}
	state := stamps(builder.Inputs())
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		inputs := builder.Inputs()
		if maps.Equal(stamps(inputs), state) {
			continue
		}
		if err := rebuild(); err != nil {
			return err
		}
		state = stamps(builder.Inputs())
	}
}

// stamp identifies one version of a file: a missing input keeps a zero stamp,
// so a file that comes back counts as a change.
type stamp struct {
	mod  time.Time
	size int64
}

func stamps(paths []string) map[string]stamp {
	out := make(map[string]stamp, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			out[path] = stamp{}
			continue
		}
		out[path] = stamp{mod: info.ModTime(), size: info.Size()}
	}
	return out
}

// writeFileString avoids a byte-slice conversion that would copy the whole file.
func writeFileString(path, data string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func containsGlob(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[{")
}
