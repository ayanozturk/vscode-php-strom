package phpstrom

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func TestSaveWireRefreshesDiagnosticsAfterDependencySave(t *testing.T) {
	const consumer = "file:///save-wire/Consumer.php"
	const dependency = "file:///save-wire/Dependency.php"
	const use = "<?php\nfunction makeThing(): SaveWireDependency {\n    return new SaveWireDependency();\n}\n"
	const old = "<?php\nclass OldSaveWireDependency {}\n"
	const updated = "<?php\nclass SaveWireDependency {}\n"

	analysed := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var initial []lsp.Diagnostic
	client := newSaveWireWithSetup(t, "", func(s *Server) {
		s.handler.idx.IndexDocument(dependency, old)
		first := true // Only the single save worker reads or writes this.
		s.analyseSave = func(work *saveDiagnosticsWork) ([]lsp.Diagnostic, func(bool)) {
			diagnostics, finish := work.provider.AnalyseForSave(work.document.URI, work.document.Text)
			if work.document.URI == consumer && first {
				first = false
				initial = diagnostics
				close(analysed)
				<-release
			}
			return diagnostics, finish
		}
	})
	t.Cleanup(unblock)
	client.open(dependency, old)
	client.open(consumer, use)
	client.send(0, "textDocument/didSave", wireDocument(consumer))
	waitForSaveWorker(t, analysed)
	if !saveWireHasDependencyError(initial) {
		t.Fatalf("fixture did not reproduce the stale dependency diagnostic: %+v", initial)
	}

	client.send(0, "textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": dependency, "version": 2},
		"contentChanges": []map[string]any{{"text": updated}},
	})
	client.send(0, "textDocument/didSave", wireDocument(dependency))
	client.send(1, "workspace/symbol", lsp.WorkspaceSymbolParams{Query: "SaveWireDependency"})
	msg := client.next()
	if msg.ID != 1 {
		t.Fatalf("dependency save did not reach foreground: %+v", msg)
	}
	symbols := wireDecode[[]lsp.SymbolInformation](t, msg.Result)
	if len(symbols) != 1 || symbols[0].Name != "SaveWireDependency" {
		t.Fatalf("foreground still sees old dependency: %+v", symbols)
	}
	unblock()

	published := map[string]bool{}
	acknowledged := map[string]bool{}
	for _, frame := range client.finish() {
		switch frame.Method {
		case "textDocument/publishDiagnostics":
			result := wireDecode[lsp.PublishDiagnosticsParams](t, frame.Params)
			if published[result.URI] || (result.URI != consumer && result.URI != dependency) {
				t.Fatalf("unexpected diagnostics for %s", result.URI)
			}
			if result.URI == consumer && saveWireHasDependencyError(result.Diagnostics) {
				t.Fatalf("save published stale dependency error after foreground saw new declaration: %+v", result.Diagnostics)
			}
			published[result.URI] = true
		case "phpstrom/saveAnalysisFinished":
			ack := wireDecode[saveAnalysisFinishedParams](t, frame.Params)
			if acknowledged[ack.URI] || !published[ack.URI] || !ack.Published {
				t.Fatalf("invalid save completion: %+v", ack)
			}
			acknowledged[ack.URI] = true
		default:
			t.Fatalf("unexpected frame: %+v", frame)
		}
	}
	if len(published) != 2 || len(acknowledged) != 2 {
		t.Fatalf("expected one publication and acknowledgement per save, got %v and %v", published, acknowledged)
	}
}

func saveWireHasDependencyError(diagnostics []lsp.Diagnostic) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "Level0.Symbols" && strings.Contains(diagnostic.Message, "SaveWireDependency") {
			return true
		}
	}
	return false
}

func TestSaveWireOnTypeEditSupersedesComputedSave(t *testing.T) {
	const uri = "file:///save-wire/Edited.php"
	const invalid = "<?php\nfunction broken( {\n"
	const clean = "<?php\nclass EditedOnType {}\n"

	analysed := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	client := newSaveWireWithSetup(t, "", func(s *Server) {
		s.handler.cfg.Diagnostics.Run = "onType"
		s.analyseSave = func(work *saveDiagnosticsWork) ([]lsp.Diagnostic, func(bool)) {
			diagnostics, finish := work.provider.AnalyseForSave(work.document.URI, work.document.Text)
			close(analysed)
			<-release
			return diagnostics, finish
		}
	})
	t.Cleanup(unblock)
	client.open(uri, invalid)
	initial := client.next()
	if initial.Method != "textDocument/publishDiagnostics" || len(wireDecode[lsp.PublishDiagnosticsParams](t, initial.Params).Diagnostics) == 0 {
		t.Fatalf("expected initial on-type errors: %+v", initial)
	}
	client.send(0, "textDocument/didSave", wireDocument(uri))
	waitForSaveWorker(t, analysed)

	client.send(0, "textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": 2},
		"contentChanges": []map[string]any{{"text": clean}},
	})
	msg := client.next()
	if msg.Method != "textDocument/publishDiagnostics" {
		t.Fatalf("new on-type analysis did not finish while save was held: %+v", msg)
	}
	result := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
	if result.URI != uri || result.Diagnostics == nil || len(result.Diagnostics) != 0 {
		t.Fatalf("expected new clean diagnostics: %+v", result)
	}

	unblock()
	msg = client.next()
	if msg.Method != "phpstrom/saveAnalysisFinished" {
		t.Fatalf("stale computed save published after clean on-type diagnostics: %+v", msg)
	}
	ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
	if ack.URI != uri || ack.Published {
		t.Fatalf("expected one negative completion for stale save: %+v", ack)
	}
	if extra := client.finish(); len(extra) != 0 {
		t.Fatalf("unexpected output after exact acknowledgement: %+v", extra)
	}
}

func TestSaveWireDependencyRefreshIsBounded(t *testing.T) {
	const consumer = "file:///save-wire/BoundedConsumer.php"
	const dependency = "file:///save-wire/BoundedDependency.php"
	const use = "<?php\nfunction makeThing(): SaveWireDependency { return new SaveWireDependency(); }\n"

	analysed := make(chan int, 2)
	releases := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var unblocks [2]sync.Once
	unblock := func(i int) { unblocks[i].Do(func() { close(releases[i]) }) }
	attempts := 0
	client := newSaveWireWithSetup(t, "", func(s *Server) {
		s.analyseSave = func(work *saveDiagnosticsWork) ([]lsp.Diagnostic, func(bool)) {
			diagnostics, finish := work.provider.AnalyseForSave(work.document.URI, work.document.Text)
			if work.document.URI == consumer {
				attempts++
				if attempts <= len(releases) {
					analysed <- attempts
					<-releases[attempts-1]
				}
			}
			return diagnostics, finish
		}
	})
	t.Cleanup(func() { unblock(0); unblock(1) })
	client.open(dependency, "<?php\nclass OldDependency {}\n")
	client.open(consumer, use)
	client.send(0, "textDocument/didSave", wireDocument(consumer))

	for i, name := range []string{"SaveWireDependency", "ReplacementDependency"} {
		select {
		case attempt := <-analysed:
			if attempt != i+1 {
				t.Fatalf("wrong analysis attempt %d", attempt)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("expected dependency refresh")
		}
		client.send(0, "textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": dependency, "version": i + 2},
			"contentChanges": []map[string]any{{"text": "<?php\nclass " + name + " {}\n"}},
		})
		client.send(0, "textDocument/didSave", wireDocument(dependency))
		client.send(i+1, "workspace/symbol", lsp.WorkspaceSymbolParams{Query: name})
		if i == 1 {
			// The first dependency snapshot was still queued. Its replacement
			// acknowledges it immediately, without waiting for consumer retry.
			frame := client.next()
			ack := wireDecode[saveAnalysisFinishedParams](t, frame.Params)
			if frame.Method != "phpstrom/saveAnalysisFinished" || ack.URI != dependency || ack.Published {
				t.Fatalf("expected one superseded dependency acknowledgement: %+v", frame)
			}
		}
		msg := client.next()
		if msg.ID != i+1 {
			t.Fatalf("dependency change did not reach foreground: %+v", msg)
		}
		symbols := wireDecode[[]lsp.SymbolInformation](t, msg.Result)
		if len(symbols) != 1 || symbols[0].Name != name {
			t.Fatalf("foreground missed dependency %s: %+v", name, symbols)
		}
		unblock(i)
	}

	consumerAcks, dependencyAcks, dependencyPubs := 0, 1, 0
	for _, msg := range client.finish() {
		switch msg.Method {
		case "textDocument/publishDiagnostics":
			diagnostics := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
			if diagnostics.URI != dependency {
				t.Fatalf("stale diagnostics published: %+v", diagnostics)
			}
			dependencyPubs++
		case "phpstrom/saveAnalysisFinished":
			ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
			switch ack.URI {
			case consumer:
				consumerAcks++
				if ack.Published {
					t.Fatalf("stale consumer received a positive acknowledgement: %+v", ack)
				}
			case dependency:
				dependencyAcks++
				if ack.Published != (dependencyAcks == 2 && dependencyPubs == 1) {
					t.Fatalf("dependency save acknowledgement inconsistent: %+v", ack)
				}
			default:
				t.Fatalf("unexpected acknowledgement: %+v", ack)
			}
		default:
			t.Fatalf("unexpected frame: %+v", msg)
		}
	}
	if attempts != 2 || consumerAcks != 1 || dependencyAcks != 2 || dependencyPubs != 1 {
		t.Fatalf("attempts=%d consumer acknowledgements=%d dependency acknowledgements=%d publications=%d",
			attempts, consumerAcks, dependencyAcks, dependencyPubs)
	}
}
