package graph

import (
	"time"

	"bearing.example/pkg/vocab"
)

// MappingDecisionKind is what a person or the settings decided about a
// vocabulary mapping (ADR 13).
type MappingDecisionKind string

// The mapping decisions. A person accepts, rejects or ends; the settings
// assert and end.
const (
	// MappingAccept asserts a proposed mapping.
	MappingAccept MappingDecisionKind = "accept"
	// MappingReject closes a mapping, proposed or in force, without
	// asserting it.
	MappingReject MappingDecisionKind = "reject"
	// MappingEnd closes a mapping in force.
	MappingEnd MappingDecisionKind = "end"
	// MappingAssert is the settings asserting a mapping boot found new,
	// changed or restored.
	MappingAssert MappingDecisionKind = "assert"
)

// MappingDecision is a person's decision on the open version of a mapping.
type MappingDecision struct {
	// ID makes the decision happen once; the server uses its event's ID.
	ID        string
	Kind      MappingDecisionKind
	MappingID string
	// Version is the open version the person decided on; a decision on
	// another is refused.
	Version int
	// Actor is who decided; required.
	Actor  string
	Reason string
	// At is when; zero means the store's clock.
	At time.Time
	// DryRun checks the decision and writes nothing, so a caller can refuse
	// it before it goes on the event log.
	DryRun bool
}

// MappingRow is one version of a mapping as it is stored: open while
// ValidTo is zero.
type MappingRow struct {
	vocab.Mapping
	Status    Status
	ValidFrom time.Time
	ValidTo   time.Time
}

// MappingFilter selects open mapping rows; empty fields match all.
type MappingFilter struct {
	ID     string
	Status Status
	// Limit bounds how many rows come back, by id; zero means all.
	Limit int
}

// MappingChange is one mapping decision, as Q3 lists it (ADR 11 as amended
// by ADR 13).
type MappingChange struct {
	// Decision is the decision's ID: the event's for a person's, a minted
	// one for the settings'.
	Decision string
	Kind     MappingDecisionKind
	At       time.Time
	// Mapping is the version decided on.
	Mapping vocab.Mapping
	// Actor and Reason are who decided and why: the settings, with the
	// mapping's justification, for a settings decision.
	Actor, Reason string
}
