package phpstrom

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayanozturk/vscode-php-strom/indexer"
	"github.com/ayanozturk/vscode-php-strom/lsp"
)

type saveWireMessage struct {
	ID     int                `json:"id"`
	Method string             `json:"method"`
	Params json.RawMessage    `json:"params"`
	Result json.RawMessage    `json:"result"`
	Error  *lsp.ResponseError `json:"error"`
}

type saveWire struct {
	t    *testing.T
	in   *io.PipeWriter
	out  <-chan saveWireMessage
	done <-chan error
}

func newSaveWire(t *testing.T, workspace string) *saveWire {
	t.Helper()
	return newSaveWireWithSetup(t, workspace, nil)
}

func newSaveWireWithSetup(t *testing.T, workspace string, setup func(*Server)) *saveWire {
	t.Helper()
	serverIn, clientIn := io.Pipe()
	clientOut, serverOut := io.Pipe()
	server := NewServer(serverIn, serverOut)
	if setup != nil {
		setup(server)
	}
	if workspace != "" {
		server.handler.idx.SetWorkspaceFolders([]indexer.WorkspaceFolder{{
			URI: wireFileURI(workspace), Name: "save-wire",
		}})
	}
	messages := make(chan saveWireMessage, 32)
	done := make(chan error, 1)
	go func() {
		done <- server.Run()
		serverOut.Close()
		serverIn.Close()
	}()
	go func() {
		defer close(messages)
		reader := &Server{reader: bufio.NewReader(clientOut)}
		for {
			raw, err := reader.readMessage()
			if err != nil {
				return
			}
			var msg saveWireMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				return
			}
			select {
			case messages <- msg:
			case <-t.Context().Done():
				return
			}
		}
	}()
	t.Cleanup(func() {
		clientIn.Close()
		clientOut.Close()
	})
	return &saveWire{t: t, in: clientIn, out: messages, done: done}
}

func (c *saveWire) send(id int, method string, params any) {
	c.t.Helper()
	msg := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if id != 0 {
		msg["id"] = id
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatalf("encode %s: %v", method, err)
	}
	// Write on a goroutine so a deadlocked server becomes a test failure.
	done := make(chan error, 1)
	go func() {
		_, err := fmt.Fprintf(c.in, "Content-Length: %d\r\n\r\n%s", len(payload), payload)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			c.t.Fatalf("write %s: %v", method, err)
		}
	case <-time.After(5 * time.Second):
		c.t.Fatalf("timed out writing %s", method)
	}
}

func (c *saveWire) next() saveWireMessage {
	c.t.Helper()
	select {
	case msg, ok := <-c.out:
		if !ok {
			c.t.Fatal("server output closed before expected message")
		}
		if msg.Error != nil {
			c.t.Fatalf("RPC %d failed: %+v", msg.ID, msg.Error)
		}
		return msg
	case <-time.After(5 * time.Second):
		c.t.Fatal("waiting for server message")
		return saveWireMessage{}
	}
}

func (c *saveWire) finish() []saveWireMessage {
	c.t.Helper()
	c.in.Close()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	var output []saveWireMessage
	for {
		select {
		case msg, ok := <-c.out:
			if ok {
				output = append(output, msg)
				continue
			}
			select {
			case err := <-c.done:
				if err != nil {
					c.t.Fatalf("server run: %v", err)
				}
				return output
			case <-timeout.C:
				c.t.Fatal("waiting for server shutdown")
			}
		case <-timeout.C:
			c.t.Fatal("waiting for output to drain")
		}
	}
}

func wireDecode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

func (c *saveWire) open(uri, text string) {
	c.send(0, "textDocument/didOpen", lsp.DidOpenTextDocumentParams{TextDocument: lsp.TextDocumentItem{
		URI: uri, LanguageID: "php", Version: 1, Text: text,
	}})
}

func wireFileURI(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func wireDocument(uri string) map[string]lsp.TextDocumentIdentifier {
	return map[string]lsp.TextDocumentIdentifier{"textDocument": {URI: uri}}
}

func TestSaveWireReloadsDiskBeforePublishingAndAcknowledgesOnce(t *testing.T) {
	workspace := t.TempDir()
	file := filepath.Join(workspace, "Saved.php")
	if err := os.WriteFile(file, []byte("<?php\r\n// 😀\r\nclass SavedOnDisk {}\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uri := wireFileURI(file)
	client := newSaveWire(t, workspace)
	client.open(uri, "<?php\r\nclass OnlyInBuffer {}\r\n")
	client.send(0, "textDocument/didSave", wireDocument(uri))
	client.send(1, "textDocument/documentSymbol", wireDocument(uri))
	client.send(2, "workspace/symbol", lsp.WorkspaceSymbolParams{Query: "SavedOnDisk"})

	acknowledged, answered, indexed, published := false, false, false, false
	for !acknowledged || !answered || !indexed {
		msg := client.next()
		switch {
		case msg.Method == "textDocument/publishDiagnostics":
			diagnostics := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
			if published || string(diagnostics.URI) != uri || diagnostics.Diagnostics == nil || len(diagnostics.Diagnostics) != 0 {
				t.Fatalf("expected exactly one empty diagnostic publication from saved disk text, got %+v", diagnostics)
			}
			published = true
		case msg.Method == "phpstrom/saveAnalysisFinished":
			ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
			if acknowledged || !published || ack.URI != uri || !ack.Published {
				t.Fatalf("expected one published save acknowledgement after diagnostics, got %+v", ack)
			}
			acknowledged = true
		case msg.ID == 1:
			symbols := wireDecode[[]lsp.DocumentSymbol](t, msg.Result)
			if answered || len(symbols) != 1 || symbols[0].Name != "SavedOnDisk" || symbols[0].SelectionRange.Start.Line != 2 {
				t.Fatalf("expected the saved CRLF document, got %+v", symbols)
			}
			answered = true
		case msg.ID == 2:
			symbols := wireDecode[[]lsp.WorkspaceSymbol](t, msg.Result)
			if indexed || len(symbols) != 1 || symbols[0].Name != "SavedOnDisk" {
				t.Fatalf("expected saved disk symbol in workspace index, got %+v", symbols)
			}
			indexed = true
		default:
			t.Fatalf("unexpected message: %+v", msg)
		}
	}
	if extra := client.finish(); len(extra) != 0 {
		t.Fatalf("extra messages after completion: %+v", extra)
	}
}

func TestSaveWireCloseReopenKeepsOnlyNewSession(t *testing.T) {
	uri := "file:///save-wire/NoDisk.php"
	client := newSaveWire(t, "")
	client.open(uri, "<?php\nfunction broken( {\n")
	client.send(0, "textDocument/didSave", wireDocument(uri))
	var firstDiagnostics bool
	for {
		msg := client.next()
		if msg.Method == "phpstrom/saveAnalysisFinished" {
			ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
			if !firstDiagnostics || ack.URI != uri || !ack.Published {
				t.Fatalf("expected broken save to publish and acknowledge, got %+v", ack)
			}
			break
		}
		if msg.Method != "textDocument/publishDiagnostics" {
			t.Fatalf("unexpected message before first completion: %+v", msg)
		}
		diagnostics := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
		if firstDiagnostics || string(diagnostics.URI) != uri || len(diagnostics.Diagnostics) == 0 {
			t.Fatalf("expected the broken in-memory PHP snapshot, got %+v", diagnostics)
		}
		firstDiagnostics = true
	}

	// Put another save immediately before close and reopen. An asynchronous
	// implementation may drop the old publication, but must still acknowledge
	// the save and never re-publish its error after the close clears it.
	client.send(0, "textDocument/didChange", lsp.DidChangeTextDocumentParams{
		TextDocument:   lsp.VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []lsp.TextDocumentContentChangeEvent{{Text: "<?php\nfunction stillBroken( {\n"}},
	})
	client.send(0, "textDocument/didSave", wireDocument(uri))
	client.send(0, "textDocument/didClose", wireDocument(uri))
	client.open(uri, "<?php\r\n// 😀\r\nclass Reopened {}\r\n")
	client.send(0, "textDocument/didSave", wireDocument(uri))
	client.send(1, "textDocument/documentSymbol", wireDocument(uri))

	acks, emptyPublications, oldPublications := 0, 0, 0
	answered := false
	for acks < 2 || !answered || emptyPublications < 2 {
		msg := client.next()
		switch {
		case msg.Method == "textDocument/publishDiagnostics":
			diagnostics := wireDecode[lsp.PublishDiagnosticsParams](t, msg.Params)
			if string(diagnostics.URI) != uri || diagnostics.Diagnostics == nil {
				t.Fatalf("invalid publication: %+v", diagnostics)
			}
			if len(diagnostics.Diagnostics) == 0 {
				emptyPublications++
			} else {
				oldPublications++
				if emptyPublications > 0 || oldPublications > 1 {
					t.Fatalf("old-session errors duplicated or returned after close/reopen: %+v", diagnostics)
				}
			}
		case msg.Method == "phpstrom/saveAnalysisFinished":
			ack := wireDecode[saveAnalysisFinishedParams](t, msg.Params)
			acks++
			if acks > 2 || ack.URI != uri || (acks == 1 && ack.Published != (oldPublications == 1)) || (acks == 2 && !ack.Published) {
				t.Fatalf("unexpected save completion %d: %+v", acks, ack)
			}
		case msg.ID == 1:
			symbols := wireDecode[[]lsp.DocumentSymbol](t, msg.Result)
			if answered || len(symbols) != 1 || symbols[0].Name != "Reopened" || symbols[0].SelectionRange.Start.Line != 2 {
				t.Fatalf("expected reopened CRLF document, got %+v", symbols)
			}
			answered = true
		default:
			t.Fatalf("unexpected message after reopen: %+v", msg)
		}
	}
	if emptyPublications != 2 {
		t.Fatalf("expected one close clear and one reopened save publication, got %d", emptyPublications)
	}
	if extra := client.finish(); len(extra) != 0 {
		t.Fatalf("extra messages after completion: %+v", extra)
	}
}
