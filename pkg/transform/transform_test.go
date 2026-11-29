package transform

import (
	"context"
	"strings"
	"testing"

	"github.com/startracex/build/pkg/compileropts"
)

func TestTransformEmitsMaps(t *testing.T) {
	opts, err := compileropts.ParseCompilerOptions(
		`{"target":"es2018","module":"commonjs","sourceMap":true,"declaration":true,"declarationMap":true}`,
	)
	if err != nil {
		t.Fatalf("ParseCompilerOptions: %v", err)
	}
	result, err := Transform(context.Background(), "src/main.ts",
		"export const add = (a: number, b: number): number => a + b;", opts)
	if err != nil {
		t.Fatalf("Transform: %v", err)
	}
	if !strings.Contains(result.Code, "exports.add") {
		t.Fatalf("expected CommonJS output, got %q", result.Code)
	}
	if result.Map == "" || result.Declaration == "" || result.DeclarationMap == "" {
		t.Fatalf("missing emitted map: %+v", result)
	}
}

func TestTransformRespectsDeclarationMapSetting(t *testing.T) {
	opts, err := compileropts.ParseCompilerOptions(`{"declaration":true}`)
	if err != nil {
		t.Fatalf("ParseCompilerOptions: %v", err)
	}
	result, err := Transform(context.Background(), "src/main.ts", "export const n: number = 1;", opts)
	if err != nil {
		t.Fatalf("Transform: %v", err)
	}
	if result.Declaration == "" {
		t.Fatal("expected a declaration")
	}
	if result.DeclarationMap != "" {
		t.Fatalf("unexpected declaration map: %q", result.DeclarationMap)
	}
}

func TestTransformAcceptsNilOptions(t *testing.T) {
	if _, err := Transform(context.Background(), "src/main.ts", "const n = 1;", nil); err != nil {
		t.Fatalf("Transform with nil options: %v", err)
	}
}
