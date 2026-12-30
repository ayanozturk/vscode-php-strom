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

func TestSaveWireCoalescesRepeatedQueuedSnapshots(t *testing.T) {
	const held = "file:///save-wire/Held.php"
	const repeated = "file:///save-wire/Repeated.php"
	const separate = "file:///save-wire/Separate.php"
	const foreground = "file:///save-wire/Other.php"
	const staleSaves = 2 * saveDiagnosticsQueueSize

	client, started, unblock := blockedSaveWire(t, held)
	client.open(held, "<?php\nclass Held {}")
	client.open(repeated, "<?php\nfunction broken( {\n")
	client.open(separate, "<?php\nclass Separate {}")
	client.open(foreground, "<?php\nclass Other {}")
	client.send(0, "textDocument/didSave", wireDocument(held))
	waitForSaveWorker(t, started)

	client.send(0, "textDocument/didSave", wireDocument(repeated))
	client.send(0, "textDocument/didSave", wireDocument(separate))
	for i := 1; i < staleSaves; i++ {
		client.send(0, "textDocument/didSave", wireDocument(repeated))
	}
	client.send(0, "textDocument/didChange", lsp.DidChangeTextDocumentParams{
		TextDocument:   lsp.VersionedTextDocumentIdentifier{URI: repeated, Version: 2},
		ContentChanges: []lsp.TextDocumentContentChangeEvent{{Text: "<?php\nclass Latest {}"}},
	})
	client.send(0, "textDocument/didSave", wireDocument(repeated))
	client.send(1, "textDocument/documentSymbol", wireDocument(foreground))

	dropped := 0
	for {
		frame := client.next()
		if frame.ID == 1 {
			symbols := wireDecode[[]lsp.DocumentSymbol](t, frame.Result)
			if len(symbols) != 1 || symbols[0].Name != "Other" {
				t.Fatalf("unexpected foreground response: %+v", symbols)
			}
			break
		}
		if frame.Method != "phpstrom/saveAnalysisFinished" {
			t.Fatalf("a superseded save ran synchronously during the burst: %+v", frame)
		}
		ack := wireDecode[saveAnalysisFinishedParams](t, frame.Params)
		if ack.URI != repeated || ack.Published {
			t.Fatalf("unexpected early acknowledgement: %+v", ack)
		}
		dropped++
	}
	if dropped != staleSaves {
		t.Fatalf("got %d superseded acknowledgements, want %d", dropped, staleSaves)
	}

	unblock()
	published, completed := map[string]bool{}, map[string]bool{}
	var order []string
	for _, frame := range client.finish() {
		switch frame.Method {
		case "textDocument/publishDiagnostics":
			result := wireDecode[lsp.PublishDiagnosticsParams](t, frame.Params)
			if published[result.URI] || len(result.Diagnostics) != 0 {
				t.Fatalf("unexpected duplicate or stale publication: %+v", result)
			}
			published[result.URI] = true
			order = append(order, result.URI)
		case "phpstrom/saveAnalysisFinished":
			ack := wireDecode[saveAnalysisFinishedParams](t, frame.Params)
			if completed[ack.URI] || !ack.Published || !published[ack.URI] {
				t.Fatalf("unexpected completion: %+v", ack)
			}
			completed[ack.URI] = true
		default:
			t.Fatalf("unexpected frame: %+v", frame)
		}
	}
	if len(order) != 3 || order[0] != held || order[1] != separate || order[2] != repeated || len(completed) != 3 {
		t.Fatalf("expected three FIFO publications and matching acknowledgements, got %v and %v", order, completed)
	}
}

// Invalidated saves must release queue capacity without waiting for unrelated
// in-flight analysis, or the next live save falls back to blocking dispatch.
func TestSaveWireInvalidatedSnapshotsFreeQueueCapacity(t *testing.T) {
	const held = "file:///save-wire/Held.php"
	const live = "file:///save-wire/Live.php"
	const foreground = "file:///save-wire/Other.php"
	client, started, unblock := blockedSaveWire(t, held)
	client.open(held, "<?php\nclass Held {}")
	client.open(live, "<?php\nclass Live {}")
	client.open(foreground, "<?php\nclass Other {}")
	client.send(0, "textDocument/didSave", wireDocument(held))
	waitForSaveWorker(t, started)

	stale := map[string]bool{}
	for i := 0; i < saveDiagnosticsQueueSize; i++ {
		uri := fmt.Sprintf("file:///save-wire/Stale%d.php", i)
		stale[uri] = false
		client.open(uri, "<?php\nfunction broken( {\n")
		client.send(0, "textDocument/didSave", wireDocument(uri))
	}
	closes := map[string]bool{}
	for i := 0; i < saveDiagnosticsQueueSize; i++ {
		uri := fmt.Sprintf("file:///save-wire/Stale%d.php", i)
		if i%2 == 0 {
			closes[uri] = false
			client.send(0, "textDocument/didClose", wireDocument(uri))
		} else {
			client.send(0, "textDocument/didChange", lsp.DidChangeTextDocumentParams{
				TextDocument:   lsp.VersionedTextDocumentIdentifier{URI: uri, Version: 2},
				ContentChanges: []lsp.TextDocumentContentChangeEvent{{Text: "<?php\nclass Edited {}"}},
			})
		}
	}
	client.send(0, "textDocument/didSave", wireDocument(live))
	client.send(1, "textDocument/documentSymbol", wireDocument(foreground))

	for {
		msg := client.next()
		if msg.ID == 1 {
			symbols := wireDecode[[]lsp.DocumentSymbol](t, msg.Result)
			if len(symbols) != 1 || symbols[0].Name != "Other" {
				t.Fatalf("unexpected foreground response: %+v", symbols)
			}
			break
		}
		switch msg.Method {
		case "textDocument/publishDiagnostics":
			result := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
			seen, wasClosed := closes[result.URI]
			if !wasClosed || seen || result.Diagnostics == nil || len(result.Diagnostics) != 0 {
				t.Fatalf("save analysis ran synchronously or published stale diagnostics: %+v", result)
			}
			closes[result.URI] = true
		case "phpstrom/saveAnalysisFinished":
			ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
			seen, wasStale := stale[ack.URI]
			if !wasStale || seen || ack.Published {
				t.Fatalf("unexpected completion before the held worker resumed: %+v", ack)
			}
			stale[ack.URI] = true
		default:
			t.Fatalf("unexpected frame before foreground response: %+v", msg)
		}
	}
	for uri, seen := range stale {
		if !seen {
			t.Fatalf("invalidated save was not acknowledged promptly: %s", uri)
		}
	}
	for uri, seen := range closes {
		if !seen {
			t.Fatalf("close did not clear diagnostics: %s", uri)
		}
	}

	unblock()
	remaining := client.finish()
	if len(remaining) != 4 {
		t.Fatalf("expected two live publications and completions, got %+v", remaining)
	}
	for i, uri := range []string{held, live} {
		pub, done := remaining[2*i], remaining[2*i+1]
		if pub.Method != "textDocument/publishDiagnostics" || wireDecode[lsp.PublishDiagnosticsParams](t, pub.Params).URI != uri {
			t.Fatalf("unexpected FIFO publication for %s: %+v", uri, pub)
		}
		ack := wireDecode[saveAnalysisFinishedParams](t, done.Params)
		if done.Method != "phpstrom/saveAnalysisFinished" || ack.URI != uri || !ack.Published {
			t.Fatalf("unexpected live completion for %s: %+v", uri, done)
		}
	}
}

func TestSaveWireDiagnosticSettingsFreeQueueCapacity(t *testing.T) {
	const held = "file:///save-wire/Held.php"
	const live = "file:///save-wire/Live.php"
	const foreground = "file:///save-wire/Other.php"
	client, started, unblock := blockedSaveWire(t, held)
	client.open(held, "<?php\nclass Held {}")
	client.open(foreground, "<?php\nclass Other {}")
	client.send(0, "textDocument/didSave", wireDocument(held))
	waitForSaveWorker(t, started)

	stale := make([]string, saveDiagnosticsQueueSize)
	for i := range stale {
		stale[i] = fmt.Sprintf("file:///save-wire/OldSettings%d.php", i)
		client.open(stale[i], fmt.Sprintf("<?php\nclass OldSettings%d {}", i))
		client.send(0, "textDocument/didSave", wireDocument(stale[i]))
	}
	client.send(0, "workspace/didChangeConfiguration", map[string]any{"settings": map[string]any{
		"format": map[string]any{"tabSize": 2},
	}})
	client.send(1, "textDocument/documentSymbol", wireDocument(foreground))
	if msg := client.next(); msg.ID != 1 {
		t.Fatalf("format-only change invalidated queued save: %+v", msg)
	}

	client.send(0, "workspace/didChangeConfiguration", map[string]any{"settings": map[string]any{
		"diagnostics": map[string]any{"analysis": map[string]any{"level": 3}},
	}})
	// Let the independent settings-triggered workspace scan complete first,
	// without releasing the save worker. The live file is not in that scan.
	dropped := 0
	checkEarlyFrame := func(msg saveWireMessage) {
		t.Helper()
		if msg.Method != "phpstrom/saveAnalysisFinished" {
			t.Fatalf("obsolete settings blocked dispatch or published stale diagnostics: %+v", msg)
		}
		ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
		if dropped == len(stale) || ack.URI != stale[dropped] || ack.Published {
			t.Fatalf("unexpected completion before the held worker resumed: %+v", ack)
		}
		dropped++
	}
	scanFinished := false
	for !scanFinished {
		switch msg := client.next(); msg.Method {
		case "phpstrom/workspaceDiagnosticsStarted", "phpstrom/workspaceDiagnosticsProgress":
		case "phpstrom/workspaceDiagnosticsFinished":
			scanFinished = true
		default:
			checkEarlyFrame(msg)
		}
	}

	client.open(live, "<?php\nfunction liveError(): int { return 'bad'; }")
	client.send(0, "textDocument/didSave", wireDocument(live))
	client.send(2, "textDocument/documentSymbol", wireDocument(foreground))
	for {
		msg := client.next()
		if msg.ID == 2 {
			symbols := wireDecode[[]lsp.DocumentSymbol](t, msg.Result)
			if len(symbols) != 1 || symbols[0].Name != "Other" {
				t.Fatalf("unexpected foreground response: %+v", symbols)
			}
			break
		}
		checkEarlyFrame(msg)
	}
	if dropped != len(stale) {
		t.Fatalf("acknowledged %d obsolete queued saves, want %d", dropped, len(stale))
	}

	unblock()
	remaining := client.finish()
	if len(remaining) != 3 {
		t.Fatalf("expected one dropped in-flight save, then one live publication and completion: %+v", remaining)
	}
	old := wireDecode[saveAnalysisFinishedParams](t, remaining[0].Params)
	if remaining[0].Method != "phpstrom/saveAnalysisFinished" || old.URI != held || old.Published {
		t.Fatalf("unexpected completion of in-flight old settings: %+v", old)
	}
	result := wireDecode[lsp.PublishDiagnosticsParams](t, remaining[1].Params)
	if remaining[1].Method != "textDocument/publishDiagnostics" || result.URI != live ||
		len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != "A.RETURN.TYPE" {
		t.Fatalf("expected exactly one level-3 return diagnostic: %+v", result)
	}
	ack := wireDecode[saveAnalysisFinishedParams](t, remaining[2].Params)
	if remaining[2].Method != "phpstrom/saveAnalysisFinished" || ack.URI != live || !ack.Published {
		t.Fatalf("unexpected completion under new settings: %+v", ack)
	}
}
