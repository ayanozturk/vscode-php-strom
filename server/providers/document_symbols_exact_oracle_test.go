package providers

import (
	"reflect"
	"testing"

	"github.com/ayanozturk/vscode-php-strom/indexer"
	"github.com/ayanozturk/vscode-php-strom/lsp"
)

// Frozen original append implementation: one DocumentSymbol per indexed
// pointer, in URI's FQN order, with a nil result for every empty index result.
func frozenProvideDocument(idx *indexer.WorkspaceIndexer, uri string) []lsp.DocumentSymbol {
	syms := idx.GetIndex().GetByURI(uri)
	var ds []lsp.DocumentSymbol
	for _, s := range syms {
		ds = append(ds, lsp.DocumentSymbol{
			Name: s.Name, Kind: lsp.SymbolKind(s.Kind), Range: rangeToLSP(s), SelectionRange: rangeToLSP(s),
		})
	}
	return ds
}

func TestProvideDocumentExactOutputOracle(t *testing.T) {
	idx := indexer.New(indexer.Config{})
	provider := &SymbolProvider{idx: idx}
	a, b := "file:///a.php", "file:///b.php"
	check := func(note string) {
		for _, uri := range []string{a, b, "file:///missing.php"} {
			got, want := provider.ProvideDocument(uri, ""), frozenProvideDocument(idx, uri)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s %s: got %#v want %#v", note, uri, got, want)
			}
		}
	}
	check("empty")
	idx.GetIndex().PutFile(a, []*indexer.Symbol{
		{URI: a, FQN: "\\A", Name: "A", Kind: indexer.KindClass, StartLine: 1, StartChar: 3, EndLine: 7, EndChar: 4},
		{URI: a, FQN: "\\A::Σ", Name: "Σ", Kind: indexer.KindMethod, StartLine: 2, StartChar: 5, EndLine: 3, EndChar: 6},
		{URI: a, FQN: "\\A::$value", Name: "value", Kind: indexer.KindProperty, StartLine: 4, StartChar: 2, EndLine: 4, EndChar: 10},
	})
	check("ordered mixed kind/range")
	idx.GetIndex().PutFile(b, []*indexer.Symbol{
		{URI: b, FQN: "\\A::Σ", Name: "Collision", Kind: indexer.KindMethod, StartLine: 8, StartChar: 9, EndLine: 9, EndChar: 1},
	})
	check("colliding pointer")
	idx.GetIndex().RemoveFile(b)
	check("partially missing collision")
	idx.GetIndex().PutFile(a, []*indexer.Symbol{
		{URI: a, FQN: "\\Only", Name: "Only", Kind: indexer.KindFunction, StartLine: 5, EndLine: 6},
	})
	check("replacement")
	idx.GetIndex().PutFile(b, []*indexer.Symbol{{URI: b, FQN: "\\Only", Name: "Other", Kind: indexer.KindClass}})
	idx.GetIndex().RemoveFile(b)
	// a still has a nonempty FQN list, but no resolved symbols. This is distinct
	// from a missing URI in Index.GetByURI; the original provider returns nil.
	syms := idx.GetIndex().GetByURI(a)
	if syms == nil || len(syms) != 0 {
		t.Fatalf("expected nonnil empty index result after collision removal, got %#v", syms)
	}
	check("nonempty URI with no remaining symbols")
	if got := provider.ProvideDocument(a, ""); got != nil {
		t.Fatalf("expected nil document symbols, got %#v", got)
	}
	idx.GetIndex().RemoveFile(a)
	check("removed")
}
