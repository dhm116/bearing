package model

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/vocab"
)

// Errors Extend returns, wrapped with the subject.
var (
	// ErrKindName means a configured kind's name is malformed or reserved.
	ErrKindName = errors.New("invalid kind name")
	// ErrKindExists means a kind is defined twice.
	ErrKindExists = errors.New("kind already defined")
	// ErrUnknownKind means a parent, domain or range names an undefined kind.
	ErrUnknownKind = errors.New("unknown kind")
	// ErrKindCycle means a kind is its own ancestor.
	ErrKindCycle = errors.New("kind cycle")
	// ErrShapeConflict means a predicate name would have a second shape.
	ErrShapeConflict = errors.New("predicate shape conflict")
	// ErrCoreWiden means a core predicate's domain or range would gain a core kind it doesn't already cover.
	ErrCoreWiden = errors.New("core predicate widened to a core kind")
	// ErrPredicateShape means a new predicate leaves its type, cardinality or conflict policy unset.
	ErrPredicateShape = errors.New("incomplete predicate shape")
	// ErrPredicateName means a predicate name is malformed or reserved.
	ErrPredicateName = errors.New("invalid predicate name")
)

// configuredKind is a configured kind's full name, <namespace>:<Kind>.
var configuredKind = regexp.MustCompile(`^([^:]+):[A-Z][A-Za-z0-9]*$`)

// KindDef is one kind of the vocabulary.
type KindDef struct {
	Name   Kind
	Parent Kind // empty: no parent
	// Identity says two records under the kind can be one thing, so kinds
	// whose lowest common ancestor it is may join (ADR 15). Only core and
	// operator kinds have it.
	Identity bool
	// Retired is when the config dropped the kind; zero means active. Only
	// WithRetired sets it. A retired kind is still valid and still resolves
	// its parent, so facts stored under it keep answering.
	Retired time.Time
}

// core is the core vocabulary, built once; registries are immutable, so
// every Core() call shares it.
var core = buildCore()

// Registry is the vocabulary the server booted with: core kinds and
// predicates, configured kinds, and adapter-declared attribute shapes.
// Immutable after construction, so safe to share. Predicates it returns
// share their Domain and Range slices; callers must not modify them.
type Registry struct {
	kinds    map[Kind]KindDef
	preds    map[string]Predicate
	children map[Kind][]Kind
	// matches maps a predicate to the predicates an exact_match maps onto it.
	matches map[string][]string
}

// Core returns the registry of the core kinds and predicates. A nil
// *Registry reads as Core() everywhere.
func Core() *Registry { return core }

// self is r, or the core vocabulary for a nil r.
func (r *Registry) self() *Registry {
	if r == nil {
		return core
	}
	return r
}

// buildCore builds the registry from pkg/vocab's core module.
func buildCore() *Registry {
	r := &Registry{kinds: map[Kind]KindDef{}, preds: map[string]Predicate{}}
	for _, t := range vocab.Core().Terms {
		if t.Type == modelv1alpha1.TermType_TERM_TYPE_KIND {
			r.kinds[Kind(t.Name)] = KindDef{Name: Kind(t.Name), Identity: t.Identity}
			continue
		}
		r.preds[t.Name] = Predicate{
			Name: t.Name, Relation: t.Type == modelv1alpha1.TermType_TERM_TYPE_RELATION,
			Domain: kindsOf(t.Domain), Range: kindsOf(t.Range),
			Type: t.ValueType, Cardinality: t.Cardinality, Conflict: t.Conflict,
		}
	}
	r.index()
	return r
}

// kindsOf converts a term's domain or range; nil stays nil (any kind).
func kindsOf(names []string) []Kind {
	if names == nil {
		return nil
	}
	out := make([]Kind, len(names))
	for i, n := range names {
		out[i] = Kind(n)
	}
	return out
}

func (r *Registry) index() {
	r.children = map[Kind][]Kind{}
	for _, k := range slices.Sorted(maps.Keys(r.kinds)) {
		if p := r.kinds[k].Parent; p != "" {
			r.children[p] = append(r.children[p], k)
		}
	}
}

// Extend returns a registry with kinds and preds added; r is unchanged. A
// predicate that exists must have the same shape, and its domain and range
// merge as a union, though only configured kinds may be added (a nil
// domain or range adds nothing, and one that is nil already stays any kind).
func (r *Registry) Extend(kinds []KindDef, preds []Predicate) (*Registry, error) {
	r = r.self()
	n := &Registry{kinds: maps.Clone(r.kinds), preds: maps.Clone(r.preds)}
	for _, d := range kinds {
		m := configuredKind.FindStringSubmatch(string(d.Name))
		switch {
		case m == nil:
			return nil, fmt.Errorf("kind %q: %w: want <namespace>:<Kind>, such as io.k8s:Service", clip(string(d.Name)), ErrKindName)
		case !vocab.ValidNamespace(m[1]):
			return nil, fmt.Errorf("kind %q: %w: the namespace must be a reverse domain, such as io.k8s", clip(string(d.Name)), ErrKindName)
		case m[1] == vocab.CoreNamespace || vocab.CoreLast(m[1]):
			// A namespace ending in core would read as core: in config, and so
			// the operator module could become the only source of kinds.
			return nil, fmt.Errorf("kind %q: %w: a namespace ending in core is reserved for %s", clip(string(d.Name)), ErrKindName, vocab.CoreNamespace)
		}
		if _, ok := n.kinds[d.Name]; ok {
			return nil, fmt.Errorf("kind %q: %w", clip(string(d.Name)), ErrKindExists)
		}
		n.kinds[d.Name] = d
	}
	for _, d := range kinds {
		if d.Parent == "" {
			continue
		}
		if _, ok := n.kinds[d.Parent]; !ok {
			return nil, fmt.Errorf("kind %q: parent %q: %w", d.Name, clip(string(d.Parent)), ErrUnknownKind)
		}
		steps := 0
		for k := d.Name; k != ""; k = n.kinds[k].Parent {
			if steps++; steps > len(n.kinds) {
				return nil, fmt.Errorf("kind %q: %w", d.Name, ErrKindCycle)
			}
		}
	}
	for _, p := range preds {
		if err := n.addPredicate(p); err != nil {
			return nil, fmt.Errorf("predicate %q: %w", clip(p.Name), err)
		}
	}
	n.index()
	return n, nil
}

func (r *Registry) addPredicate(p Predicate) error {
	if IsCorePredicate(p.Name) || p.Name == PredicateExists {
		return fmt.Errorf("%w: only the core claims it", ErrPredicateName)
	}
	if !ValidPredicateName(p.Name) {
		return fmt.Errorf("%w: want lowercase letters, digits and underscores, after <namespace>: for a module's, with a reverse domain that does not end in core", ErrPredicateName)
	}
	for _, k := range slices.Concat(p.Domain, p.Range) {
		if _, ok := r.kinds[k]; !ok {
			return fmt.Errorf("kind %q: %w", clip(string(k)), ErrUnknownKind)
		}
	}
	old, ok := r.preds[p.Name]
	if !ok {
		if p.Cardinality == modelv1alpha1.Cardinality_CARDINALITY_UNSPECIFIED || p.Conflict == modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_UNSPECIFIED ||
			!p.Relation && p.Type == modelv1alpha1.ValueType_VALUE_TYPE_UNSPECIFIED {
			return fmt.Errorf("%w: cardinality and conflict policy are required, and a type for an attribute", ErrPredicateShape)
		}
		p.Domain, p.Range = slices.Clone(p.Domain), slices.Clone(p.Range)
		r.preds[p.Name] = p
		return nil
	}
	if old.Relation != p.Relation || old.Type != p.Type || old.Cardinality != p.Cardinality || old.Conflict != p.Conflict {
		return fmt.Errorf("%w: it already has another relation flag, type, cardinality or conflict policy", ErrShapeConflict)
	}
	if _, coreOwned := core.preds[p.Name]; coreOwned {
		for _, side := range [][2][]Kind{{old.Domain, p.Domain}, {old.Range, p.Range}} {
			for _, k := range side[1] {
				if _, isCore := core.kinds[k]; isCore && side[0] != nil && !slices.ContainsFunc(side[0], func(d Kind) bool { return r.IsA(k, d) }) {
					return fmt.Errorf("kind %q: %w", k, ErrCoreWiden)
				}
			}
		}
	}
	old.Domain, old.Range = union(old.Domain, p.Domain), union(old.Range, p.Range)
	r.preds[p.Name] = old
	return nil
}

// union merges kind lists; a nil old list means any kind and stays so, and an
// added list that is nil or empty adds nothing.
func union(a, b []Kind) []Kind {
	if a == nil {
		return nil
	}
	out := append(make([]Kind, 0, len(a)+len(b)), a...)
	out = append(out, b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// Valid reports whether k is a kind of the vocabulary.
func (r *Registry) Valid(k Kind) bool { _, ok := r.self().kinds[k]; return ok }

// Retired reports when k was retired, and whether it was.
func (r *Registry) Retired(k Kind) (time.Time, bool) {
	t := r.self().kinds[k].Retired
	return t, !t.IsZero()
}

// WithRetired returns a registry that also holds kinds the config dropped
// (each with Retired set), for reading stored facts; r is unchanged. A
// predicate in preds replaces the domain and range of the one of that name,
// or is added when r has none: the caller passes what the store holds, merged
// with r's. Kinds r already has are left alone.
func (r *Registry) WithRetired(kinds []KindDef, preds []Predicate) *Registry {
	r = r.self()
	n := &Registry{kinds: maps.Clone(r.kinds), preds: maps.Clone(r.preds)}
	for _, d := range kinds {
		if _, ok := n.kinds[d.Name]; !ok {
			n.kinds[d.Name] = d
		}
	}
	for _, p := range preds {
		if old, ok := n.preds[p.Name]; ok {
			old.Domain, old.Range = p.Domain, p.Range
			p = old
		}
		n.preds[p.Name] = p
	}
	n.index()
	return n
}

// WithMappings returns a registry that reads the mappings in force (ADR 13);
// r is unchanged. Each kind in broader takes its value as its parent; the
// others keep theirs. A broader edge from a kind r lacks, or one that would
// close a cycle, is left out: the store refuses both before they are in
// force. exact maps a predicate to the one it is an exact_match of, so
// Matching on the second also returns the first.
func (r *Registry) WithMappings(broader map[Kind]Kind, exact map[string]string) *Registry {
	r = r.self()
	n := &Registry{kinds: maps.Clone(r.kinds), preds: r.preds, matches: map[string][]string{}}
	for _, k := range slices.Sorted(maps.Keys(broader)) {
		d, ok := n.kinds[k]
		if !ok {
			continue
		}
		old := d.Parent
		d.Parent = broader[k]
		n.kinds[k] = d
		if n.IsA(d.Parent, k) {
			d.Parent = old
			n.kinds[k] = d
		}
	}
	for _, sub := range slices.Sorted(maps.Keys(exact)) {
		n.matches[exact[sub]] = append(n.matches[exact[sub]], sub)
	}
	n.index()
	return n
}

// Matching returns pred and the predicates an exact_match in force maps onto
// it, sorted: the stored predicates whose facts answer for pred.
func (r *Registry) Matching(pred string) []string {
	return slices.Sorted(slices.Values(append([]string{pred}, r.self().matches[pred]...)))
}

// Predicates lists every registered predicate, sorted by name.
func (r *Registry) Predicates() []Predicate {
	r = r.self()
	out := make([]Predicate, 0, len(r.preds))
	for _, n := range slices.Sorted(maps.Keys(r.preds)) {
		out = append(out, r.preds[n])
	}
	return out
}

// Kinds lists every kind, sorted.
func (r *Registry) Kinds() []Kind {
	return slices.Sorted(maps.Keys(r.self().kinds))
}

// Identity reports whether k carries identity (KindDef.Identity).
func (r *Registry) Identity(k Kind) bool { return r.self().kinds[k].Identity }

// Parent returns k's parent, or "" when it has none.
func (r *Registry) Parent(k Kind) Kind { return r.self().kinds[k].Parent }

// IsA reports whether k is ancestor or one of its descendants (reflexive).
func (r *Registry) IsA(k, ancestor Kind) bool {
	r = r.self()
	for ; k != ""; k = r.kinds[k].Parent {
		if k == ancestor {
			return true
		}
	}
	return false
}

// Descendants returns k and every kind below it, sorted.
func (r *Registry) Descendants(k Kind) []Kind {
	r = r.self()
	out := []Kind{k}
	for i := 0; i < len(out); i++ {
		out = append(out, r.children[out[i]]...)
	}
	slices.Sort(out)
	return out
}

// WithDescendants returns kinds and every kind below them, sorted, once each.
func (r *Registry) WithDescendants(kinds []Kind) []Kind {
	var out []Kind
	for _, k := range kinds {
		out = append(out, r.Descendants(k)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Joinable reports whether records of the kinds in a and in b may share a
// cluster (ADR 15): each kind of one with each kind of the other, since pairs
// alone would let a third kind bridge two that must stay apart. Two kinds may
// join when one is an ancestor of the other, or when their lowest common
// ancestor carries identity. An empty kind joins any.
func (r *Registry) Joinable(a, b []Kind) bool {
	r = r.self()
	for _, x := range a {
		for _, y := range b {
			if x == "" || y == "" {
				continue
			}
			if c := r.common(x, y); c != x && c != y && !r.kinds[c].Identity {
				return false
			}
		}
	}
	return true
}

// ClusterKind is the kind of a cluster holding kinds, in any order: the
// deepest when they lie on one line of descent, otherwise their lowest common
// ancestor. Empty kinds are ignored; it is empty when none is left or they
// share no ancestor.
func (r *Registry) ClusterKind(kinds []Kind) Kind {
	r = r.self()
	var deepest, shared Kind
	line := true
	for _, k := range kinds {
		switch {
		case k == "":
		case deepest == "":
			deepest, shared = k, k
		default:
			shared = r.common(shared, k)
			if r.IsA(k, deepest) {
				deepest = k
			} else if !r.IsA(deepest, k) {
				line = false
			}
		}
	}
	if line {
		return deepest
	}
	return shared
}

// common is the lowest common ancestor of a and b, each its own ancestor, or
// "" when they share none.
func (r *Registry) common(a, b Kind) Kind {
	for ; a != "" && !r.IsA(b, a); a = r.kinds[a].Parent {
	}
	return a
}

// WithModule returns a registry with an adapter module's terms added; r is
// unchanged. Its kinds have no parent, since a kind's place is a broader
// mapping, and its predicates take the shapes the module gives them; an empty
// domain or range is any kind.
func (r *Registry) WithModule(m vocab.Module) (*Registry, error) {
	var kinds []KindDef
	var preds []Predicate
	for _, t := range m.Terms {
		full := vocab.Full(m.Namespace, t.Name)
		if t.Type == modelv1alpha1.TermType_TERM_TYPE_KIND {
			kinds = append(kinds, KindDef{Name: Kind(full)})
			continue
		}
		p := Predicate{
			Name: full, Relation: t.Type == modelv1alpha1.TermType_TERM_TYPE_RELATION,
			Type: t.ValueType, Cardinality: t.Cardinality, Conflict: t.Conflict,
		}
		if len(t.Domain) > 0 {
			p.Domain = kindsOf(t.Domain)
		}
		if len(t.Range) > 0 {
			p.Range = kindsOf(t.Range)
		}
		preds = append(preds, p)
	}
	// Kinds first, so a domain or range may name a kind defined later.
	out, err := r.Extend(kinds, nil)
	if err != nil {
		return nil, fmt.Errorf("module %s: %w", m.Namespace, err)
	}
	if out, err = out.Extend(nil, preds); err != nil {
		return nil, fmt.Errorf("module %s: %w", m.Namespace, err)
	}
	return out, nil
}

// Predicate returns a registered predicate. same_as and distinct_from are not
// in the registry; unregistered attributes are adapter-declared.
func (r *Registry) Predicate(name string) (Predicate, bool) {
	p, ok := r.self().preds[name]
	return p, ok
}

// InDomain reports whether k, or an ancestor of k, is in p's domain.
func (r *Registry) InDomain(p Predicate, k Kind) bool { return r.within(p.Domain, k) }

// InRange reports whether k, or an ancestor of k, is in relation p's range.
func (r *Registry) InRange(p Predicate, k Kind) bool { return r.within(p.Range, k) }

func (r *Registry) within(kinds []Kind, k Kind) bool {
	return kinds == nil || slices.ContainsFunc(kinds, func(d Kind) bool { return r.IsA(k, d) })
}
