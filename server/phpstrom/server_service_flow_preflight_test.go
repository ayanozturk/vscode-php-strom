package phpstrom

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/ayanozturk/vscode-php-strom/indexer"
	"github.com/ayanozturk/vscode-php-strom/lsp"
)

func writeServiceFlowWireOpen(t *testing.T, input *bytes.Buffer, uri, source string) {
	t.Helper()
	raw, err := json.Marshal(lsp.DidOpenTextDocumentParams{TextDocument: lsp.TextDocumentItem{
		URI: uri, LanguageID: "php", Version: 1, Text: source,
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeTestNotification(t, input, "textDocument/didOpen", raw)
}

func writeServiceFlowWireSave(t *testing.T, input *bytes.Buffer, uri string) {
	t.Helper()
	raw, err := json.Marshal(lsp.DidSaveTextDocumentParams{TextDocument: lsp.TextDocumentIdentifier{URI: uri}})
	if err != nil {
		t.Fatal(err)
	}
	writeTestNotification(t, input, "textDocument/didSave", raw)
}

func readServiceFlowWireDiagnostics(t *testing.T, output *bytes.Buffer, uri string) []lsp.Diagnostic {
	t.Helper()
	reader := &Server{reader: bufio.NewReader(output)}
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
			if err := json.Unmarshal(frame.Params, &params); err != nil || params.URI != uri {
				t.Fatalf("unexpected diagnostics frame: %+v (%v)", params, err)
			}
			diagnostics = params.Diagnostics
			published++
		case "phpstrom/indexingStarted", "phpstrom/indexingProgress", "phpstrom/indexingFinished":
			// Workspace metadata setup emits its own ordinary progress frames.
		case "phpstrom/saveAnalysisFinished":
			var params saveAnalysisFinishedParams
			if err := json.Unmarshal(frame.Params, &params); err != nil || params.URI != uri || !params.Published {
				t.Fatalf("unexpected save completion: %+v (%v)", params, err)
			}
			acknowledged++
		default:
			t.Fatalf("unexpected frame: %+v", frame)
		}
	}
	if published != 1 || acknowledged != 1 {
		t.Fatalf("expected one diagnostic publication and one save completion, got %d/%d", published, acknowledged)
	}
	return diagnostics
}

func runServiceFlowWire(t *testing.T, uri, source string, setup func(*Server)) []lsp.Diagnostic {
	t.Helper()
	var input, output bytes.Buffer
	s := NewServer(&input, &output)
	if setup != nil {
		setup(s)
	}
	writeServiceFlowWireOpen(t, &input, uri, source)
	writeServiceFlowWireSave(t, &input, uri)
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	return readServiceFlowWireDiagnostics(t, &output, uri)
}

func TestServiceFlowWirePreflightKeepsNonObjectFindings(t *testing.T) {
	const uri = "file:///service-flow/Scalar.php"
	for _, tc := range []struct {
		name, source string
		line         uint32
		message      string
	}{
		{"unassigned parameter", "<?php\nfunction consume(int $value): void {\n    $value->missing();\n}\n", 2, "Cannot call method missing() on int."},
		{"different assigned variable", "<?php\nfunction consume(int $value): void {\n    $other = 1;\n    $value->missing();\n}\n", 3, "Cannot call method missing() on int."},
		{"assigned receiver", "<?php\nfunction consume(int $value): void {\n    $value = 1;\n    $value->missing();\n}\n", 3, "Cannot call method missing() on 1."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diagnostics := runServiceFlowWire(t, uri, tc.source, nil)
			found := 0
			for _, d := range diagnostics {
				if d.Code == "Level2.MethodNonObject" || d.Code == "Level8.MethodNonObject" {
					if d.Range.Start.Line != tc.line || d.Message != tc.message {
						t.Fatalf("unexpected non-object finding: %+v", d)
					}
					found++
				}
			}
			if found != 1 {
				t.Fatalf("expected exactly one genuine scalar receiver finding, got %+v", diagnostics)
			}
			encoded, err := json.Marshal(diagnostics)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("framed diagnostic control: %s", encoded)
		})
	}
}

func TestServiceFlowWirePreflightPreservesAuthoritativeServiceResolution(t *testing.T) {
	root := t.TempDir()
	write := func(relative, content string) string {
		t.Helper()
		path := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("vendor/psr/container/ContainerInterface.php", `<?php
namespace Psr\Container;
interface ContainerInterface { public function get(string $id): ?object; }
`)
	write("vendor/symfony/dependency-injection/ContainerInterface.php", `<?php
namespace Symfony\Component\DependencyInjection;
use Psr\Container\ContainerInterface as PsrContainerInterface;
interface ContainerInterface extends PsrContainerInterface {}
`)
	write("src/Container.php", `<?php
namespace Framework;
class Container implements \Psr\Container\ContainerInterface { public function get(string $id): ?object { return null; } }
class RoutingEngine { public function routes(): array { return []; } }
class Kernel { public function getContainer(): Container { return new Container(); } }
class ExternalGateway { public function result(): ?object { return null; } }
`)
	write("var/cache/dev/App_KernelDebugContainer.xml", `<?xml version="1.0"?><container><services><service id="routing.engine" class="Framework\RoutingEngine" public="true"/></services></container>`)
	source := `<?php
$kernel = new \Framework\Kernel();
$container = $kernel->getContainer();
$engine = $container->get('routing.engine');
$routes = array_keys($engine->routes());
$gateway = new \Framework\ExternalGateway();
$result = $gateway->result();
$unrelated = $result->routes();
function invalid(int $number): void {
    $number->missing();
}
`
	uri := "file://" + filepath.ToSlash(write("scripts/consumer.php", source))
	diagnostics := runServiceFlowWire(t, uri, source, func(s *Server) {
		s.handler.idx.SetWorkspaceFolders([]indexer.WorkspaceFolder{{URI: "file://" + filepath.ToSlash(root), Name: "test"}})
		s.handler.idx.IndexWorkspace()
	})
	seen := map[uint32]int{}
	for _, d := range diagnostics {
		if d.Code == "Level2.MethodNonObject" || d.Code == "Level8.MethodNonObject" {
			seen[d.Range.Start.Line]++
		}
	}
	if len(seen) != 2 || seen[7] != 1 || seen[9] != 1 {
		t.Fatalf("service metadata must still suppress only the resolved receiver; got %+v", diagnostics)
	}
}
