package compileropts

import (
	"strings"
	"testing"

	"github.com/startracex/tsgo/pkg/core"
)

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
