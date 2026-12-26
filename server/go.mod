module github.com/ayanozturk/vscode-php-strom

go 1.27.0

toolchain go1.27.5

// Pin tracks tusk main. Recent notable fixes (see tusk's
// own commit history for detail): Phase 4 CST-direct analysis path
// (AnalysisContext.Content); several O(N^2) performance fixes in the
// CST-direct diagnostics/lowering/indexing paths (shared-parse reuse,
// per-class lowering memoization, positionAt on long single-line files,
// ProjectUsageGraph re-indexing); a large ext/standard phpstubs coverage
// gap plus new Mbstring/PDO/ddtrace stubs; a $this-in-property-hooks
// binder fix; a reserved-word method/member name fix (e.g. `function
// declare()`); a false-positive fix for enum case values that are valid
// PHP 8.1+ constant expressions we can't statically evaluate (e.g.
// `OtherEnum::CASE->value`); a LineTable rebuild-per-diagnostic fix
// (diagnostics scan on a real 10k-file workspace: 31s -> 5s); and a
// LexAllContext token-slice pre-sizing fix (biggest single allocator on a
// real 16.6k-file workspace, -38% on its own footprint); three parser
// correctness fixes (reserved-word class names in expression position,
// `self::$$dynamicProp`, and `yield from` nested in an expression - the
// last was silently building the wrong tree even in cases that didn't
// error, e.g. Symfony's own AmpResponseV4.php); and a Level0.Symbols
// false-positive fix for `$var::staticMethod()` / `$this::method()`
// (variable class was lowered without "$" and inventing `…\var`).
// The current pin also preserves PHPDoc through method and property attributes,
// contextual named-argument identifiers, array-shorthand union arms, generic repository
// return contracts, type aliases in local @var annotations, and guaranteed
// retry-loop catch assignments. Callback contracts now retain signature metadata,
// infer supported closure/arrow returns, and preserve generic call-site bindings.
// It also includes compound-guard narrowing, integer-range return compatibility,
// array-shape and callable fixes, more conservative empty-array diagnostics,
// and PHPDoc class-constant (self::CONST_*, ClassName::CONST_*) and utility
// types (int-mask, int-mask-of, key-of, value-of).
// Sibling override: make test-server-dev.
// Checklist: make pin-parser-checklist
require github.com/ayanozturk/tusk v1.0.1-dev.10
