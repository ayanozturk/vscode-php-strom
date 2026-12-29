package phpstrom

import (
	"crypto/sha256"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func TestMeasureReferencesRealWire(t *testing.T) {
	const uri = "file:///references/Measure.php"
	const n = 300
	control := os.Getenv("STROM_REF_CONTROL") == "1"
	var source strings.Builder
	source.WriteString("<?php\nnamespace Sample;\nclass Target {}\n")
	padding := strings.Repeat("x", 360)
	for i := 0; i < n; i++ {
		body := "new Target()"
		if control && i > 0 {
			body = "000000000000"
		}
		source.WriteString(fmt.Sprintf("function f%d() { /* %s */ return %s; }\n", i, padding, body))
	}
	c := newSaveWire(t, "")
	c.open(uri, source.String())
	req := lsp.ReferenceParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: uri},
		Position:     lsp.Position{Line: 2, Character: 7},
		Context:      lsp.ReferenceContext{IncludeDeclaration: true},
	}
	want := n + 1
	if control {
		want = 2
	}
	c.send(1, "textDocument/references", req)
	warm := c.next()
	if warm.ID != 1 || len(wireDecode[[]lsp.Location](t, warm.Result)) != want {
		t.Fatal("unexpected warm reference result")
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	c.send(2, "textDocument/references", req)
	msg := c.next()
	duration := time.Since(start)
	runtime.ReadMemStats(&after)
	if msg.ID != 2 || len(wireDecode[[]lsp.Location](t, msg.Result)) != want {
		t.Fatal("unexpected measured reference result")
	}
	if string(warm.Result) != string(msg.Result) {
		t.Fatal("reference results changed after warming")
	}
	fmt.Printf("REFERENCE_MEASURE bytes=%d refs=%d ns=%d allocated=%d allocs=%d sha=%x\n",
		source.Len(), want, duration.Nanoseconds(), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs, sha256.Sum256(msg.Result))
	if extra := c.finish(); len(extra) != 0 {
		t.Fatalf("unexpected extra frames: %+v", extra)
	}
}
