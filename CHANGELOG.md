# Changelog

All notable changes to PHP Strom are documented in this file.

## 1.1.15

### Changed

- Update the bundled Tusk analyser to recognise tool-specific PHPDoc before standard tags, resolve imported type aliases, and use inherited method PHPDoc when checking for missing types.

### Fixed

- Build against VS Code 1.89's type definitions while keeping native MCP registration limited to hosts that support it.
- Verify matching Tusk versions when packaging, whether each Go module uses a single-line or grouped dependency declaration.

## 1.1.14 - 2026-12-26

This release includes the changes listed for 1.1.11 below and the subsequent analyser updates.

### Changed

- Improve PHPDoc diagnostics for class-constant and utility types, including `key-of` and `int-mask-of`.
- Improve variable-flow diagnostics for short-circuit assignments, `isset` and coalesce guards, and by-reference outputs on typed receivers.

### Fixed

- Avoid a crash in the bundled analyser's shared cache.

## 1.1.11

This update includes the work from the unreleased 1.1.1–1.1.10 builds.

### Added

- Bundle Tusk MCP for all six desktop targets and register it automatically for trusted workspace folders on supported VS Code hosts. Set `phpstrom.mcp.enabled` to false to opt out.
- Preview validated whitespace fixes through `tusk_fix` and discover supported rules with `tusk_rules`.

### Changed

- Faster diagnostic and editor position mapping on long ASCII lines, including in files that also contain Unicode. Unicode positions and CRLF line endings are handled as before.
- Resolve diagnostic positions through a per-document line table instead of rescanning and copying the document for every diagnostic (about 3.5× faster in the 300 KB benchmark).
- Speed up hover and go-to-definition by skipping functions that cannot contain the requested line during type inference (about 13× faster in the 300 KB benchmark).
- Reduce copying and allocations when indexing workspaces and running diagnostics, with faster symbol lookups, cheaper re-indexing of unchanged documents, lower per-keystroke costs, and faster signature help and suppression scanning.
- Update the bundled Tusk analyser to share structured generic inference across functions and methods, validate supported method and constructor arguments against template bounds, and preserve those bounds in inferred returns and when forwarding nullable template arguments.

### Fixed

- Skip nested vendor folders during workspace discovery, and prevent unrelated method results when hovering over PHP keywords.
- Improve parser handling of PHP 8.3 readonly anonymous classes and interpolated `${...}` statement expressions.
- On macOS and Linux, the language server can start from a read-only installation when its bundled binary is already executable. The extension still tries to repair a missing execute bit.
- Packaging stops if a platform build fails or produces no binary. Packaged language-server and MCP executables now use the same verified Go patch release and Tusk revision.
- Update the system dependency linked by the Windows MCP executables.

## 1.1.0 - 2026-10-13

### Changed

- Updated the bundled Tusk parser and analyser to the current pinned revision, including recent indexing and analysis performance improvements.

## 1.0.0 - 2026-10-11

### Added

- Initial 1.0 release of PHP language support for VS Code, with workspace indexing, diagnostics, hover, navigation, signature help, completion, document outline, and workspace symbols.
- Bundled language-server binaries for macOS, Linux, and Windows on amd64 and arm64.

### Changed

- Documented the implemented language features and the LSP providers that are not yet available.

## 0.1.38 - 2026-09-08

### Fixed

- Reduced false-positive argument type diagnostics for list-shaped values.
- Preserved iterable PHPDoc on enum methods and promoted parameters.

### Changed

- Made `onSave` the default diagnostics mode so PHP files are not fully re-analysed while typing.

## 0.1.37 - 2026-09-08

### Fixed

- Correctly treated code after a return followed by a trailing comment as unreachable.

## 0.1.36 - 2026-09-08

### Added

- Added memory limit handling and prioritised class members in completion results.

### Changed

- Removed the unused TypeScript language server and stopped advertising unsupported LSP capabilities.
- Built the extension client into `dist/` consistently for Makefile builds, tests, and extension-host debugging.
- Simplified the diagnostics view and updated PHP 8.5 stubs.

### Fixed

- Applied ternary and property-guard type narrowing to editor diagnostics.
- Honoured the configured analysis level and excluded vendored paths from reporting.
- Indexed enum `$name` and `$value` members and removed incorrect Doctrine value hovers.

## 0.1.35 - 2026-09-04

### Added

- Added Quick Config for choosing the analysis level.

### Fixed

- Improved PHPDoc type, bound, callable, argument, inheritance, and declaration diagnostics.
- Aligned built-in `DateTime` return types and expanded expression analysis.
- Mapped diagnostic spans to UTF-16 editor ranges.
- Improved callable, array-shape, union, nullable, and expression receiver analysis.
- Reduced false positives for built-in and trait methods.

### Changed

- Added per-family analysis toggles and removed PHPStan branding from analysis levels.
- Reused semantic snapshots across analysis, incrementally refreshed workspace semantics, and scoped cache invalidation by dependency.
- Reduced semantic fact and flow storage overhead.

## 0.1.29 - 2026-08-30

### Added

- Added workspace diagnostics progress tracking.
- Enabled the workspace diagnostics scan on startup by default.
- Added an editor latency regression gate.

### Changed

- Improved workspace indexing and cached definition and declaration lookups.

## 0.1.28 - 2026-08-27

Maintenance release.

## 0.1.27 - 2026-08-25

### Changed

- Integrated parser compatibility improvements.

## 0.1.26 - 2026-08-23

### Fixed

- Corrected generic PHPDoc method argument counts.

## 0.1.25 - 2026-08-22

### Changed

- Hardened parser fuzz integration and workspace file discovery.
