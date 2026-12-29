package providers

import "testing"

func TestServiceFlowPreflightAssignmentTargetsCoverSupportedScopes(t *testing.T) {
	source := `<?php
$root = 1;
function plain(int $parameter): void { $local = 2; }
class Example { public function example(): void { $member = 3; } }
enum ExampleEnum { case A; public function example(): void { $enumLocal = 4; } }
`
	snapshot := parseSemanticSnapshot(source)
	if snapshot.parsed != nil {
		defer snapshot.parsed.Release()
	}
	targets := serviceFlowAssignmentTargets(snapshot.nodes)
	for _, name := range []string{"root", "local", "member", "enumLocal"} {
		if _, ok := targets[name]; !ok {
			t.Fatalf("eligible assignment %q missing from conservative preflight: %+v", name, targets)
		}
	}
	if _, ok := targets["parameter"]; ok {
		t.Fatalf("unassigned parameter should not need the existing service flow fallback: %+v", targets)
	}
}
