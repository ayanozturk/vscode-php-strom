package indexer

import (
	"strings"
	"sync"
)

const shards = 64

// Index is a concurrent, sharded in-memory symbol store.
type Index struct {
	shards [shards]shard
	// nameShards holds the lowercase-name secondary index, sharded by the name
	// itself (not the symbol's FQN) so GetByName touches exactly one shard.
	nameShards [shards]nameShard
	muURI      sync.Mutex
	uriToFQNs  map[string][]string // published FQN slices are immutable; replace or delete only
}

type nameShard struct {
	mu          sync.RWMutex
	byNameLower map[string][]*Symbol // lowercase unqualified name → symbols
}

type shard struct {
	mu    sync.RWMutex
	byFQN map[string]*Symbol // FQN → symbol
	// byOwnerLower is keyed by lowercase owner FQN (before "::"), then by the
	// member's own FQN, mirroring byFQN's overwrite-on-collision semantics:
	// distinct files that (legitimately, e.g. Symfony's per-scenario test
	// fixtures) declare a member under the exact same FQN must not leave
	// stale entries from a superseded file sitting alongside the current one.
	// A plain append-only []*Symbol here previously accumulated exactly that
	// kind of stale duplicate.
	byOwnerLower map[string]map[string]*Symbol
}

func newIndex() *Index {
	idx := &Index{
		uriToFQNs: make(map[string][]string),
	}
	for i := range idx.shards {
		idx.shards[i].byFQN = make(map[string]*Symbol)
		idx.nameShards[i].byNameLower = make(map[string][]*Symbol)
		idx.shards[i].byOwnerLower = make(map[string]map[string]*Symbol)
	}
	return idx
}

func (idx *Index) shardFor(key string) *shard {
	h := fnv32(key)
	return &idx.shards[h%shards]
}

func (idx *Index) nameShardFor(nameLower string) *nameShard {
	return &idx.nameShards[fnv32(nameLower)%shards]
}

// symbolOwnerLower returns the lowercased owner FQN for a member symbol whose
// FQN has the "\Owner\Class::member" shape, or "", false for non-members.
func symbolOwnerLower(fqn string) (string, bool) {
	i := strings.Index(fqn, "::")
	if i < 0 {
		return "", false
	}
	return strings.ToLower(fqn[:i]), true
}

// PutFile replaces all symbols for a given URI atomically.
func (idx *Index) PutFile(uri string, symbols []*Symbol) {
	// First remove all old symbols for this URI (only locks active shards containing the symbols)
	idx.RemoveFile(uri)

	var fqns []string
	if len(symbols) > 0 {
		fqns = make([]string, 0, len(symbols))
		grouped := make(map[*shard][]*Symbol, min(len(symbols), shards))
		ownerGrouped := make(map[*shard][]*Symbol, min(len(symbols), shards))
		for _, sym := range symbols {
			s := idx.shardFor(sym.FQN)
			grouped[s] = append(grouped[s], sym)
			fqns = append(fqns, sym.FQN)
			if ownerLower, ok := symbolOwnerLower(sym.FQN); ok {
				os := idx.shardFor(ownerLower)
				ownerGrouped[os] = append(ownerGrouped[os], sym)
			}
		}
		for s, shardSymbols := range grouped {
			s.mu.Lock()
			for _, sym := range shardSymbols {
				s.byFQN[sym.FQN] = sym
			}
			s.mu.Unlock()
		}
		type namedSymbol struct {
			nameLower string
			sym       *Symbol
		}
		nameGrouped := make(map[*nameShard][]namedSymbol, min(len(symbols), shards))
		for _, sym := range symbols {
			nameLower := strings.ToLower(sym.Name)
			ns := idx.nameShardFor(nameLower)
			nameGrouped[ns] = append(nameGrouped[ns], namedSymbol{nameLower, sym})
		}
		for ns, entries := range nameGrouped {
			ns.mu.Lock()
			for _, e := range entries {
				ns.byNameLower[e.nameLower] = append(ns.byNameLower[e.nameLower], e.sym)
			}
			ns.mu.Unlock()
		}
		for s, shardSymbols := range ownerGrouped {
			s.mu.Lock()
			for _, sym := range shardSymbols {
				ownerLower, _ := symbolOwnerLower(sym.FQN)
				members := s.byOwnerLower[ownerLower]
				if members == nil {
					members = make(map[string]*Symbol)
					s.byOwnerLower[ownerLower] = members
				}
				members[sym.FQN] = sym
			}
			s.mu.Unlock()
		}
	}

	idx.muURI.Lock()
	if len(fqns) > 0 {
		idx.uriToFQNs[uri] = fqns
	} else {
		delete(idx.uriToFQNs, uri)
	}
	idx.muURI.Unlock()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// RemoveFile removes all symbols for a URI.
func (idx *Index) RemoveFile(uri string) {
	idx.muURI.Lock()
	fqns, ok := idx.uriToFQNs[uri]
	if !ok {
		idx.muURI.Unlock()
		return
	}
	delete(idx.uriToFQNs, uri)
	idx.muURI.Unlock()

	type ownerFQN struct {
		ownerLower string
		fqn        string
	}

	grouped := make(map[*shard][]string, min(len(fqns), shards))
	ownerGrouped := make(map[*shard][]ownerFQN, min(len(fqns), shards))
	for _, fqn := range fqns {
		s := idx.shardFor(fqn)
		grouped[s] = append(grouped[s], fqn)
		if ownerLower, ok := symbolOwnerLower(fqn); ok {
			os := idx.shardFor(ownerLower)
			ownerGrouped[os] = append(ownerGrouped[os], ownerFQN{ownerLower: ownerLower, fqn: fqn})
		}
	}

	// Names of the symbols actually removed from byFQN, grouped by the name
	// shard that indexes them. Locks are taken one at a time, never nested.
	removedNames := make(map[*nameShard][]string, min(len(fqns), shards))
	for s, shardFQNs := range grouped {
		s.mu.Lock()
		for _, fqn := range shardFQNs {
			sym, exists := s.byFQN[fqn]
			if !exists {
				continue
			}
			nameLower := strings.ToLower(sym.Name)
			ns := idx.nameShardFor(nameLower)
			removedNames[ns] = append(removedNames[ns], nameLower)
			delete(s.byFQN, fqn)
		}
		s.mu.Unlock()
	}
	for ns, names := range removedNames {
		ns.mu.Lock()
		for _, nameLower := range names {
			current := ns.byNameLower[nameLower]
			if len(current) == 0 {
				continue
			}
			updated := current[:0]
			for _, existing := range current {
				if existing.URI != uri {
					updated = append(updated, existing)
				}
			}
			if len(updated) == 0 {
				delete(ns.byNameLower, nameLower)
			} else {
				// Clear the dropped tail so removed symbols can be collected.
				clear(current[len(updated):])
				ns.byNameLower[nameLower] = updated
			}
		}
		ns.mu.Unlock()
	}

	// byOwnerLower is keyed by (ownerLower, fqn), mirroring byFQN's own
	// unconditional delete-by-key above: whichever file currently "owns" a
	// colliding FQN in byFQN is the same one byOwnerLower reflects.
	for s, entries := range ownerGrouped {
		s.mu.Lock()
		for _, e := range entries {
			members := s.byOwnerLower[e.ownerLower]
			if members == nil {
				continue
			}
			delete(members, e.fqn)
			if len(members) == 0 {
				delete(s.byOwnerLower, e.ownerLower)
			}
		}
		s.mu.Unlock()
	}
}

// Size returns the number of indexed symbols without materialising a full slice.
func (idx *Index) Size() int {
	total := 0
	for i := range idx.shards {
		s := &idx.shards[i]
		s.mu.RLock()
		total += len(s.byFQN)
		s.mu.RUnlock()
	}
	return total
}

// GetByFQN returns the symbol with the given fully-qualified name, or nil.
// Accepts names with or without a leading backslash without heap-allocating
// when prepending the backslash for typical FQN lengths.
func (idx *Index) GetByFQN(fqn string) *Symbol {
	if fqn == "" {
		return nil
	}
	if fqn[0] == '\\' {
		s := idx.shardFor(fqn)
		s.mu.RLock()
		sym := s.byFQN[fqn]
		s.mu.RUnlock()
		return sym
	}
	if len(fqn) < 255 {
		var buf [256]byte
		buf[0] = '\\'
		copy(buf[1:], fqn)
		keyBytes := buf[:1+len(fqn)]
		s := &idx.shards[fnv32Bytes(keyBytes)%shards]
		s.mu.RLock()
		sym := s.byFQN[string(keyBytes)]
		s.mu.RUnlock()
		return sym
	}
	key := `\` + fqn
	s := idx.shardFor(key)
	s.mu.RLock()
	sym := s.byFQN[key]
	s.mu.RUnlock()
	return sym
}

// asciiLowerToBuf writes the ASCII-lowercased form of s into buf if s is pure
// ASCII and len(s) <= len(buf). Returns (buf[:len(s)], true) on success, or
// (nil, false) when the caller must fall back to strings.ToLower(s).
func asciiLowerToBuf(s string, buf *[256]byte) ([]byte, bool) {
	if len(s) > len(buf) {
		return nil, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return nil, false
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	return buf[:len(s)], true
}

// GetByName returns all symbols whose unqualified name matches (case-insensitive).
// This is an O(1) lookup: one shard lock and one map probe, backed by the
// name-sharded byNameLower secondary index.
func (idx *Index) GetByName(name string) []*Symbol {
	var buf [256]byte
	if lower, ok := asciiLowerToBuf(name, &buf); ok {
		ns := &idx.nameShards[fnv32Bytes(lower)%shards]
		ns.mu.RLock()
		found := ns.byNameLower[string(lower)]
		if len(found) == 0 {
			ns.mu.RUnlock()
			return nil
		}
		out := append(make([]*Symbol, 0, len(found)), found...)
		ns.mu.RUnlock()
		return out
	}
	nameLower := strings.ToLower(name)
	ns := idx.nameShardFor(nameLower)
	ns.mu.RLock()
	defer ns.mu.RUnlock()
	found := ns.byNameLower[nameLower]
	if len(found) == 0 {
		return nil
	}
	// Copy: writers filter the stored slice in place.
	return append(make([]*Symbol, 0, len(found)), found...)
}

// GetByURI returns all symbols declared in a file.
// Uses the uriToFQNs lookup to avoid scanning all shards.
func (idx *Index) GetByURI(uri string) []*Symbol {
	idx.muURI.Lock()
	fqns := idx.uriToFQNs[uri]
	if len(fqns) == 0 {
		idx.muURI.Unlock()
		return nil
	}
	// PutFile owns a new FQN slice on every publication, and RemoveFile
	// only deletes the map entry. Holding this immutable slice snapshot is
	// safe after unlocking, without allocating a copy before taking shard locks.
	idx.muURI.Unlock()

	all := make([]*Symbol, 0, len(fqns))
	for _, fqn := range fqns {
		s := idx.shardFor(fqn)
		s.mu.RLock()
		if sym := s.byFQN[fqn]; sym != nil {
			all = append(all, sym)
		}
		s.mu.RUnlock()
	}
	return all
}

// Search does a case-insensitive substring match against symbol names.
// Caller should limit results.
func (idx *Index) Search(query string) []*Symbol {
	lower := strings.ToLower(query)
	var results []*Symbol
	for i := range idx.shards {
		s := &idx.shards[i]
		s.mu.RLock()
		for _, sym := range s.byFQN {
			if strings.Contains(strings.ToLower(sym.Name), lower) {
				results = append(results, sym)
			}
		}
		s.mu.RUnlock()
	}
	return results
}

// MethodsByOwner returns members (methods, promoted properties, etc.) whose
// FQN is "ownerFQN::member", matched case-insensitively on ownerFQN. Backed
// by the byOwnerLower secondary index, so this is an O(1) shard lookup
// instead of a linear scan over every indexed symbol.
func (idx *Index) MethodsByOwner(ownerFQN string) []*Symbol {
	var buf [256]byte
	if lower, ok := asciiLowerToBuf(ownerFQN, &buf); ok {
		s := &idx.shards[fnv32Bytes(lower)%shards]
		s.mu.RLock()
		members := s.byOwnerLower[string(lower)]
		if len(members) == 0 {
			s.mu.RUnlock()
			return nil
		}
		out := make([]*Symbol, 0, len(members))
		for _, sym := range members {
			out = append(out, sym)
		}
		s.mu.RUnlock()
		return out
	}
	ownerLower := strings.ToLower(ownerFQN)
	s := idx.shardFor(ownerLower)
	s.mu.RLock()
	defer s.mu.RUnlock()
	members := s.byOwnerLower[ownerLower]
	if len(members) == 0 {
		return nil
	}
	out := make([]*Symbol, 0, len(members))
	for _, sym := range members {
		out = append(out, sym)
	}
	return out
}

// MemberByOwner returns the member of ownerFQN with the given kind whose short name
// matches case-insensitively, scanning only that owner's members.
func (idx *Index) MemberByOwner(ownerFQN, name string, kind SymbolKind) *Symbol {
	var buf [256]byte
	if lower, ok := asciiLowerToBuf(ownerFQN, &buf); ok {
		s := &idx.shards[fnv32Bytes(lower)%shards]
		s.mu.RLock()
		for _, sym := range s.byOwnerLower[string(lower)] {
			if sym.Kind == kind && strings.EqualFold(sym.Name, name) {
				s.mu.RUnlock()
				return sym
			}
		}
		s.mu.RUnlock()
		return nil
	}
	ownerLower := strings.ToLower(ownerFQN)
	s := idx.shardFor(ownerLower)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sym := range s.byOwnerLower[ownerLower] {
		if sym.Kind == kind && strings.EqualFold(sym.Name, name) {
			return sym
		}
	}
	return nil
}

// FuzzySearch matches acronyms / camelCase abbreviations.
// E.g. "HM" matches "HttpManager".
func (idx *Index) FuzzySearch(query string) []*Symbol {
	var results []*Symbol
	for i := range idx.shards {
		s := &idx.shards[i]
		s.mu.RLock()
		for _, sym := range s.byFQN {
			if camelMatch(sym.Name, query) {
				results = append(results, sym)
			}
		}
		s.mu.RUnlock()
	}
	return results
}

// AllSymbols returns a flat copy of every symbol in the index.
func (idx *Index) AllSymbols() []*Symbol {
	var all []*Symbol
	for i := range idx.shards {
		s := &idx.shards[i]
		s.mu.RLock()
		for _, sym := range s.byFQN {
			all = append(all, sym)
		}
		s.mu.RUnlock()
	}
	return all
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

func fnv32(s string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

func fnv32Bytes(b []byte) uint32 {
	var h uint32 = 2166136261
	for _, c := range b {
		h ^= uint32(c)
		h *= 16777619
	}
	return h
}

// camelMatch returns true if query is a prefix sequence of uppercase initials
// from name, e.g. camelMatch("HttpResponseFactory", "HRF") → true.
func camelMatch(name, query string) bool {
	qi := 0
	q := strings.ToUpper(query)
	for _, ch := range name {
		if qi >= len(q) {
			return true
		}
		if strings.ToUpper(string(ch)) == string(q[qi]) {
			qi++
		}
	}
	return qi >= len(q)
}
