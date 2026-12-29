package phpstrom

import (
	"reflect"
	"testing"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func saveWireReadDiagnostics(t *testing.T, c *saveWire, uri string) []lsp.Diagnostic {
	t.Helper()
	msg := c.next()
	if msg.Method != "textDocument/publishDiagnostics" {
		t.Fatalf("expected diagnostics, got %+v", msg)
	}
	p := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
	if p.URI != uri || p.Diagnostics == nil {
		t.Fatalf("unexpected publication: %+v", p)
	}
	msg = c.next()
	if msg.Method != "phpstrom/saveAnalysisFinished" {
		t.Fatalf("expected completion, got %+v", msg)
	}
	a := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
	if a.URI != uri || !a.Published {
		t.Fatalf("unexpected completion: %+v", a)
	}
	return p.Diagnostics
}

func TestSaveWireEditorConfigKeepsDiagnosticsCache(t *testing.T) {
	const uri = "file:///save-wire/PreserveWarm.php"
	const body = "<?php\nfunction preserveWarm(int $n): int { return 'bad'; }\n"

	var h *Handler
	c := newSaveWireWithSetup(t, "", func(s *Server) { h = s.handler })
	c.open(uri, body)
	completion := lsp.CompletionParams{TextDocument: lsp.TextDocumentIdentifier{URI: uri}, Position: lsp.Position{Line: 1, Character: 0}}
	c.send(1, "textDocument/completion", completion)
	oldCompletions := wireDecode[[]lsp.CompletionItem](t, c.next().Result)
	if len(oldCompletions) < 2 {
		t.Fatalf("expected multiple completion items, got %d", len(oldCompletions))
	}
	c.send(0, "textDocument/didSave", wireDocument(uri))
	oldDiagnostics := saveWireReadDiagnostics(t, c, uri)
	before := h.EditorTrace().Cache
	if before.ParseMisses == 0 || before.SemanticMisses == 0 {
		t.Fatalf("expected a warm cache after first save: %+v", before)
	}

	c.send(0, "workspace/didChangeConfiguration", map[string]any{"settings": map[string]any{
		"completion": map[string]any{"maxItems": 1},
		"format":     map[string]any{"tabSize": 2},
	}})
	c.send(2, "textDocument/completion", completion)
	if got := wireDecode[[]lsp.CompletionItem](t, c.next().Result); len(got) != 1 {
		t.Fatalf("new editor configuration not applied: got %d completion items", len(got))
	}
	c.send(0, "textDocument/didSave", wireDocument(uri))
	if got := saveWireReadDiagnostics(t, c, uri); !reflect.DeepEqual(got, oldDiagnostics) {
		t.Fatalf("editor settings changed diagnostics: before %+v, after %+v", oldDiagnostics, got)
	}
	after := h.EditorTrace().Cache
	if after.ParseHits != before.ParseHits+1 || after.SemanticHits != before.SemanticHits+1 ||
		after.ParseMisses != before.ParseMisses || after.SemanticMisses != before.SemanticMisses {
		t.Fatalf("editor settings discarded compatible snapshots: before %+v, after %+v", before, after)
	}

	c.send(0, "workspace/didChangeConfiguration", map[string]any{"settings": map[string]any{
		"diagnostics": map[string]any{"analysis": map[string]any{"level": 0}},
	}})
	for {
		msg := c.next()
		if msg.Method == "phpstrom/workspaceDiagnosticsFinished" {
			break
		}
		if msg.Method != "phpstrom/workspaceDiagnosticsStarted" && msg.Method != "phpstrom/workspaceDiagnosticsProgress" && msg.Method != "textDocument/publishDiagnostics" {
			t.Fatalf("unexpected diagnostics settings change frame: %+v", msg)
		}
	}
	c.send(0, "textDocument/didSave", wireDocument(uri))
	if got := saveWireReadDiagnostics(t, c, uri); len(got) != 0 {
		t.Fatalf("level 0 diagnostics included prior level findings: %+v", got)
	}
	if extra := c.finish(); len(extra) != 0 {
		t.Fatalf("unexpected extra frames: %+v", extra)
	}
}

func TestSaveWireEditorConfigLetsInFlightSaveWarmCache(t *testing.T) {
	const uri = "file:///save-wire/WarmDuringConfig.php"
	const text = "<?php\nfunction warmDuringConfig(int $n): int { return $n; }"
	started, release := make(chan struct{}), make(chan struct{})
	var handler *Handler
	var blocked bool
	c := newSaveWireWithSetup(t, "", func(s *Server) {
		handler = s.handler
		s.analyseSave = func(w *saveDiagnosticsWork) ([]lsp.Diagnostic, func(bool)) {
			if !blocked {
				blocked = true
				close(started)
				select {
				case <-release:
				case <-t.Context().Done():
				}
			}
			return w.provider.AnalyseForSave(w.document.URI, w.document.Text)
		}
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	c.open(uri, text)
	c.send(0, "textDocument/didSave", wireDocument(uri))
	waitForSaveWorker(t, started)
	c.send(0, "workspace/didChangeConfiguration", map[string]any{"settings": map[string]any{
		"format": map[string]any{"tabSize": 2},
	}})
	c.send(1, "textDocument/documentSymbol", wireDocument(uri))
	if msg := c.next(); msg.ID != 1 {
		t.Fatalf("expected foreground response before held save: %+v", msg)
	}
	close(release)
	first := saveWireReadDiagnostics(t, c, uri)
	before := handler.EditorTrace().Cache
	c.send(0, "textDocument/didSave", wireDocument(uri))
	second := saveWireReadDiagnostics(t, c, uri)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("same save changed diagnostics: %+v != %+v", first, second)
	}
	after := handler.EditorTrace().Cache
	if before.ParseMisses != 1 || before.SemanticMisses != 1 ||
		after.ParseHits != before.ParseHits+1 || after.SemanticHits != before.SemanticHits+1 ||
		after.ParseMisses != before.ParseMisses || after.SemanticMisses != before.SemanticMisses {
		t.Fatalf("in-flight save did not warm the live cache: before %+v, after %+v", before, after)
	}
	if extra := c.finish(); len(extra) != 0 {
		t.Fatalf("unexpected extra frames: %+v", extra)
	}
}

func TestSaveWireDiscoveryConfigDiscardOldSnapshots(t *testing.T) {
	const uri = "file:///save-wire/Discovery.php"
	const text = "<?php\nfunction discovery(int $n): int { return $n; }"
	cases := []struct {
		name     string
		settings map[string]any
	}{
		{"associations", map[string]any{"files": map[string]any{"associations": []string{"**/*.phtml"}}}},
		{"exclude", map[string]any{"files": map[string]any{"exclude": []string{"**/old/**"}}}},
		{"size", map[string]any{"files": map[string]any{"maxSize": 50_000}}},
		{"include paths", map[string]any{"environment": map[string]any{"includePaths": []string{"include"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var h *Handler
			c := newSaveWireWithSetup(t, "", func(s *Server) { h = s.handler })
			c.open(uri, text)
			c.send(0, "textDocument/didSave", wireDocument(uri))
			want := saveWireReadDiagnostics(t, c, uri)
			c.send(0, "workspace/didChangeConfiguration", map[string]any{"settings": tc.settings})
			c.send(0, "textDocument/didSave", wireDocument(uri))
			if got := saveWireReadDiagnostics(t, c, uri); !reflect.DeepEqual(got, want) {
				t.Fatalf("discovery settings unexpectedly changed the open-file diagnostic result: %+v", got)
			}
			trace := h.EditorTrace().Cache
			if trace.ParseMisses != 1 || trace.SemanticMisses != 1 || trace.ParseHits != 0 || trace.SemanticHits != 0 {
				t.Fatalf("discovery changes must retain existing cache invalidation: %+v", trace)
			}
			if extra := c.finish(); len(extra) != 0 {
				t.Fatalf("unexpected discovery settings change frames: %+v", extra)
			}
		})
	}
}
