package query

import (
	"context"
	"fmt"
	"time"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/vocab"
)

// Mapping is one open vocabulary mapping (ADR 13): a SKOS-style link
// between two terms, or a derives rule.
type Mapping struct {
	ID        string `json:"id"`
	Version   int    `json:"version"`
	Subject   string `json:"subject"`
	Predicate string `json:"predicate"`
	Object    string `json:"object"`
	// Rule is a derives rule's body.
	Rule *MappingRule `json:"rule,omitempty"`
	// Status is asserted (in force) or proposed (waiting for a decision).
	Status        string    `json:"status,omitempty"`
	Author        string    `json:"author"`
	Justification string    `json:"justification"`
	ValidFrom     time.Time `json:"valid_from,omitzero"`
}

// MappingRule is what a derives rule makes.
type MappingRule struct {
	TargetKind string `json:"target_kind"`
	Key        string `json:"key"`
	Guess      bool   `json:"guess,omitempty"`
}

// MappingChange is one mapping decision in a Changes window: accepted,
// rejected or ended by a person, or asserted or ended by the settings at
// boot. Proposals are not decisions and never appear.
type MappingChange struct {
	// Decision is the decision's ID: the event's, for a person's.
	Decision string    `json:"decision"`
	Kind     string    `json:"kind"`
	At       time.Time `json:"at"`
	Mapping  Mapping   `json:"mapping"`
	// Actor is who decided: the person, or "settings".
	Actor string `json:"actor"`
	// Reason is the person's reason, or the settings mapping's
	// justification.
	Reason string `json:"reason"`
}

// MaxMappingsLimit bounds Mappings; zero asks for it.
const MaxMappingsLimit = 1000

// Mappings returns the open mappings with status (asserted or proposed;
// empty for both), by id, at most limit (1 to MaxMappingsLimit; zero means
// the most): what `bearing vocab review` lists.
func (q *Querier) Mappings(ctx context.Context, status string, limit int) ([]Mapping, error) {
	if status != "" && status != string(graph.Asserted) && status != string(graph.Proposed) {
		return nil, fmt.Errorf("%w: status must be asserted or proposed", ErrInvalidRequest)
	}
	if limit < 0 || limit > MaxMappingsLimit {
		return nil, fmt.Errorf("%w: limit must be from 1 to %d", ErrInvalidRequest, MaxMappingsLimit)
	}
	if limit == 0 {
		limit = MaxMappingsLimit
	}
	rows, err := q.Graph.Mappings(ctx, graph.MappingFilter{Status: graph.Status(status), Limit: limit})
	if err != nil {
		return nil, fmt.Errorf("mappings: %w", err)
	}
	out := make([]Mapping, len(rows))
	for i, r := range rows {
		out[i] = mappingOf(r.Mapping)
		out[i].Status, out[i].ValidFrom = string(r.Status), r.ValidFrom
	}
	return out, nil
}

func mappingOf(m vocab.Mapping) Mapping {
	out := Mapping{
		ID: m.ID, Version: m.Version, Subject: m.Subject, Predicate: string(m.Predicate), Object: m.Object,
		Author: m.Author, Justification: m.Justification,
	}
	if m.Rule != nil {
		out.Rule = &MappingRule{TargetKind: m.Rule.TargetKind, Key: m.Rule.Key, Guess: m.Rule.Guess}
	}
	return out
}

// mappingChanges converts the store's mapping decisions.
func mappingChanges(cs []graph.MappingChange) []MappingChange {
	out := make([]MappingChange, len(cs))
	for i, c := range cs {
		out[i] = MappingChange{Decision: c.Decision, Kind: string(c.Kind), At: c.At, Mapping: mappingOf(c.Mapping), Actor: c.Actor, Reason: c.Reason}
	}
	return out
}
