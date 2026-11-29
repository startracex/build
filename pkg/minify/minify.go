// Package minify shrinks emitted JavaScript: it drops trivia, prunes dead and redundant syntax,
// and renames local bindings. The pipeline follows terser and oxc-minify.
// Every pass parses the current text so it works on real positions,
// and the compress passes repeat to a fixed point because a fold can expose another.
// The last pass prints from the token stream, which keeps string, regular-expression,
// and template contents byte for byte and avoids the precedence bookkeeping a full re-printer would need.
package minify

import (
	"fmt"
	"strings"

	"github.com/startracex/build/pkg/jsedit"
	"github.com/startracex/build/pkg/sourcemap"
	"github.com/startracex/tsgo/pkg/ast"
	"github.com/startracex/tsgo/pkg/diagnostics"
)

// Options configure one minify run.
type Options struct {
	// Compress folds constants, drops unreachable statements, and removes redundant syntax.
	Compress bool
	// Mangle renames function- and block-scoped bindings.
	Mangle bool
	// MangleTopLevel also renames module-scope bindings that no export names.
	// Leave it off when the output shares a scope with code you do not control.
	MangleTopLevel bool
}

// Result is the minified text and a map from it back to the input text.
type Result struct {
	Code string
	// Map is nil when Code equals the input. Its one source is the input file name.
	Map *sourcemap.Map
}

// maxCompressPasses bounds the fold loop; one pass rewrites one nesting level, so this limits how deep a fold may nest.
const maxCompressPasses = 8

// sourceCache keeps the tree of the last parsed text.
type sourceCache struct {
	file *ast.SourceFile
	src  string
}

func (c *sourceCache) parseTree(src string) (*ast.SourceFile, error) {
	if c.file != nil && c.src == src {
		return c.file, nil
	}
	file, err := parse(src)
	if err != nil {
		return nil, err
	}
	c.src, c.file = src, file
	return file, nil
}

// Minify parses src as JavaScript and returns its compact form.
// fileName names the input in the returned map; JSX is rejected, so transform it before minifying.
func Minify(fileName, src string, opts Options) (Result, error) {
	if strings.TrimSpace(src) == "" {
		return Result{Code: src}, nil
	}
	shebang, body := splitShebang(src)
	lineOffset := 0
	if shebang != "" {
		lineOffset = 1
	}
	var stages []stage
	tree := &sourceCache{}
	cur := body
	if opts.Compress {
		// Loosening first lets a const join a let run when the passes merge declarations.
		edits, err := loosenConsts(tree, cur)
		if err != nil {
			return Result{}, err
		}
		if len(edits) > 0 {
			next, err := applyStage(cur, edits)
			if err != nil {
				return Result{}, err
			}
			stages = append(stages, stage{source: cur, edits: edits})
			cur = next
		}
		for range maxCompressPasses {
			edits, err := compress(tree, cur)
			if err != nil {
				return Result{}, err
			}
			if len(edits) == 0 {
				break
			}
			next, err := applyStage(cur, edits)
			if err != nil {
				return Result{}, err
			}
			stages = append(stages, stage{source: cur, edits: edits})
			cur = next
		}
	}
	if opts.Mangle {
		edits, err := mangle(tree, cur, opts.MangleTopLevel)
		if err != nil {
			return Result{}, err
		}
		if len(edits) > 0 {
			next, err := applyStage(cur, edits)
			if err != nil {
				return Result{}, err
			}
			stages = append(stages, stage{source: cur, edits: edits})
			cur = next
		}
	}
	code, points, err := print(tree, cur, newOrigin(body, lineOffset, stages))
	if err != nil {
		return Result{}, err
	}
	if shebang != "" {
		code = shebang + "\n" + code
	}
	if code == src {
		return Result{Code: code}, nil
	}
	var sources []string
	if fileName != "" {
		sources = append(sources, fileName)
	}
	m := sourcemap.BuildMap(sources, points)
	if m != nil && lineOffset != 0 {
		m = sourcemap.OffsetLines(m, lineOffset)
	}
	return Result{Code: code, Map: m}, nil
}

// applyStage applies edits and returns the rewritten text; sourcemap.ApplyEdits sorts edits in place.
func applyStage(src string, edits []sourcemap.Edit) (string, error) {
	next, err := sourcemap.ApplyEdits(src, edits)
	if err != nil {
		return "", fmt.Errorf("minify: %w", err)
	}
	return next, nil
}

// stage is one edit pass; source is the text the edits apply to. cursor and delta cache the walk,
// because positions are mapped in increasing order.
type stage struct {
	source string
	edits  []sourcemap.Edit
	cursor int
	delta  int
}

// origin maps an offset in the printed text back to the input text by undoing the passes in reverse.
type origin struct {
	stages     []stage
	lines      lineIndex
	lineOffset int
}

func newOrigin(src string, lineOffset int, stages []stage) *origin {
	return &origin{stages: stages, lines: newLineIndex(src), lineOffset: lineOffset}
}

func (o *origin) at(off int) (line, col int) {
	for i := len(o.stages) - 1; i >= 0; i-- {
		off = o.stages[i].mapBack(off)
	}
	line, col = o.lines.position(off)
	return line + o.lineOffset, col
}

// mapBack moves off from the text after st to the text before it; a point inside a replacement moves to its start.
func (st *stage) mapBack(off int) int {
	for st.cursor < len(st.edits) {
		e := st.edits[st.cursor]
		newStart := e.Start + st.delta
		newEnd := newStart + len(e.Text)
		if off < newStart {
			return off - st.delta
		}
		if off < newEnd {
			return e.Start
		}
		st.delta += len(e.Text) - (e.End - e.Start)
		st.cursor++
	}
	return off - st.delta
}

// splitShebang separates a leading #! line, which the printer must keep verbatim.
func splitShebang(src string) (shebang, body string) {
	if !strings.HasPrefix(src, "#!") {
		return "", src
	}
	line, rest, ok := strings.Cut(src, "\n")
	if !ok {
		return line, ""
	}
	return line, rest
}

// parse reads emitted JavaScript and fails on syntax errors, which would otherwise yield a silently wrong tree.
func parse(src string) (*ast.SourceFile, error) {
	file := jsedit.ParseEmittedJS(src)
	if file == nil || file.Statements == nil {
		return nil, fmt.Errorf("minify: cannot parse JavaScript")
	}
	for _, diag := range file.Diagnostics() {
		if diag.Category() != diagnostics.CategoryError {
			continue
		}
		if text := diag.MessageText(); text != "" {
			return nil, fmt.Errorf("minify: %s at offset %d", text, diag.Pos())
		}
		return nil, fmt.Errorf("minify: syntax error at offset %d", diag.Pos())
	}
	if jsx := findJSX(file.AsNode()); jsx != nil {
		return nil, fmt.Errorf("minify: JSX output is not supported, transform it first")
	}
	return file, nil
}

func findJSX(n *ast.Node) *ast.Node {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment,
		ast.KindJsxOpeningElement, ast.KindJsxClosingElement, ast.KindJsxOpeningFragment,
		ast.KindJsxClosingFragment, ast.KindJsxAttribute, ast.KindJsxAttributes,
		ast.KindJsxSpreadAttribute, ast.KindJsxExpression, ast.KindJsxNamespacedName,
		ast.KindJsxText:
		return n
	}
	var found *ast.Node
	n.ForEachChild(func(child *ast.Node) bool {
		found = findJSX(child)
		return found != nil
	})
	return found
}

// walk visits n and every descendant in source order.
func walk(n *ast.Node, fn func(*ast.Node)) {
	if n == nil {
		return
	}
	fn(n)
	n.ForEachChild(func(child *ast.Node) bool {
		walk(child, fn)
		return false
	})
}

// nameText returns the identifier text of a name node, or "" for patterns and computed names.
func nameText(n *ast.Node) string {
	if n == nil || n.Kind != ast.KindIdentifier {
		return ""
	}
	return n.Text()
}
