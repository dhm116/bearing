package server

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/telemetry"
)

var mappingEnums = map[graph.MappingDecisionKind]eventv1alpha1.MappingDecided_Decision{
	graph.MappingAccept: eventv1alpha1.MappingDecided_DECISION_ACCEPT,
	graph.MappingReject: eventv1alpha1.MappingDecided_DECISION_REJECT,
	graph.MappingEnd:    eventv1alpha1.MappingDecided_DECISION_END,
}

// MappingDecision is a request to decide a vocabulary mapping, as
// DecideMapping takes it.
type MappingDecision struct {
	Kind      graph.MappingDecisionKind
	MappingID string
	// Version is the version the person reviewed; zero takes the open one.
	Version int
	Reason  string
}

// DecideMapping checks a person's decision on the open version of a mapping
// against the store, so one the store would refuse is refused here, naming what the mapping
// needs first. Then it puts the decision on the log, in order with the
// identity decisions, since a broader mapping changes clusters, naming the
// version it checked, and returns once it is there (ADR 13). It fails as DecideLink does, and with
// graph.ErrNotFound for a mapping with no open version.
//
// An id may have two open versions: one in force and a newer proposal beside
// it. A decision that names a version decides that one. One that names none
// decides, for end, the version in force, and otherwise the newest open one.
func (s *Server) DecideMapping(ctx context.Context, d MappingDecision, actor *eventv1alpha1.Actor) (Logged, error) {
	if s.cfg.Links == nil {
		return Logged{}, ErrNoLinkDecider
	}
	if actor.GetSubject() == "" || actor.GetAgent() {
		return Logged{}, fmt.Errorf("%w: only a person decides", graph.ErrInvalidDecision)
	}
	enum, ok := mappingEnums[d.Kind]
	if !ok || d.MappingID == "" {
		return Logged{}, fmt.Errorf("%w: decision must be accept, reject or end, with a mapping id", graph.ErrInvalidDecision)
	}
	open, err := s.cfg.Links.Mappings(ctx, graph.MappingFilter{ID: d.MappingID})
	if err != nil {
		return Logged{}, fmt.Errorf("look up mapping: %w", err)
	}
	if len(open) == 0 {
		return Logged{}, fmt.Errorf("mapping %s: %w", d.MappingID, graph.ErrNotFound)
	}
	version := decidedVersion(open, d)
	if version == 0 {
		return Logged{}, fmt.Errorf("%w: version %s is open, not %d: review it again", graph.ErrInvalidDecision, openVersions(open), d.Version)
	}
	id := string(identityPartition) + "/" + s.cfg.NewID()
	if err := s.cfg.Links.DecideMapping(ctx, graph.MappingDecision{
		ID: id, Kind: d.Kind, MappingID: d.MappingID, Version: version, Actor: actor.GetSubject(), At: s.clk.Now(), DryRun: true,
	}); err != nil {
		return Logged{}, err
	}
	msg := &eventv1alpha1.MappingDecided{MappingId: d.MappingID, Version: int64(version), Decision: enum, Reason: clipReason(d.Reason), Actor: actor}
	return s.logDecision(ctx, id, msg)
}

// decidedVersion is the open version of the mapping d names, or 0 if none.
// An id may have two open versions: one in force and a newer proposal beside
// it. Without a version, end means the one in force and the others the newest.
func decidedVersion(open []graph.MappingRow, d MappingDecision) int {
	newest, inForce := 0, 0
	for _, r := range open {
		if d.Version != 0 && r.Version == d.Version {
			return r.Version
		}
		newest = max(newest, r.Version)
		if !r.Proposed {
			inForce = r.Version
		}
	}
	switch {
	case d.Version != 0:
		return 0
	case d.Kind == graph.MappingEnd && inForce != 0:
		return inForce
	}
	return newest
}

// openVersions names the open versions, for a refusal.
func openVersions(open []graph.MappingRow) string {
	vs := make([]string, len(open))
	for i, r := range open {
		vs[i] = strconv.Itoa(r.Version)
	}
	return strings.Join(vs, " and ")
}

// handleMappingDecided applies one mapping decision. It holds identityMu,
// since accepting or ending a broader recomputes clusters a matching run
// reads.
func (s *Server) handleMappingDecided(ctx context.Context, e store.Entry) error {
	msg := &eventv1alpha1.MappingDecided{}
	if err := s.decisionEvent(e, msg); err != nil {
		return err
	}
	var kind graph.MappingDecisionKind
	for k, v := range mappingEnums {
		if v == msg.GetDecision() {
			kind = k
		}
	}
	s.identityMu.Lock()
	defer s.identityMu.Unlock()
	err := s.cfg.Links.DecideMapping(ctx, graph.MappingDecision{
		ID: e.ID, Kind: kind, MappingID: msg.GetMappingId(), Version: int(msg.GetVersion()),
		Actor: msg.GetActor().GetSubject(), Reason: clipReason(msg.GetReason()), At: e.Time,
	})
	if errors.Is(err, graph.ErrUnchanged) {
		// Two people accepted at once: the first decision stands.
		telemetry.Logger(pkgName).WarnContext(ctx, "a mapping decision changed nothing: the mapping was already in that state",
			"event", e.ID, "decision", string(kind), "mapping", model.Clip(msg.GetMappingId()))
		return nil
	}
	return decisionApplied(e, err)
}
