package phpstrom

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func presentationFrames(t *testing.T, out *bytes.Buffer, uri string) []lsp.Diagnostic {
	t.Helper()
	reader := &Server{reader: bufio.NewReader(out)}
	var diagnostics []lsp.Diagnostic
	published, acknowledged := 0, 0
	for {
		raw, err := reader.readMessage()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var frame struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		switch frame.Method {
		case "textDocument/publishDiagnostics":
			var params lsp.PublishDiagnosticsParams
			if json.Unmarshal(frame.Params, &params) != nil || params.URI != uri {
				t.Fatal("unexpected diagnostics frame")
			}
			diagnostics = params.Diagnostics
			published++
		case "phpstrom/saveAnalysisFinished":
			var params saveAnalysisFinishedParams
			if json.Unmarshal(frame.Params, &params) != nil || params.URI != uri || !params.Published {
				t.Fatal("unexpected save completion")
			}
			acknowledged++
		default:
			t.Fatalf("unexpected notification %q", frame.Method)
		}
	}
	if published != 1 || acknowledged != 1 || diagnostics == nil {
		t.Fatal("missing exact publication/ack")
	}
	return diagnostics
}

func TestMeasureDiagnosticPresentationRealWire(t *testing.T) {
	const uri = "file:///presentation/Measure.php"
	mode := os.Getenv("STROM_PRESENTATION_MODE")
	if mode == "" {
		t.Skip("explicit measurement mode required")
	}
	var source strings.Builder
	source.WriteString("<?php\n")
	for range 5000 {
		source.WriteString("// An ordinary source note.\n")
	}
	want := 0
	for i := 0; i < 160; i++ {
		switch mode {
		case "clean":
			fmt.Fprintf(&source, "function f%d(): int { return 1; }\n", i)
		case "dense":
			fmt.Fprintf(&source, "function f%d(): int { return 'bad'; }\n", i)
			want++
		case "mixed":
			if i%2 == 0 {
				fmt.Fprintf(&source, "function f%d(): int { return 'bad'; } // @phpstan-ignore-line\n", i)
			} else {
				fmt.Fprintf(&source, "function f%d(): int { return 'bad'; }\n", i)
				want++
			}
		default:
			t.Fatal("unknown test condition")
		}
	}
	var input, output bytes.Buffer
	server := NewServer(&input, &output)
	raw, _ := json.Marshal(lsp.DidOpenTextDocumentParams{TextDocument: lsp.TextDocumentItem{URI: uri, LanguageID: "php", Version: 1, Text: source.String()}})
	save, _ := json.Marshal(lsp.DidSaveTextDocumentParams{TextDocument: lsp.TextDocumentIdentifier{URI: uri}})
	writeTestNotification(t, &input, "textDocument/didOpen", raw)
	writeTestNotification(t, &input, "textDocument/didSave", save)
	if err := server.Run(); err != nil {
		t.Fatal(err)
	}
	warm := presentationFrames(t, &output, uri)
	if len(warm) != want {
		t.Fatalf("unexpected warm diagnostics %d want %d", len(warm), want)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	writeTestNotification(t, &input, "textDocument/didSave", save)
	if err := server.Run(); err != nil {
		t.Fatal(err)
	}
	measured := presentationFrames(t, &output, uri)
	duration := time.Since(start)
	runtime.ReadMemStats(&after)
	warmJSON, _ := json.Marshal(warm)
	measuredJSON, _ := json.Marshal(measured)
	if !bytes.Equal(warmJSON, measuredJSON) {
		t.Fatal("diagnostic output changed after warmup")
	}
	fmt.Printf("PRESENTATION_MEASURE bytes=%d findings=%d ns=%d allocated=%d allocs=%d sha=%x\n", source.Len(), len(measured), duration.Nanoseconds(), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs, sha256.Sum256(measuredJSON))
}
