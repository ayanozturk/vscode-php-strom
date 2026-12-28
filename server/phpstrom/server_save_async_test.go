package phpstrom

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

// Hold an actual save analysis inside the worker until the test has driven
// other framed messages through the transport.
func blockedSaveWire(t *testing.T, blockedURI string) (*saveWire, <-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var once, holdOnce sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	client := newSaveWireWithSetup(t, "", func(s *Server) {
		s.handler.idx.IndexDocument("file:///save-wire/Other.php", "<?php\nclass Other {}")
		s.analyseSave = func(work *saveDiagnosticsWork) ([]lsp.Diagnostic, func(bool)) {
			if work.document.URI == blockedURI {
				holdOnce.Do(func() {
					close(started)
					<-release
				})
			}
			return work.provider.AnalyseForSave(work.document.URI, work.document.Text)
		}
	})
	return client, started, unblock
}

func waitForSaveWorker(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("save analysis did not start off dispatch")
	}
}

func TestSaveWireDoesNotBlockForegroundAndDropsReopenedSnapshot(t *testing.T) {
	const uri = "file:///save-wire/Old.php"
	const other = "file:///save-wire/Other.php"
	const invalid = "<?php\nfunction broken( {\n"

	client, started, unblock := blockedSaveWire(t, uri)
	client.open(uri, invalid)
	client.open(other, "<?php\nclass Other {}")
	client.send(0, "textDocument/didSave", wireDocument(uri))
	waitForSaveWorker(t, started)

	client.send(1, "textDocument/documentSymbol", wireDocument(other))
	msg := client.next()
	if msg.ID != 1 {
		t.Fatalf("foreground response did not precede held save: %+v", msg)
	}
	symbols := wireDecode[[]lsp.DocumentSymbol](t, msg.Result)
	if len(symbols) != 1 || symbols[0].Name != "Other" {
		t.Fatalf("unexpected foreground response: %+v", symbols)
	}

	client.send(0, "textDocument/didClose", wireDocument(uri))
	client.open(uri, invalid) // Same text and version, different open session.
	client.send(2, "textDocument/documentSymbol", wireDocument(other))
	msg = client.next()
	if msg.Method != "textDocument/publishDiagnostics" {
		t.Fatalf("expected close to clear diagnostics before foreground barrier: %+v", msg)
	}
	clear := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
	if clear.URI != uri || clear.Diagnostics == nil || len(clear.Diagnostics) != 0 {
		t.Fatalf("invalid close clear: %+v", clear)
	}
	if msg := client.next(); msg.ID != 2 {
		t.Fatalf("reopen was not processed: %+v", msg)
	}
	unblock()
	msg = client.next()
	if msg.Method != "phpstrom/saveAnalysisFinished" {
		t.Fatalf("old save published after close and same-version reopen: %+v", msg)
	}
	ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
	if ack.URI != uri || ack.Published {
		t.Fatalf("expected exactly one dropped old save completion: %+v", ack)
	}
	if extra := client.finish(); len(extra) != 0 {
		t.Fatalf("unexpected extra notifications: %+v", extra)
	}
}

func TestSaveWireConfigurationChange(t *testing.T) {
	const uri = "file:///save-wire/Config.php"
	for _, scenario := range []struct {
		name     string
		settings map[string]any
		drop     bool
	}{
		{"diagnostics disabled", map[string]any{"diagnostics": map[string]any{"enable": false}}, true},
		{"format only", map[string]any{"format": map[string]any{"tabSize": 2}}, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			client, started, unblock := blockedSaveWire(t, uri)
			client.open(uri, "<?php\nfunction broken( {\n")
			client.send(0, "textDocument/didSave", wireDocument(uri))
			waitForSaveWorker(t, started)
			client.send(0, "workspace/didChangeConfiguration", map[string]any{"settings": scenario.settings})
			client.send(1, "textDocument/documentSymbol", wireDocument(uri))

			published, acknowledged, answered, scanFinished := false, false, false, !scenario.drop
			for !acknowledged || !answered || !scanFinished {
				msg := client.next()
				switch {
				case msg.Method == "phpstrom/workspaceDiagnosticsStarted" && scenario.drop:
				case msg.Method == "phpstrom/workspaceDiagnosticsFinished" && !scanFinished:
					scanFinished = true
				case msg.ID == 1 && !answered:
					answered = true
					unblock()
				case msg.Method == "textDocument/publishDiagnostics" && !scenario.drop && !published:
					d := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
					if d.URI != uri || len(d.Diagnostics) == 0 {
						t.Fatalf("unexpected diagnostics: %+v", d)
					}
					published = true
				case msg.Method == "phpstrom/saveAnalysisFinished" && !acknowledged:
					ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
					if ack.URI != uri || ack.Published != !scenario.drop || ack.Published != published {
						t.Fatalf("unexpected save acknowledgement: %+v", ack)
					}
					acknowledged = true
				default:
					t.Fatalf("unexpected frame after configuration change: %+v", msg)
				}
			}
			if extra := client.finish(); len(extra) != 0 {
				t.Fatalf("unexpected extra notifications: %+v", extra)
			}
		})
	}
}

func TestSaveWireBackpressurePreservesEveryCompletion(t *testing.T) {
	const held = "file:///save-wire/Held.php"
	client, started, unblock := blockedSaveWire(t, held)
	client.open(held, "<?php\nclass Held {}")
	client.send(0, "textDocument/didSave", wireDocument(held))
	waitForSaveWorker(t, started)

	var overflow string
	for i := 0; i <= saveDiagnosticsQueueSize; i++ {
		overflow = fmt.Sprintf("file:///save-wire/Burst%d.php", i)
		client.open(overflow, fmt.Sprintf("<?php\nclass Burst%d {}", i))
		client.send(0, "textDocument/didSave", wireDocument(overflow))
	}

	if msg := client.next(); msg.Method != "textDocument/publishDiagnostics" ||
		wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params).URI != overflow {
		t.Fatalf("overflow save must publish while older queued saves wait: %+v", msg)
	}
	msg := client.next()
	ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
	if msg.Method != "phpstrom/saveAnalysisFinished" || ack.URI != overflow || !ack.Published {
		t.Fatalf("invalid overflow save acknowledgement: %+v", msg)
	}
	unblock()

	publications := map[string]bool{overflow: true}
	completed := map[string]bool{overflow: true}
	for _, msg := range client.finish() {
		switch msg.Method {
		case "textDocument/publishDiagnostics":
			uri := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params).URI
			if publications[uri] {
				t.Fatalf("duplicate publication for %s", uri)
			}
			publications[uri] = true
		case "phpstrom/saveAnalysisFinished":
			ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
			if completed[ack.URI] || !publications[ack.URI] || !ack.Published {
				t.Fatalf("unexpected completion: %+v", ack)
			}
			completed[ack.URI] = true
		default:
			t.Fatalf("unexpected frame while draining: %+v", msg)
		}
	}
	if len(completed) != saveDiagnosticsQueueSize+2 || len(publications) != len(completed) {
		t.Fatalf("EOF did not drain every accepted save: %d pubs, %d completions", len(publications), len(completed))
	}
}
