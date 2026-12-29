package phpstrom

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func TestReferenceWireExactBufferRanges(t *testing.T) {
	const uri = "file:///references/Open.php"
	const peer = "file:///references/Peer.php"
	const unrelated = "file:///references/Other.php"
	const uses = 32
	var source strings.Builder
	source.WriteString("<?php\r\nnamespace Sample;\r\nclass Target {}\r\n")
	want := []lsp.Range{{Start: lsp.Position{Line: 2, Character: 6}, End: lsp.Position{Line: 2, Character: 12}}}
	for i := 0; i < uses; i++ {
		prefix := fmt.Sprintf("function f%d() { /* 😀 café */ return new ", i)
		source.WriteString(prefix + "Target(); }\r\n")
		col := uint32(len(utf16.Encode([]rune(prefix))))
		want = append(want, lsp.Range{
			Start: lsp.Position{Line: uint32(i + 3), Character: col},
			End:   lsp.Position{Line: uint32(i + 3), Character: col + 6},
		})
	}

	c := newSaveWireWithSetup(t, "", func(s *Server) {
		s.handler.idx.IndexDocument(peer, "<?php\nnamespace Sample;\nfunction peer(Target $target) {}\n")
		s.handler.idx.IndexDocument(unrelated, "<?php\nnamespace Elsewhere;\nclass Target {}\n")
	})
	c.open(uri, source.String())
	doc := lsp.TextDocumentIdentifier{URI: uri}
	pos := want[1].Start

	for i, includeDecl := range []bool{true, false} {
		c.send(i+1, "textDocument/references", lsp.ReferenceParams{
			TextDocument: doc, Position: pos, Context: lsp.ReferenceContext{IncludeDeclaration: includeDecl},
		})
		msg := c.next()
		if msg.ID != i+1 {
			t.Fatalf("unexpected references frame: %+v", msg)
		}
		got := wireDecode[[]lsp.Location](t, msg.Result)
		expected := append([]lsp.Range(nil), want...)
		if !includeDecl {
			expected = expected[1:]
		}
		var active []lsp.Range
		var peers []lsp.Range
		for _, hit := range got {
			switch hit.URI {
			case uri:
				active = append(active, hit.Range)
			case peer:
				peers = append(peers, hit.Range)
			default:
				t.Fatalf("unrelated reference leaked: %+v", hit)
			}
		}
		if !reflect.DeepEqual(active, expected) {
			t.Fatalf("includeDecl=%t: exact UTF-16 buffer ranges differ: got %+v, want %+v", includeDecl, active, expected)
		}
		if len(peers) != 1 || peers[0] != (lsp.Range{
			Start: lsp.Position{Line: 2, Character: 14}, End: lsp.Position{Line: 2, Character: 20},
		}) {
			t.Fatalf("stored peer coordinates changed: %+v", peers)
		}
	}

	c.send(3, "textDocument/rename", lsp.RenameParams{TextDocument: doc, Position: pos, NewName: "Replacement"})
	msg := c.next()
	if msg.ID != 3 {
		t.Fatalf("unexpected rename frame: %+v", msg)
	}
	edit := wireDecode[lsp.WorkspaceEdit](t, msg.Result)
	if len(edit.Changes) != 2 || len(edit.Changes[uri]) != len(want) || len(edit.Changes[peer]) != 1 {
		t.Fatalf("rename changed target set: %+v", edit.Changes)
	}
	for i, entry := range edit.Changes[uri] {
		if entry.Range != want[i] || entry.NewText != "Replacement" {
			t.Fatalf("rename edit %d = %+v, want %+v", i, entry, want[i])
		}
	}
	if extra := c.finish(); len(extra) != 0 {
		t.Fatalf("unexpected extra frames: %+v", extra)
	}
}

// The reference path must not alter analysis diagnostics. This synthetic
// mismatch is also independently checked against the pinned PHPStan engine
// during the before/after performance experiment.
func TestReferenceWirePreservesReturnRule(t *testing.T) {
	const uri = "file:///references/Return.php"
	const text = "<?php\nfunction returnMismatch(): int {\n    return 'bad';\n}\n"
	c := newSaveWire(t, "")
	c.open(uri, text)
	c.send(0, "textDocument/didSave", wireDocument(uri))
	diagnostics := saveWireReadDiagnostics(t, c, uri)
	if len(diagnostics) != 1 || diagnostics[0].Code != "A.RETURN.TYPE" || diagnostics[0].Range.Start.Line != 2 {
		t.Fatalf("expected one existing return mismatch on line 3, got %+v", diagnostics)
	}
	t.Logf("engine diagnostic control: %+v", diagnostics[0])
	if extra := c.finish(); len(extra) != 0 {
		t.Fatalf("unexpected extra frames: %+v", extra)
	}
}
