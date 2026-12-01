package compileropts

import (
	"strings"
	"testing"

	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/tsgo/pkg/core"
)

// A diagnostic that names no file prints only its code and message; a located one keeps path:line:col.
func TestErrorFromDiagnosticsLocation(t *testing.T) {
	const src = "const = 1;"
	diags := jsedit.ParseEmittedJS(src).Diagnostics()
	if len(diags) == 0 {
		t.Fatal("expected a syntax error")
	}
	if err := ErrorFromCodes(diags); err == nil || strings.Contains(err.Error(), ":1:") {
		t.Fatalf("a code-only error carries a location: %v", err)
	}
	if err := ErrorFromDiagnostics("a.ts", src, diags); err == nil || !strings.Contains(err.Error(), "a.ts:1:") {
		t.Fatalf("a located error lost its position: %v", err)
	}
	if err := ErrorFromCodes(nil); err != nil {
		t.Fatalf("no diagnostics = %v, want nil", err)
	}
}

func TestParseCompilerOptions(t *testing.T) {
	opts, err := ParseCompilerOptions(`{"target":"es2018","module":"commonjs","sourceMap":true}`)
	if err != nil {
		t.Fatalf("ParseCompilerOptions: %v", err)
	}
	if opts.Target != core.ScriptTargetES2018 {
		t.Fatalf("target = %v, want es2018", opts.Target)
	}
	if opts.Module != core.ModuleKindCommonJS {
		t.Fatalf("module = %v, want commonjs", opts.Module)
	}
}

func TestParseCompilerOptionsInvalidTarget(t *testing.T) {
	_, err := ParseCompilerOptions(`{"target":"nope"}`)
	if err == nil || !strings.Contains(err.Error(), "TS6046") {
		t.Fatalf("expected an invalid target error, got %v", err)
	}
}
