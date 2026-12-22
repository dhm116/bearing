package boot

import (
	"fmt"
	"slices"
	"strings"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

// published is what one adapter published in Describe across its sources
// (ADR 13): its module, and the suggestions sent with it.
type published struct {
	module      vocab.Module
	suggestions []*adapterv1alpha1.MappingSuggestion
	// sources are the adapter's sources, in settings order.
	sources []string
}

// adapterModules gathers, per adapter in settings order, the module its
// sources published in described (aligned with plans), checked as it came off
// the wire. A namespace belongs to an adapter, not a source: every source of
// an adapter must publish the same namespace, and the terms of all of them
// are taken, so a source still on an older version publishes a subset. An
// adapter whose module fails is returned in refused with why, naming the
// source; it is not in the result.
func adapterModules(s *Settings, plans []sourcePlan, described []adapter.DescribeResult) ([]published, map[string]error) {
	by := map[string]*published{}
	refused := map[string]error{}
	for i, p := range plans {
		pb := described[i].Module
		name := p.decl.GetName()
		if pb == nil || refused[name] != nil {
			continue
		}
		m, err := moduleOf(name, pb)
		if err != nil {
			refused[name] = fmt.Errorf("source %s: adapter %s's module refused: %w", p.name, name, err)
			delete(by, name)
			continue
		}
		have := by[name]
		if have == nil {
			by[name] = &published{module: m, suggestions: described[i].Suggestions, sources: []string{p.name}}
			continue
		}
		if have.module.Namespace != m.Namespace {
			refused[name] = fmt.Errorf("source %s: adapter %s's module refused: it publishes %s, and source %s publishes %s: an adapter has one namespace",
				p.name, name, model.Clip(m.Namespace), have.sources[0], have.module.Namespace)
			delete(by, name)
			continue
		}
		if err := mergeTerms(&have.module, m); err != nil {
			refused[name] = fmt.Errorf("source %s: adapter %s's module refused: %w, as source %s publishes it", p.name, name, err, have.sources[0])
			delete(by, name)
			continue
		}
		have.sources = append(have.sources, p.name)
	}
	var out []published
	for _, a := range s.Adapters {
		if p := by[a.Name]; p != nil {
			out = append(out, *p)
		}
	}
	return out, refused
}

// mergeTerms adds to into the terms of m it lacks. A term both publish must
// have one shape: a term only grows, so two shapes is one source wrong.
func mergeTerms(into *vocab.Module, m vocab.Module) error {
	for _, t := range m.Terms {
		i := slices.IndexFunc(into.Terms, func(h vocab.Term) bool { return h.Name == t.Name })
		switch {
		case i < 0:
			into.Terms = append(into.Terms, t)
		case !sameTerm(into.Terms[i], t):
			return fmt.Errorf("term %s has another shape", model.Clip(t.Name))
		default:
			h := &into.Terms[i]
			h.Domain, h.Range = unionKinds(h.Domain, t.Domain), unionKinds(h.Range, t.Range)
		}
	}
	return nil
}

// unionKinds joins two domains or ranges; an empty one is any kind.
func unionKinds(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// sameTerm reports whether a and b are one term; a domain or range that grew
// still counts as the same term's newer version.
func sameTerm(a, b vocab.Term) bool {
	return a.Type == b.Type && a.ValueType == b.ValueType && a.Cardinality == b.Cardinality && a.Conflict == b.Conflict
}

// moduleOf is the module adapter sent, checked. Its Adapter is the settings
// name, never anything the adapter said.
func moduleOf(adapter string, pb *adapterv1alpha1.VocabularyModule) (vocab.Module, error) {
	m := vocab.Module{Namespace: pb.GetNamespace(), Version: pb.GetVersion(), Adapter: adapter}
	if src := pb.GetSource(); src != nil {
		m.Source = vocab.Source{Repo: src.GetRepo(), Path: src.GetPath(), Commit: src.GetCommit(), SHA256: src.GetSha256()}
		if m.Source != (vocab.Source{}) {
			m.Source.VerifiedBy = vocab.SelfReported // nothing checked it
		}
	}
	for _, t := range pb.GetTerms() {
		m.Terms = append(m.Terms, vocab.Term{
			Name: t.GetName(), Type: t.GetType(), ValueType: t.GetValueType(), Cardinality: t.GetCardinality(), Conflict: t.GetConflict(),
			Domain: t.GetDomain(), Range: t.GetRange(),
		})
	}
	return m, m.Check()
}

// withModule is reg with m's terms: kinds without a parent, since a kind's
// place is a broader mapping, and predicates with the shapes m gives them.
func withModule(reg *model.Registry, m vocab.Module) (*model.Registry, error) {
	var kinds []model.KindDef
	var preds []model.Predicate
	for _, t := range m.Terms {
		full := vocab.Full(m.Namespace, t.Name)
		if t.Type == modelv1alpha1.TermType_TERM_TYPE_KIND {
			kinds = append(kinds, model.KindDef{Name: model.Kind(full)})
			continue
		}
		preds = append(preds, model.Predicate{
			Name: full, Relation: t.Type == modelv1alpha1.TermType_TERM_TYPE_RELATION,
			Type: t.ValueType, Cardinality: t.Cardinality, Conflict: t.Conflict, Domain: kindsOf(t.Domain), Range: kindsOf(t.Range),
		})
	}
	// Kinds first, so a domain or range may name a kind defined later.
	out, err := reg.Extend(kinds, nil)
	if err == nil {
		out, err = out.Extend(nil, preds)
	}
	return out, err
}

// kindsOf is a domain or range as sent; empty is any kind.
func kindsOf(names []string) []model.Kind {
	if len(names) == 0 {
		return nil
	}
	out := make([]model.Kind, len(names))
	for i, n := range names {
		out[i] = model.Kind(n)
	}
	return out
}

// maxJustification bounds a suggestion's justification, which is shown with
// it and stored for good.
const maxJustification = 1024

// suggestionsOf checks what p's adapter suggests against reg and names, as
// settings mappings and rules are checked, and returns them with stored
// names. Each starts at a term of the adapter's own module. The store sets
// their ids and author from the adapter's name.
func suggestionsOf(names *vocab.Names, reg *model.Registry, p published) ([]vocab.Mapping, error) {
	if len(p.suggestions) > vocab.MaxModuleTerms {
		return nil, fmt.Errorf("more than %d suggestions", vocab.MaxModuleTerms)
	}
	var out []vocab.Mapping
	for i, sg := range p.suggestions {
		if len(sg.GetJustification()) > maxJustification {
			return nil, fmt.Errorf("suggestions[%d] (%s): a justification is at most %d bytes", i, model.Clip(sg.GetId()), maxJustification)
		}
		if !strings.HasPrefix(sg.GetSubject(), p.module.Namespace+":") {
			return nil, fmt.Errorf("suggestions[%d]: subject %q is not a term of the adapter's module, %s", i, model.Clip(sg.GetSubject()), p.module.Namespace)
		}
		why := sg.GetJustification()
		if strings.TrimSpace(why) == "" {
			why = "suggested by the " + p.module.Adapter + " adapter"
		}
		var m vocab.Mapping
		var err error
		if vocab.MappingPredicate(sg.GetPredicate()) == vocab.Derives {
			m, err = settingsRule(names, reg, RuleSettings{
				ID: sg.GetId(), Kind: sg.GetSubject(), Relation: sg.GetObject(), TargetKind: sg.GetTargetKind(), Key: sg.GetKey(), Guess: sg.GetGuess(), Justification: why,
			})
		} else {
			m, err = settingsMapping(names, reg, MappingSettings{ID: sg.GetId(), Predicate: sg.GetPredicate(), Subject: sg.GetSubject(), Object: sg.GetObject(), Justification: why})
		}
		if err != nil {
			return nil, fmt.Errorf("suggestions[%d] (%s): %w", i, model.Clip(sg.GetId()), err)
		}
		if m.Version = int(sg.GetVersion()); m.Version < 1 {
			return nil, fmt.Errorf("suggestions[%d] (%s): version must be 1 or more", i, model.Clip(sg.GetId()))
		}
		out = append(out, m)
	}
	return out, nil
}
