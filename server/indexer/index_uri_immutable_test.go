package indexer

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
)

// frozenGetByURI mirrors the prior copying path, including pointer identity,
// FQN order and nil versus empty results when colliding FQNs are removed.
func frozenGetByURI(idx *Index, uri string) []*Symbol {
	idx.muURI.Lock()
	fqns := idx.uriToFQNs[uri]
	if len(fqns) == 0 {
		idx.muURI.Unlock()
		return nil
	}
	copyFQNs := append([]string(nil), fqns...)
	idx.muURI.Unlock()
	out := make([]*Symbol, 0, len(copyFQNs))
	for _, fqn := range copyFQNs {
		s := idx.shardFor(fqn)
		s.mu.RLock()
		if sym := s.byFQN[fqn]; sym != nil {
			out = append(out, sym)
		}
		s.mu.RUnlock()
	}
	return out
}

func TestGetByURIImmutableSnapshotOracle(t *testing.T) {
	idx := newIndex()
	files := []string{"file:///a.php", "file:///b.php", "file:///c.php", "file:///missing.php"}
	fqns := []string{"\\Alpha", "\\Alpha::run", "\\Beta", "\\Beta::$value", "\\Unicode\\Σ", "\\Foo\\" + strings.Repeat("LongName", 45)}
	r := rand.New(rand.NewSource(2197))
	for step := 0; step < 1200; step++ {
		uri := files[r.Intn(len(files)-1)]
		if r.Intn(4) == 0 {
			idx.RemoveFile(uri)
		} else {
			count := r.Intn(9)
			syms := make([]*Symbol, count)
			for i := range syms {
				fqn := fqns[r.Intn(len(fqns))]
				syms[i] = &Symbol{URI: uri, FQN: fqn, Name: fmt.Sprintf("name_%d_%d", step, i), Kind: KindClass}
			}
			idx.PutFile(uri, syms)
		}
		for _, query := range files {
			got, want := idx.GetByURI(query), frozenGetByURI(idx, query)
			if (got == nil) != (want == nil) || !slices.Equal(got, want) {
				t.Fatalf("step %d URI %q: got %#v, want %#v", step, query, got, want)
			}
			if len(got) > 0 {
				got[0] = nil // caller may mutate its returned slice, never the index
				if again := idx.GetByURI(query); !slices.Equal(again, want) {
					t.Fatalf("step %d URI %q: result slice aliased index", step, query)
				}
			}
		}
	}
}

func TestURIFQNPublicationSurvivesConcurrentReplaceRemove(t *testing.T) {
	const uri = "file:///changing.php"
	idx := newIndex()
	original := []*Symbol{
		{URI: uri, FQN: "\\Original", Name: "Original", Kind: KindClass},
		{URI: uri, FQN: "\\Original::method", Name: "method", Kind: KindMethod},
	}
	idx.PutFile(uri, original)
	idx.muURI.Lock()
	retained := idx.uriToFQNs[uri]
	idx.muURI.Unlock()
	want := []string{"\\Original", "\\Original::method"}
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 400; i++ {
			idx.PutFile(uri, []*Symbol{
				{URI: uri, FQN: "\\Changing", Name: "Changing", Kind: KindClass},
				{URI: uri, FQN: fmt.Sprintf("\\Changing::method%d", i), Name: "method", Kind: KindMethod},
			})
			if i%3 == 0 {
				idx.RemoveFile(uri)
			}
		}
	}()
	for reader := 0; reader < 4; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 1200; i++ {
				if !slices.Equal(retained, want) {
					t.Error("published FQN slice was mutated while an older reader retained it")
					return
				}
				got := idx.GetByURI(uri)
				if len(got) > 2 {
					t.Error("lookup returned more entries than any published URI snapshot")
					return
				}
				for _, sym := range got {
					if sym == nil || sym.URI != uri {
						t.Error("lookup returned nil or unrelated pointer")
						return
					}
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	if !slices.Equal(retained, want) {
		t.Fatalf("old publication changed: %q", retained)
	}
	idx.RemoveFile(uri)
	if got := idx.GetByURI(uri); got != nil {
		t.Fatalf("removed URI should be nil, got %#v", got)
	}
}

var immutableURIBenchmarkSink []*Symbol

func BenchmarkGetByURIImmutableSnapshot(b *testing.B) {
	for _, tc := range []struct {
		name      string
		n         int
		long      bool
		collision bool
	}{
		{"missing", 0, false, false}, {"one", 1, false, false}, {"typical_16", 16, false, false},
		{"dense_128", 128, false, false}, {"large_1024", 1024, false, false}, {"long_64", 64, true, false},
		{"colliding_removed_128", 128, false, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			idx := newIndex()
			uri := "file:///bench.php"
			syms := make([]*Symbol, tc.n)
			for i := range syms {
				fqn := fmt.Sprintf("\\Bench%d", i)
				if tc.long {
					fqn = fmt.Sprintf("\\%s%d", strings.Repeat("DeepNamespace\\", 25), i)
				}
				syms[i] = &Symbol{URI: uri, FQN: fqn, Name: fmt.Sprintf("Bench%d", i), Kind: KindClass}
			}
			idx.PutFile(uri, syms)
			if tc.collision {
				other := "file:///collision.php"
				duplicates := make([]*Symbol, tc.n/2)
				for i := range duplicates {
					duplicates[i] = &Symbol{URI: other, FQN: syms[i].FQN, Name: syms[i].Name, Kind: KindClass}
				}
				idx.PutFile(other, duplicates)
				idx.RemoveFile(other)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				immutableURIBenchmarkSink = idx.GetByURI(uri)
			}
		})
	}
}
