package minify

import (
	"strings"
	"testing"
)

func TestCacheReusesMinifiedText(t *testing.T) {
	cache := NewCache()
	const src = "export const value = 1 + 1;"
	first, err := cache.Minify("a.js", src, Options{Compress: true})
	if err != nil {
		t.Fatal(err)
	}
	if first.Code == src {
		t.Fatalf("expected the text to shrink: %q", first.Code)
	}
	second, err := cache.Minify("b.js", src, Options{Compress: true})
	if err != nil {
		t.Fatal(err)
	}
	if first.Code != second.Code {
		t.Fatalf("reuse changed the text: %q vs %q", first.Code, second.Code)
	}
	if first.Map == second.Map {
		t.Fatal("the two files share one map instance")
	}
	if text := first.Map.JSON(); !strings.Contains(text, "a.js") {
		t.Fatalf("the first map lost its own source: %s", text)
	}
	if text := second.Map.JSON(); !strings.Contains(text, "b.js") {
		t.Fatalf("the reused map was not retargeted: %s", text)
	}
}

func TestCacheNilMinifies(t *testing.T) {
	var cache *Cache
	res, err := cache.Minify("a.js", "const value = 1;", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Code == "" {
		t.Fatal("a nil cache must still minify")
	}
}

func TestCacheKeepsOptionsApart(t *testing.T) {
	cache := NewCache()
	const src = "function outer(first, second) { const inner = first + second; return inner * 2; }"
	plain, err := cache.Minify("a.js", src, Options{Compress: true})
	if err != nil {
		t.Fatal(err)
	}
	mangled, err := cache.Minify("b.js", src, Options{Compress: true, Mangle: true})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Code == mangled.Code {
		t.Fatalf("mangle reused the unmangled result: %q", mangled.Code)
	}
}
