package providers

import "github.com/ayanozturk/vscode-php-strom/lsp"

// AnalyseForSave analyses an immutable save snapshot. The caller must invoke
// finish once, under its document-lifecycle guard: only a still-current save
// may warm the interactive cache. Existing immutable snapshots can be reused
// without placing in-flight results into the interactive cache.
func (p *DiagnosticsProvider) AnalyseForSave(uri, text string) (diagnostics []lsp.Diagnostic, finish func(current bool)) {
	cache := p.cache
	if cache == nil {
		return p.AnalyseTransient(uri, text), nil
	}
	local := newSemanticDocumentCache()
	cache.mu.RLock()
	initial, ok := cache.byURI[uri]
	if ok && initial.text == text {
		local.byURI[uri] = initial
	}
	if analysis, ok := cache.analysis[uri]; ok && analysis.text == text {
		local.analysis[uri] = analysis
	}
	cache.mu.RUnlock()

	provider := *p
	provider.cache = local
	diagnostics = provider.Analyse(uri, text)
	result, parsed := local.byURI[uri]
	analysis, hasAnalysis := local.analysis[uri]
	return diagnostics, func(current bool) {
		adopted := false
		if current && parsed {
			cache.mu.Lock()
			active, activeOK := cache.analysis[uri]
			// A concurrent foreground lookup may already have built newer
			// facts for this text. Don't replace them with older save facts.
			if !activeOK || active.text != text ||
				(hasAnalysis && active.semanticRevision <= analysis.semanticRevision) {
				cache.byURI[uri] = result
				if hasAnalysis {
					cache.analysis[uri] = analysis
				} else {
					delete(cache.analysis, uri)
				}
				adopted = true
			}
			cache.mu.Unlock()
		}
		if !adopted && result.parsed != nil && result.parsed != initial.parsed {
			// Only release a fresh result that was never shared.
			result.parsed.Release()
		}
		trace := local.traceSnapshot()
		cache.trace.parseHits.Add(trace.ParseHits)
		cache.trace.parseMisses.Add(trace.ParseMisses)
		cache.trace.semanticHits.Add(trace.SemanticHits)
		cache.trace.semanticMisses.Add(trace.SemanticMisses)
	}
}
