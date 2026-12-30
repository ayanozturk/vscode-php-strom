package providers

// diagnostics.go — implements DiagnosticsProvider using tusk analysis and
// style rules from github.com/ayanozturk/tusk (local: tusk).

import (
	"hash/crc32"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/ayanozturk/tusk/analyse"
	"github.com/ayanozturk/tusk/ast"
	goparser "github.com/ayanozturk/tusk/diag"
	"github.com/ayanozturk/tusk/sharedcache"
	"github.com/ayanozturk/tusk/style"
	"github.com/ayanozturk/tusk/syntax"

	"github.com/ayanozturk/vscode-php-strom/indexer"
	"github.com/ayanozturk/vscode-php-strom/lsp"
)

var analysisSourceLocks [64]sync.Mutex

func runAnalysisRulesForSource(filename string, source []byte, nodes []ast.Node, parsed *syntax.ParseResult, ctx *analyse.AnalysisContext) []analyse.AnalysisIssue {
	if isVendoredAnalysisPath(filename) {
		return nil
	}
	lock := &analysisSourceLocks[crc32.ChecksumIEEE([]byte(filename))%uint32(len(analysisSourceLocks))]
	lock.Lock()
	defer lock.Unlock()

	sharedcache.StoreCachedFileContent(filename, source)
	defer sharedcache.DeleteCachedFileContent(filename)

	ctx.Content = source
	// Prefer the ParseAndLower result that owned lowering + facts so the fused
	// CST path does not parse again (hybrid A/B ownership).
	if parsed != nil {
		ctx.Parsed = parsed
	}
	return analyse.RunAnalysisRulesWithContext(filename, nodes, ctx)
}

type workspaceSymbolResolver struct {
	idx *indexer.WorkspaceIndexer
}

func (r workspaceSymbolResolver) ResolveServiceType(id string) (string, bool) {
	if r.idx == nil {
		return "", false
	}
	return r.idx.ResolveServiceType(id)
}

type projectFallbackResolver struct {
	project  *analyse.ProjectIndex
	fallback workspaceSymbolResolver
}

func (r projectFallbackResolver) ResolveServiceType(id string) (string, bool) {
	return r.fallback.ResolveServiceType(id)
}

func (r projectFallbackResolver) ClassExists(name string) bool {
	_, ok := r.ResolveClass(name)
	return ok
}

func (r projectFallbackResolver) FunctionExists(name string) bool {
	if r.project != nil && r.project.FunctionExists(name) {
		return true
	}
	return r.fallback.FunctionExists(name)
}

func (r projectFallbackResolver) ConstantExists(name string) bool {
	if r.project != nil && r.project.ConstantExists(name) {
		return true
	}
	return r.fallback.ConstantExists(name)
}

func (r projectFallbackResolver) ResolveClass(name string) (analyse.ResolvedClass, bool) {
	if r.project != nil {
		if class, ok := r.project.ResolveClass(name); ok {
			return class, true
		}
	}
	return r.fallback.ResolveClass(name)
}

func (r projectFallbackResolver) ResolveMethod(className, methodName string) (analyse.ResolvedMethod, bool) {
	if r.project != nil {
		if method, ok := r.project.ResolveMethod(className, methodName); ok {
			return method, true
		}
	}
	return r.fallback.ResolveMethod(className, methodName)
}

func (r projectFallbackResolver) ResolveMethodWithGenerics(className, methodName string, typeArguments []string) (analyse.ResolvedMethod, bool) {
	if r.project != nil {
		if method, ok := r.project.ResolveMethodWithGenerics(className, methodName, typeArguments); ok {
			return method, true
		}
	}
	return r.fallback.ResolveMethodWithGenerics(className, methodName, typeArguments)
}

func (r projectFallbackResolver) ResolveOwnMethod(className, methodName string) (analyse.ResolvedMethod, bool) {
	if r.project != nil {
		if method, ok := r.project.ResolveOwnMethod(className, methodName); ok {
			return method, true
		}
	}
	return r.fallback.ResolveOwnMethod(className, methodName)
}

func (r projectFallbackResolver) MethodsDeclaredBy(className string) []analyse.ResolvedMethod {
	if r.project != nil {
		if methods := r.project.MethodsDeclaredBy(className); len(methods) > 0 {
			return methods
		}
	}
	return r.fallback.MethodsDeclaredBy(className)
}

func (r projectFallbackResolver) ResolveProperty(className, propertyName string) (analyse.ResolvedProperty, bool) {
	if r.project != nil {
		if property, ok := r.project.ResolveProperty(className, propertyName); ok {
			return property, true
		}
	}
	return r.fallback.ResolveProperty(className, propertyName)
}

func (r projectFallbackResolver) ResolveConstant(className, constantName string) (analyse.ResolvedConstant, bool) {
	if r.project != nil {
		if constant, ok := r.project.ResolveConstant(className, constantName); ok {
			return constant, true
		}
	}
	return r.fallback.ResolveConstant(className, constantName)
}

func (r projectFallbackResolver) ResolveOwnConstant(className, constantName string) (analyse.ResolvedConstant, bool) {
	if r.project != nil {
		if constant, ok := r.project.ResolveOwnConstant(className, constantName); ok {
			return constant, true
		}
	}
	return r.fallback.ResolveOwnConstant(className, constantName)
}

func (r projectFallbackResolver) ResolveFunction(name string) (analyse.ResolvedFunction, bool) {
	if r.project != nil {
		if fn, ok := r.project.ResolveFunction(name); ok {
			return fn, true
		}
	}
	return r.fallback.ResolveFunction(name)
}

func (r projectFallbackResolver) DuplicateClasses(filename string) []analyse.DuplicateSymbol {
	if r.project == nil {
		return nil
	}
	return r.project.DuplicateClasses(filename)
}

func (r projectFallbackResolver) classLineage(className string) []string {
	var out []string
	seen := map[string]struct{}{}
	var walk func(string)
	walk = func(name string) {
		key := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), `\`))
		if key == "" {
			return
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, name)
		class, ok := r.ResolveClass(name)
		if !ok {
			return
		}
		for _, parent := range class.Extends {
			walk(parent)
		}
		for _, iface := range class.Implements {
			walk(iface)
		}
		for _, trait := range class.Traits {
			walk(trait)
		}
	}
	walk(className)
	return out
}

func resolveDirectProjectMethod(project *analyse.ProjectIndex, className, methodName string) (analyse.ResolvedMethod, bool) {
	if project == nil {
		return analyse.ResolvedMethod{}, false
	}
	class, ok := project.ResolveClass(className)
	if ok {
		className = class.Name
	}
	methods := project.Methods[resolverIndexKey(className)]
	if methods == nil {
		return analyse.ResolvedMethod{}, false
	}
	method, ok := methods[strings.ToLower(methodName)]
	if !ok {
		return analyse.ResolvedMethod{}, false
	}
	method.DeclaringClass = className
	return method, true
}

func resolverIndexKey(name string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), `\`))
}

func (r workspaceSymbolResolver) ClassExists(name string) bool {
	_, ok := r.resolveClassSymbol(name)
	return ok
}

func (r workspaceSymbolResolver) FunctionExists(name string) bool {
	fn, ok := r.ResolveFunction(name)
	return ok && fn.Name != ""
}

func (r workspaceSymbolResolver) ConstantExists(name string) bool {
	if r.idx == nil {
		return false
	}
	idx := r.idx.GetIndex()
	if candidate := strings.TrimSpace(name); candidate != "" {
		if sym := idx.GetByFQN(candidate); sym != nil && sym.Kind == indexer.KindConstant {
			return true
		}
	}
	lookup := unqualifiedName(name)
	for _, sym := range idx.GetByName(lookup) {
		if sym.Kind == indexer.KindConstant && strings.EqualFold(sym.Name, lookup) {
			return true
		}
	}
	return false
}

func (r workspaceSymbolResolver) ResolveClass(name string) (analyse.ResolvedClass, bool) {
	sym, ok := r.resolveClassSymbol(name)
	if !ok {
		return analyse.ResolvedClass{}, false
	}
	return analyse.ResolvedClass{
		Name:       sym.FQN,
		Extends:    append([]string(nil), sym.Extends...),
		Implements: append([]string(nil), sym.Implements...),
		Traits:     append([]string(nil), sym.Traits...),
		Kind:       resolvedClassKind(sym.Kind),
		Final:      sym.IsFinal,
		Abstract:   sym.IsAbstract,
		Readonly:   sym.IsReadonly,
	}, true
}

func (r workspaceSymbolResolver) ResolveMethod(className, methodName string) (analyse.ResolvedMethod, bool) {
	return r.resolveMethodWithTemplates(className, methodName, nil, nil)
}

func (r workspaceSymbolResolver) ResolveMethodWithGenerics(className, methodName string, typeArguments []string) (analyse.ResolvedMethod, bool) {
	classSym, ok := r.resolveClassSymbol(className)
	if !ok {
		return analyse.ResolvedMethod{}, false
	}
	bindings := make(map[string]string, len(classSym.Templates))
	for i, template := range classSym.Templates {
		if i >= len(typeArguments) {
			break
		}
		bindings[template] = typeArguments[i]
	}
	return r.resolveMethodWithTemplates(className, methodName, bindings, nil)
}

func (r workspaceSymbolResolver) ResolveOwnMethod(className, methodName string) (analyse.ResolvedMethod, bool) {
	return r.resolveDirectMethod(className, methodName)
}

func (r workspaceSymbolResolver) MethodsDeclaredBy(className string) []analyse.ResolvedMethod {
	classSym, ok := r.resolveClassSymbol(className)
	if !ok {
		return nil
	}
	var methods []analyse.ResolvedMethod
	for _, sym := range r.idx.GetIndex().MethodsByOwner(classSym.FQN) {
		if sym.Kind == indexer.KindMethod {
			method := resolvedMethod(sym)
			if classSym.Kind == indexer.KindInterface {
				method.Abstract = true
			}
			methods = append(methods, method)
		}
	}
	sort.Slice(methods, func(i, j int) bool {
		return strings.ToLower(methods[i].Name) < strings.ToLower(methods[j].Name)
	})
	return methods
}

func (r workspaceSymbolResolver) resolveMethodWithTemplates(className, methodName string, bindings map[string]string, seen map[string]struct{}) (analyse.ResolvedMethod, bool) {
	classSym, ok := r.resolveClassSymbol(className)
	if !ok {
		return analyse.ResolvedMethod{}, false
	}
	var key string
	if seen != nil {
		key = strings.ToLower(strings.TrimPrefix(classSym.FQN, `\`))
		if _, exists := seen[key]; exists {
			return analyse.ResolvedMethod{}, false
		}
	}
	if method, found := r.resolveDirectMethod(classSym.FQN, methodName); found {
		if len(bindings) > 0 {
			method.ReturnType = applyTemplateBindings(method.ReturnType, bindings)
			for i := range method.Params {
				method.Params[i].Type = applyTemplateBindings(method.Params[i].Type, bindings)
			}
		}
		return method, true
	}
	if len(classSym.Extends) == 0 && len(classSym.Implements) == 0 && len(classSym.Traits) == 0 {
		return analyse.ResolvedMethod{}, false
	}
	if seen == nil {
		seen = make(map[string]struct{}, 4)
		key = strings.ToLower(strings.TrimPrefix(classSym.FQN, `\`))
	}
	seen[key] = struct{}{}
	defer delete(seen, key)
	parentGroups := [3][]string{classSym.Extends, classSym.Implements, classSym.Traits}
	for _, group := range parentGroups {
		for _, parentName := range group {
			parentSym, parentOK := r.resolveClassSymbol(parentName)
			if !parentOK {
				continue
			}
			parentBindings := map[string]string(nil)
			if relation, relationOK := genericParentRelation(classSym, parentName); relationOK {
				parentBindings = make(map[string]string, len(parentSym.Templates))
				for i, template := range parentSym.Templates {
					if i >= len(relation.TypeArguments) {
						break
					}
					parentBindings[template] = applyTemplateBindings(relation.TypeArguments[i], bindings)
				}
			}
			if method, found := r.resolveMethodWithTemplates(parentSym.FQN, methodName, parentBindings, seen); found {
				return method, true
			}
		}
	}
	return analyse.ResolvedMethod{}, false
}

func genericParentRelation(classSym *indexer.Symbol, parentName string) (indexer.GenericParent, bool) {
	for _, relation := range classSym.GenericParents {
		if strings.EqualFold(strings.TrimPrefix(relation.FQN, `\`), strings.TrimPrefix(parentName, `\`)) {
			return relation, true
		}
	}
	return indexer.GenericParent{}, false
}

func applyTemplateBindings(raw string, bindings map[string]string) string {
	if raw == "" || len(bindings) == 0 {
		return raw
	}
	var out strings.Builder
	for start := 0; start < len(raw); {
		if !isGenericIdentifierByte(raw[start]) {
			out.WriteByte(raw[start])
			start++
			continue
		}
		end := start + 1
		for end < len(raw) && isGenericIdentifierByte(raw[end]) {
			end++
		}
		token := raw[start:end]
		if replacement, ok := bindings[token]; ok {
			out.WriteString(replacement)
		} else {
			out.WriteString(token)
		}
		start = end
	}
	return out.String()
}

func isGenericIdentifierByte(value byte) bool {
	return value == '\\' || value == '_' || value >= '0' && value <= '9' || value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= 0x80
}

func (r workspaceSymbolResolver) resolveDirectMethod(className, methodName string) (analyse.ResolvedMethod, bool) {
	classSym, ok := r.resolveClassSymbol(className)
	if !ok {
		return analyse.ResolvedMethod{}, false
	}

	idx := r.idx.GetIndex()
	if sym := idx.GetByFQN(classSym.FQN + "::" + methodName); sym != nil && sym.Kind == indexer.KindMethod {
		method := resolvedMethod(sym)
		if classSym.Kind == indexer.KindInterface {
			method.Abstract = true
		}
		return method, true
	}

	if sym := idx.MemberByOwner(classSym.FQN, methodName, indexer.KindMethod); sym != nil {
		method := resolvedMethod(sym)
		if classSym.Kind == indexer.KindInterface {
			method.Abstract = true
		}
		return method, true
	}

	return analyse.ResolvedMethod{}, false
}

func (r workspaceSymbolResolver) ResolveProperty(className, propertyName string) (analyse.ResolvedProperty, bool) {
	for _, candidate := range r.classLineage(className) {
		if property, ok := r.resolveDirectProperty(candidate, propertyName); ok {
			return property, true
		}
	}
	return analyse.ResolvedProperty{}, false
}

func (r workspaceSymbolResolver) ResolveConstant(className, constantName string) (analyse.ResolvedConstant, bool) {
	for _, candidate := range r.classLineage(className) {
		if constant, ok := r.ResolveOwnConstant(candidate, constantName); ok {
			return constant, true
		}
	}
	return analyse.ResolvedConstant{}, false
}

func (r workspaceSymbolResolver) ResolveOwnConstant(className, constantName string) (analyse.ResolvedConstant, bool) {
	classSym, ok := r.resolveClassSymbol(className)
	if !ok {
		return analyse.ResolvedConstant{}, false
	}
	idx := r.idx.GetIndex()
	if sym := idx.GetByFQN(classSym.FQN + "::" + constantName); sym != nil && sym.Kind == indexer.KindConstant {
		return resolvedConstant(sym), true
	}
	if sym := idx.MemberByOwner(classSym.FQN, constantName, indexer.KindConstant); sym != nil {
		return resolvedConstant(sym), true
	}
	return analyse.ResolvedConstant{}, false
}

func (r workspaceSymbolResolver) resolveDirectProperty(className, propertyName string) (analyse.ResolvedProperty, bool) {
	classSym, ok := r.resolveClassSymbol(className)
	if !ok {
		return analyse.ResolvedProperty{}, false
	}

	idx := r.idx.GetIndex()
	if sym := idx.GetByFQN(classSym.FQN + "::$" + propertyName); sym != nil && sym.Kind == indexer.KindProperty {
		return resolvedProperty(sym), true
	}

	if sym := idx.MemberByOwner(classSym.FQN, propertyName, indexer.KindProperty); sym != nil {
		return resolvedProperty(sym), true
	}

	return analyse.ResolvedProperty{}, false
}

func (r workspaceSymbolResolver) classLineage(className string) []string {
	var out []string
	seen := map[string]struct{}{}
	var walk func(string)
	walk = func(name string) {
		key := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), `\`))
		if key == "" {
			return
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, name)
		class, ok := r.ResolveClass(name)
		if !ok {
			return
		}
		for _, parent := range class.Extends {
			walk(parent)
		}
		for _, iface := range class.Implements {
			walk(iface)
		}
		for _, trait := range class.Traits {
			walk(trait)
		}
	}
	walk(className)
	return out
}

func (r workspaceSymbolResolver) ResolveFunction(name string) (analyse.ResolvedFunction, bool) {
	if r.idx == nil {
		return analyse.ResolvedFunction{}, false
	}
	idx := r.idx.GetIndex()
	if candidate := strings.TrimSpace(name); candidate != "" {
		if sym := idx.GetByFQN(candidate); sym != nil && sym.Kind == indexer.KindFunction {
			return resolvedFunction(sym), true
		}
	}
	if strings.Contains(name, `\`) {
		return analyse.ResolvedFunction{}, false
	}
	lookup := unqualifiedName(name)
	for _, sym := range idx.GetByName(lookup) {
		if sym.Kind == indexer.KindFunction && strings.EqualFold(sym.Name, lookup) {
			return resolvedFunction(sym), true
		}
	}
	return analyse.ResolvedFunction{}, false
}

func (r workspaceSymbolResolver) DuplicateClasses(string) []analyse.DuplicateSymbol {
	return nil
}

func (r workspaceSymbolResolver) resolveClassSymbol(name string) (*indexer.Symbol, bool) {
	if r.idx == nil {
		return nil, false
	}

	idx := r.idx.GetIndex()
	if candidate := strings.TrimSpace(name); candidate != "" {
		sym := idx.GetByFQN(candidate)
		if sym != nil && isClassLikeKind(sym.Kind) {
			return sym, true
		}
	}

	// Only fall back to unqualified name lookup when the input is not a
	// fully-qualified name. If the name contains a namespace separator the
	// caller already provided a specific FQN; guessing by short name would
	// match unrelated classes and produce false-positive diagnostics.
	if strings.Contains(name, `\`) {
		return nil, false
	}

	lookup := unqualifiedName(name)
	if lookup == "" {
		return nil, false
	}
	for _, sym := range prioritizeDefinitionMatches(idx.GetByName(lookup), lookup, 0) {
		if !isClassLikeKind(sym.Kind) {
			continue
		}
		if strings.EqualFold(sym.Name, lookup) {
			return sym, true
		}
	}

	return nil, false
}

func normalizeWorkspaceTypeCandidate(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	return ensureLeadingSlash(name)
}

func resolveWorkspaceTypeCandidates(name string) []string {
	candidate := normalizeWorkspaceTypeCandidate(name)
	if candidate == "" {
		return nil
	}
	return []string{candidate}
}

func resolvedMethod(sym *indexer.Symbol) analyse.ResolvedMethod {
	params := make([]analyse.ResolvedParam, 0, len(sym.Params))
	for _, param := range sym.Params {
		params = append(params, analyse.ResolvedParam{
			Name:       param.Name,
			Type:       param.Type,
			HasDefault: param.HasDefault,
			IsVariadic: param.IsVariadic,
		})
	}
	return analyse.ResolvedMethod{
		Name:           sym.Name,
		DeclaringClass: strings.TrimSuffix(sym.FQN, "::"+sym.Name),
		ReturnType:     sym.ReturnType,
		Params:         params,
		Visibility:     sym.Visibility,
		IsStatic:       sym.IsStatic,
		Abstract:       sym.IsAbstract,
	}
}

func resolvedFunction(sym *indexer.Symbol) analyse.ResolvedFunction {
	params := make([]analyse.ResolvedParam, 0, len(sym.Params))
	for _, param := range sym.Params {
		params = append(params, analyse.ResolvedParam{
			Name:       param.Name,
			Type:       param.Type,
			HasDefault: param.HasDefault,
			IsVariadic: param.IsVariadic,
		})
	}
	return analyse.ResolvedFunction{Name: sym.Name, ReturnType: sym.ReturnType, Params: params}
}

func resolvedProperty(sym *indexer.Symbol) analyse.ResolvedProperty {
	return analyse.ResolvedProperty{
		Name:       sym.Name,
		Type:       sym.Type,
		Visibility: sym.Visibility,
		IsStatic:   sym.IsStatic,
		Readonly:   sym.IsReadonly,
	}
}

func resolvedConstant(sym *indexer.Symbol) analyse.ResolvedConstant {
	return analyse.ResolvedConstant{
		Name:           sym.Name,
		DeclaringClass: strings.TrimSuffix(sym.FQN, "::"+sym.Name),
		Type:           sym.Type,
		Visibility:     sym.Visibility,
		Final:          sym.IsFinal,
	}
}

func resolvedClassKind(kind indexer.SymbolKind) string {
	switch kind {
	case indexer.KindInterface:
		return "interface"
	case indexer.KindModule:
		return "trait"
	case indexer.KindEnum:
		return "enum"
	default:
		return "class"
	}
}

// DiagnosticsProvider produces LSP diagnostics by running tusk analysis
// and style rules against the document text.
type DiagnosticsProvider struct {
	idx   *indexer.WorkspaceIndexer
	cfg   Config
	cache *semanticDocumentCache
}

// Forget releases parsed and semantic state retained for a document that is no
// longer open. The cache is shared with hover and definition providers.
func (p *DiagnosticsProvider) Forget(uri string) {
	if p != nil {
		p.cache.forget(uri)
	}
}

func (p *DiagnosticsProvider) IgnoresAll(uri string) bool {
	return p.cfg.DiagnosticsExclusions.IgnoresAll(uriToFilename(uri))
}

func (p *DiagnosticsProvider) Analyse(uri, text string) []lsp.Diagnostic {
	filename := uriToFilename(uri)
	if p.cfg.DiagnosticsExclusions.IgnoresAll(filename) {
		return []lsp.Diagnostic{}
	}
	snapshot := p.cache.snapshot(uri, text)
	return p.cfg.DiagnosticsExclusions.Filter(filename, p.analyseParsed(uri, filename, text, snapshot.nodes, snapshot.parsed, snapshot.errors))
}

// AnalyseTransient analyses a closed/background document without retaining its
// AST or semantic snapshot in the interactive document cache. Workspace scans
// may cover thousands of files, while the cache is intended for repeated
// diagnostics and semantic queries against open documents.
func (p *DiagnosticsProvider) AnalyseTransient(uri, text string) []lsp.Diagnostic {
	filename := uriToFilename(uri)
	if p.cfg.DiagnosticsExclusions.IgnoresAll(filename) {
		return []lsp.Diagnostic{}
	}
	return p.analyseTransientNonIgnored(filename, text)
}

// AnalyseTransientFiltered analyses a file that the caller has already verified
// is not completely ignored by DiagnosticsExclusions.IgnoresAll.
func (p *DiagnosticsProvider) AnalyseTransientFiltered(uri, text string) []lsp.Diagnostic {
	return p.analyseTransientNonIgnored(uriToFilename(uri), text)
}

func (p *DiagnosticsProvider) analyseTransientNonIgnored(filename, text string) []lsp.Diagnostic {
	snapshot := parseSemanticSnapshot(text)
	if snapshot.parsed != nil {
		defer snapshot.parsed.Release()
	}
	return p.cfg.DiagnosticsExclusions.filterExplicit(filename, p.analyseParsed("", filename, text, snapshot.nodes, snapshot.parsed, snapshot.errors))
}

func (p *DiagnosticsProvider) AnalyseParsed(uri, text string, nodes []ast.Node, parseErrors []goparser.ParseError) []lsp.Diagnostic {
	filename := uriToFilename(uri)
	if p.cfg.DiagnosticsExclusions.IgnoresAll(filename) {
		return []lsp.Diagnostic{}
	}
	// External nodes have no shared ParseResult; fused rules may Parse once via Content.
	return p.cfg.DiagnosticsExclusions.Filter(filename, p.analyseParsed(uri, filename, text, nodes, nil, parseErrors))
}

func (p *DiagnosticsProvider) analyseParsed(cacheKey, filename, text string, nodes []ast.Node, parsed *syntax.ParseResult, parseErrors []goparser.ParseError) []lsp.Diagnostic {
	if isPharArchivePath(filename) {
		return nil
	}
	var diagnostics []goparser.Diagnostic
	var positions sourcePositionMapper

	var source []byte
	if parsed != nil && parsed.File != nil && len(parsed.File.Source) == len(text) {
		source = parsed.File.Source
	} else {
		source = []byte(text)
	}
	defer sharedcache.DeleteCachedLines(source)

	// Run analysis rules (assignment-in-condition, empty statements, etc.)
	analysisCtx := p.cache.analysisContextForFile(p.idx, cacheKey, filename, text, nodes)
	analysisCtx.PHPVersion = p.cfg.PHPVersion
	analysisCtx.AnalysisLevel = p.cfg.AnalysisLevel
	analysisCtx.DisabledIssueCodes = p.cfg.disabledAnalysisIssueCodes()
	for _, issue := range analyse.FilterIssues(runAnalysisRulesForSource(filename, source, nodes, parsed, analysisCtx), p.cfg.DiagnosticsOverrides) {
		if positions.lineStarts == nil {
			positions = newSourcePositionMapper(text)
		}
		// nil source skips AsDiagnostic's per-issue rescan of the whole
		// document; the span comes from the mapper's line table instead.
		d := issue.AsDiagnostic(nil, "phpstrom")
		d.Span = positions.byteSpanFromRunePositions(issue.Line, issue.Column, issue.EndLine, issue.EndColumn)
		diagnostics = append(diagnostics, d)
	}

	if !p.cfg.DisabledAnalysis.Style && !isVendoredAnalysisPath(filename) {
		for _, issue := range style.FilterIssues(style.RunSelectedRules(filename, source, nodes, []string{"all"}), p.cfg.DiagnosticsOverrides) {
			if positions.lineStarts == nil {
				positions = newSourcePositionMapper(text)
			}
			d := issue.AsDiagnostic(nil, "phpstrom")
			d.Span = positions.byteSpanFromRunePositions(issue.Line, issue.Column, issue.EndLine, issue.EndColumn)
			diagnostics = append(diagnostics, d)
		}
	}

	if !p.cfg.DisabledAnalysis.SyntaxErrors {
		for _, pe := range parseErrors {
			diagnostics = append(diagnostics, pe.AsDiagnostic(filename, "phpstrom"))
		}
	}
	// A clean document has no spans or suppression targets. Keep the existing
	// non-nil empty result without scanning its text again for presentation.
	if len(diagnostics) == 0 {
		return []lsp.Diagnostic{}
	}
	if positions.lineStarts == nil {
		positions = newSourcePositionMapper(text)
	}
	goparser.Sort(diagnostics)
	diags := make([]lsp.Diagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		diags = append(diags, positions.toLSPDiagnostic(diagnostic))
	}
	diags = filterResolvedServiceMethodDiagnostics(filename, nodes, analysisCtx, diags)
	if len(diags) == 0 {
		return diags
	}
	return collectInlineDiagnosticSuppressions(text).filter(diags)
}

func (c Config) disabledAnalysisIssueCodes() map[string]bool {
	d := c.DisabledAnalysis
	disabled := make(map[string]bool)
	add := func(off bool, codes ...string) {
		if !off {
			return
		}
		for _, code := range codes {
			disabled[code] = true
		}
	}
	add(d.UndefinedSymbols, "Level0.Symbols", "Level2.MethodExistence", "Level7.MethodUnion")
	add(d.UndefinedVariables, "Level1.Variables")
	add(d.ClassModel, "Level0.ClassModel")
	add(d.InvalidCalls, "Level0.Invocation")
	add(d.Language, "Level0.Language")
	add(d.TypeErrors,
		"A.RETURN.TYPE", "A.RETURN.VOID", "A.RETURN.NEVER", "A.VOID.PURE",
		"A.PROP.TYPE", "A.ARG.TYPE", "A.ARG.COUNT",
		"Level0.PropertyCallableType",
		"A.ASSIGN.OP.INVALID", "A.BINARY.OP.INVALID",
		"Level2.PHPDocClass", "Level2.PHPDocParamName", "Level2.PHPDocParamType",
		"Level2.PHPDocPropertyType", "Level2.PHPDocReturnType",
		"Level2.PHPDocGenericLessTypes", "Level2.PHPDocGenericMoreTypes", "Level2.PHPDocNotGeneric", "Level2.PHPDocGenericNotSubtype",
		"Level6.MissingGenericType", "Level6.MissingIterableValueType",
		"Level6.MissingParameterType", "Level6.MissingReturnType", "Level6.MissingPropertyType",
		"Level2.MethodNonObject", "Level8.MethodNonObject",
	)
	add(d.MethodVisibility, "Level2.MethodVisibility")
	add(d.ThrowTypes, "Level3.ThrowType")
	add(d.Deprecated, "A.DEPRECATED.CALL")
	add(d.UnreachableCode, "Generic.CodeAnalysis.UnreachableCode")
	add(d.EmptyStatements, "Generic.CodeAnalysis.EmptyStatement")
	add(d.AssignmentInCondition, "Generic.CodeAnalysis.AssignmentInCondition")
	add(d.SideEffects, "PSR1.Files.SideEffects")
	if len(disabled) == 0 {
		return nil
	}
	return disabled
}

// lineColToRange retains the legacy point contract for callers that only have
// one-based line/column without an end span (tests and transitional paths).
func lineColToRange(line, col int) lsp.Range {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	pos := lsp.Position{
		Line:      uint32(line - 1),
		Character: uint32(col - 1),
	}
	return lsp.Range{Start: pos, End: pos}
}

type inlineDiagnosticSuppressions struct {
	ignoreLines map[uint32]struct{}
}

func collectInlineDiagnosticSuppressions(text string) inlineDiagnosticSuppressions {
	var suppressions inlineDiagnosticSuppressions
	var lineNo uint32
	for {
		// Skip every marker-free line in one pass over the prefix. Only
		// lines containing at least one '@' need case-folding and checks.
		marker := strings.IndexByte(text, '@')
		if marker < 0 {
			return suppressions
		}
		prefix := text[:marker]
		lineNo += uint32(strings.Count(prefix, "\n"))
		start := strings.LastIndexByte(prefix, '\n') + 1
		end := len(text)
		if newline := strings.IndexByte(text[marker:], '\n'); newline >= 0 {
			end = marker + newline
		}
		lower := strings.ToLower(text[start:end])
		ignoreLine := strings.Contains(lower, "@phpstan-ignore-line") ||
			strings.Contains(lower, "@psalm-suppress") ||
			strings.Contains(lower, "@phpcs:ignore")
		ignoreNext := strings.Contains(lower, "@phpstan-ignore-next-line") ||
			strings.Contains(lower, "@psalm-suppress-next-line")
		if ignoreLine || ignoreNext {
			if suppressions.ignoreLines == nil {
				suppressions.ignoreLines = make(map[uint32]struct{})
			}
			if ignoreLine {
				suppressions.ignoreLines[lineNo] = struct{}{}
			}
			if ignoreNext {
				suppressions.ignoreLines[lineNo+1] = struct{}{}
			}
		}
		if end == len(text) {
			return suppressions
		}
		text = text[end+1:]
		lineNo++
	}
}

func (s inlineDiagnosticSuppressions) filter(diags []lsp.Diagnostic) []lsp.Diagnostic {
	if len(s.ignoreLines) == 0 || len(diags) == 0 {
		return diags
	}
	filtered := diags[:0]
	for _, diag := range diags {
		if _, ok := s.ignoreLines[diag.Range.Start.Line]; ok {
			continue
		}
		filtered = append(filtered, diag)
	}
	return filtered
}

// isPharArchivePath reports whether path is a .phar package. A .phar is a
// packaged distributable (a PHP stub followed by a compiled/serialized
// manifest and file contents section that is binary, not PHP source) - it
// is never meant to be hand-edited, and once the lexer runs past the stub
// into the binary section every subsequent "token" is garbage. Reporting
// syntax errors or style issues there is pure noise: a single vendored
// .phar (e.g. phpstan.phar) can produce hundreds of meaningless
// "Parser.ExpectedToken" diagnostics with no actionable content.
func isPharArchivePath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".phar")
}

func isVendoredAnalysisPath(path string) bool {
	if path == "" {
		return false
	}
	normalized := strings.ReplaceAll(path, "\\", "/")
	for _, segment := range strings.Split(normalized, "/") {
		if segment == "vendor" {
			return true
		}
	}
	return false
}

// uriToFilename strips the file:// scheme for display in issue messages.
func uriToFilename(uri string) string {
	const prefix = "file://"
	if len(uri) > len(prefix) {
		return uri[len(prefix):]
	}
	return uri
}
