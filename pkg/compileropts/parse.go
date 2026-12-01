package compileropts

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/diagnostics"
	"github.com/startracex/tsgo/pkg/locale"
	"github.com/startracex/tsgo/pkg/tsoptions"
	"github.com/startracex/tsgo/pkg/tspath"
	"github.com/startracex/tsgo/pkg/vfs"
)

type EmptyFS struct{}

func (EmptyFS) CaseSensitivity() tspath.CaseSensitivity                     { return tspath.CaseSensitive }
func (EmptyFS) FileExists(tspath.RootedFilePath) bool                       { return false }
func (EmptyFS) ReadFile(tspath.RootedFilePath) (string, bool)               { return "", false }
func (EmptyFS) WriteFile(tspath.RootedFilePath, string) error               { return nil }
func (EmptyFS) AppendFile(tspath.RootedFilePath, string) error              { return nil }
func (EmptyFS) Remove(tspath.RootedPath) error                              { return nil }
func (EmptyFS) Chtimes(tspath.RootedPath, time.Time, time.Time) error       { return nil }
func (EmptyFS) DirectoryExists(tspath.RootedDirectoryPath) bool             { return false }
func (EmptyFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries { return vfs.Entries{} }
func (EmptyFS) Stat(tspath.RootedPath) vfs.FileInfo                         { return nil }
func (EmptyFS) Realpath(path tspath.RootedPath) tspath.RootedPath           { return path }

func ParseCompilerOptions(text string) (*core.CompilerOptions, error) {
	if strings.TrimSpace(text) == "" {
		return &core.CompilerOptions{}, nil
	}
	fileName := "module.ts"
	var raw map[string]any
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return &core.CompilerOptions{}, fmt.Errorf("compiler options: %w", err)
	}
	// A literal file list keeps tsconfig parsing from globbing or touching the file system.
	config := map[string]any{
		"compilerOptions": raw,
		"files":           []string{fileName},
	}
	host := tsoptions.NewDefaultParseConfigHost(EmptyFS{})
	base := tspath.RootedDirectoryPathFromNormalized("/")
	parsed := tsoptions.ParseJsonConfigFileContent(config, host, base, nil, "", nil, nil)
	if err := ErrorFromDiagnostics("compilerOptions", "", parsed.Errors); err != nil {
		return &core.CompilerOptions{}, err
	}
	if parsed.ParsedConfig == nil || parsed.ParsedConfig.CompilerOptions == nil {
		return &core.CompilerOptions{}, nil
	}
	return parsed.ParsedConfig.CompilerOptions, nil
}

// ErrorFromDiagnostics formats diagnostics that name a file, as a linked module does.
func ErrorFromDiagnostics(path, src string, diags []*ast.Diagnostic) error {
	return ErrorFromDiagnosticsWhere(path, src, diags, nil)
}

// ErrorFromCodes formats diagnostics that name no file, as a tsconfig.json parse error does.
func ErrorFromCodes(diags []*ast.Diagnostic) error {
	return ErrorFromDiagnosticsWhere("", "", diags, nil)
}

// ErrorFromDiagnosticsWhere also applies keep, so a caller can ignore diagnostics it does not act on.
// A location is printed only when either part of it is known.
func ErrorFromDiagnosticsWhere(path, src string, diags []*ast.Diagnostic, keep func(*ast.Diagnostic) bool) error {
	var b strings.Builder
	n := 0
	locate := path != "" || src != ""
	for _, d := range diags {
		if d == nil || d.Category() != diagnostics.CategoryError {
			continue
		}
		if keep != nil && !keep(d) {
			continue
		}
		if n > 0 {
			b.WriteByte('\n')
		}
		if locate {
			line, col := lineCol(src, d.Pos())
			fmt.Fprintf(&b, "%s:%d:%d: TS%d: %s", path, line, col, d.Code(), d.Localize(locale.Default))
		} else {
			fmt.Fprintf(&b, "TS%d: %s", d.Code(), d.Localize(locale.Default))
		}
		n++
	}
	if n == 0 {
		return nil
	}
	return errors.New(b.String())
}

func lineCol(src string, pos int) (int, int) {
	if pos < 0 {
		pos = 0
	}
	if pos > len(src) {
		pos = len(src)
	}
	line, col := 1, 1
	for i := 0; i < pos; i++ {
		if src[i] == '\n' {
			line++
			col = 1
			continue
		}
		col++
	}
	return line, col
}
