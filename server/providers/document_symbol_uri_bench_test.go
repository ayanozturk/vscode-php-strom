package providers

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ayanozturk/vscode-php-strom/indexer"
	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func TestDocumentSymbolsReplaceRemoveURI(t *testing.T) {
	const uri = "file:///workspace/Changing.php"
	idx := indexer.New(indexer.Config{})
	p := &SymbolProvider{idx: idx}
	old := "<?php\nclass Old { public function alpha(): void {} }\n"
	next := "<?php\nclass Replacement { public function beta(): void {} }\n"
	idx.IndexDocument(uri, old)
	names := func(text string) map[string]bool {
		got := p.ProvideDocument(uri, text)
		result := make(map[string]bool, len(got))
		for _, s := range got {
			result[s.Name] = true
		}
		return result
	}
	if got := names(old); !got["Old"] || !got["alpha"] {
		t.Fatalf("expected original declaration and method, got %v", got)
	}
	idx.IndexDocument(uri, next)
	if got := names(next); !got["Replacement"] || !got["beta"] || got["Old"] || got["alpha"] {
		t.Fatalf("expected replaced declarations without old names, got %v", got)
	}
	idx.GetIndex().RemoveFile(uri)
	if got := p.ProvideDocument(uri, next); len(got) != 0 {
		t.Fatalf("removed URI returned %v", got)
	}
}

var immutableDocumentSymbolBenchmarkSink []lsp.DocumentSymbol

func BenchmarkProvideDocumentImmutableURISnapshot(b *testing.B) {
	for _, tc := range []struct {
		name string
		n    int
		long bool
	}{
		{"missing", 0, false}, {"small_4", 4, false}, {"typical_32", 32, false}, {"dense_256", 256, false}, {"large_1024", 1024, false}, {"long_64", 64, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			idx := indexer.New(indexer.Config{})
			p := &SymbolProvider{idx: idx}
			uri := "file:///workspace/Bench.php"
			syms := make([]*indexer.Symbol, tc.n)
			for i := range syms {
				fqn := fmt.Sprintf("\\Bench%d", i)
				if tc.long {
					fqn = fmt.Sprintf("\\%s%d", strings.Repeat("DeepNamespace\\", 25), i)
				}
				syms[i] = &indexer.Symbol{URI: uri, FQN: fqn, Name: fmt.Sprintf("Bench%d", i), Kind: indexer.KindClass, StartLine: uint32(i), EndLine: uint32(i + 1)}
			}
			idx.GetIndex().PutFile(uri, syms)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				immutableDocumentSymbolBenchmarkSink = p.ProvideDocument(uri, "")
			}
		})
	}
}
