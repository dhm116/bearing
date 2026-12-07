package server

import (
	"context"
	"fmt"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/store"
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
	Reason    string
}

// DecideMapping checks a person's decision on a mapping against the store,
// so one the store would refuse is refused here, naming what the mapping
// needs first. Then it puts the decision on the log, in order with the
// identity decisions, since a broader mapping changes clusters, and returns
// once it is there (ADR 13). It fails as DecideLink does, and with
// graph.ErrNotFound for a mapping with no open version.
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
	id := string(identityPartition) + "/" + s.cfg.NewID()
	if err := s.cfg.Links.DecideMapping(ctx, graph.MappingDecision{
		ID: id, Kind: d.Kind, MappingID: d.MappingID, Actor: actor.GetSubject(), At: s.clk.Now(), DryRun: true,
	}); err != nil {
		return Logged{}, err
	}
	msg := &eventv1alpha1.MappingDecided{MappingId: d.MappingID, Decision: enum, Reason: clipReason(d.Reason), Actor: actor}
	return s.logDecision(ctx, id, msg)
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
	return decisionApplied(e, s.cfg.Links.DecideMapping(ctx, graph.MappingDecision{
		ID: e.ID, Kind: kind, MappingID: msg.GetMappingId(),
		Actor: msg.GetActor().GetSubject(), Reason: clipReason(msg.GetReason()), At: e.Time,
	}))
}
