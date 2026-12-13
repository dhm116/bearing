package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/query"
	"bearing.example/pkg/vocab"
)

func (w *apiWorld) decideMapping(token, body string) *httptest.ResponseRecorder {
	return w.doBody(token, http.MethodPost, "/v1/vocab/decisions", body)
}

// mappingStatus is the open status of a mapping id, or "" when none is open.
func (w *apiWorld) mappingStatus(id string) graph.Status {
	w.t.Helper()
	rows, err := w.mem.Mappings(w.t.Context(), graph.MappingFilter{ID: id})
	if err != nil {
		w.t.Fatal(err)
	}
	if len(rows) == 0 {
		return ""
	}
	return rows[0].Status
}

func TestAPIMappingDecisionIsCheckedLoggedAndApplied(t *testing.T) {
	t.Parallel()
	w := newAPIWorld(t)

	rec := w.do("reader", http.MethodGet, "/v1/vocab/mappings?status=proposed")
	var listed struct {
		Mappings []query.Mapping `json:"mappings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || rec.Code != http.StatusOK ||
		len(listed.Mappings) != 1 || listed.Mappings[0].ID != "catalog-slug" || listed.Mappings[0].Status != "proposed" {
		t.Fatalf("review: got %d %s, want the one proposal", rec.Code, rec.Body.String())
	}

	got := decisionLogged(t, w.decideMapping("admin", `{"decision":"accept","mapping_id":"catalog-slug","reason":"a slug names a thing"}`))
	es := w.entries(identityPartition)
	msg := &eventv1alpha1.MappingDecided{}
	if len(es) != 1 || es[0].ID != got.EventID {
		t.Fatalf("got %+v, want the one decision the answer names", es)
	}
	if err := model.DecodeJSON(es[0].Data, msg); err != nil || msg.GetActor().GetSubject() != "carol" ||
		msg.GetDecision() != eventv1alpha1.MappingDecided_DECISION_ACCEPT || msg.GetMappingId() != "catalog-slug" {
		t.Fatalf("got %v (%v), want an accept of catalog-slug by carol", msg, err)
	}
	if s := w.mappingStatus("catalog-slug"); s != graph.Proposed {
		t.Fatalf("got %q before the decision was applied, want proposed", s)
	}

	w.start()
	waitFor(t, "the decision to be applied", func() bool { return w.drained(identityPartition) })
	if s := w.mappingStatus("catalog-slug"); s != graph.Asserted {
		t.Fatalf("got %q after the decision was applied, want asserted", s)
	}
	// Replaying the event, as a restart without the commit would, changes nothing.
	if err := w.s.handleMappingDecided(t.Context(), es[0]); err != nil {
		t.Fatal(err)
	}

	// Q3 lists the decision with its actor and reason, once.
	rec = w.do("reader", http.MethodGet, "/v1/changes?since=2026-10-01T00:00:00Z&until=2026-10-02T00:00:00Z")
	var ch query.Changes
	if err := json.Unmarshal(rec.Body.Bytes(), &ch); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("changes: got %d %s", rec.Code, rec.Body.String())
	}
	if len(ch.Mappings) != 1 || ch.Mappings[0].Kind != "accept" || ch.Mappings[0].Actor != "carol" ||
		ch.Mappings[0].Reason != "a slug names a thing" || ch.Mappings[0].Decision != got.EventID {
		t.Errorf("got mapping changes %+v, want the accept by carol with her reason", ch.Mappings)
	}
}

func TestAPIMappingDecisionRefusalsLogNothing(t *testing.T) {
	t.Parallel()
	w := newAPIWorld(t)
	if err := w.mem.PutMappings(t.Context(), []vocab.Mapping{{
		ID: "from-settings", Version: 1, Subject: "slug", Predicate: vocab.CloseMatch,
		Object: "name", Author: vocab.SettingsAuthor, Justification: "j",
	}}, w.clk.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, token, body string
		code              int
		text              string
	}{
		{"a token caller", "reader", `{"decision":"accept","mapping_id":"catalog-slug"}`, http.StatusForbidden, ""},
		{"an unknown mapping", "admin", `{"decision":"accept","mapping_id":"nope"}`, http.StatusNotFound, ""},
		{"an unknown decision", "admin", `{"decision":"promote","mapping_id":"catalog-slug"}`, http.StatusBadRequest, "accept, reject or end"},
		{"ending a proposal", "admin", `{"decision":"end","mapping_id":"catalog-slug"}`, http.StatusBadRequest, "reject it instead"},
		{"a settings mapping", "admin", `{"decision":"end","mapping_id":"from-settings"}`, http.StatusBadRequest, "in the settings"},
		{"an unknown field", "admin", `{"decision":"accept","mapping_id":"catalog-slug","link_id":"x"}`, http.StatusBadRequest, ""},
		{"no mapping id", "admin", `{"decision":"accept"}`, http.StatusBadRequest, "mapping_id"},
	} {
		rec := w.decideMapping(tt.token, tt.body)
		if rec.Code != tt.code || !strings.Contains(rec.Body.String(), tt.text) {
			t.Errorf("%s: got %d %s, want %d naming %q", tt.name, rec.Code, rec.Body.String(), tt.code, tt.text)
		}
	}
	if n := len(w.entries(identityPartition)); n != 0 {
		t.Errorf("%d decisions were logged, want none", n)
	}
	if s := w.mappingStatus("catalog-slug"); s != graph.Proposed {
		t.Errorf("got %q, want the proposal untouched", s)
	}
	for _, target := range []string{"/v1/vocab/mappings?status=bogus", "/v1/vocab/mappings?other=1"} {
		if rec := w.do("reader", http.MethodGet, target); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", target, rec.Code)
		}
	}
	if _, err := w.s.DecideMapping(t.Context(), MappingDecision{Kind: graph.MappingAccept, MappingID: "catalog-slug"}, &eventv1alpha1.Actor{Subject: "claude", Agent: true}); !errors.Is(err, graph.ErrInvalidDecision) {
		t.Errorf("an agent: got %v, want ErrInvalidDecision", err)
	}
	w.s.cfg.Links = nil
	if rec := w.decideMapping("admin", `{"decision":"accept","mapping_id":"catalog-slug"}`); rec.Code != http.StatusNotImplemented {
		t.Errorf("no decider: got %d, want 501", rec.Code)
	}
}

// A mapping decision the store refuses when it is applied (the state changed
// after the check) is a dead letter naming the reason.
func TestMappingDecisionsTheStoreRefusesAreDeadLettered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	person := &eventv1alpha1.Actor{Subject: "carol"}
	h.append(string(identityPartition), "unknown", &eventv1alpha1.MappingDecided{Decision: eventv1alpha1.MappingDecided_DECISION_ACCEPT, MappingId: "nope", Actor: person})
	h.append(string(identityPartition), "an-agent", &eventv1alpha1.MappingDecided{Decision: eventv1alpha1.MappingDecided_DECISION_ACCEPT, MappingId: "nope", Actor: &eventv1alpha1.Actor{Subject: "claude", Agent: true}})
	h.start()
	waitFor(t, "the decisions to be applied", func() bool { return h.drained(identityPartition) })
	if n := len(h.entries("core/dead_letter")); n != 2 {
		t.Errorf("got %d dead letters, want 2", n)
	}
}

// A decision names the version its caller reviewed; one that is no longer
// open is refused before anything is logged, naming both.
func TestAPIMappingDecisionRefusesAVersionThatIsNotOpen(t *testing.T) {
	t.Parallel()
	w := newAPIWorld(t)
	v2 := vocab.Mapping{
		ID: "catalog-slug", Version: 2, Subject: "slug", Predicate: vocab.CloseMatch, Object: "name",
		Author: "catalog-acme", Justification: "a slug is a short name", Proposed: true,
	}
	if err := w.mem.PutMappings(t.Context(), []vocab.Mapping{v2}, w.clk.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	w.clk.Advance(2 * time.Minute)
	rec := w.decideMapping("admin", `{"decision":"accept","mapping_id":"catalog-slug","version":1}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "version 2 is open, not 1") {
		t.Errorf("a stale version: got %d %s, want 400 naming both", rec.Code, rec.Body.String())
	}
	for _, body := range []string{
		`{"decision":"accept","mapping_id":"catalog-slug","version":"2"}`,
		`{"decision":"accept","mapping_id":"catalog-slug","version":0}`,
		`{"decision":"accept","mapping_id":"catalog-slug","version":1.5}`,
	} {
		if rec := w.decideMapping("admin", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", body, rec.Code)
		}
	}
	if n := len(w.entries(identityPartition)); n != 0 {
		t.Fatalf("%d decisions were logged, want none", n)
	}
	decisionLogged(t, w.decideMapping("admin", `{"decision":"accept","mapping_id":"catalog-slug","version":2}`))
	msg := &eventv1alpha1.MappingDecided{}
	if err := model.DecodeJSON(w.entries(identityPartition)[0].Data, msg); err != nil || msg.GetVersion() != 2 {
		t.Errorf("got %v (%v), want the event to name version 2", msg, err)
	}
}

// Two people accept one proposal at once: both pass the check, the first
// applies, and the second changes nothing instead of becoming a dead letter.
func TestMappingAcceptsThatRaceApplyTheFirstAndDropTheSecond(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if err := h.mem.PutMappings(t.Context(), []vocab.Mapping{{
		ID: "m", Version: 1, Subject: "slug", Predicate: vocab.CloseMatch, Object: "name",
		Author: "catalog-acme", Justification: "j", Proposed: true,
	}}, t0); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"carol", "dave"} {
		h.append(string(identityPartition), "accept-by-"+who, &eventv1alpha1.MappingDecided{
			Decision: eventv1alpha1.MappingDecided_DECISION_ACCEPT, MappingId: "m", Version: 1, Actor: &eventv1alpha1.Actor{Subject: who},
		})
	}
	h.start()
	waitFor(t, "the decisions to be applied", func() bool { return h.drained(identityPartition) })
	if n := len(h.entries("core/dead_letter")); n != 0 {
		t.Errorf("got %d dead letters, want none: the second accept changes nothing", n)
	}
	rows, err := h.mem.Mappings(t.Context(), graph.MappingFilter{ID: "m"})
	if err != nil || len(rows) != 1 || rows[0].Status != graph.Asserted {
		t.Errorf("got %+v, %v, want the mapping in force", rows, err)
	}
}

func TestAPIMappingsTakesALimitFromOneToAThousand(t *testing.T) {
	t.Parallel()
	w := newAPIWorld(t)
	if err := w.mem.PutMappings(t.Context(), []vocab.Mapping{{
		ID: "catalog-title", Version: 1, Subject: "title", Predicate: vocab.CloseMatch, Object: "name",
		Author: "catalog-acme", Justification: "a title names a thing", Proposed: true,
	}}, w.clk.Now()); err != nil {
		t.Fatal(err)
	}
	count := func(target string) int {
		rec := w.do("reader", http.MethodGet, target)
		var listed struct {
			Mappings []query.Mapping `json:"mappings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: got %d %s", target, rec.Code, rec.Body.String())
		}
		return len(listed.Mappings)
	}
	if n, one := count("/v1/vocab/mappings"), count("/v1/vocab/mappings?limit=1"); n != 2 || one != 1 {
		t.Errorf("got %d without a limit and %d with limit=1, want 2 and 1", n, one)
	}
	for _, target := range []string{"/v1/vocab/mappings?limit=0", "/v1/vocab/mappings?limit=1001", "/v1/vocab/mappings?limit=x"} {
		if rec := w.do("reader", http.MethodGet, target); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", target, rec.Code)
		}
	}
}

// An id can have two open versions: one in force and a newer proposal beside
// it. Each decision names its version, and is checked and applied against
// that one, so neither blocks the other.
func TestAPIDecidesEachOfTwoOpenVersions(t *testing.T) {
	t.Parallel()
	w := newAPIWorld(t)
	w.start()
	decide := func(body string) {
		t.Helper()
		decisionLogged(t, w.decideMapping("admin", body))
		waitFor(t, "the decision to be applied", func() bool { return w.drained(identityPartition) })
	}
	open := func() map[int]graph.Status {
		rows, err := w.mem.Mappings(t.Context(), graph.MappingFilter{ID: "catalog-slug"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[int]graph.Status{}
		for _, r := range rows {
			out[r.Version] = r.Status
		}
		return out
	}
	propose := func(v int) {
		t.Helper()
		w.clk.Advance(time.Minute)
		if err := w.mem.PutMappings(t.Context(), []vocab.Mapping{{
			ID: "catalog-slug", Version: v, Subject: "slug", Predicate: vocab.CloseMatch, Object: "name",
			Author: "catalog-acme", Justification: "a slug is a short name", Proposed: true,
		}}, w.clk.Now()); err != nil {
			t.Fatal(err)
		}
		w.clk.Advance(time.Minute)
	}
	decide(`{"decision":"accept","mapping_id":"catalog-slug","version":1,"reason":"yes"}`)
	propose(2)
	if got := open(); got[1] != graph.Asserted || got[2] != graph.Proposed || len(got) != 2 {
		t.Fatalf("got %v, want version 1 in force and 2 proposed", got)
	}
	decide(`{"decision":"reject","mapping_id":"catalog-slug","version":2,"reason":"not yet"}`)
	if got := open(); got[1] != graph.Asserted || len(got) != 1 {
		t.Fatalf("after rejecting 2: got %v, want version 1 still in force", got)
	}
	propose(3)
	decide(`{"decision":"end","mapping_id":"catalog-slug","version":1,"reason":"retire it"}`)
	if got := open(); got[3] != graph.Proposed || len(got) != 1 {
		t.Fatalf("after ending 1: got %v, want only the proposal 3", got)
	}
	decide(`{"decision":"accept","mapping_id":"catalog-slug","version":3,"reason":"better"}`)
	if got := open(); got[3] != graph.Asserted || len(got) != 1 {
		t.Fatalf("after accepting 3: got %v, want version 3 in force", got)
	}
	propose(4)
	decide(`{"decision":"accept","mapping_id":"catalog-slug","version":4,"reason":"newer"}`)
	if got := open(); got[4] != graph.Asserted || len(got) != 1 {
		t.Fatalf("after accepting 4 beside 3: got %v, want version 4 alone in force", got)
	}
}

// A decision with no version ends the version in force, and accepts or
// rejects the newest open one.
func TestAPIDecisionWithoutAVersionEndsTheOneInForceAndDecidesTheNewestOtherwise(t *testing.T) {
	t.Parallel()
	w := newAPIWorld(t)
	w.start()
	decide := func(body string) {
		t.Helper()
		decisionLogged(t, w.decideMapping("admin", body))
		waitFor(t, "the decision to be applied", func() bool { return w.drained(identityPartition) })
	}
	open := func() map[int]graph.Status {
		t.Helper()
		rows, err := w.mem.Mappings(t.Context(), graph.MappingFilter{ID: "catalog-slug"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[int]graph.Status{}
		for _, r := range rows {
			out[r.Version] = r.Status
		}
		return out
	}
	propose := func(v int) {
		t.Helper()
		w.clk.Advance(time.Minute)
		if err := w.mem.PutMappings(t.Context(), []vocab.Mapping{{
			ID: "catalog-slug", Version: v, Subject: "slug", Predicate: vocab.CloseMatch, Object: "name",
			Author: "catalog-acme", Justification: "a slug is a short name", Proposed: true,
		}}, w.clk.Now()); err != nil {
			t.Fatal(err)
		}
		w.clk.Advance(time.Minute)
	}
	decide(`{"decision":"accept","mapping_id":"catalog-slug","reason":"yes"}`)
	propose(2)
	decide(`{"decision":"accept","mapping_id":"catalog-slug","reason":"the newest"}`)
	if got := open(); got[2] != graph.Asserted || len(got) != 1 {
		t.Fatalf("accept with no version: got %v, want version 2 in force", got)
	}
	propose(3)
	decide(`{"decision":"end","mapping_id":"catalog-slug","reason":"retire it"}`)
	if got := open(); got[3] != graph.Proposed || len(got) != 1 {
		t.Fatalf("end with no version: got %v, want version 2 ended and the proposal 3 left", got)
	}
	decide(`{"decision":"reject","mapping_id":"catalog-slug","reason":"no"}`)
	if got := open(); len(got) != 0 {
		t.Fatalf("reject with no version: got %v, want nothing open", got)
	}
}
