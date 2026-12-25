# Bundled MCP command

This directory carries the Tusk 0.11.0 MCP command and tests as a standalone
Go module until a published Tusk pin includes cmd/tusk-mcp. Keep the parser
pin aligned with server/go.mod. The pinned syntax API predates ParseDocument,
so inspect.go uses Parse, lowers the selected declaration and reparses the
edited source for syntax previews. Source licensing is in mcp-licenses.

Run GOWORK=off go test ./... here. From the extension root, make package
stages both commands for each target. To test an upstream checkout instead,
set MCP_DIR=../tusk/cmd/tusk-mcp on that make invocation. The VSIX includes
the compiled executables and licenses only.
