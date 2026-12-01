package link

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/startracex/properpack/pkg/compileropts"
	"github.com/startracex/properpack/pkg/filepath"
	"github.com/startracex/properpack/pkg/jsedit"
	"github.com/startracex/properpack/pkg/modpath"
	"github.com/startracex/properpack/pkg/sourcemap"
	"github.com/startracex/properpack/pkg/treeshake"
	"github.com/startracex/tsgo/pkg/ast"
)

type esModule struct {
	cjsSkip       map[*ast.Node]bool
	ctx           *linkContext
	exports       map[string]*esExp
	extFinal      map[extKey]string
	file          *ast.SourceFile
	imports       map[string]*esImport // local name -> import
	liveExp       map[string]bool
	liveLoc       map[string]bool
	locals        map[string]*esLocal
	resolved      map[string]expTarget // export name -> target, filled on first successful resolution
	scanned       map[string]bool
	scanning      map[string]bool
	cjsMode       cjsMode
	id            string
	jsMap         *sourcemap.Map
	linkedMap     *sourcemap.Map
	path          string // os path for resolve importer
	src           string
	cjsNamedOrder []string
	depOrder      []string          // module ids in declaration order, for evaluation order
	extStars      []string          // external specifiers re-exported with export *
	requireLocals map[string]string // required module id -> namespace object local
	needed        []string
	sideImps      []string
	stars         []string // module ids re-exported with export *
	cjsWrapAll    bool
	effectsFree   bool
	inst          bool
}

type extKey struct{ spec, name string }

// cycleKey names one export a walk has already entered.
// A module pointer and a name compare without building the id-prefixed string a key used to hash,
// and module ids are long paths, so this is the cheapest way to break an export cycle.
type cycleKey struct {
	mod  *esModule
	name string
}

// newCycleSet starts an export walk with an empty cycle stack.
func newCycleSet() map[cycleKey]bool { return map[cycleKey]bool{} }

type esLocal struct {
	cjsInit *ast.Node
	// Property-level tree shaking: when escapes is false, only props keys are live on an object-literal initializer.
	props           map[string]bool
	stmt            *ast.Node
	cjsFromExports  string // const x = __cjsExports.x
	cjsExportName   string // exports property name when the local key differs
	final           string
	name            string
	nsObject        string // module id whose namespace object this local materializes
	idents          []*ast.Node
	cjsFactory      bool // var require_x = __commonJS(...)
	cjsFromFactory  bool // const __cjsExports = require_x()
	cjsObjectBundle bool // const __cjsExports = { a, b }
	defExpr         bool // synthetic const for `export default <expr>`
	anonDecl        bool // anonymous `export default function(){}` / `class{}` needing a name
	escapes         bool
}

type esImport struct {
	props      map[string]bool
	final      string
	imported   string // export name, "*" for namespace
	local      string
	module     string // empty if external
	spec       string
	escapes    bool
	external   bool
	namespace  bool
	sideEffect bool // bare `import "spec"` with no bindings
	used       bool
}

type esExp struct {
	name     string
	local    string
	from     string
	fromName string
	starNS   bool // export * as ns
}

type namer struct {
	used  map[string]int      // base -> allocation attempts
	taken map[string]struct{} // final names already issued
}

func (n *namer) take(preferred string) string {
	base := preferred
	if !jsedit.IsIdentifierName(base) {
		base = "binding"
	}
	for {
		n.used[base]++
		name := base
		if n.used[base] > 1 {
			name = fmt.Sprintf("%s$%d", base, n.used[base])
		}
		if _, ok := n.taken[name]; ok {
			// e.g. preferred "foo$2" already took that exact name
			continue
		}
		n.taken[name] = struct{}{}
		return name
	}
}

func parseLinkedModule(ctx *linkContext, id, src, path string) (*esModule, error) {
	file := ctx.parse(id, src)
	if err := compileropts.ErrorFromDiagnostics(id, src, file.Diagnostics()); err != nil {
		return nil, err
	}
	impPath := path
	if impPath == "" {
		impPath = filepath.FromSlash(id)
	}
	m := &esModule{
		id:            id,
		src:           src,
		file:          file,
		locals:        map[string]*esLocal{},
		imports:       map[string]*esImport{},
		exports:       map[string]*esExp{},
		liveExp:       map[string]bool{},
		liveLoc:       map[string]bool{},
		scanning:      map[string]bool{},
		scanned:       map[string]bool{},
		requireLocals: map[string]string{},
		ctx:           ctx,
		path:          impPath,
	}
	if file.Statements != nil {
		for _, stmt := range file.Statements.Nodes {
			if err := m.declareStmt(stmt); err != nil {
				return nil, err
			}
		}
	}
	m.attachCJSExports()
	return m, nil
}

func (m *esModule) declareStmt(stmt *ast.Node) error {
	switch stmt.Kind {
	case ast.KindImportDeclaration, ast.KindJSImportDeclaration:
		return m.declareImport(stmt)
	case ast.KindExportDeclaration:
		return m.declareExport(stmt)
	case ast.KindExportAssignment:
		exp := stmt.AsExportAssignment()
		if exp.Expression != nil && exp.Expression.Kind == ast.KindIdentifier && !exp.IsExportEquals {
			m.exports["default"] = &esExp{name: "default", local: exp.Expression.Text()}
			m.noteExportedLocal(exp.Expression.Text())
			return nil
		}
		local := &esLocal{name: "default", stmt: stmt, defExpr: true}
		m.locals["default"] = local
		m.exports["default"] = &esExp{name: "default", local: "default"}
		return nil
	case ast.KindFunctionDeclaration:
		if name := stmt.AsFunctionDeclaration().Name(); name != nil {
			m.addLocal(name.Text(), stmt, name)
			if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
				exported := name.Text()
				if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsDefault) {
					exported = "default"
				}
				m.exports[exported] = &esExp{name: exported, local: name.Text()}
			}
		} else {
			m.declareAnonymousDefault(stmt)
		}
	case ast.KindClassDeclaration:
		if name := stmt.AsClassDeclaration().Name(); name != nil {
			m.addLocal(name.Text(), stmt, name)
			if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
				exported := name.Text()
				if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsDefault) {
					exported = "default"
				}
				m.exports[exported] = &esExp{name: exported, local: name.Text()}
			}
		} else {
			m.declareAnonymousDefault(stmt)
		}
	case ast.KindVariableStatement:
		m.declareVars(stmt)
	}
	return nil
}

// declareAnonymousDefault records `export default function(){}` / `export default class{}`.
// The declaration has no name to bind, so the linker names it after the default export.
func (m *esModule) declareAnonymousDefault(stmt *ast.Node) {
	if !ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) ||
		!ast.HasSyntacticModifier(stmt, ast.ModifierFlagsDefault) {
		return
	}
	if m.locals["default"] != nil {
		return
	}
	m.locals["default"] = &esLocal{name: "default", stmt: stmt, defExpr: true, anonDecl: true}
	m.exports["default"] = &esExp{name: "default", local: "default"}
}

func (m *esModule) addLocal(name string, stmt, ident *ast.Node) {
	loc := m.locals[name]
	if loc == nil {
		loc = &esLocal{name: name, stmt: stmt}
		m.locals[name] = loc
	}
	if ident != nil {
		loc.idents = append(loc.idents, ident)
	}
	if loc.stmt == nil {
		loc.stmt = stmt
	}
}

func (m *esModule) declareVars(stmt *ast.Node) {
	listNode := stmt.AsVariableStatement().DeclarationList
	if listNode == nil {
		return
	}
	list := listNode.AsVariableDeclarationList()
	if list.Declarations == nil {
		return
	}
	exported := ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport)
	for _, declNode := range list.Declarations.Nodes {
		decl := declNode.AsVariableDeclaration()
		eachBindingIdent(decl.Name(), func(id *ast.Node) {
			m.addLocal(id.Text(), stmt, id)
			if exported {
				m.exports[id.Text()] = &esExp{name: id.Text(), local: id.Text()}
			}
		})
	}
}

func (m *esModule) declareImport(stmt *ast.Node) error {
	decl := stmt.AsImportDeclaration()
	spec := specifierText(decl.ModuleSpecifier)
	resolved, external, err := m.ctx.resolve(m.osPath(), spec)
	if err != nil {
		return err
	}
	chunkExt := ""
	if !external && resolved != "" && m.ctx.opts.Chunks != nil {
		if cp := m.ctx.chunkRel(modpath.ModuleID(resolved)); cp != "" && cp != m.ctx.opts.LinkingChunk {
			external = true
			chunkExt = m.ctx.chunkSpec(cp)
		}
	}
	if !external && chunkExt == "" && resolved != "" {
		// Declaration order decides evaluation order.
		m.depOrder = append(m.depOrder, modpath.ModuleID(resolved))
	}
	if decl.ImportClause == nil {
		if external {
			// A bare import still runs for its side effects.
			// When the target sits in another chunk the page has to load that chunk,
			// not the package name the source wrote.
			useSpec := spec
			if chunkExt != "" {
				useSpec = chunkExt
			}
			key := m.uniqueImportKey("sideEffect")
			m.imports[key] = &esImport{
				local: key, spec: useSpec, external: true, sideEffect: true, used: true,
				props: map[string]bool{},
			}
			return nil
		}
		id := modpath.ModuleID(resolved)
		m.addSideImp(id)
		return nil
	}
	clause := decl.ImportClause.AsImportClause()
	if clause.PhaseModifier == ast.KindTypeKeyword {
		return nil
	}
	if !external && chunkExt == "" && resolved != "" {
		// A named import still runs the module it names, so its side effects stay in the bundle
		// even when no binding is used; that is what makes dropping the statement safe.
		// A package that declares no side effects is skipped when the module is instantiated.
		m.addSideImp(modpath.ModuleID(resolved))
	}
	add := func(local, imported string, namespace bool) {
		useSpec := spec
		if chunkExt != "" {
			useSpec = chunkExt
		}
		m.imports[local] = &esImport{
			local:     local,
			spec:      useSpec,
			module:    modpath.ModuleID(resolved),
			external:  external,
			imported:  imported,
			namespace: namespace,
			props:     map[string]bool{},
		}
		if external {
			m.imports[local].module = ""
		}
	}
	if clause.Name() != nil {
		add(clause.Name().Text(), "default", false)
	}
	if clause.NamedBindings == nil {
		return nil
	}
	switch clause.NamedBindings.Kind {
	case ast.KindNamespaceImport:
		add(clause.NamedBindings.AsNamespaceImport().Name().Text(), "*", true)
	case ast.KindNamedImports:
		elements := clause.NamedBindings.AsNamedImports().Elements
		if elements == nil {
			return nil
		}
		for _, el := range elements.Nodes {
			spec := el.AsImportSpecifier()
			if spec.IsTypeOnly || spec.Name() == nil {
				continue
			}
			local := spec.Name().Text()
			imported := local
			if spec.PropertyName != nil {
				imported = spec.PropertyName.Text()
			}
			add(local, imported, false)
		}
	}
	return nil
}

func (m *esModule) declareExport(stmt *ast.Node) error {
	decl := stmt.AsExportDeclaration()
	if decl.IsTypeOnly {
		return nil
	}
	if decl.ModuleSpecifier == nil && decl.ExportClause != nil && decl.ExportClause.Kind == ast.KindNamedExports {
		elements := decl.ExportClause.AsNamedExports().Elements
		if elements == nil {
			return nil
		}
		for _, el := range elements.Nodes {
			spec := el.AsExportSpecifier()
			if spec.IsTypeOnly || spec.Name() == nil {
				continue
			}
			exported := spec.Name().Text()
			local := exported
			if spec.PropertyName != nil {
				local = spec.PropertyName.Text()
			}
			m.exports[exported] = &esExp{name: exported, local: local}
			// An exported import must stay imported even when nothing else reads it.
			m.noteExportedLocal(local)
		}
		return nil
	}
	if decl.ModuleSpecifier == nil {
		return nil
	}
	spec := specifierText(decl.ModuleSpecifier)
	resolved, external, err := m.ctx.resolve(m.osPath(), spec)
	if err != nil {
		return err
	}
	// A re-export from a module that lives in another chunk is an external re-export of that chunk.
	useSpec := spec
	if !external && resolved != "" && m.ctx.opts.Chunks != nil {
		if cp := m.ctx.chunkRel(modpath.ModuleID(resolved)); cp != "" && cp != m.ctx.opts.LinkingChunk {
			external = true
			useSpec = m.ctx.chunkSpec(cp)
		}
	}
	from := ""
	if !external {
		from = modpath.ModuleID(resolved)
		// A re-export still evaluates the module it names,
		// so its side effects stay in the bundle even when no export of it is used.
		m.addSideImp(from)
	}
	if decl.ExportClause == nil {
		if external {
			if m.ctx.cjsFormat() {
				return fmt.Errorf("cannot re-export * from external module %s in CommonJS output", strconv.Quote(useSpec))
			}
			if !slices.Contains(m.extStars, useSpec) {
				m.extStars = append(m.extStars, useSpec)
			}
			return nil
		}
		m.stars = append(m.stars, from)
		m.depOrder = append(m.depOrder, from)
		return nil
	}
	switch decl.ExportClause.Kind {
	case ast.KindNamespaceExport:
		name := decl.ExportClause.AsNamespaceExport().Name().Text()
		if external {
			// Bind the external namespace to a unique local and export that binding.
			key := m.uniqueImportKey(name)
			m.imports[key] = &esImport{
				local: key, spec: useSpec, external: true, imported: "*", namespace: true,
				escapes: true, used: true, props: map[string]bool{},
			}
			m.exports[name] = &esExp{name: name, local: key}
			return nil
		}
		// Materialize the internal namespace object as a local, exported under this name.
		key := m.uniqueLocalKey(name)
		m.locals[key] = &esLocal{name: key, nsObject: from}
		m.exports[name] = &esExp{name: name, local: key}
		m.depOrder = append(m.depOrder, from)
	case ast.KindNamedExports:
		elements := decl.ExportClause.AsNamedExports().Elements
		if elements == nil {
			return nil
		}
		for _, el := range elements.Nodes {
			specNode := el.AsExportSpecifier()
			if specNode.IsTypeOnly || specNode.Name() == nil {
				continue
			}
			exported := specNode.Name().Text()
			orig := exported
			if specNode.PropertyName != nil {
				orig = specNode.PropertyName.Text()
			}
			if external {
				// Keep the binding imported, then re-export it from this module.
				key := m.uniqueImportKey(exported)
				m.imports[key] = &esImport{
					local: key, spec: useSpec, external: true, imported: orig, used: true,
					props: map[string]bool{},
				}
				m.exports[exported] = &esExp{name: exported, local: key}
				continue
			}
			m.exports[exported] = &esExp{name: exported, from: from, fromName: orig}
		}
		if !external {
			m.depOrder = append(m.depOrder, from)
		}
	}
	return nil
}

// noteExportedLocal makes an import backing an exported local binding live,
// including the namespace object an `import * as ns` needs when the export is the only reader.
func (m *esModule) noteExportedLocal(name string) {
	imp := m.imports[name]
	if imp == nil {
		return
	}
	imp.used = true
	if imp.namespace {
		imp.escapes = true
	}
}

// uniqueImportKey returns a unique local key for a synthesized import binding.
func (m *esModule) uniqueImportKey(base string) string {
	key := base
	if !jsedit.IsIdentifierName(key) {
		key = "ext"
	}
	for m.locals[key] != nil || m.imports[key] != nil {
		key += "$"
	}
	return key
}

func (m *esModule) osPath() string {
	if m.path != "" {
		return m.path
	}
	return filepath.FromSlash(m.id)
}

type expTarget struct {
	mod     *esModule
	local   string
	extSpec string
	extName string
	extNS   bool
}

func markLive(mods map[string]*esModule, entry *esModule) error {
	// instantiate walks side-effect imports (import "./x.js") so their impure statements stay live.
	if err := entry.instantiate(mods); err != nil {
		return err
	}
	names, err := entry.publicNames(mods, newCycleSet())
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := markExport(mods, entry, name, newCycleSet()); err != nil {
			return err
		}
	}
	return nil
}

func (m *esModule) publicNames(mods map[string]*esModule, stack map[cycleKey]bool) ([]string, error) {
	key := cycleKey{mod: m}
	if stack[key] {
		return nil, nil
	}
	stack[key] = true
	defer delete(stack, key)
	seen := map[string]struct{}{}
	var names []string
	add := func(name string) {
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for name := range m.exports {
		add(name)
	}
	for _, star := range m.stars {
		dep := mods[star]
		if dep == nil {
			continue
		}
		nested, err := dep.publicNames(mods, stack)
		if err != nil {
			return nil, err
		}
		for _, name := range nested {
			if name == "default" {
				continue
			}
			if _, explicit := m.exports[name]; explicit {
				continue
			}
			add(name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func markExport(mods map[string]*esModule, m *esModule, name string, stack map[cycleKey]bool) error {
	return markExportProps(mods, m, name, nil, true, stack)
}

func markExportProps(mods map[string]*esModule, m *esModule, name string, props map[string]bool, escapes bool, stack map[cycleKey]bool) error {
	key := cycleKey{mod: m, name: name}
	if stack[key] {
		// Still merge newly discovered property uses onto the local.
		target, ok, err := m.resolveExport(mods, name, newCycleSet())
		if err != nil || !ok || target.mod == nil || target.local == "" {
			return err
		}
		return markLocalProps(mods, target.mod, target.local, props, escapes)
	}
	stack[key] = true
	target, ok, err := m.resolveExport(mods, name, newCycleSet())
	if err != nil || !ok {
		return err
	}
	m.liveExp[name] = true
	if err := m.instantiate(mods); err != nil {
		return err
	}
	if target.mod != nil && target.local != "" {
		m.need(target.mod.id)
		return markLocalProps(mods, target.mod, target.local, props, escapes)
	}
	return nil
}

func (m *esModule) need(id string) {
	if id == "" || id == m.id {
		return
	}
	if slices.Contains(m.needed, id) {
		return
	}
	m.needed = append(m.needed, id)
}

// addSideImp records a module whose side effects this one keeps when it runs.
func (m *esModule) addSideImp(id string) {
	if id == "" || id == m.id {
		return
	}
	if slices.Contains(m.sideImps, id) {
		return
	}
	m.sideImps = append(m.sideImps, id)
}

func markLocal(mods map[string]*esModule, m *esModule, name string) error {
	return markLocalProps(mods, m, name, nil, true)
}

func markLocalProps(mods map[string]*esModule, m *esModule, name string, props map[string]bool, escapes bool) error {
	// A namespace import's local stands for the module namespace object:
	// everything exported by the dependency must stay live, and the object itself must be rendered.
	if imp, ok := m.imports[name]; ok && imp.namespace && m.locals[name] == nil {
		imp.escapes = true
		return m.markImport(mods, imp, "*")
	}
	loc := m.locals[name]
	grown := false
	if loc != nil {
		if loc.props == nil {
			loc.props = map[string]bool{}
		}
		if escapes && !loc.escapes {
			loc.escapes = true
			grown = true
		}
		for p := range props {
			if !loc.props[p] {
				loc.props[p] = true
				grown = true
			}
		}
	}
	already := m.liveLoc[name]
	if already && (escapes || len(props) == 0) {
		// Fully escaping use; ensure we scanned the whole initializer once.
		if loc != nil && loc.escapes && loc.stmt != nil && !loc.defExpr {
			return nil
		}
	}
	if !already {
		m.liveLoc[name] = true
		if err := m.instantiate(mods); err != nil {
			return err
		}
	}
	if loc == nil {
		return nil
	}
	if m.scanning[name] || (m.scanned[name] && !grown) {
		return nil
	}
	m.scanning[name] = true
	m.scanned[name] = true
	defer delete(m.scanning, name)
	switch {
	case loc.nsObject != "":
		dep := mods[loc.nsObject]
		if dep == nil {
			return nil
		}
		m.need(dep.id)
		names, err := dep.publicNames(mods, newCycleSet())
		if err != nil {
			return err
		}
		for _, n := range names {
			if !loc.escapes && len(loc.props) > 0 && !loc.props[n] {
				continue
			}
			if err := markExport(mods, dep, n, newCycleSet()); err != nil {
				return err
			}
		}
		return nil
	case loc.cjsFromExports != "":
		return markLocal(mods, m, cjsExportsLocal)
	case loc.cjsFromFactory:
		return markLocal(mods, m, cjsRequireLocal)
	case loc.cjsObjectBundle:
		if !loc.escapes && len(loc.props) > 0 {
			for n := range loc.props {
				if err := markLocal(mods, m, n); err != nil {
					return err
				}
			}
			return nil
		}
		for _, n := range m.cjsNamedOrder {
			if err := markLocal(mods, m, n); err != nil {
				return err
			}
		}
		return nil
	case loc.cjsFactory:
		return nil
	case loc.cjsInit != nil:
		return m.scanNode(mods, loc.cjsInit)
	case loc.stmt != nil:
		if !loc.escapes && len(loc.props) > 0 {
			return m.scanObjectProps(mods, loc)
		}
		return m.scanNode(mods, loc.stmt)
	default:
		return nil
	}
}

func (m *esModule) instantiate(mods map[string]*esModule) error {
	if m.inst {
		return nil
	}
	m.inst = true
	for _, id := range m.sideImps {
		dep := mods[id]
		if dep == nil || dep.effectsFree {
			continue
		}
		if err := dep.instantiate(mods); err != nil {
			return err
		}
	}
	return m.scanSideEffects(mods)
}

func (m *esModule) scanSideEffects(mods map[string]*esModule) error {
	if m.file == nil || m.file.Statements == nil {
		return nil
	}
	for _, stmt := range m.file.Statements.Nodes {
		if m.cjsSkip[stmt] {
			continue
		}
		if isSkippableStmt(m.src, stmt) || treeshake.IsPureDecl(m.src, stmt) {
			continue
		}
		if err := m.scanNode(mods, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (m *esModule) scanNode(mods map[string]*esModule, root *ast.Node) error {
	var scanErr error
	m.walkRefs(root, nil, m.moduleScope(), func(r ref) {
		if scanErr != nil {
			return
		}
		scanErr = m.applyRef(mods, r)
	})
	return scanErr
}

func (m *esModule) applyRef(mods map[string]*esModule, r ref) error {
	switch r.kind {
	case refName:
		if imp, ok := m.imports[r.name]; ok {
			imp.escapes = true
			return m.markImport(mods, imp, "")
		}
		if _, ok := m.locals[r.name]; ok {
			return markLocal(mods, m, r.name)
		}
	case refLocalProp:
		return markLocalProps(mods, m, r.name, map[string]bool{r.prop: true}, false)
	case refImportProp:
		imp := m.imports[r.name]
		if imp == nil {
			return nil
		}
		if imp.props == nil {
			imp.props = map[string]bool{}
		}
		imp.props[r.prop] = true
		return m.markImport(mods, imp, "")
	case refNSProp:
		imp := m.imports[r.name]
		if imp == nil {
			return nil
		}
		imp.props[r.prop] = true
		return m.markImport(mods, imp, r.prop)
	case refNSValue:
		imp := m.imports[r.name]
		if imp == nil {
			return nil
		}
		imp.escapes = true
		return m.markImport(mods, imp, "*")
	case refRequire:
		return m.markRequire(mods, r.module)
	case refDynamic:
		if r.external {
			return nil
		}
		if m.ctx != nil {
			if _, ok := m.ctx.splitDynamicImport(r.module); ok {
				return nil
			}
		}
		m.need(r.module)
		m.depOrder = append(m.depOrder, r.module)
		dep := mods[r.module]
		if dep == nil {
			return nil
		}
		names, err := dep.publicNames(mods, newCycleSet())
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := markExport(mods, dep, name, newCycleSet()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *esModule) resolveExport(mods map[string]*esModule, name string, stack map[cycleKey]bool) (expTarget, bool, error) {
	// A name resolves to one binding for the whole link, so a repeat answer costs no walk.
	// Only successes are kept: a name a cycle cut short may still resolve through another path.
	if target, ok := m.resolved[name]; ok {
		return target, true, nil
	}
	target, ok, err := m.resolveExportUncached(mods, name, stack)
	if ok && err == nil {
		if m.resolved == nil {
			m.resolved = make(map[string]expTarget, len(m.exports))
		}
		m.resolved[name] = target
	}
	return target, ok, err
}

// resolveExportUncached walks the export tables of one module, following re-exports and star exports.
func (m *esModule) resolveExportUncached(mods map[string]*esModule, name string, stack map[cycleKey]bool) (expTarget, bool, error) {
	key := cycleKey{mod: m, name: name}
	if stack[key] {
		return expTarget{}, false, nil
	}
	stack[key] = true
	if exp, ok := m.exports[name]; ok {
		if exp.local != "" {
			if imp, isImp := m.imports[exp.local]; isImp && exp.from == "" {
				if imp.external {
					return expTarget{extSpec: imp.spec, extName: imp.imported, extNS: imp.namespace}, true, nil
				}
				if imp.namespace {
					// The namespace object local stands in for the dependency's namespace.
					return expTarget{mod: m, local: exp.local}, true, nil
				}
				dep := mods[imp.module]
				if dep == nil {
					return expTarget{}, false, fmt.Errorf("missing module for %s", imp.spec)
				}
				return dep.resolveExport(mods, imp.imported, stack)
			}
			return expTarget{mod: m, local: exp.local}, true, nil
		}
		if mods[exp.from] == nil && exp.fromName != "" {
			spec := exp.from
			if exp.starNS {
				return expTarget{extSpec: spec, extName: "*", extNS: true}, true, nil
			}
			return expTarget{extSpec: spec, extName: exp.fromName}, true, nil
		}
		dep := mods[exp.from]
		if dep == nil {
			return expTarget{}, false, fmt.Errorf("cannot resolve export %s", name)
		}
		if exp.fromName == "*" {
			return expTarget{}, false, fmt.Errorf("namespace re-export %s is not a value export", name)
		}
		return dep.resolveExport(mods, exp.fromName, stack)
	}
	if name != "default" && m.cjsAllowsProp(name) {
		m.ensureCJSProp(name)
		if exp, ok := m.exports[name]; ok && exp.local != "" {
			return expTarget{mod: m, local: exp.local}, true, nil
		}
	}
	if name == "default" {
		return expTarget{}, false, nil
	}
	for _, star := range m.stars {
		dep := mods[star]
		if dep == nil {
			continue
		}
		// A star export usually brings a binding of its own module, and resolving that here
		// avoids a recursive call, its cycle key, and the name it would have to join.
		if exp, ok := dep.exports[name]; ok && exp.local != "" && exp.from == "" {
			if _, alias := dep.imports[exp.local]; !alias {
				return expTarget{mod: dep, local: exp.local}, true, nil
			}
		}
		target, ok, err := dep.resolveExport(mods, name, stack)
		if err != nil || ok {
			return target, ok, err
		}
	}
	return expTarget{}, false, nil
}

type refKind int

const (
	refName refKind = iota
	refLocalProp
	refImportProp
	refNSProp
	refNSValue
	refDynamic
	refRequire
)

type ref struct {
	kind      refKind
	name      string
	prop      string
	module    string
	external  bool
	node      *ast.Node
	shorthand bool
}

type scope struct {
	names  map[string]bool
	parent *scope
	module bool
}

func (s *scope) define(name string) {
	if name != "" {
		s.names[name] = true
	}
}

func (s *scope) shadows(name string) bool {
	for s != nil && !s.module {
		if s.names[name] {
			return true
		}
		s = s.parent
	}
	return false
}

func (m *esModule) moduleScope() *scope {
	sc := &scope{names: map[string]bool{}, module: true}
	for name := range m.locals {
		sc.define(name)
	}
	return sc
}

func (m *esModule) walkRefs(n, parent *ast.Node, sc *scope, fn func(ref)) {
	if n == nil || sc == nil {
		return
	}
	switch n.Kind {
	case ast.KindImportDeclaration, ast.KindJSImportDeclaration, ast.KindExportDeclaration:
		return
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
		ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
		m.walkFunction(n, sc, fn)
		return
	case ast.KindBlock:
		m.walkBlock(n, sc, fn)
		return
	case ast.KindCatchClause:
		clause := n.AsCatchClause()
		inner := &scope{names: map[string]bool{}, parent: sc}
		if clause.VariableDeclaration != nil {
			eachBindingIdent(clause.VariableDeclaration.AsVariableDeclaration().Name(), func(id *ast.Node) {
				inner.define(id.Text())
			})
		}
		if clause.Block != nil {
			m.walkBlock(clause.Block, inner, fn)
		}
		return
	case ast.KindForStatement:
		stmt := n.AsForStatement()
		inner := &scope{names: map[string]bool{}, parent: sc}
		defineLexical(stmt.Initializer, inner)
		m.walk(stmt.Initializer, n, inner, fn)
		m.walk(stmt.Condition, n, inner, fn)
		m.walk(stmt.Incrementor, n, inner, fn)
		m.walk(stmt.Statement, n, inner, fn)
		return
	case ast.KindForInStatement, ast.KindForOfStatement:
		stmt := n.AsForInOrOfStatement()
		inner := &scope{names: map[string]bool{}, parent: sc}
		defineLexical(stmt.Initializer, inner)
		m.walk(stmt.Initializer, n, inner, fn)
		m.walk(stmt.Expression, n, inner, fn)
		m.walk(stmt.Statement, n, inner, fn)
		return
	case ast.KindIdentifier:
		m.noteIdent(n, parent, sc, fn)
		return
	case ast.KindPropertyAccessExpression:
		m.walkAccess(n, sc, fn)
		return
	case ast.KindElementAccessExpression:
		m.walkElement(n, sc, fn)
		return
	case ast.KindCallExpression:
		call := n.AsCallExpression()
		if call.Expression != nil && call.Expression.Kind == ast.KindImportKeyword {
			m.noteDynamic(n, fn)
			return
		}
		if id, ok := m.requireTarget(n, sc); ok {
			fn(ref{kind: refRequire, name: "require", module: id, node: n})
			return
		}
	case ast.KindBindingElement:
		el := n.AsBindingElement()
		if el.Initializer != nil {
			m.walk(el.Initializer, n, sc, fn)
		}
		return
	}
	n.ForEachChild(func(child *ast.Node) bool {
		m.walkRefs(child, n, sc, fn)
		return false
	})
}

func (m *esModule) walk(n, parent *ast.Node, sc *scope, fn func(ref)) {
	m.walkRefs(n, parent, sc, fn)
}

func (m *esModule) walkFunction(n *ast.Node, sc *scope, fn func(ref)) {
	fnScope := &scope{names: map[string]bool{}, parent: sc}
	for _, p := range n.Parameters() {
		eachBindingIdent(p.AsParameterDeclaration().Name(), func(id *ast.Node) { fnScope.define(id.Text()) })
	}
	for _, p := range n.Parameters() {
		// A default value is evaluated in the parameter scope and can read a module binding, so it keeps that binding alive.
		if init := p.AsParameterDeclaration().Initializer; init != nil {
			m.walk(init, p, fnScope, fn)
		}
	}
	if n.Kind == ast.KindFunctionExpression {
		if name := n.AsFunctionExpression().Name(); name != nil {
			fnScope.define(name.Text())
		}
	}
	if body := n.Body(); body != nil {
		collectVars(body, fnScope)
		if body.Kind == ast.KindBlock {
			m.walkBlock(body, fnScope, fn)
			return
		}
		m.walk(body, n, fnScope, fn)
	}
}

func (m *esModule) walkBlock(n *ast.Node, sc *scope, fn func(ref)) {
	block := n.AsBlock()
	inner := &scope{names: map[string]bool{}, parent: sc}
	if block.Statements != nil {
		for _, stmt := range block.Statements.Nodes {
			defineLexical(stmt, inner)
			if stmt.Kind == ast.KindFunctionDeclaration {
				if name := stmt.AsFunctionDeclaration().Name(); name != nil {
					inner.define(name.Text())
				}
			}
			if stmt.Kind == ast.KindClassDeclaration {
				if name := stmt.AsClassDeclaration().Name(); name != nil {
					inner.define(name.Text())
				}
			}
		}
		for _, stmt := range block.Statements.Nodes {
			m.walk(stmt, n, inner, fn)
		}
	}
}

func (m *esModule) walkAccess(n *ast.Node, sc *scope, fn func(ref)) {
	access := n.AsPropertyAccessExpression()
	if access.Expression != nil && access.Expression.Kind == ast.KindIdentifier && access.Name() != nil {
		obj := access.Expression.Text()
		prop := access.Name().Text()
		if !sc.shadows(obj) {
			if imp, ok := m.imports[obj]; ok {
				if imp.namespace {
					fn(ref{kind: refNSProp, name: obj, prop: prop, node: n})
					return
				}
				fn(ref{kind: refImportProp, name: obj, prop: prop, node: n})
				return
			}
			if _, ok := m.locals[obj]; ok {
				fn(ref{kind: refLocalProp, name: obj, prop: prop, node: n})
				return
			}
		}
	}
	m.walk(access.Expression, n, sc, fn)
}

func (m *esModule) walkElement(n *ast.Node, sc *scope, fn func(ref)) {
	el := n.AsElementAccessExpression()
	if el.Expression != nil && el.Expression.Kind == ast.KindIdentifier && el.ArgumentExpression != nil &&
		el.ArgumentExpression.Kind == ast.KindStringLiteral {
		obj := el.Expression.Text()
		prop := el.ArgumentExpression.Text()
		if !sc.shadows(obj) {
			if imp, ok := m.imports[obj]; ok {
				if imp.namespace {
					fn(ref{kind: refNSProp, name: obj, prop: prop, node: n})
					return
				}
				fn(ref{kind: refImportProp, name: obj, prop: prop, node: n})
				return
			}
			if _, ok := m.locals[obj]; ok {
				fn(ref{kind: refLocalProp, name: obj, prop: prop, node: n})
				return
			}
		}
	}
	m.walk(el.Expression, n, sc, fn)
	m.walk(el.ArgumentExpression, n, sc, fn)
}

func (m *esModule) noteDynamic(n *ast.Node, fn func(ref)) {
	args := n.Arguments()
	if len(args) < 1 || specifierText(args[0]) == "" {
		call := n.AsCallExpression()
		m.walk(call.Expression, n, m.moduleScope(), fn)
		for _, arg := range args {
			m.walk(arg, n, m.moduleScope(), fn)
		}
		return
	}
	spec := specifierText(args[0])
	resolved, external, err := m.ctx.resolve(m.osPath(), spec)
	if err != nil || external {
		fn(ref{kind: refDynamic, name: spec, external: true, node: n})
		return
	}
	fn(ref{kind: refDynamic, name: spec, module: modpath.ModuleID(resolved), node: n})
}

// requireTarget resolves require("...") when the target is part of this bundle.
func (m *esModule) requireTarget(n *ast.Node, sc *scope) (string, bool) {
	call := n.AsCallExpression()
	if call.Expression == nil || call.Expression.Kind != ast.KindIdentifier || call.Expression.Text() != "require" {
		return "", false
	}
	// A module local or an inner scope can shadow the CommonJS require function.
	if sc == nil || sc.shadows("require") || m.locals["require"] != nil || m.imports["require"] != nil {
		return "", false
	}
	args := n.Arguments()
	if len(args) != 1 {
		return "", false
	}
	spec := specifierText(args[0])
	if spec == "" {
		return "", false
	}
	resolved, external, err := m.ctx.resolve(m.osPath(), spec)
	if err != nil || external || resolved == "" {
		return "", false
	}
	id := modpath.ModuleID(resolved)
	if rel := m.ctx.chunkRel(id); rel != "" && rel != m.ctx.opts.LinkingChunk {
		// require() is synchronous, so a target in another chunk cannot be loaded.
		return "", false
	}
	return id, true
}

// markRequire keeps a required module's exports live and records the binding that replaces the call.
func (m *esModule) markRequire(mods map[string]*esModule, id string) error {
	dep := mods[id]
	if dep == nil {
		return nil
	}
	m.need(id)
	m.depOrder = append(m.depOrder, id)
	if err := dep.instantiate(mods); err != nil {
		return err
	}
	if dep.cjsMode != cjsNone {
		// require() returns module.exports, which the CommonJS binding holds.
		return markExportProps(mods, dep, "default", nil, true, newCycleSet())
	}
	key, ok := m.requireLocals[id]
	if !ok {
		key = m.uniqueLocalKey("requireNS")
		m.locals[key] = &esLocal{name: key, nsObject: id}
		m.requireLocals[id] = key
		if err := markLocalProps(mods, m, key, nil, true); err != nil {
			return err
		}
	}
	return nil
}

// requireExpr is the value a bundled require("...") call is replaced with.
func (m *esModule) requireExpr(mods map[string]*esModule, id string) string {
	dep := mods[id]
	if dep == nil {
		return ""
	}
	if dep.cjsMode != cjsNone {
		target, ok, err := dep.resolveExport(mods, "default", newCycleSet())
		if err != nil || !ok {
			return ""
		}
		return bindingText(target, dep)
	}
	if key := m.requireLocals[id]; key != "" {
		return m.locals[key].final
	}
	return ""
}

// requireEdits rewrites bundled require() calls in a module body emitted verbatim.
func (m *esModule) requireEdits(mods map[string]*esModule) []sourcemap.Edit {
	if m.file == nil {
		return nil
	}
	var edits []sourcemap.Edit
	m.walkRefs(m.file.AsNode(), nil, m.moduleScope(), func(r ref) {
		if r.kind != refRequire || r.node == nil {
			return
		}
		if text := m.requireExpr(mods, r.module); text != "" {
			edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, r.node), End: r.node.End(), Text: text})
		}
	})
	return edits
}

func (m *esModule) noteIdent(n, parent *ast.Node, sc *scope, fn func(ref)) {
	if isDeclarationName(n, parent) || isPropertyName(n, parent) {
		return
	}
	name := n.Text()
	if sc.shadows(name) {
		return
	}
	if imp, ok := m.imports[name]; ok && imp.namespace {
		fn(ref{kind: refNSValue, name: name, node: n})
		return
	}
	shorthand := parent != nil && parent.Kind == ast.KindShorthandPropertyAssignment
	fn(ref{kind: refName, name: name, node: n, shorthand: shorthand})
}

func isDeclarationName(n, parent *ast.Node) bool {
	if parent == nil || n == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindFunctionDeclaration:
		name := parent.AsFunctionDeclaration().Name()
		return name == n
	case ast.KindFunctionExpression:
		name := parent.AsFunctionExpression().Name()
		return name == n
	case ast.KindClassDeclaration:
		name := parent.AsClassDeclaration().Name()
		return name == n
	case ast.KindClassExpression:
		name := parent.AsClassExpression().Name()
		return name == n
	case ast.KindVariableDeclaration:
		return parent.AsVariableDeclaration().Name() == n
	case ast.KindParameter:
		return parent.AsParameterDeclaration().Name() == n
	case ast.KindBindingElement:
		return parent.AsBindingElement().Name() == n
	default:
		return false
	}
}

func isPropertyName(n, parent *ast.Node) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression:
		return parent.AsPropertyAccessExpression().Name() == n
	case ast.KindPropertyAssignment:
		return parent.AsPropertyAssignment().Name() == n
	case ast.KindPropertyDeclaration:
		return parent.AsPropertyDeclaration().Name() == n
	case ast.KindMethodDeclaration:
		return parent.AsMethodDeclaration().Name() == n
	case ast.KindGetAccessor:
		return parent.AsGetAccessorDeclaration().Name() == n
	case ast.KindSetAccessor:
		return parent.AsSetAccessorDeclaration().Name() == n
	case ast.KindMetaProperty:
		// import.meta / new.target name tokens are not references.
		return parent.AsMetaProperty().Name() == n
	case ast.KindLabeledStatement:
		return parent.AsLabeledStatement().Label == n
	case ast.KindBreakStatement:
		return parent.AsBreakStatement().Label == n
	case ast.KindContinueStatement:
		return parent.AsContinueStatement().Label == n
	default:
		return false
	}
}

func defineLexical(n *ast.Node, sc *scope) {
	if n == nil {
		return
	}
	var listNode *ast.Node
	switch n.Kind {
	case ast.KindVariableStatement:
		listNode = n.AsVariableStatement().DeclarationList
	case ast.KindVariableDeclarationList:
		// A for, for-in, or for-of initializer binds in the loop scope.
		listNode = n
	default:
		return
	}
	if listNode == nil {
		return
	}
	list := listNode.AsVariableDeclarationList()
	if list.Flags&(ast.NodeFlagsLet|ast.NodeFlagsConst) == 0 || list.Declarations == nil {
		return
	}
	for _, declNode := range list.Declarations.Nodes {
		eachBindingIdent(declNode.AsVariableDeclaration().Name(), func(id *ast.Node) {
			sc.define(id.Text())
		})
	}
}

func collectVars(n *ast.Node, fnScope *scope) {
	if n == nil {
		return
	}
	switch n.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
		ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor,
		ast.KindClassDeclaration, ast.KindClassExpression:
		return
	case ast.KindVariableStatement:
		listNode := n.AsVariableStatement().DeclarationList
		if listNode == nil {
			return
		}
		list := listNode.AsVariableDeclarationList()
		if list.Declarations == nil {
			return
		}
		lexical := list.Flags&(ast.NodeFlagsLet|ast.NodeFlagsConst) != 0
		for _, declNode := range list.Declarations.Nodes {
			decl := declNode.AsVariableDeclaration()
			if !lexical {
				eachBindingIdent(decl.Name(), func(id *ast.Node) { fnScope.define(id.Text()) })
			}
			collectVars(decl.Initializer, fnScope)
		}
		return
	}
	n.ForEachChild(func(child *ast.Node) bool {
		collectVars(child, fnScope)
		return false
	})
}

func eachBindingIdent(n *ast.Node, fn func(*ast.Node)) {
	if n == nil {
		return
	}
	switch n.Kind {
	case ast.KindIdentifier:
		fn(n)
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		n.ForEachChild(func(child *ast.Node) bool {
			if child.Kind == ast.KindBindingElement {
				eachBindingIdent(child.AsBindingElement().Name(), fn)
			}
			return false
		})
	}
}

func isSkippableStmt(src string, stmt *ast.Node) bool {
	switch stmt.Kind {
	case ast.KindImportDeclaration, ast.KindJSImportDeclaration, ast.KindExportDeclaration:
		return true
	case ast.KindExportAssignment:
		exp := stmt.AsExportAssignment()
		return exp.Expression != nil && exp.Expression.Kind == ast.KindIdentifier
	case ast.KindExpressionStatement:
		expr := stmt.AsExpressionStatement().Expression
		if expr != nil && expr.Kind == ast.KindStringLiteral && expr.Text() == "use strict" {
			return true
		}
		// Pure expression statements (incl. /*#__PURE__*/ calls) have no live binding.
		return treeshake.IsPureExpr(src, expr)
	default:
		return false
	}
}

func assignNames(mods map[string]*esModule, order []string, names *namer) error {
	preferred := map[extKey]string{}
	for _, id := range order {
		m := mods[id]
		for _, imp := range m.imports {
			if !imp.external || !importLive(m, imp) || imp.sideEffect {
				continue
			}
			if imp.namespace && imp.escapes {
				key := extKey{imp.spec, "*"}
				if _, ok := preferred[key]; !ok {
					preferred[key] = imp.local
				}
				continue
			}
			if imp.namespace {
				for prop := range imp.props {
					key := extKey{imp.spec, prop}
					if _, ok := preferred[key]; !ok {
						preferred[key] = prop
					}
				}
				continue
			}
			key := extKey{imp.spec, imp.imported}
			if _, ok := preferred[key]; !ok {
				if imp.imported == "default" {
					preferred[key] = imp.local
				} else {
					preferred[key] = imp.imported
				}
			}
		}
	}
	extFinal := map[extKey]string{}
	keys := make([]extKey, 0, len(preferred))
	for key := range preferred {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b extKey) int {
		if a.spec != b.spec {
			return strings.Compare(a.spec, b.spec)
		}
		return strings.Compare(a.name, b.name)
	})
	for _, key := range keys {
		extFinal[key] = names.take(preferred[key])
	}
	for _, id := range order {
		m := mods[id]
		locals := make([]string, 0, len(m.locals))
		for name, loc := range m.locals {
			if m.liveLoc[name] || (loc.defExpr && m.liveExp["default"]) || loc.anonDecl || m.keptLocal(loc) {
				locals = append(locals, name)
			}
		}
		slices.Sort(locals)
		for _, name := range locals {
			loc := m.locals[name]
			pref := name
			switch {
			case loc.defExpr:
				pref = "_default"
			case loc.cjsFactory:
				pref = cjsFactoryPreferredName(m.id)
			case name == cjsExportsLocal:
				pref = cjsExportsLocal
			}
			loc.final = names.take(pref)
		}
		for _, imp := range m.imports {
			if !imp.external || imp.sideEffect {
				continue
			}
			if imp.namespace && imp.escapes {
				imp.final = extFinal[extKey{imp.spec, "*"}]
				continue
			}
			if !imp.namespace {
				imp.final = extFinal[extKey{imp.spec, imp.imported}]
			}
		}
		for _, imp := range m.imports {
			if imp.external || !imp.namespace || !imp.escapes {
				continue
			}
			imp.final = names.take(imp.local)
		}
	}
	for _, id := range order {
		m := mods[id]
		m.extFinal = extFinal
	}
	for _, id := range order {
		m := mods[id]
		for _, imp := range m.imports {
			if imp.external || imp.namespace || imp.final != "" {
				continue
			}
			dep := mods[imp.module]
			if dep == nil {
				continue
			}
			target, ok, err := dep.resolveExport(mods, imp.imported, newCycleSet())
			if err != nil || !ok || target.mod == nil {
				continue
			}
			if loc := target.mod.locals[target.local]; loc != nil {
				imp.final = loc.final
			}
		}
	}
	return nil
}

func importLive(m *esModule, imp *esImport) bool {
	if imp.sideEffect {
		return true
	}
	if imp.external && imp.namespace && (imp.escapes || len(imp.props) > 0) {
		return true
	}
	if imp.namespace {
		return false
	}
	// A named/default import is live when its local name was referenced from live code,
	// normally recorded by markImport on the dependency export.
	// External imports have no dependency module and markImport records nothing for them,
	// so usage is recorded directly on the import; external namespaces are live via props/escapes.
	return imp.used
}

func (m *esModule) markImport(mods map[string]*esModule, imp *esImport, prop string) error {
	imp.used = true
	if imp.props == nil {
		imp.props = map[string]bool{}
	}
	if prop != "" && prop != "*" {
		imp.props[prop] = true
	}
	if imp.external {
		return nil
	}
	dep := mods[imp.module]
	if dep == nil {
		return nil
	}
	m.need(dep.id)
	if imp.namespace && (prop == "*" || imp.escapes) {
		names, err := dep.publicNames(mods, newCycleSet())
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := markExport(mods, dep, name, newCycleSet()); err != nil {
				return err
			}
		}
		return nil
	}
	if imp.namespace {
		return markExport(mods, dep, prop, newCycleSet())
	}
	imported := imp.imported
	if imported == "*" {
		return nil
	}
	// Named import: pass through property usage onto the exported local.
	escapes := imp.escapes || len(imp.props) == 0
	return markExportProps(mods, dep, imported, imp.props, escapes, newCycleSet())
}

func renderLinked(mods map[string]*esModule, order []string, entry *esModule, format string, helper string, cwd, rootDir string, preserve []string, sourceMap bool) string {
	var paths []string
	for _, id := range order {
		paths = append(paths, filepath.FromSlash(id))
	}
	root := rootDir
	if root == "" {
		root = modpath.DisplayRoot(cwd, paths)
	}
	sorted := topoModules(mods, entry, preserve)

	var b strings.Builder
	var lines []string
	if format == "cjs" {
		lines = externalRequires(sorted)
	} else {
		lines = externalImports(sorted)
	}
	for _, line := range lines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if len(lines) > 0 {
		b.WriteByte('\n')
	}
	if helper != "" && anyCJSDynamic(sorted) {
		b.WriteString(commonJSHelperSource(helper))
		b.WriteString("\n\n")
	}
	type section struct {
		display string
		body    string
	}
	var sections []section
	for _, m := range sorted {
		body := strings.TrimSpace(m.renderBody(mods, helper, sourceMap))
		if body == "" {
			continue
		}
		if n := len(sections); n > 0 && needsStatementEnd(sections[n-1].body, body) {
			// A verbatim module can end without a semicolon, and the next body may start with a token that continues it.
			sections[n-1].body += ";"
		}
		sections = append(sections, section{display: modpath.DisplayRel(root, m.osPath()), body: body})
	}
	// The section bodies make up most of the file, so the builder is sized once instead of growing into them.
	size := 0
	for _, s := range sections {
		size += len(s.display) + len(s.body) + 4
	}
	b.Grow(size)
	for _, s := range sections {
		b.WriteString("// ")
		b.WriteString(s.display)
		b.WriteByte('\n')
		b.WriteString(s.body)
		b.WriteString("\n\n")
	}
	named, def := entry.exportList(mods)
	extStars := entry.externalStars(mods, newCycleSet())
	// A chunk exposes the exports of every module it preserves, so importers can reach them.
	named, def = preserveExports(mods, entry, preserve, named, def)
	for _, id := range preserve {
		if m := mods[id]; m != nil {
			extStars = append(extStars, m.externalStars(mods, newCycleSet())...)
		}
	}
	if len(extStars) > 1 {
		slices.Sort(extStars)
		extStars = slices.Compact(extStars)
	}
	if format == "cjs" {
		b.WriteString("module.exports = {\n")
		for _, item := range named {
			key := item
			binding := item
			if left, right, ok := strings.Cut(item, " as "); ok {
				binding, key = left, right
			}
			if !jsedit.IsIdentifierName(key) {
				key = strconv.Quote(key)
			}
			b.WriteString("  ")
			b.WriteString(key)
			b.WriteString(": ")
			b.WriteString(binding)
			b.WriteString(",\n")
		}
		if def != "" {
			b.WriteString("  default: ")
			b.WriteString(def)
			b.WriteString(",\n")
		}
		b.WriteString("};\n")
		return b.String()
	}
	if len(named) == 0 && def == "" {
		for _, spec := range extStars {
			fmt.Fprintf(&b, "export * from %s;\n", strconv.Quote(spec))
		}
		// A module with no exports still has to read as one, or a consumer decides by file extension.
		// That depends on the module set, never on text in the body, which may spell "import" in a string.
		b.WriteString("export {};\n")
		return b.String()
	}
	if len(named) > 0 {
		b.WriteString("export {\n")
		for _, item := range named {
			b.WriteString("  ")
			b.WriteString(item)
			b.WriteString(",\n")
		}
		b.WriteString("};\n")
	}
	if def != "" {
		b.WriteString("export default ")
		b.WriteString(def)
		b.WriteString(";\n")
	}
	for _, spec := range extStars {
		fmt.Fprintf(&b, "export * from %s;\n", strconv.Quote(spec))
	}
	return b.String()
}

// preserveExports adds the public exports of the modules a chunk preserves,
// so importers of the chunk can reach bindings that belong to a non-root shared module.
func preserveExports(mods map[string]*esModule, entry *esModule, preserve []string, named []string, def string) ([]string, string) {
	if len(preserve) == 0 {
		return named, def
	}
	seen := map[string]bool{}
	for _, item := range named {
		seen[exportName(item)] = true
	}
	if def != "" {
		seen["default"] = true
	}
	var defaults []string
	for _, id := range preserve {
		m := mods[id]
		if m == nil || m == entry {
			continue
		}
		moduleNamed, moduleDef := m.exportList(mods)
		for _, item := range moduleNamed {
			name := exportName(item)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			named = append(named, item)
		}
		if moduleDef != "" && moduleDef != def && !slices.Contains(defaults, moduleDef) {
			defaults = append(defaults, moduleDef)
		}
	}
	// A chunk has one default export, so only an unambiguous preserved default can be exposed.
	if def == "" && len(defaults) == 1 {
		def = defaults[0]
	}
	return named, def
}

// exportName is the exported name in an export-list entry, which is "name" or "binding as name".
func exportName(item string) string {
	if _, after, ok := strings.Cut(item, " as "); ok {
		return strings.Trim(after, `"`)
	}
	return item
}

// externalStars lists `export * from "spec"` targets reachable through internal star re-exports.
func (m *esModule) externalStars(mods map[string]*esModule, stack map[cycleKey]bool) []string {
	key := cycleKey{mod: m}
	if m == nil || stack[key] {
		return nil
	}
	stack[key] = true
	defer delete(stack, key)
	out := slices.Clone(m.extStars)
	for _, id := range m.stars {
		if dep := mods[id]; dep != nil {
			out = append(out, dep.externalStars(mods, stack)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func externalRequires(mods []*esModule) []string {
	type named struct{ exported, local string }
	type group struct {
		spec  string
		def   string
		ns    string
		named []named
		side  bool
	}
	groups := map[string]*group{}
	var specs []string
	for _, m := range mods {
		for _, imp := range m.imports {
			if !imp.external || !importLive(m, imp) {
				continue
			}
			g := groups[imp.spec]
			if g == nil {
				g = &group{spec: imp.spec}
				groups[imp.spec] = g
				specs = append(specs, imp.spec)
			}
			if imp.sideEffect {
				g.side = true
				continue
			}
			switch {
			case imp.namespace && imp.escapes:
				g.ns = imp.final
			case imp.namespace:
				for prop := range imp.props {
					g.named = append(g.named, named{prop, m.extFinal[extKey{imp.spec, prop}]})
				}
			case imp.imported == "default":
				g.def = imp.final
			default:
				g.named = append(g.named, named{imp.imported, imp.final})
			}
		}
	}
	slices.Sort(specs)
	var lines []string
	for _, spec := range specs {
		g := groups[spec]
		before := len(lines)
		if g.ns != "" {
			lines = append(lines, fmt.Sprintf("const %s = require(%s);", g.ns, strconv.Quote(g.spec)))
		}
		if g.def != "" {
			lines = append(lines, fmt.Sprintf("const %s = require(%s);", g.def, strconv.Quote(g.spec)))
		}
		seen := map[string]bool{}
		var parts []string
		slices.SortFunc(g.named, func(a, b named) int { return strings.Compare(a.exported, b.exported) })
		for _, item := range g.named {
			if item.local == "" || seen[item.exported] {
				continue
			}
			seen[item.exported] = true
			key := item.exported
			if !jsedit.IsIdentifierName(key) {
				key = strconv.Quote(key)
			}
			if item.local == item.exported {
				parts = append(parts, key)
			} else {
				parts = append(parts, key+": "+item.local)
			}
		}
		if len(parts) > 0 {
			lines = append(lines, fmt.Sprintf("const { %s } = require(%s);", strings.Join(parts, ", "), strconv.Quote(g.spec)))
		}
		if g.side && len(lines) == before {
			lines = append(lines, fmt.Sprintf("require(%s);", strconv.Quote(g.spec)))
		}
	}
	return lines
}

func topoModules(mods map[string]*esModule, entry *esModule, preserve []string) []*esModule {
	var out []*esModule
	visiting := map[string]bool{}
	done := map[string]bool{}
	var visit func(*esModule)
	visit = func(m *esModule) {
		if m == nil || !m.inst || done[m.id] || visiting[m.id] {
			return
		}
		visiting[m.id] = true
		deps := m.deps(mods)
		for _, id := range deps {
			visit(mods[id])
		}
		visiting[m.id] = false
		done[m.id] = true
		out = append(out, m)
	}
	visit(entry)
	// A chunk also renders the modules it preserves, not just the entry's dependency graph.
	for _, id := range preserve {
		visit(mods[id])
	}
	return out
}

// needsStatementEnd reports whether prev needs a semicolon so next,
// starting with an expression-continuing token, stays separate.
func needsStatementEnd(prev, next string) bool {
	trimmed := strings.TrimRight(prev, " \t\r\n")
	if trimmed == "" || strings.HasSuffix(trimmed, ";") {
		return false
	}
	i := skipTrivia(next)
	if i >= len(next) {
		return false
	}
	switch next[i] {
	case '(', '[', '`', '+', '-', '/':
		return true
	}
	return false
}

func (m *esModule) deps(mods map[string]*esModule) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id == "" || seen[id] || mods[id] == nil || !mods[id].inst {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	// Declaration order preserves dependency evaluation order; remaining needs follow.
	for _, id := range m.depOrder {
		add(id)
	}
	for _, id := range m.needed {
		add(id)
	}
	for _, id := range m.sideImps {
		add(id)
	}
	return out
}

func externalImports(mods []*esModule) []string {
	type named struct{ exported, local string }
	type group struct {
		spec  string
		def   string
		ns    string
		named []named
		side  bool
	}
	groups := map[string]*group{}
	var specs []string
	for _, m := range mods {
		for _, imp := range m.imports {
			if !imp.external || !importLive(m, imp) {
				continue
			}
			g := groups[imp.spec]
			if g == nil {
				g = &group{spec: imp.spec}
				groups[imp.spec] = g
				specs = append(specs, imp.spec)
			}
			if imp.sideEffect {
				g.side = true
				continue
			}
			switch {
			case imp.namespace && imp.escapes:
				g.ns = imp.final
			case imp.namespace:
				for prop := range imp.props {
					g.named = append(g.named, named{prop, m.extFinal[extKey{imp.spec, prop}]})
				}
			case imp.imported == "default":
				g.def = imp.final
			default:
				g.named = append(g.named, named{imp.imported, imp.final})
			}
		}
	}
	slices.Sort(specs)
	var lines []string
	for _, spec := range specs {
		g := groups[spec]
		if g.ns != "" {
			lines = append(lines, fmt.Sprintf("import * as %s from %s;", g.ns, strconv.Quote(g.spec)))
		}
		seen := map[string]bool{}
		var parts []string
		slices.SortFunc(g.named, func(a, b named) int { return strings.Compare(a.exported, b.exported) })
		for _, item := range g.named {
			if item.local == "" || seen[item.exported] {
				continue
			}
			seen[item.exported] = true
			key := item.exported
			if !jsedit.IsIdentifierName(key) {
				key = strconv.Quote(key)
			}
			if item.local == item.exported {
				parts = append(parts, key)
			} else {
				parts = append(parts, key+" as "+item.local)
			}
		}
		if g.def == "" && len(parts) == 0 {
			if g.side {
				lines = append(lines, "import "+strconv.Quote(g.spec)+";")
			}
			continue
		}
		line := "import "
		if g.def != "" {
			line += g.def
			if len(parts) > 0 {
				line += ", "
			}
		}
		if len(parts) > 0 {
			line += "{ " + strings.Join(parts, ", ") + " }"
		}
		line += " from " + strconv.Quote(g.spec) + ";"
		lines = append(lines, line)
	}
	return lines
}

func (entry *esModule) exportList(mods map[string]*esModule) (named []string, def string) {
	names, err := entry.publicNames(mods, newCycleSet())
	if err != nil {
		return nil, ""
	}
	for _, name := range names {
		if !entry.liveExp[name] {
			continue
		}
		target, ok, err := entry.resolveExport(mods, name, newCycleSet())
		if err != nil || !ok {
			continue
		}
		binding := bindingText(target, entry)
		if binding == "" {
			continue
		}
		if name == "default" {
			def = binding
			continue
		}
		if binding == name && jsedit.IsIdentifierName(name) {
			named = append(named, name)
			continue
		}
		if jsedit.IsIdentifierName(name) {
			named = append(named, binding+" as "+name)
			continue
		}
		named = append(named, binding+" as "+strconv.Quote(name))
	}
	return named, def
}

func bindingText(target expTarget, m *esModule) string {
	if target.mod != nil && target.local != "" {
		if loc := target.mod.locals[target.local]; loc != nil {
			return loc.final
		}
		// A namespace re-export binds the import's object.
		if imp := target.mod.imports[target.local]; imp != nil {
			return imp.final
		}
	}
	if target.extSpec != "" {
		return m.extFinal[extKey{target.extSpec, target.extName}]
	}
	return ""
}

func (m *esModule) renderBody(mods map[string]*esModule, helper string, sourceMap bool) string {
	var chunks []string
	for _, obj := range m.namespaceLocalObjects(mods) {
		chunks = append(chunks, obj)
	}
	for _, imp := range m.namespaceObjects(mods) {
		chunks = append(chunks, imp)
	}
	// Static CommonJS bindings follow the module body, since a const or let they read is not hoisted.
	if m.cjsMode != cjsStatic {
		chunks = append(chunks, m.renderCJSBindings(mods, helper)...)
	}
	if !m.cjsWrapAll && m.file != nil && m.file.Statements != nil {
		var edits []sourcemap.Edit
		for _, stmt := range m.file.Statements.Nodes {
			edits = append(edits, m.statementEdits(mods, stmt)...)
		}
		clean := sanitizeEdits(edits)
		text := applySanitized(m.src, clean)
		if sourceMap {
			if !m.jsMap.IsZero() && len(clean) > 0 {
				m.linkedMap = sourcemap.RemapEdits(m.jsMap, m.src, clean)
			} else if !m.jsMap.IsZero() {
				m.linkedMap = m.jsMap
			}
		}
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			// Account for leading trim when remapping was based on full edited text.
			if !m.linkedMap.IsZero() {
				if lead := strings.Index(text, trimmed); lead > 0 {
					leadLines := strings.Count(text[:lead], "\n")
					if leadLines > 0 {
						// Negative offset: drop leading generated lines from the map.
						m.linkedMap = sourcemap.DropLeadingLines(m.linkedMap, leadLines)
					}
				}
			}
			chunks = append(chunks, trimmed)
		}
	} else if sourceMap && !m.jsMap.IsZero() {
		m.linkedMap = m.jsMap
	}
	if m.cjsMode == cjsStatic {
		chunks = append(chunks, m.renderCJSBindings(mods, helper)...)
	}
	return strings.Join(chunks, "\n")
}

func (m *esModule) namespaceObjects(mods map[string]*esModule) []string {
	var locals []string
	for name := range m.imports {
		locals = append(locals, name)
	}
	slices.Sort(locals)
	var out []string
	for _, name := range locals {
		imp := m.imports[name]
		if imp.external || !imp.namespace || !imp.escapes || imp.final == "" {
			continue
		}
		dep := mods[imp.module]
		if dep == nil {
			continue
		}
		out = append(out, "const "+imp.final+" = {\n"+m.namespaceProps(mods, dep)+"\n};")
	}
	return out
}

// namespaceLocalObjects materializes the namespace objects of `export * as ns from "./m"` locals.
func (m *esModule) namespaceLocalObjects(mods map[string]*esModule) []string {
	var keys []string
	for name, loc := range m.locals {
		if loc.nsObject != "" {
			keys = append(keys, name)
		}
	}
	slices.Sort(keys)
	var out []string
	for _, key := range keys {
		loc := m.locals[key]
		if loc.final == "" {
			continue
		}
		dep := mods[loc.nsObject]
		if dep == nil {
			continue
		}
		out = append(out, "const "+loc.final+" = {\n"+m.namespaceProps(mods, dep)+"\n};")
	}
	return out
}

// namespaceProps renders the live exports of dep as getter properties so the object stays a live view.
func (m *esModule) namespaceProps(mods map[string]*esModule, dep *esModule) string {
	names, _ := dep.publicNames(mods, newCycleSet())
	var props []string
	for _, exp := range names {
		if !dep.liveExp[exp] {
			continue
		}
		target, ok, err := dep.resolveExport(mods, exp, newCycleSet())
		if err != nil || !ok {
			continue
		}
		binding := bindingText(target, dep)
		if binding == "" {
			continue
		}
		props = append(props, propLine(exp, binding))
	}
	return strings.Join(props, "\n")
}

func propLine(name, binding string) string {
	if jsedit.IsIdentifierName(name) {
		return "  get " + name + "() { return " + binding + "; },"
	}
	return "  get " + strconv.Quote(name) + "() { return " + binding + "; },"
}

// objectKeyText renders an object literal key, quoting names that are not identifiers.
func objectKeyText(name string) string {
	if jsedit.IsIdentifierName(name) {
		return name
	}
	return strconv.Quote(name)
}

func (m *esModule) statementEdits(mods map[string]*esModule, stmt *ast.Node) []sourcemap.Edit {
	if stmt.Pos() < 0 || stmt.End() <= stmt.Pos() {
		return nil
	}
	if !m.keepStmt(stmt) {
		// Keep leading trivia so removing a statement does not join its neighbours.
		return []sourcemap.Edit{{Start: jsedit.TokenStart(m.src, stmt), End: stmt.End(), Text: ""}}
	}
	if stmt.Kind == ast.KindExportAssignment {
		exp := stmt.AsExportAssignment()
		if exp.Expression == nil || exp.Expression.Kind == ast.KindIdentifier {
			return []sourcemap.Edit{{Start: jsedit.TokenStart(m.src, stmt), End: stmt.End(), Text: ""}}
		}
		loc := m.locals["default"]
		if loc == nil || loc.final == "" {
			return []sourcemap.Edit{{Start: jsedit.TokenStart(m.src, stmt), End: stmt.End(), Text: ""}}
		}
		expr := m.renameSpan(exp.Expression.Pos(), exp.Expression.End())
		return []sourcemap.Edit{{Start: jsedit.TokenStart(m.src, stmt), End: stmt.End(), Text: "const " + loc.final + " = " + strings.TrimSpace(expr) + ";"}}
	}
	var edits []sourcemap.Edit
	if loc := m.locals["default"]; loc != nil && loc.anonDecl && loc.stmt == stmt {
		// An anonymous default declaration needs a name so stripping the export prefix leaves valid syntax.
		if _, after, ok := stripExportSpan(m.src, stmt); ok && loc.final != "" {
			if pos, ok := anonymousDeclNamePos(m.src, after, stmt.End()); ok {
				edits = append(edits, sourcemap.Edit{Start: pos, End: pos, Text: " " + loc.final})
			}
		}
	}
	if start, end, ok := stripExportSpan(m.src, stmt); ok {
		edits = append(edits, sourcemap.Edit{Start: start, End: end, Text: ""})
	}
	edits = append(edits, m.objectPropStripEdits(stmt)...)
	m.walkRefs(stmt, nil, m.moduleScope(), func(r ref) {
		switch r.kind {
		case refName:
			final, ok := m.outputName(r.name)
			if !ok || r.node == nil {
				return
			}
			text := final
			if r.shorthand && final != r.node.Text() {
				text = r.node.Text() + ": " + final
			} else if final == r.node.Text() {
				return
			}
			edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, r.node), End: r.node.End(), Text: text})
		case refLocalProp, refImportProp:
			// x.prop keeps only the object reference here; the tree shaker handles the property.
			final, ok := m.outputName(r.name)
			if !ok || final == r.name {
				return
			}
			if obj := objectIdent(r.node); obj != nil {
				edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, obj), End: obj.End(), Text: final})
			}
		case refNSProp:
			imp := m.imports[r.name]
			if imp == nil {
				return
			}
			if imp.escapes {
				if imp.final != "" && imp.final != r.name {
					obj := objectIdent(r.node)
					if obj != nil {
						edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, obj), End: obj.End(), Text: imp.final})
					}
				}
				return
			}
			if final := m.propBinding(mods, imp, r.prop); final != "" {
				edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, r.node), End: r.node.End(), Text: final})
			}
		case refRequire:
			if final := m.requireExpr(mods, r.module); final != "" {
				edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, r.node), End: r.node.End(), Text: final})
			}
		case refDynamic:
			if r.external || r.module == "" {
				return
			}
			edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, r.node), End: r.node.End(), Text: m.dynamicNamespace(mods, r.module)})
		}
	})
	for _, loc := range m.locals {
		if loc.final == "" || loc.stmt != stmt {
			continue
		}
		for _, id := range loc.idents {
			if id.Text() == loc.final {
				continue
			}
			edits = append(edits, sourcemap.Edit{Start: jsedit.TokenStart(m.src, id), End: id.End(), Text: loc.final})
		}
	}
	return edits
}

// keptLocal reports whether loc's declaration stays despite no references;
// a side-effect initializer is kept, so its name must stay bundle-unique.
func (m *esModule) keptLocal(loc *esLocal) bool {
	if loc == nil || loc.stmt == nil {
		return false
	}
	return m.keepStmt(loc.stmt)
}

func (m *esModule) keepStmt(stmt *ast.Node) bool {
	if m.cjsWrapAll || m.cjsSkip[stmt] {
		return false
	}
	if isSkippableStmt(m.src, stmt) {
		return false
	}
	if treeshake.IsPureDecl(m.src, stmt) {
		names := declaredLocals(stmt)
		for _, name := range names {
			if m.liveLoc[name] {
				return true
			}
		}
		if len(names) > 0 {
			return false
		}
	}
	return true
}

func declaredLocals(stmt *ast.Node) []string {
	var names []string
	switch stmt.Kind {
	case ast.KindFunctionDeclaration:
		if name := stmt.AsFunctionDeclaration().Name(); name != nil {
			names = append(names, name.Text())
		}
	case ast.KindClassDeclaration:
		if name := stmt.AsClassDeclaration().Name(); name != nil {
			names = append(names, name.Text())
		}
	case ast.KindVariableStatement:
		listNode := stmt.AsVariableStatement().DeclarationList
		if listNode == nil {
			return nil
		}
		list := listNode.AsVariableDeclarationList()
		if list.Declarations == nil {
			return nil
		}
		for _, declNode := range list.Declarations.Nodes {
			eachBindingIdent(declNode.AsVariableDeclaration().Name(), func(id *ast.Node) {
				names = append(names, id.Text())
			})
		}
	}
	return names
}

func (m *esModule) outputName(name string) (string, bool) {
	if imp, ok := m.imports[name]; ok && imp.final != "" {
		return imp.final, true
	}
	if loc, ok := m.locals[name]; ok && loc.final != "" {
		return loc.final, true
	}
	return "", false
}

func (m *esModule) propBinding(mods map[string]*esModule, imp *esImport, prop string) string {
	if imp.external {
		return m.extFinal[extKey{imp.spec, prop}]
	}
	dep := mods[imp.module]
	if dep == nil {
		return ""
	}
	target, ok, err := dep.resolveExport(mods, prop, newCycleSet())
	if err != nil || !ok {
		return ""
	}
	return bindingText(target, dep)
}

func (m *esModule) renameSpan(start, end int) string {
	var edits []sourcemap.Edit
	if m.file != nil {
		m.walkRefs(m.file.AsNode(), nil, m.moduleScope(), func(r ref) {
			if r.node == nil || r.node.Pos() < start || r.node.End() > end || r.kind != refName {
				return
			}
			final, ok := m.outputName(r.name)
			if ok && final != r.node.Text() {
				edits = append(edits, sourcemap.Edit{Start: r.node.Pos() - start, End: r.node.End() - start, Text: final})
			}
		})
	}
	text := applyEdits(m.src[start:end], edits)
	if text == "" && end > start {
		return m.src[start:end]
	}
	return text
}

func objectIdent(n *ast.Node) *ast.Node {
	switch n.Kind {
	case ast.KindPropertyAccessExpression:
		expr := n.AsPropertyAccessExpression().Expression
		if expr != nil && expr.Kind == ast.KindIdentifier {
			return expr
		}
	case ast.KindElementAccessExpression:
		expr := n.AsElementAccessExpression().Expression
		if expr != nil && expr.Kind == ast.KindIdentifier {
			return expr
		}
	}
	return nil
}

// dynamicNamespace renders the namespace object an internal import() resolves to.
func (m *esModule) dynamicNamespace(mods map[string]*esModule, id string) string {
	if m.ctx != nil {
		if expr, ok := m.ctx.splitDynamicImport(id); ok {
			return expr
		}
	}
	dep := mods[id]
	if dep == nil {
		return "Promise.resolve({})"
	}
	names, _ := dep.publicNames(mods, newCycleSet())
	var parts []string
	for _, name := range names {
		if !dep.liveExp[name] {
			continue
		}
		target, ok, err := dep.resolveExport(mods, name, newCycleSet())
		if err != nil || !ok {
			continue
		}
		binding := bindingText(target, dep)
		if binding == "" {
			continue
		}
		switch {
		case binding == name && jsedit.IsIdentifierName(name):
			parts = append(parts, name)
		case jsedit.IsIdentifierName(name):
			parts = append(parts, name+": "+binding)
		default:
			parts = append(parts, strconv.Quote(name)+": "+binding)
		}
	}
	return "Promise.resolve({ " + strings.Join(parts, ", ") + " })"
}

func stripExportSpan(src string, stmt *ast.Node) (int, int, bool) {
	if stmt.Pos() < 0 || stmt.End() > len(src) || stmt.End() < stmt.Pos() {
		return 0, 0, false
	}
	seg := src[stmt.Pos():stmt.End()]
	i := skipTrivia(seg)
	if !hasWord(seg, i, "export") {
		return 0, 0, false
	}
	j := i + len("export")
	j = skipSpaces(seg, j)
	if hasWord(seg, j, "default") {
		j += len("default")
		j = skipSpaces(seg, j)
	}
	return stmt.Pos() + i, stmt.Pos() + j, true
}

func skipTrivia(s string) int {
	i := 0
	for i < len(s) {
		switch {
		case s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r':
			i++
		case strings.HasPrefix(s[i:], "//"):
			if nl := strings.IndexByte(s[i:], '\n'); nl >= 0 {
				i += nl + 1
				continue
			}
			return len(s)
		case strings.HasPrefix(s[i:], "/*"):
			if end := strings.Index(s[i:], "*/"); end >= 0 {
				i += end + 2
				continue
			}
			return len(s)
		default:
			return i
		}
	}
	return i
}

func skipSpaces(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// anonymousDeclNamePos returns the offset after the function/class keyword where a missing declaration name belongs,
// skipping async and a generator star.
func anonymousDeclNamePos(src string, from, limit int) (int, bool) {
	if from < 0 || limit > len(src) || from >= limit {
		return 0, false
	}
	seg := src[from:limit]
	i := skipTrivia(seg)
	for i < len(seg) {
		c := seg[i]
		if !isWordStart(c) {
			return 0, false
		}
		j := i + 1
		for j < len(seg) && isWordPart(seg[j]) {
			j++
		}
		switch seg[i:j] {
		case "async":
			i = skipTrivia(seg[j:]) + j
		case "function":
			// A generator star is part of the name position.
			k := skipTrivia(seg[j:]) + j
			if k < len(seg) && seg[k] == '*' {
				return from + k + 1, true
			}
			return from + j, true
		case "class":
			return from + j, true
		default:
			return 0, false
		}
	}
	return 0, false
}

func isWordStart(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isWordPart(c byte) bool {
	return isWordStart(c) || c >= '0' && c <= '9'
}

func hasWord(s string, i int, word string) bool {
	if i < 0 || i+len(word) > len(s) || s[i:i+len(word)] != word {
		return false
	}
	if i+len(word) < len(s) {
		r := rune(s[i+len(word)])
		if r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
