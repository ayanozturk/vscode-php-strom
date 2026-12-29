package phpstrom

import (
	"time"

	"github.com/ayanozturk/vscode-php-strom/lsp"
	"github.com/ayanozturk/vscode-php-strom/providers"
)

const saveDiagnosticsQueueSize = 8

type saveDiagnosticsWork struct {
	document Document
	provider *providers.DiagnosticsProvider
	started  time.Time
	revision uint64
}

// Membership and ordering are guarded by dispatchMu. Only the worker removes
// the front snapshot; dispatch may replace an older queued save for the same
// URI. In-flight work is never mutated.
type saveDiagnosticsQueue struct {
	pending []*saveDiagnosticsWork
	wake    chan struct{}
}

func (q *saveDiagnosticsQueue) remove(i int) *saveDiagnosticsWork {
	work := q.pending[i]
	copy(q.pending[i:], q.pending[i+1:])
	last := len(q.pending) - 1
	q.pending[last] = nil
	q.pending = q.pending[:last]
	return work
}

func (q *saveDiagnosticsQueue) removeURI(uri string) *saveDiagnosticsWork {
	for i, queued := range q.pending {
		if queued.document.URI == uri {
			return q.remove(i)
		}
	}
	return nil
}

func (q *saveDiagnosticsQueue) enqueue(work *saveDiagnosticsWork) (replaced *saveDiagnosticsWork, accepted bool) {
	replaced = q.removeURI(work.document.URI)
	if len(q.pending) == saveDiagnosticsQueueSize {
		return nil, false
	}
	// Append, rather than replacing in place, to preserve order relative to
	// other queued files. A repeated save cannot crowd out distinct files.
	q.pending = append(q.pending, work)
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return replaced, true
}

// startSaveDiagnostics owns a single worker for the lifetime of the transport.
// EOF drains the finite queue so each accepted save gets its completion.
func (s *Server) startSaveDiagnostics() func() {
	queue := &saveDiagnosticsQueue{
		pending: make([]*saveDiagnosticsWork, 0, saveDiagnosticsQueueSize),
		wake:    make(chan struct{}, 1),
	}
	s.saveDiagnostics = queue
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range queue.wake {
			for {
				s.dispatchMu.Lock()
				if len(queue.pending) == 0 {
					s.dispatchMu.Unlock()
					break
				}
				work := queue.remove(0)
				s.dispatchMu.Unlock()
				s.handler.runSavedDiagnostics(work)
			}
		}
	}()
	return func() {
		close(queue.wake)
		<-done
		s.saveDiagnostics = nil
	}
}

// invalidateSavedDiagnostics runs in dispatch order. Discard obsolete queued
// work now so it cannot force a later, unrelated save into synchronous
// backpressure. In-flight work remains immutable and acknowledges itself.
func (h *Handler) invalidateSavedDiagnostics(uri string) {
	if h.pendingSaveDiagnostics[uri] == nil {
		return
	}
	delete(h.pendingSaveDiagnostics, uri)
	if queue := h.srv.saveDiagnostics; queue != nil {
		if work := queue.removeURI(uri); work != nil {
			h.completeSavedDiagnostics(work, time.Now(), nil, nil, false)
		}
	}
}

// invalidateSaveDiagnosticsRevision runs in dispatch order when the diagnostic
// settings or workspace changes. Queued snapshots all belong to the old
// revision; let the next live save use their capacity instead of falling back
// to synchronous diagnostics. In-flight work still completes on its own.
func (h *Handler) invalidateSaveDiagnosticsRevision() {
	h.saveDiagnosticsRevision++
	clear(h.pendingSaveDiagnostics)
	if queue := h.srv.saveDiagnostics; queue != nil {
		started := time.Now()
		for _, work := range queue.pending {
			h.completeSavedDiagnostics(work, started, nil, nil, false)
		}
		clear(queue.pending)
		queue.pending = queue.pending[:0]
	}
}

func (h *Handler) saveDocument(doc Document, started time.Time) {
	// Workspace navigation must see the new disk snapshot before the next
	// request. Leave index writes in dispatch order; only analysis moves.
	h.runDocumentAnalysis(func() { h.indexDocument(doc.URI, doc.Text) })
	if queue := h.srv.saveDiagnostics; queue != nil {
		h.runtimeMu.RLock()
		provider := h.prov.Diagnostics
		h.runtimeMu.RUnlock()
		work := &saveDiagnosticsWork{document: doc, provider: provider, started: started, revision: h.saveDiagnosticsRevision}
		replaced, accepted := queue.enqueue(work)
		if accepted {
			h.pendingSaveDiagnostics[doc.URI] = work
			if replaced != nil {
				h.completeSavedDiagnostics(replaced, time.Now(), nil, nil, false)
			}
			return
		}
		// Under distinct-file burst load, backpressure instead of retaining
		// an unbounded set of saved texts or silently dropping diagnostics.
		delete(h.pendingSaveDiagnostics, doc.URI)
	}
	published := false
	h.runDocumentAnalysis(func() {
		published = h.publishDiagnostics(doc.URI, doc.Text, doc.Version)
	})
	h.finishSavedDiagnostics(doc, started, published)
}

func (h *Handler) runSavedDiagnostics(work *saveDiagnosticsWork) {
	doc := work.document
	started := time.Now()

	for attempt := 0; ; attempt++ {
		h.srv.dispatchMu.Lock()
		if !h.isCurrentSave(work) {
			h.completeSavedDiagnostics(work, started, nil, nil, false)
			h.srv.dispatchMu.Unlock()
			return
		}
		revision := h.idx.ExportedSemanticRevision()
		h.srv.dispatchMu.Unlock()

		var diagnostics []lsp.Diagnostic
		var commit func(bool)
		h.runDocumentAnalysis(func() {
			if h.srv.analyseSave != nil {
				diagnostics, commit = h.srv.analyseSave(work)
			} else {
				diagnostics, commit = work.provider.AnalyseForSave(doc.URI, doc.Text)
			}
		})

		h.srv.dispatchMu.Lock()
		current := h.isCurrentSave(work)
		projectChanged := current && revision != h.idx.ExportedSemanticRevision()
		if projectChanged && attempt == 0 {
			// A different file can be saved and indexed while this
			// analysis runs. Retry once without holding dispatch; do
			// not let continuous workspace edits stall the save queue.
			if commit != nil {
				commit(false)
			}
			h.srv.dispatchMu.Unlock()
			continue
		}
		h.completeSavedDiagnostics(work, started, diagnostics, commit, current && !projectChanged)
		h.srv.dispatchMu.Unlock()
		return
	}
}

// completeSavedDiagnostics runs with dispatchMu held.
func (h *Handler) completeSavedDiagnostics(work *saveDiagnosticsWork, started time.Time, diagnostics []lsp.Diagnostic, commit func(bool), published bool) {
	doc := work.document
	if h.pendingSaveDiagnostics[doc.URI] == work {
		delete(h.pendingSaveDiagnostics, doc.URI)
	}
	if commit != nil {
		h.runtimeMu.RLock()
		sameProvider := h.prov.Diagnostics == work.provider
		h.runtimeMu.RUnlock()
		commit(published && sameProvider)
	}
	if published {
		h.notifyDiagnostics(doc.URI, diagnostics)
	}
	h.trace.record(EditorTraceEvent{
		Operation: "diagnostics_publication", Outcome: saveDiagnosticsOutcome(published),
		URI: doc.URI, Version: doc.Version, DurationMicros: time.Since(started).Microseconds(),
	})
	h.finishSavedDiagnostics(doc, work.started, published)
}

func (h *Handler) isCurrentSave(work *saveDiagnosticsWork) bool {
	// The pointer identifies one particular save; matching text and version
	// alone could accept an earlier save after a close/reopen.
	return h.pendingSaveDiagnostics[work.document.URI] == work && work.revision == h.saveDiagnosticsRevision
}

func (h *Handler) finishSavedDiagnostics(doc Document, started time.Time, published bool) {
	h.srv.Notify("phpstrom/saveAnalysisFinished", saveAnalysisFinishedParams{
		URI: doc.URI, Published: published,
	})
	h.trace.record(EditorTraceEvent{
		Operation: "save_analysis", Outcome: saveDiagnosticsOutcome(published),
		URI: doc.URI, Version: doc.Version, DurationMicros: time.Since(started).Microseconds(),
	})
}

func saveDiagnosticsOutcome(published bool) string {
	if published {
		return "published"
	}
	return "stale_dropped"
}
