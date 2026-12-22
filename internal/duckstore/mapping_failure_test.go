package duckstore

import (
	"errors"
	"strings"
	"testing"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

func TestMappingWritesReportAFailingStepAndWriteNothing(t *testing.T) {
	t.Parallel()
	settings := vocab.Mapping{
		ID: "stage-env", Version: 1, Subject: string(stageKind), Predicate: vocab.Broader, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	put := func(s *Store) error { return s.PutMappings(t.Context(), []vocab.Mapping{settings}, at(10)) }
	accept := func(s *Store) error {
		return s.DecideMapping(t.Context(), graph.MappingDecision{ID: "d1", Kind: graph.MappingAccept, MappingID: "ns-env", Version: 1, Actor: "a", At: at(20)})
	}
	changes := func(s *Store) error { _, err := s.MappingChanges(t.Context(), at(0), at(100), 0); return err }
	mappings := func(s *Store) error { _, err := s.Mappings(t.Context(), graph.MappingFilter{}); return err }
	extends := func(s *Store) error {
		_, err := s.SyncVocabulary(t.Context(), withKinds(t, []model.KindDef{{Name: stageKind, Parent: model.KindEnvironment}}), at(10), nil)
		return err
	}
	for _, tc := range []struct {
		name  string
		setup []string // nil closes the database
		call  func(*Store) error
		want  string
	}{
		{"put, no database", nil, put, "put mappings: begin"},
		{"decide, no database", nil, accept, "begin"},
		{"changes, no database", nil, changes, "closed"},
		{"mappings, no database", nil, mappings, "closed"},
		{"put, no prefix table", []string{`DROP TABLE prefix`}, put, "prefix"},
		{"put, no decision table", []string{`DROP TABLE mapping_decision`}, put, "decision"},
		{"decide, no decision table", []string{`DROP TABLE mapping_decision`}, accept, "mapping_decision"},
		{"changes, no decision table", []string{`DROP TABLE mapping_decision`}, changes, "mapping changes"},
		{"extends, no decision table", []string{`DROP TABLE mapping_decision`}, extends, "extends:com.acme:Stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := mappingStore(t)
			putOK(t, s, 5, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
			if tc.setup == nil {
				if err := s.db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for _, q := range tc.setup {
				if _, err := s.db.ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
			if err := tc.call(s); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
			if tc.setup != nil && s.Vocabulary().IsA(nsKind, model.KindEnvironment) {
				t.Error("got the live vocabulary changed by a failed write")
			}
		})
	}
}

func TestCheckShapeNamesWhatDiffers(t *testing.T) {
	t.Parallel()
	anyDomain := nsRegion
	anyDomain.Name, anyDomain.Domain = "any_region", nil
	many := nsRegion
	many.Name, many.Cardinality, many.Conflict = "many_region", modelv1alpha1.Cardinality_CARDINALITY_MANY, modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET
	reg := withKinds(t, []model.KindDef{{Name: nsKind}}, nsRegion, anyDomain, many)
	for _, tc := range []struct{ sub, obj, want string }{
		{"many_region", "region", "different shapes"},
		{"any_region", "region", "takes any kind as its domain"},
		{"ns_region", "name", "needs a mapping io.k8s:Namespace broader one of Person, Team"},
		{"ns_region", "nope", "must both be predicates"},
	} {
		if err := checkShape(reg, tc.sub, tc.obj); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s onto %s: got %v, want %q", tc.sub, tc.obj, err, tc.want)
		}
	}
}

func TestPutMappingsRefusesTwoExactMatchesForOnePredicate(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	m := func(id, obj string) vocab.Mapping {
		return vocab.Mapping{ID: id, Version: 1, Subject: "team_owner", Predicate: vocab.ExactMatch, Object: obj, Author: vocab.SettingsAuthor, Justification: "j"}
	}
	err := s.PutMappings(t.Context(), []vocab.Mapping{m("a", "owned_by"), m("b", "owned_by")}, at(10))
	if err == nil || !strings.Contains(err.Error(), "two exact_match mappings") {
		t.Fatalf("got %v, want two exact_match mappings refused", err)
	}
}

func TestDecideMappingRefusesAcceptingAMappingAlreadyInForce(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	decideOK(t, s, "d1", graph.MappingAccept, "ns-env", 20)
	if err := decideM(t, s, "d2", graph.MappingAccept, "ns-env", 21); !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "already in force") {
		t.Errorf("got %v, want a refusal saying it is already in force", err)
	}
	cs, err := s.MappingChanges(t.Context(), at(0), at(100), 0)
	if err != nil || len(cs) != 1 {
		t.Errorf("got %d decisions, %v, want one", len(cs), err)
	}
	if err := decideM(t, s, "d3", "promote", "ns-env", 22); err == nil || !strings.Contains(err.Error(), "accept, reject or end") {
		t.Errorf("got %v, want an unknown decision refused", err)
	}
}

func TestDecideMappingRefusesADecisionOnAVersionItDidNotSee(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	v2 := suggestion("ns-env", string(nsKind), vocab.Broader, string(stageKind))
	v2.Version = 2
	putOK(t, s, 15, v2)
	err := s.DecideMapping(t.Context(), graph.MappingDecision{ID: "d1", Kind: graph.MappingAccept, MappingID: "ns-env", Version: 1, Actor: "a", At: at(20)})
	if !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "version 2 is open, not 1") {
		t.Errorf("an older version: got %v, want it refused", err)
	}
	err = s.DecideMapping(t.Context(), graph.MappingDecision{ID: "d2", Kind: graph.MappingAccept, MappingID: "ns-env", Version: 2, Actor: "a", At: at(12)})
	if !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "dated before the open version") {
		t.Errorf("a decision dated before the version: got %v, want it refused", err)
	}
	if got := openMappingIDs(t, s, graph.Proposed); len(got) != 1 {
		t.Errorf("got %v proposed, want version 2 untouched", got)
	}
}

func TestMappingsRefuseABroaderFromACoreKind(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	m := vocab.Mapping{
		ID: "env-stage", Version: 1, Subject: "Environment", Predicate: vocab.Broader, Object: string(stageKind),
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{m}, at(10)); err == nil || !strings.Contains(err.Error(), "#351") {
		t.Errorf("boot: got %v, want a refusal pointing at issue #351", err)
	}
	if _, err := s.db.ExecContext(t.Context(), `INSERT INTO mapping VALUES ('core-env', 1, 'Environment', 'broader', 'com.acme:Stage', NULL, NULL, false, 'proposed', 'k8s', 'j', ?, NULL)`, at(11)); err != nil {
		t.Fatal(err)
	}
	if err := decideM(t, s, "d1", graph.MappingAccept, "core-env", 20); !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "#351") {
		t.Errorf("accept: got %v, want a refusal pointing at issue #351", err)
	}
}
