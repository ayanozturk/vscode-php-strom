package phpstrom

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func TestMeasureServiceFlowRealWire(t *testing.T) {
	const uri = "file:///service-flow/Measure.php"
	const n = 600
	mode := os.Getenv("STROM_FLOW_MODE")
	var source strings.Builder
	source.WriteString("<?php\n")
	if mode == "mixed" {
		source.WriteString("function seed(): int { $other = 1; return $other; }\n")
	}
	padding := strings.Repeat("x", 96)
	for i := 0; i < n; i++ {
		if mode == "clean" {
			fmt.Fprintf(&source, "function f%d(int $value): int { /* %s */ return $value; }\n", i, padding)
		} else {
			fmt.Fprintf(&source, "function f%d(int $value): void { /* %s */ $value->missing(); }\n", i, padding)
		}
	}
	var input, output bytes.Buffer
	server := NewServer(&input, &output)
	writeServiceFlowWireOpen(t, &input, uri, source.String())
	writeServiceFlowWireSave(t, &input, uri)
	if err := server.Run(); err != nil {
		t.Fatal(err)
	}
	warm := readServiceFlowWireDiagnostics(t, &output, uri)
	want := n
	if mode == "clean" {
		want = 0
	}
	count := func(d []lsp.Diagnostic) int {
		result := 0
		for _, x := range d {
			if x.Code == "Level2.MethodNonObject" || x.Code == "Level8.MethodNonObject" {
				result++
			}
		}
		return result
	}
	if count(warm) != want {
		t.Fatalf("warm diagnostics mismatch: %d want %d", count(warm), want)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	writeServiceFlowWireSave(t, &input, uri)
	if err := server.Run(); err != nil {
		t.Fatal(err)
	}
	measured := readServiceFlowWireDiagnostics(t, &output, uri)
	duration := time.Since(start)
	runtime.ReadMemStats(&after)
	warmJSON, _ := json.Marshal(warm)
	measureJSON, _ := json.Marshal(measured)
	if !bytes.Equal(warmJSON, measureJSON) {
		t.Fatal("diagnostics changed after warming")
	}
	fmt.Printf("FLOW_MEASURE bytes=%d findings=%d ns=%d allocated=%d allocs=%d sha=%x\n",
		source.Len(), len(measured), duration.Nanoseconds(), after.TotalAlloc-before.TotalAlloc,
		after.Mallocs-before.Mallocs, sha256.Sum256(measureJSON))
}
