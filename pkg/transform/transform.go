package transform

import (
	"context"
	"fmt"

	"github.com/startracex/properpack/pkg/compileropts"
	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/core"
	"github.com/startracex/tsgo/pkg/transpile"
)

// Result holds emitted text and source maps; maps stay empty when the option is off.
type Result struct {
	Code           string
	Map            string
	Declaration    string
	DeclarationMap string
}

// Emit transpiles one module for bundling.
// The text keeps neither a shebang nor a sourceMappingURL comment, and a JavaScript input
// reports syntax errors only, because the caller already checked its semantics when it parsed the file.
func Emit(ctx context.Context, fileName, source string, opts *core.CompilerOptions) (Result, error) {
	emitted, name, err := transpileModule(ctx, fileName, source, opts)
	if err != nil {
		return Result{}, err
	}
	syntaxOnly := func(d *ast.Diagnostic) bool { return !modpath.IsJavaScriptSource(name) || d.Code() < 2000 }
	if err := compileropts.ErrorFromDiagnosticsWhere(name, source, emitted.Diagnostics, syntaxOnly); err != nil {
		return Result{}, err
	}
	return Result{
		Code: jsedit.StripSourceMappingComment(jsedit.StripShebang(emitted.OutputText)),
		Map:  emitted.SourceMapText,
	}, nil
}

// Declarations emits only the declaration text for one file.
// Diagnostics are returned instead of reported: a JavaScript input produces no declaration,
// and the caller decides whether an empty result is an error.
func Declarations(ctx context.Context, fileName, source string, opts *core.CompilerOptions) (Result, []*ast.Diagnostic, error) {
	decl, _, err := transpileDeclarations(ctx, fileName, source, opts)
	if err != nil {
		return Result{}, nil, err
	}
	return Result{
		Declaration:    jsedit.StripSourceMappingComment(decl.OutputText),
		DeclarationMap: decl.SourceMapText,
	}, decl.Diagnostics, nil
}

// Transform transpiles one source file and emits declarations only when requested.
func Transform(ctx context.Context, fileName, source string, opts *core.CompilerOptions) (Result, error) {
	emitted, name, err := transpileModule(ctx, fileName, source, opts)
	if err != nil {
		return Result{}, err
	}
	if err := compileropts.ErrorFromDiagnostics(name, source, emitted.Diagnostics); err != nil {
		return Result{}, err
	}
	result := Result{
		Code: jsedit.StripSourceMappingComment(emitted.OutputText),
		Map:  emitted.SourceMapText,
	}
	if opts != nil && opts.Declaration.IsTrue() {
		decl, diagnostics, err := Declarations(ctx, name, source, opts)
		if err != nil {
			return Result{}, err
		}
		if err := compileropts.ErrorFromDiagnostics(name, source, diagnostics); err != nil {
			return Result{}, err
		}
		result.Declaration = decl.Declaration
		result.DeclarationMap = decl.DeclarationMap
	}
	return result, nil
}

// transpileModule runs the single-file emit and reports the file name diagnostics are written with.
func transpileModule(ctx context.Context, fileName, source string, opts *core.CompilerOptions) (*transpile.Output, string, error) {
	if fileName == "" {
		fileName = "module.ts"
	}
	emitted := transpile.TranspileModule(ctx, source, transpile.Options{
		FileName:          filepath.Base(fileName),
		CompilerOptions:   opts,
		ReportDiagnostics: true,
	})
	if emitted == nil {
		return nil, fileName, fmt.Errorf("transform: emit canceled")
	}
	return emitted, fileName, nil
}

// transpileDeclarations runs the declaration-only emit, which skips the JavaScript one.
func transpileDeclarations(ctx context.Context, fileName, source string, opts *core.CompilerOptions) (*transpile.Output, string, error) {
	if fileName == "" {
		fileName = "module.ts"
	}
	decl := transpile.TranspileDeclaration(ctx, source, transpile.Options{
		FileName:          filepath.Base(fileName),
		CompilerOptions:   opts,
		ReportDiagnostics: true,
	})
	if decl == nil {
		return nil, fileName, fmt.Errorf("transform: declaration emit canceled")
	}
	return decl, fileName, nil
}
