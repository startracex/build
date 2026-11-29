package transform

import (
	"context"
	"fmt"

	"github.com/startracex/build/pkg/compileropts"
	"github.com/startracex/build/pkg/filepath"
	"github.com/startracex/build/pkg/jsedit"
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

// Transform transpiles one source file and emits declarations only when requested.
func Transform(ctx context.Context, fileName, source string, opts *core.CompilerOptions) (Result, error) {
	if fileName == "" {
		fileName = "module.ts"
	}
	options := transpile.Options{
		FileName:          filepath.Base(fileName),
		CompilerOptions:   opts,
		ReportDiagnostics: true,
	}
	emitted := transpile.TranspileModule(ctx, source, options)
	if emitted == nil {
		return Result{}, fmt.Errorf("transform: emit canceled")
	}
	if err := compileropts.ErrorFromDiagnostics(fileName, source, emitted.Diagnostics); err != nil {
		return Result{}, err
	}
	result := Result{
		Code: jsedit.StripSourceMappingComment(emitted.OutputText),
		Map:  emitted.SourceMapText,
	}
	if opts != nil && opts.Declaration.IsTrue() {
		decl := transpile.TranspileDeclaration(ctx, source, options)
		if decl == nil {
			return Result{}, fmt.Errorf("transform: declaration emit canceled")
		}
		if err := compileropts.ErrorFromDiagnostics(fileName, source, decl.Diagnostics); err != nil {
			return Result{}, err
		}
		result.Declaration = jsedit.StripSourceMappingComment(decl.OutputText)
		result.DeclarationMap = decl.SourceMapText
	}
	return result, nil
}
