package providers

import (
	"reflect"
	"testing"

	"github.com/ayanozturk/vscode-php-strom/indexer"
)

func TestSaveDiagnosticsCacheAdoptsOnlyCurrentSnapshots(t *testing.T) {
	const uri = "file:///save-cache/Demo.php"
	const text = "<?php\r\n// 😀\r\nfunction broken( {\r\n"
	provider := NewRegistry(indexer.New(indexer.Config{}), Config{}).Diagnostics
	want := provider.AnalyseTransient(uri, text)
	if len(want) == 0 {
		t.Fatal("expected syntax diagnostics in fixture")
	}

	got, drop := provider.AnalyseForSave(uri, text)
	if !reflect.DeepEqual(want, got) || len(provider.cache.byURI) != 0 {
		t.Fatalf("async analysis changed diagnostics or wrote shared cache: %+v", got)
	}
	provider.Forget(uri)
	drop(false)
	if len(provider.cache.byURI) != 0 || len(provider.cache.analysis) != 0 {
		t.Fatal("dropped save warmed the cache after close")
	}

	got, adopt := provider.AnalyseForSave(uri, text)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("cold async diagnostics differ: %+v", got)
	}
	adopt(true)
	if provider.cache.byURI[uri].parsed == nil || provider.cache.analysis[uri].snapshot == nil {
		t.Fatal("current save did not warm both caches")
	}
	before := provider.cache.traceSnapshot()
	got, keep := provider.AnalyseForSave(uri, text)
	keep(true)
	after := provider.cache.traceSnapshot()
	if !reflect.DeepEqual(want, got) || after.ParseHits != before.ParseHits+1 || after.SemanticHits != before.SemanticHits+1 {
		t.Fatalf("warm save did not reuse both snapshots: before=%+v after=%+v", before, after)
	}
}
