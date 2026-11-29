package link

import (
	"fmt"
	"strings"
	"testing"
)

// linkBenchGraph builds a deterministic module graph: every module imports up to three earlier ones,
// so the graph is wide and shares dependencies.
func linkBenchGraph(n int) (map[string]Module, string) {
	mods := make(map[string]Module, n+1)
	for i := range n {
		var b strings.Builder
		var refs []string
		for d := max(0, i-3); d < i; d++ {
			fmt.Fprintf(&b, "import { v%d } from \"./m%d.js\";\n", d, d)
			refs = append(refs, fmt.Sprintf("v%d", d))
		}
		if len(refs) == 0 {
			fmt.Fprintf(&b, "export const v%d = 1;\n", i)
		} else {
			fmt.Fprintf(&b, "export const v%d = %s;\n", i, strings.Join(refs, " + "))
		}
		fmt.Fprintf(&b, "export function f%d(x) { return x * %d + v%d; }\n", i, i, i)
		id := fmt.Sprintf("/src/m%d.js", i)
		mods[id] = Module{ID: id, Code: b.String()}
	}
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "export * from \"./m%d.js\";\n", i)
	}
	entry := "/src/main.js"
	mods[entry] = Module{ID: entry, Code: b.String()}
	return mods, entry
}

// BenchmarkLinkNoCache measures one Link call that probes the file system for every module,
// which is what a split build repeated for each file it links.
func BenchmarkLinkNoCache(b *testing.B) { benchmarkLink(b, false) }

// BenchmarkLinkCache measures the same call reusing the lookups of the previous one.
func BenchmarkLinkCache(b *testing.B) { benchmarkLink(b, true) }

func benchmarkLink(b *testing.B, cache bool) {
	mods, entry := linkBenchGraph(300)
	opts := Options{Format: "esm", Resolver: testResolver{}}
	if cache {
		opts.Cache = &Cache{}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := Link(mods, entry, opts); err != nil {
			b.Fatal(err)
		}
	}
}
