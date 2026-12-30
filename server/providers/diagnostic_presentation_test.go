package providers

import (
	"maps"
	"math/rand"
	"strings"
	"testing"

	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func TestDiagnosticPresentationSuppressionMatchesPriorScan(t *testing.T) {
	reference := func(text string) map[uint32]struct{} {
		lines := make(map[uint32]struct{})
		for i, line := range strings.Split(text, "\n") {
			lower := strings.ToLower(line)
			if strings.Contains(lower, "@phpstan-ignore-line") || strings.Contains(lower, "@psalm-suppress") || strings.Contains(lower, "@phpcs:ignore") {
				lines[uint32(i)] = struct{}{}
			}
			if strings.Contains(lower, "@phpstan-ignore-next-line") || strings.Contains(lower, "@psalm-suppress-next-line") {
				lines[uint32(i+1)] = struct{}{}
			}
		}
		return lines
	}
	lines := []string{"", "<?php", "plain comment", "// @PHPSTAN-IGNORE-LINE", "// @phpstan-ignore-next-line", "@psalm-suppress-next-line", "@phpcs:ignore", "@param string", "🙂\xff\r", "@", "foo @phpstan-ignore-line @phpstan-ignore-next-line"}
	rng := rand.New(rand.NewSource(20261230))
	for i := 0; i < 1000; i++ {
		var source strings.Builder
		for range rng.Intn(50) {
			source.WriteString(lines[rng.Intn(len(lines))])
			if rng.Intn(2) == 0 {
				source.WriteString("\r")
			}
			source.WriteString("\n")
		}
		source.WriteString(lines[rng.Intn(len(lines))])
		got, want := collectInlineDiagnosticSuppressions(source.String()).ignoreLines, reference(source.String())
		if !maps.Equal(got, want) {
			t.Fatalf("suppression set changed: got %v want %v", got, want)
		}
	}
}

func TestDiagnosticPresentationPreservesCleanAndSuppressedReturnFindings(t *testing.T) {
	level := 9
	p := NewRegistry(nil, Config{AnalysisLevel: &level, DisabledAnalysis: DisabledAnalysis{Style: true, SideEffects: true}}).Diagnostics
	if got := p.Analyse("file:///clean.php", "<?php\nfunction clean(): int { return 1; }\n"); got == nil || len(got) != 0 {
		t.Fatalf("clean diagnostic response must remain non-nil empty, got %+v", got)
	}
	source := `<?php
function suppressed(): int {
    return 'bad'; // @phpstan-ignore-line
}
function ignoredNext(): int {
    // @phpstan-ignore-next-line
    return 'bad';
}
function retained(): int {
    return 'bad';
}
`
	got := p.Analyse("file:///suppressed.php", source)
	if len(got) != 1 || got[0].Code != "A.RETURN.TYPE" || got[0].Range.Start != (lsp.Position{Line: 9, Character: 4}) {
		t.Fatalf("expected exactly the unsuppressed return finding, got %+v", got)
	}
}
