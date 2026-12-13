package boot

import (
	"fmt"
	"slices"
	"strings"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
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
		m, err := adapter.ModuleOf(name, pb)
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
		have.sources = append(have.sources, p.name)
		for _, t := range m.Terms {
			if !slices.ContainsFunc(have.module.Terms, func(h vocab.Term) bool { return h.Name == t.Name }) {
				have.module.Terms = append(have.module.Terms, t)
			}
		}
	}
	var out []published
	for _, a := range s.Adapters {
		if p := by[a.Name]; p != nil {
			out = append(out, *p)
		}
	}
	return out, refused
}

// suggestionsOf checks what p's adapter suggests against reg and names, as
// settings mappings and rules are checked, and returns them with stored
// names. Each starts at a term of the adapter's own module. The store sets
// their ids and author from the adapter's name.
func suggestionsOf(names *vocab.Names, reg *model.Registry, p published) ([]vocab.Mapping, error) {
	var out []vocab.Mapping
	for i, sg := range p.suggestions {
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
