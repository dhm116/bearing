package server

import (
	"net/http"
	"strconv"
	"strings"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/query"
)

// mappingsAnswer is the answer to GET /v1/vocab/mappings: an object, so
// fields can be added.
type mappingsAnswer struct {
	Mappings []query.Mapping `json:"mappings"`
}

func (a *API) mappings(w http.ResponseWriter, r *http.Request, _ Caller) {
	p := parseParams(r, "status", "limit")
	status := p.text("status", maxPredicateBytes)
	limit := p.number("limit", query.MaxMappingsLimit)
	if p.err != "" {
		badRequest(w, r, "invalid_request", p.err)
		return
	}
	ms, err := a.cfg.Query.Mappings(r.Context(), status, limit)
	a.answer(w, r, mappingsAnswer{Mappings: ms}, err)
}

// mappingDecisionFields are the keys a mapping decision body may hold.
var mappingDecisionFields = map[string]bool{"decision": true, "mapping_id": true, "version": true, "reason": true}

// decideMapping puts a person's decision on a vocabulary mapping on the log,
// after the store has checked it: a refusal is a 400 that names what the
// mapping needs first. Who may decide is api.link_decisions' to say, as for
// identity links.
func (a *API) decideMapping(w http.ResponseWriter, r *http.Request, c Caller) {
	req, ok := a.readDecision(w, r, c, "vocabulary mappings", mappingDecisionFields, "decision, mapping_id, reason and an integer version")
	if !ok {
		return
	}
	id := req["mapping_id"]
	if id == "" || len(id) > maxRefBytes || strings.ContainsFunc(id, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
		badRequest(w, r, "invalid_request", "mapping_id must be a mapping id of at most 1,024 bytes")
		return
	}
	d := MappingDecision{Kind: graph.MappingDecisionKind(req["decision"]), MappingID: id, Reason: req["reason"]}
	if v, ok := req["version"]; ok {
		d.Version, _ = strconv.Atoi(v) // decodeDecision checked it
	}
	logged, err := a.cfg.Server.DecideMapping(r.Context(), d, actorOf(c))
	answerLogged(w, r, "mapping", logged, err)
}
