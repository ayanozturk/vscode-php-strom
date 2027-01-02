<p align="center">
  <img src="phpstrom-logo.png" alt="PHP Strom logo" width="180">
</p>

<h1 align="center">PHP Strom</h1>

Open-source PHP language support for VS Code. A TypeScript client talks to a bundled Go language server that runs [tusk](https://github.com/ayanozturk/tusk) for parsing, indexing, and diagnostics.

Not a complete Intelephense/PhpStorm stand-in. Unimplemented LSP features (formatting, rename, folding, code actions, code lens, inlay hints, document links, type hierarchy, implementations, references, highlights, and similar) are not advertised until implemented.

## Tusk MCP for AI tools

The PHP Strom VSIX includes the Tusk MCP server for macOS, Linux and Windows
on x64 and ARM64. On VS Code hosts with native MCP provider support, open
a trusted local PHP workspace and run **MCP: List Servers**. Select **Tusk**
and approve the server if prompted. VS Code controls tool discovery, startup
and permissions. No separate Go installation or `.vscode/mcp.json` is needed.
Other editors and external clients manage their own MCP configurations.

The extension advertises one local stdio server per supported workspace folder.
Each server can read PHP files under that folder. It provides 16 read-only tools,
including semantic search, diagnostics, call graphs, validated style fixes and edit previews. Tool
results can be passed to your model by the client. Watch mode is enabled,
with full-scan fallback. Persistent disk caching is off. Disable
`phpstrom.mcp.enabled` to withdraw the provider's definitions. Remove any
manual Tusk entry you previously added if you see duplicate servers.

## What it does now

- Workspace indexing of PHP files, with bundled extension stubs and Composer PHP-version detection (`auto` → `composer.json`, else 8.3)
- Diagnostics from the parser analyser (syntax, undefined symbols/variables, class model, invalid calls, language, types, visibility, throws, deprecated, unreachable, empty statements, assignment-in-condition; optional side-effects and style). Toggle families under `phpstrom.diagnostics.analysis.*`
- Hover (inferred type + PHPDoc when indexed)
- Go to definition and declaration, including typed `->` / `::` members
- Go to type definition
- Signature help for calls and `new`
- Completion from the symbol index plus PHP keywords
- Document outline and workspace symbol search
- Problems view (list/tree, path/regex/error filters) and status for indexing/analysis
- Commands: restart server, clear cache, re-index, refresh problems scan

## PHPStan rule-class parity

The latest canonical [Tusk PHPStan rule-class ledger](https://github.com/ayanozturk/tusk/blob/main/docs/phpstan-rule-coverage.md) tracks PHPStan 2.4.1's 330 distinct stock rule classes across levels 0–10:

| Class status | Classes | Share of 330 |
| --- | ---: | ---: |
| Full | 4 | 1.2% |
| Partial | 21 | 6.4% |
| Unsupported | 0 | 0.0% |
| Unreviewed | 305 | 92.4% |
| **Total** | **330** | **100%** |

This is the upstream **Tusk main** snapshot, not a coverage claim for the extension package. PHP Strom 1.1.15 currently pins bundled Tusk `v1.0.1-dev.11` in `server/go.mod`; the table does not imply that release contains every change in the latest ledger. Counts are PHPStan rule classes, not the 1,196 pinned fixture executions. Keep this snapshot aligned with Tusk's canonical ledger when the upstream class inventory or statuses change; link the exact ledger rather than duplicating detailed rule decisions here.

## Install

Marketplace publisher: `AOSSoftware`. Or build a VSIX locally:

```sh
make install    # Go server + extension, package, install into VS Code
# or
make package    # VSIX only
```

Needs Go 1.26+, Node.js, and the `code` CLI on `PATH` for `make install`.
A Node `DEP0169` (`url.parse`) warning from `code --install-extension` is upstream
([vscode#319867](https://github.com/microsoft/vscode/issues/319867)); `make install`
disables that warning only for the install child process. Our packaging path has no
`url.parse` callers.

## Release

Move the entries under `Unreleased` in [CHANGELOG.md](CHANGELOG.md) into the new version, then bump and validate the extension with `make release`. After the version commit is on `main` and has passed release validation, run the **Publish extension** GitHub Actions workflow on `main` with that full lowercase commit SHA (`expected_sha`) and the version from `package.json` (`expected_version`). The workflow stops before packaging if the commit or version differs. If `main` has moved, revalidate it before dispatching again. The workflow packages one VSIX and publishes that exact file to both the VS Code Marketplace and Open VSX.

The workflow requires repository Actions secrets named `VSCE_PAT` and `OVSX_PAT`. The equivalent local command is:

```sh
VSCE_PAT=... OVSX_PAT=... make publish-all
```

Use `make publish-marketplace` or `make publish-open-vsx` when intentionally publishing to only one registry. `make publish` remains an alias for the VS Code Marketplace target.

## Develop

Release and local builds use the parser revision pinned in `server/go.mod`. They do not require a sibling checkout.

```sh
make build-server-local   # host language-server binary
make build-ext
make test-server
make test-ext
make test-editor-latency  # synthetic editor-path regression gate
```

Local extension JavaScript is always `dist/extension.js` (webpack via `make build-ext` or `npm run package`); `out/` is only the test harness.

To build against a local parser checkout:

```sh
make build-server-dev LOCAL_TUSK_DIR=/path/to/tusk
make test-server-dev
```

## Configuration

Settings live under `phpstrom.*` in VS Code. The ones that affect behaviour today:

- `phpstrom.enable`
- `phpstrom.environment.phpVersion` / `phpVersionOverride` / `includePaths`
- `phpstrom.files.associations` / `files.exclude` / `files.maxSize`
- `phpstrom.stubs`
- `phpstrom.diagnostics.enable` / `run` / `workspaceScanOnStart` / `exclude` / `overrides`
- `phpstrom.diagnostics.analysis.*` (style and side-effects default off)

`phpstrom.diagnostics.overrides` example:

```json
{
  "phpstrom.diagnostics.overrides": {
    "PSR1.Classes.ClassDeclaration.PascalCase": {
      "classes": ["/^Legacy_/", "SpecialClass"]
    }
  }
}
```

Format, completion `use`-insert, and PHPDoc generation settings exist in the schema but have no working Go providers yet. Code lens and inlay-hint settings were removed from the schema until real providers exist.

## Packaging

One VSIX bundles language-server binaries for `darwin-arm64`, `darwin-x64`, `linux-arm64`, `linux-x64`, `win32-arm64`, and `win32-x64`.

## License

MIT. Source: https://github.com/ayanozturk/vscode-php-strom
