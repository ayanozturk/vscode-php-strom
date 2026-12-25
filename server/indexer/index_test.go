package indexer

import (
	"strings"
	"testing"
)

func methodSymbol(uri, fqn, name string) *Symbol {
	return &Symbol{URI: uri, FQN: fqn, Name: name, Kind: KindMethod}
}

func TestMethodsByOwnerReflectsPutFile(t *testing.T) {
	idx := newIndex()
	idx.PutFile("file:///Foo.php", []*Symbol{
		{URI: "file:///Foo.php", FQN: `\Foo`, Name: "Foo", Kind: KindClass},
		methodSymbol("file:///Foo.php", `\Foo::bar`, "bar"),
		methodSymbol("file:///Foo.php", `\Foo::baz`, "baz"),
	})

	got := idx.MethodsByOwner(`\Foo`)
	if len(got) != 2 {
		t.Fatalf("expected 2 methods declared by \\Foo, got %d: %+v", len(got), got)
	}

	// Case-insensitive owner match, mirroring how classSym.FQN is looked up.
	if got := idx.MethodsByOwner(`\foo`); len(got) != 2 {
		t.Fatalf("expected case-insensitive owner match, got %d", len(got))
	}
}

func TestMethodsByOwnerClearedOnRemoveFile(t *testing.T) {
	idx := newIndex()
	idx.PutFile("file:///Foo.php", []*Symbol{
		methodSymbol("file:///Foo.php", `\Foo::bar`, "bar"),
		methodSymbol("file:///Foo.php", `\Foo::baz`, "baz"),
	})
	idx.RemoveFile("file:///Foo.php")

	if got := idx.MethodsByOwner(`\Foo`); len(got) != 0 {
		t.Fatalf("expected no methods after RemoveFile, got %d: %+v", len(got), got)
	}
}

func TestMethodsByOwnerStaysConsistentAcrossPutFileReplace(t *testing.T) {
	idx := newIndex()
	idx.PutFile("file:///Foo.php", []*Symbol{
		methodSymbol("file:///Foo.php", `\Foo::bar`, "bar"),
		methodSymbol("file:///Foo.php", `\Foo::baz`, "baz"),
	})
	// PutFile on the same URI must fully replace, not accumulate, the owner index.
	idx.PutFile("file:///Foo.php", []*Symbol{
		methodSymbol("file:///Foo.php", `\Foo::bar`, "bar"),
	})

	got := idx.MethodsByOwner(`\Foo`)
	if len(got) != 1 || got[0].Name != "bar" {
		t.Fatalf("expected only 'bar' to remain after replace, got %d: %+v", len(got), got)
	}
}

func TestMethodsByOwnerDoesNotAccumulateStaleEntriesAcrossCollidingFiles(t *testing.T) {
	// Regression test: distinct files can legitimately declare a member under
	// the exact same FQN (e.g. Symfony's per-scenario ProjectServiceContainer
	// test fixtures, each in its own file but sharing one namespace+class
	// name). MethodsByOwner must reflect only the FQN's current owner in
	// byFQN, not accumulate every file that ever declared it.
	idx := newIndex()
	idx.PutFile("file:///fixtureA.php", []*Symbol{
		methodSymbol("file:///fixtureA.php", `\Foo::bar`, "bar"),
	})
	// A second, unrelated file declares a member under the identical FQN.
	idx.PutFile("file:///fixtureB.php", []*Symbol{
		methodSymbol("file:///fixtureB.php", `\Foo::bar`, "bar"),
		methodSymbol("file:///fixtureB.php", `\Foo::baz`, "baz"),
	})

	got := idx.MethodsByOwner(`\Foo`)
	if len(got) != 2 {
		t.Fatalf("expected 2 members (bar overwritten by fixtureB, baz added), got %d: %+v", len(got), got)
	}
	for _, m := range got {
		if m.URI != "file:///fixtureB.php" {
			t.Fatalf("expected all members to belong to the current owner fixtureB, got member from %s", m.URI)
		}
	}
}

func TestMethodsByOwnerIsolatesDifferentOwnersInSameShard(t *testing.T) {
	idx := newIndex()
	// Multiple unrelated classes across multiple files must not bleed into
	// each other's owner bucket, including when two owners happen to land in
	// the same shard.
	idx.PutFile("file:///A.php", []*Symbol{methodSymbol("file:///A.php", `\A::run`, "run")})
	idx.PutFile("file:///B.php", []*Symbol{methodSymbol("file:///B.php", `\B::run`, "run")})

	a := idx.MethodsByOwner(`\A`)
	b := idx.MethodsByOwner(`\B`)
	if len(a) != 1 || a[0].FQN != `\A::run` {
		t.Fatalf("expected exactly \\A::run for owner \\A, got %+v", a)
	}
	if len(b) != 1 || b[0].FQN != `\B::run` {
		t.Fatalf("expected exactly \\B::run for owner \\B, got %+v", b)
	}
}

func TestMemberByOwnerMatchesKindAndCaseOnlyWithinOwner(t *testing.T) {
	idx := newIndex()
	idx.PutFile("file:///A.php", []*Symbol{
		{URI: "file:///A.php", FQN: `\A`, Name: "A", Kind: KindClass},
		methodSymbol("file:///A.php", `\A::doWork`, "doWork"),
		{URI: "file:///A.php", FQN: `\A::$items`, Name: "items", Kind: KindProperty},
		{URI: "file:///A.php", FQN: `\A::LIMIT`, Name: "LIMIT", Kind: KindConstant},
	})
	idx.PutFile("file:///B.php", []*Symbol{
		methodSymbol("file:///B.php", `\B::doWork`, "doWork"),
	})

	if got := idx.MemberByOwner(`\a`, "DOWORK", KindMethod); got == nil || got.FQN != `\A::doWork` {
		t.Fatalf("expected case-insensitive method match on \\A, got %+v", got)
	}
	if got := idx.MemberByOwner(`\A`, "items", KindProperty); got == nil || got.FQN != `\A::$items` {
		t.Fatalf("expected property match, got %+v", got)
	}
	if got := idx.MemberByOwner(`\A`, "LIMIT", KindConstant); got == nil {
		t.Fatal("expected constant match")
	}
	if got := idx.MemberByOwner(`\A`, "items", KindMethod); got != nil {
		t.Fatalf("kind must be enforced, got %+v", got)
	}
	if got := idx.MemberByOwner(`\C`, "doWork", KindMethod); got != nil {
		t.Fatalf("member of another owner must not match, got %+v", got)
	}
}

func TestGetByFQNAcceptsBareAndLeadingSlashZeroAlloc(t *testing.T) {
	idx := newIndex()
	longBare := strings.Repeat("LongNamespace\\", 20) + "TargetClass"
	idx.PutFile("file:///A.php", []*Symbol{
		{URI: "file:///A.php", FQN: `\App\Service\UserManager`, Name: "UserManager", Kind: KindClass},
		{URI: "file:///A.php", FQN: `\` + longBare, Name: "TargetClass", Kind: KindClass},
	})

	if got := idx.GetByFQN(`\App\Service\UserManager`); got == nil || got.Name != "UserManager" {
		t.Fatalf("expected match with leading slash, got %+v", got)
	}
	if got := idx.GetByFQN(`App\Service\UserManager`); got == nil || got.Name != "UserManager" {
		t.Fatalf("expected match without leading slash, got %+v", got)
	}
	if got := idx.GetByFQN(longBare); got == nil || got.Name != "TargetClass" {
		t.Fatalf("expected match for >256-byte bare FQN, got %+v", got)
	}
	if got := idx.GetByFQN(""); got != nil {
		t.Fatalf("expected nil for empty FQN, got %+v", got)
	}

	allocs := testing.AllocsPerRun(100, func() {
		if idx.GetByFQN(`App\Service\UserManager`) == nil {
			t.Fatal("missing symbol")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs for bare FQN lookup, got %v", allocs)
	}
}

func TestMemberByOwnerZeroAlloc(t *testing.T) {
	idx := newIndex()
	idx.PutFile("file:///A.php", []*Symbol{
		{URI: "file:///A.php", FQN: `\App\Service\UserManager::findUser`, Name: "findUser", Kind: KindMethod},
	})
	if got := idx.MemberByOwner(`\APP\Service\UserManager`, "FINDUSER", KindMethod); got == nil || got.Name != "findUser" {
		t.Fatalf("expected case-insensitive method match, got %+v", got)
	}
	allocs := testing.AllocsPerRun(100, func() {
		if idx.MemberByOwner(`\App\Service\UserManager`, "findUser", KindMethod) == nil {
			t.Fatal("missing method")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs for MemberByOwner, got %v", allocs)
	}
}

