package duckstore

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/internal/testkit"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

const (
	nsKind    = model.Kind("io.k8s:Namespace")
	stageKind = model.Kind("com.acme:Stage")
)

var (
	// nsRegion is an adapter attribute of one shape with the core's region.
	nsRegion = model.Predicate{
		Name: "ns_region", Domain: []model.Kind{nsKind}, Type: modelv1alpha1.ValueType_VALUE_TYPE_STRING,
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_ONE, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE,
	}
	// teamOwner is an adapter relation of one shape with the core's owned_by.
	teamOwner = model.Predicate{
		Name: "team_owner", Relation: true, Domain: []model.Kind{nsKind}, Range: []model.Kind{model.KindTeam},
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET,
	}
)

// mappingStore is a store whose vocabulary has io.k8s:Namespace and
// com.acme:Stage with no parent, after a boot with no mappings. It holds an
// Environment record and a Namespace record joined by an asserted same_as
// that the kind line keeps apart.
func mappingStore(t *testing.T) *Store {
	t.Helper()
	reg := withKinds(t, []model.KindDef{{Name: nsKind}, {Name: stageKind}}, nsRegion, teamOwner)
	s := newStore(t, Config{Now: func() time.Time { return at(1000) }, NewID: testkit.NewSeqIDs("id-").NewID, Registry: reg})
	s.SetRegistry(syncOK(t, s, reg, 0))
	putOK(t, s, 0)
	ingestOK(t, s, "src",
		obs("o1", 1, "Environment", "env:prod"),
		obs("o2", 2, string(nsKind), "k8s:ns/prod", attrs("ns_region", "eu"), rel("team_owner", "gh:team/pay", false)),
		obs("o3", 3, "Team", "gh:team/pay"))
	link(t, s, sameAs(idOf(t, s, "env:prod"), idOf(t, s, "k8s:ns/prod"), graph.Asserted, "r"))
	return s
}

// suggestion is a proposed mapping from an adapter.
func suggestion(id, subject string, pred vocab.MappingPredicate, object string) vocab.Mapping {
	return vocab.Mapping{
		ID: id, Version: 1, Subject: subject, Predicate: pred, Object: object,
		Author: "kubernetes-acme", Justification: "suggested by the adapter", Proposed: true,
	}
}

func decideM(t *testing.T, s *Store, id string, kind graph.MappingDecisionKind, mapping string, n int) error {
	t.Helper()
	return s.DecideMapping(t.Context(), graph.MappingDecision{ID: id, Kind: kind, MappingID: mapping, Version: 1, Actor: "local:501", Reason: "checked", At: at(n)})
}

func decideOK(t *testing.T, s *Store, id string, kind graph.MappingDecisionKind, mapping string, n int) {
	t.Helper()
	if err := decideM(t, s, id, kind, mapping, n); err != nil {
		t.Fatal(err)
	}
}

func joined(t *testing.T, s *Store) bool {
	t.Helper()
	return clusterOf(t, s, "env:prod") == clusterOf(t, s, "k8s:ns/prod")
}

func TestDecideMappingAcceptingABroaderReclustersTheRecordsBelowIt(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	if joined(t, s) {
		t.Fatal("got the Namespace in the Environment's cluster before any broader, want them apart")
	}
	decideOK(t, s, "d1", graph.MappingAccept, "ns-env", 20)
	if !joined(t, s) {
		t.Error("got the records apart after the broader was accepted, want one cluster")
	}
	if !s.Vocabulary().IsA(nsKind, model.KindEnvironment) {
		t.Error("got the vocabulary without the accepted broader")
	}
	decideOK(t, s, "d2", graph.MappingEnd, "ns-env", 30)
	if joined(t, s) {
		t.Error("got one cluster after the broader ended, want the records apart again")
	}
	if s.Vocabulary().IsA(nsKind, model.KindEnvironment) {
		t.Error("got the ended broader still in the vocabulary")
	}
}

func TestPutMappingsABroaderAddedAtALaterBootReclustersTheRecordsBelowIt(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	m := vocab.Mapping{
		ID: "ns-env", Version: 1, Subject: string(nsKind), Predicate: vocab.Broader, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "a namespace is an environment here",
	}
	putOK(t, s, 10, m)
	if !joined(t, s) {
		t.Error("got the records apart after boot asserted the broader, want one cluster")
	}
	putOK(t, s, 20) // dropped from the settings
	if joined(t, s) {
		t.Error("got one cluster after boot ended the broader, want the records apart")
	}
}

func TestDecideMappingRefusesASecondBroaderAndACycle(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10,
		suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"),
		suggestion("ns-component", string(nsKind), vocab.Broader, "Component"),
		suggestion("ns-stage", string(nsKind), vocab.Broader, string(stageKind)),
		suggestion("stage-ns", string(stageKind), vocab.Broader, string(nsKind)))
	decideOK(t, s, "d1", graph.MappingAccept, "ns-env", 20)
	err := decideM(t, s, "d2", graph.MappingAccept, "ns-component", 21)
	if !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "ns-env") || !strings.Contains(err.Error(), "ns-component") {
		t.Fatalf("second broader: got %v, want ErrInvalidDecision naming both mappings", err)
	}
	decideOK(t, s, "d3", graph.MappingEnd, "ns-env", 22)
	decideOK(t, s, "d4", graph.MappingAccept, "ns-stage", 23)
	err = decideM(t, s, "d5", graph.MappingAccept, "stage-ns", 24)
	if !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle: got %v, want ErrInvalidDecision naming a cycle", err)
	}
	if rows := openMappingIDs(t, s, graph.Asserted); !reflect.DeepEqual(rows, []string{"ns-stage"}) {
		t.Errorf("got %v in force, want only ns-stage: a refused decision writes nothing", rows)
	}
}

func TestMappingsRefuseOneThatEndsAtAnAdaptersTerm(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, suggestion("stage-ns", string(stageKind), vocab.Broader, string(nsKind)))
	if _, err := s.db.ExecContext(t.Context(), `INSERT INTO prefix (namespace, owner, version) VALUES ('io.k8s', 'adapter/kubernetes', '1') ON CONFLICT (namespace) DO UPDATE SET owner = 'adapter/kubernetes'`); err != nil {
		t.Fatal(err)
	}
	err := decideM(t, s, "d1", graph.MappingAccept, "stage-ns", 20)
	if !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "io.k8s:Namespace is an adapter's term") {
		t.Errorf("accept: got %v, want ErrInvalidDecision naming the adapter's term", err)
	}
	// The settings path at boot refuses it too.
	m := vocab.Mapping{
		ID: "stage-ns-settings", Version: 1, Subject: string(stageKind), Predicate: vocab.Broader, Object: string(nsKind),
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{m}, at(30)); !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "adapter's term") {
		t.Errorf("boot: got %v, want ErrVocabularyChanged naming the adapter's term", err)
	}
}

func TestExactMatchIsShapeCheckedAtAcceptAndNamesTheBroaderItNeedsFirst(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10,
		suggestion("region", "ns_region", vocab.ExactMatch, "region"),
		suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"),
		suggestion("bad-shape", "ns_region", vocab.ExactMatch, "slug"),
	)
	err := decideM(t, s, "d1", graph.MappingAccept, "region", 20)
	if !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "needs a mapping io.k8s:Namespace broader Environment first") {
		t.Fatalf("got %v, want ErrInvalidDecision naming the broader it needs", err)
	}
	decideOK(t, s, "d2", graph.MappingAccept, "ns-env", 21)
	decideOK(t, s, "d3", graph.MappingAccept, "region", 22)
	// Ending what the exact_match needs would leave it failing at boot.
	if err := decideM(t, s, "d4", graph.MappingEnd, "ns-env", 23); !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "end exact_match region first") {
		t.Errorf("end the broader: got %v, want a refusal naming the exact_match to end first", err)
	}
	decideOK(t, s, "d5", graph.MappingEnd, "region", 24)
	if err := decideM(t, s, "d6", graph.MappingAccept, "bad-shape", 25); !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "within slug's") {
		t.Errorf("a domain off the object's: got %v, want a refusal", err)
	}
}

func TestPutMappingsShapeChecksExactMatchAtBoot(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	m := vocab.Mapping{
		ID: "region", Version: 1, Subject: "ns_region", Predicate: vocab.ExactMatch, Object: "region",
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{m}, at(10)); !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "io.k8s:Namespace broader Environment") {
		t.Fatalf("got %v, want ErrVocabularyChanged naming the broader it needs", err)
	}
	kinds := vocab.Mapping{
		ID: "kinds", Version: 1, Subject: string(stageKind), Predicate: vocab.ExactMatch, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{kinds}, at(10)); !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "broader") {
		t.Fatalf("two kinds: got %v, want a refusal pointing at broader", err)
	}
	broader := vocab.Mapping{
		ID: "ns-env", Version: 1, Subject: string(nsKind), Predicate: vocab.Broader, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	putOK(t, s, 20, broader, m)
}

func TestFactsReadTodaysExactMatch(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	regions := func() int {
		t.Helper()
		fs, err := s.Facts(t.Context(), graph.FactFilter{Predicate: "region"})
		if err != nil {
			t.Fatal(err)
		}
		return len(fs)
	}
	if n := regions(); n != 0 {
		t.Fatalf("got %d region facts before any mapping, want 0", n)
	}
	putOK(t, s, 10, suggestion("region", "ns_region", vocab.ExactMatch, "region"), suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	decideOK(t, s, "d1", graph.MappingAccept, "ns-env", 20)
	decideOK(t, s, "d2", graph.MappingAccept, "region", 21)
	if n := regions(); n != 1 {
		t.Errorf("got %d region facts after the exact_match, want the ns_region fact", n)
	}
	decideOK(t, s, "d3", graph.MappingEnd, "region", 22)
	if n := regions(); n != 0 {
		t.Errorf("got %d region facts after it ended, want 0", n)
	}
}

func TestDecideMappingRefusesASettingsMappingAndAnUnknownOne(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, vocab.Mapping{
		ID: "ns-env", Version: 1, Subject: string(nsKind), Predicate: vocab.Broader, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "j",
	})
	if err := decideM(t, s, "d1", graph.MappingEnd, "ns-env", 20); !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "settings") {
		t.Errorf("got %v, want a settings mapping refused", err)
	}
	if err := decideM(t, s, "d2", graph.MappingAccept, "nope", 20); !errors.Is(err, graph.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
	if err := decideM(t, s, "d3", "promote", "ns-env", 20); !errors.Is(err, graph.ErrInvalidDecision) {
		t.Errorf("got %v, want an unknown decision refused", err)
	}
}

func TestDecideMappingRejectsAProposalAndEndsOnlyWhatIsInForce(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"), suggestion("ns-stage", string(nsKind), vocab.Broader, string(stageKind)))
	if err := decideM(t, s, "d1", graph.MappingEnd, "ns-env", 20); !errors.Is(err, graph.ErrInvalidDecision) || !strings.Contains(err.Error(), "reject it instead") {
		t.Errorf("end a proposal: got %v, want it refused", err)
	}
	decideOK(t, s, "d2", graph.MappingReject, "ns-env", 21)
	decideOK(t, s, "d3", graph.MappingAccept, "ns-stage", 22)
	decideOK(t, s, "d4", graph.MappingReject, "ns-stage", 23) // rejected after it was accepted
	if got := openMappingIDs(t, s, ""); len(got) != 0 {
		t.Errorf("got %v open, want none", got)
	}
	// A suggestion decided on is not proposed again at the next boot.
	putOK(t, s, 30, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	if got := openMappingIDs(t, s, ""); len(got) != 0 {
		t.Errorf("got %v open after the adapter suggested it again, want none", got)
	}
}

func TestDecideMappingAppliesADecisionOnceAndADryRunWritesNothing(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	if err := s.DecideMapping(t.Context(), graph.MappingDecision{ID: "d1", Kind: graph.MappingAccept, MappingID: "ns-env", Version: 1, Actor: "a", DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if got := openMappingIDs(t, s, graph.Proposed); !reflect.DeepEqual(got, []string{"ns-env"}) || joined(t, s) {
		t.Fatalf("got %v proposed after a dry run, want it untouched", got)
	}
	decideOK(t, s, "d1", graph.MappingAccept, "ns-env", 20)
	decideOK(t, s, "d2", graph.MappingEnd, "ns-env", 21)
	decideOK(t, s, "d1", graph.MappingAccept, "ns-env", 22) // replayed: already applied
	if got := openMappingIDs(t, s, ""); len(got) != 0 {
		t.Errorf("got %v open after a replay, want the end to stand", got)
	}
	if err := s.DecideMapping(t.Context(), graph.MappingDecision{ID: "d3", Kind: graph.MappingAccept, MappingID: "ns-env"}); !errors.Is(err, graph.ErrInvalidDecision) {
		t.Errorf("got %v, want a decision with no actor refused", err)
	}
}

func TestMappingChangesListDecisionsWithAuthorAndJustificationButNoProposals(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	settings := vocab.Mapping{
		ID: "stage-env", Version: 1, Subject: string(stageKind), Predicate: vocab.Broader, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "a stage is an environment",
	}
	putOK(t, s, 10, settings, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	putOK(t, s, 11, settings, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment")) // unchanged: no event
	decideOK(t, s, "d1", graph.MappingAccept, "ns-env", 20)
	putOK(t, s, 30) // stage-env dropped from the settings
	putOK(t, s, 40, settings)
	cs, err := s.MappingChanges(t.Context(), at(0), at(100), 0)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id                   string
		kind                 graph.MappingDecisionKind
		at                   time.Time
		actor, reason, decID string
	}
	var got []row
	for _, c := range cs {
		r := row{c.Mapping.ID, c.Kind, c.At, c.Actor, c.Reason, ""}
		if !strings.HasPrefix(c.Decision, "settings/") {
			r.decID = c.Decision
		}
		got = append(got, r)
	}
	want := []row{
		{"stage-env", graph.MappingAssert, at(40), "settings", "a stage is an environment", ""},
		{"stage-env", graph.MappingEnd, at(30), "settings", "no longer in the settings", ""},
		{"ns-env", graph.MappingAccept, at(20), "local:501", "checked", "d1"},
		{"stage-env", graph.MappingAssert, at(10), "settings", "a stage is an environment", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v,\nwant %+v", got, want)
	}
	if got := openMappingIDs(t, s, graph.Asserted); !reflect.DeepEqual(got, []string{"ns-env", "stage-env"}) {
		t.Errorf("got %v in force, want the restored settings mapping back in force", got)
	}
}

func TestPutMappingsRefusesANewVersionFromAnotherAuthor(t *testing.T) {
	t.Parallel()
	s := mappingStore(t)
	putOK(t, s, 10, suggestion("ns-env", string(nsKind), vocab.Broader, "Environment"))
	m := vocab.Mapping{
		ID: "ns-env", Version: 2, Subject: string(nsKind), Predicate: vocab.Broader, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{m}, at(20)); !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "kubernetes-acme") {
		t.Errorf("got %v, want ErrVocabularyChanged naming the id's author", err)
	}
}

func TestSyncVocabularyTurnsExtendsIntoADatedBroaderThatCountsAsOne(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	child := func(parent model.Kind) *model.Registry {
		return withKinds(t, []model.KindDef{{Name: stageKind, Parent: parent}})
	}
	syncOK(t, s, child(""), 1)
	syncOK(t, s, child(model.KindEnvironment), 2) // extends added later
	syncOK(t, s, child(model.KindComponent), 3)   // and changed
	syncOK(t, s, child(""), 4)                    // and dropped
	read := syncOK(t, s, child(model.KindComponent), 5)
	if got, want := mappingRows(t, s, "extends:com.acme:Stage"), []mappingRow{
		{1, "2m0s", "3m0s"}, {2, "3m0s", "4m0s"}, {2, "5m0s", "-"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("got rows %v, want %v", got, want)
	}
	if !read.IsA(stageKind, model.KindComponent) || !s.Vocabulary().IsA(stageKind, model.KindComponent) {
		t.Error("got the kind off its parent's line")
	}
	m := vocab.Mapping{
		ID: "stage-env", Version: 1, Subject: string(stageKind), Predicate: vocab.Broader, Object: "Environment",
		Author: vocab.SettingsAuthor, Justification: "j",
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{m}, at(6)); !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "extends:com.acme:Stage") {
		t.Errorf("got %v, want a second broader refused, naming the extends row", err)
	}
}

// openMappingIDs lists the ids of the open rows with status ("" for any).
func openMappingIDs(t *testing.T, s *Store, status graph.Status) []string {
	t.Helper()
	rows, err := s.Mappings(t.Context(), graph.MappingFilter{Status: status})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
}

func TestSyncVocabularyAddingExtendsToAKindWithRecordsReclustersThem(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{Now: func() time.Time { return at(1000) }, NewID: testkit.NewSeqIDs("id-").NewID})
	child := func(parent model.Kind) *model.Registry {
		return withKinds(t, []model.KindDef{{Name: stageKind, Parent: parent}})
	}
	syncOK(t, s, child(""), 0)
	putOK(t, s, 0)
	ingestOK(t, s, "src", obs("o1", 1, "Environment", "env:prod"), obs("o2", 2, string(stageKind), "stage:prod"))
	link(t, s, sameAs(idOf(t, s, "env:prod"), idOf(t, s, "stage:prod"), graph.Asserted, "r"))
	together := func() bool { return clusterOf(t, s, "env:prod") == clusterOf(t, s, "stage:prod") }
	if together() {
		t.Fatal("got a parentless Stage in the Environment's cluster, want them apart")
	}
	syncOK(t, s, child(model.KindEnvironment), 10)
	putOK(t, s, 10)
	if !together() {
		t.Error("got the records apart after the kind gained extends Environment, want them joined")
	}
}
