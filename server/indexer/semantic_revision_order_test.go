package indexer

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/ayanozturk/tusk/analyse"
)

// Keep the original forward scan as an equivalence oracle. Insertion order,
// not the highest numeric revision, determines which matching event wins.
func forwardSemanticRevision(base uint64, events []semanticChangeEvent, text string) (uint64, bool) {
	revision, matched := base, false
	for _, event := range events {
		folded := strings.ToLower(text)
		for _, name := range event.dependencyNames {
			if containsPHPIdentifier(folded, name) {
				revision, matched = event.revision, true
				break
			}
		}
	}
	return revision, matched
}

func TestDocumentSemanticRevisionOrderAndBoundaries(t *testing.T) {
	cases := []struct {
		name string
		text string
		logs []semanticChangeEvent
		want uint64
	}{
		{"no events", "Mixed Case", nil, 10},
		{"matching revisions use insertion order", "new FOO(); new Bar();", []semanticChangeEvent{{99, []string{"foo"}}, {11, []string{"bar"}}}, 11},
		{"latest miss falls back to earlier match", "new Foo();", []semanticChangeEvent{{11, []string{"foo"}}, {12, []string{"baz"}}}, 11},
		{"latest match suppresses older match", "foo(); bar();", []semanticChangeEvent{{11, []string{"foo"}}, {12, []string{"bar", "foo"}}, {13, nil}}, 12},
		{"no keyword embedded in another identifier", "foobar _foo foo9 naïvefoo fooé", []semanticChangeEvent{{11, []string{"foo"}}}, 10},
		{"one failed substring does not hide a later whole word", "foobar; \\Foo();", []semanticChangeEvent{{11, []string{"foo"}}}, 11},
		{"qualified names and a trailing identifier delimiter", "new \\ACME\\Fab();", []semanticChangeEvent{{11, []string{"acme\\fab"}}}, 11},
		{"qualified name prefix is not whole identifier", "new \\Acme\\Fab_1();", []semanticChangeEvent{{11, []string{"acme\\fab"}}}, 10},
		{"folded Unicode", "new Élan();", []semanticChangeEvent{{11, []string{"élan"}}}, 11},
		{"invalid UTF8 through the existing Go fold", "new \xff();", []semanticChangeEvent{{11, []string{"�"}}}, 11},
		{"noncanonical dependency is not case-folded again", "new Foo();", []semanticChangeEvent{{11, []string{"FOO", ""}}}, 10},
		{"one event with no dependencies", "Mixed Case", []semanticChangeEvent{{11, nil}}, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wi := WorkspaceIndexer{semanticBase: 10, semanticChanges: tc.logs}
			got := wi.documentSemanticRevisionLocked(tc.text)
			want, matched := forwardSemanticRevision(10, tc.logs, tc.text)
			if got != tc.want || got != want {
				t.Fatalf("revision=%d, want %d (forward=%d)", got, tc.want, want)
			}
			trace := wi.SemanticTrace()
			if trace.RevisionChecks != 1 || (trace.DependencyMatches == 1) != matched || trace.DependencyMatches > 1 {
				t.Fatalf("trace counters changed: %+v, matched %t", trace, matched)
			}
		})
	}
}

func TestDocumentSemanticRevisionMatchesForwardAfterCompaction(t *testing.T) {
	r := rand.New(rand.NewSource(620))
	names := []string{"", "Foo", "\\ACME\\FAB", "foo", "BAR", "éLAN", "a0", "Élan", "�", "foo9"}
	parts := []string{"", "new Foo()", "\\Acme\\Fab::BAR()", "foobAR", "foo9", "élan", "ÉLANé", "\xff", "x_foo", "foo_9", "$fOo", "a0", " FOO "}
	delimiters := []string{"", " ", "\n", "\\", "::", "_", "\t", ";"}
	for scenario := 0; scenario < 80; scenario++ {
		var wi WorkspaceIndexer
		var checks, matches uint64
		for at := 0; at < 100; at++ {
			var dependencies []string
			complete := true
			switch {
			case scenario%4 == 0: // Hit the event-count cap with valid events.
				dependencies = []string{names[1+r.Intn(len(names)-1)]}
			case (at+scenario)%37 == 0:
				complete = false
			case (at+scenario)%23 == 0:
				dependencies = make([]string, maxSemanticChangeDependencyNames+1)
			default:
				for n := r.Intn(7); n > 0; n-- {
					dependencies = append(dependencies, names[r.Intn(len(names))])
				}
			}
			wi.recordSemanticChangesLocked(analyse.ProjectIndexChanges{Complete: complete, DependencyNames: dependencies})
			if len(wi.semanticChanges) > maxSemanticChangeEvents {
				t.Fatalf("scenario %d exceeded the event cap", scenario)
			}
			if (!complete || len(dependencies) == 0 || len(dependencies) > maxSemanticChangeDependencyNames || scenario%4 == 0 && at == maxSemanticChangeEvents) &&
				(len(wi.semanticChanges) != 0 || wi.semanticBase != wi.semanticRevision) {
				t.Fatalf("scenario %d event %d did not compact", scenario, at)
			}
			var text strings.Builder
			for n := r.Intn(12); n > 0; n-- {
				text.WriteString(delimiters[r.Intn(len(delimiters))])
				text.WriteString(parts[r.Intn(len(parts))])
			}
			input := text.String()
			want, matched := forwardSemanticRevision(wi.semanticBase, wi.semanticChanges, input)
			checks++
			if matched {
				matches++
			}
			if got := wi.documentSemanticRevisionLocked(input); got != want {
				t.Fatalf("scenario %d event %d: revision %d != %d for %q", scenario, at, got, want, input)
			}
			trace := wi.SemanticTrace()
			if trace.RevisionChecks != checks || trace.DependencyMatches != matches {
				t.Fatalf("scenario %d event %d changed trace accounting: %+v", scenario, at, trace)
			}
		}
	}
}

var semanticRevisionBenchmarkResult uint64

func BenchmarkDocumentSemanticRevision(b *testing.B) {
	events := make([]semanticChangeEvent, 48)
	for i := range events {
		events[i] = semanticChangeEvent{revision: uint64(i + 2), dependencyNames: []string{fmt.Sprintf("feature%03d", i)}}
	}
	upper := "<?php\n" + strings.Repeat("// An Ordinary Source Note\n", 2500)
	lower := strings.ToLower(upper)
	fixtures := []struct {
		name   string
		text   string
		events []semanticChangeEvent
	}{
		{"NoEvents", upper, nil},
		{"OneMiss", upper, events[:1]},
		{"LatestMatch", upper + "new FEATURE047();\n", events},
		{"EarliestMatch", upper + "new FEATURE000();\n", events},
		{"NoMatch", upper, events},
		{"LowercaseNoMatch", lower, events},
	}
	for _, f := range fixtures {
		b.Run(f.name, func(b *testing.B) {
			wi := WorkspaceIndexer{semanticBase: 1, semanticChanges: f.events}
			b.ReportAllocs()
			for b.Loop() {
				semanticRevisionBenchmarkResult = wi.documentSemanticRevisionLocked(f.text)
			}
		})
	}
}
