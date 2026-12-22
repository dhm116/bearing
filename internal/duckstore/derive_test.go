package duckstore

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

const (
	apiKey  = "k:component/api"
	ownerOf = "k:team/{{ .team }}"
)

// ownerRule is a rule that makes owned_by from a Component's team attribute.
func ownerRule(id string, version int, key string, guess bool) vocab.Mapping {
	return vocab.Mapping{
		ID: id, Version: version, Subject: "Component", Predicate: vocab.Derives, Object: "owned_by",
		Rule: &vocab.Rule{TargetKind: "Team", Key: key, Guess: guess}, Author: "settings", Justification: "the team attribute names the owner",
	}
}

func team(name string) func(*modelv1alpha1.ObservationData) { return attrs("team", name) }

// owners lists the owned_by facts as "subject object status [from,to)
// obs:rule,rule", with minutes after t0, sorted; "stated" is a source the
// observation stated.
func owners(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), `
		SELECT sub.name, obj.name, f.status, f.valid_from, f.valid_to,
		  (SELECT string_agg(x, ' ' ORDER BY x) FROM (SELECT fs.observation_id || ':' || string_agg(coalesce(nullif(fs.rule, ''), 'stated'), ',' ORDER BY fs.rule) AS x
		     FROM fact_source fs WHERE fs.fact_id = f.id GROUP BY fs.observation_id))
		FROM fact f JOIN entity sub ON sub.id = f.subject_id JOIN entity obj ON obj.id = f.object_id
		WHERE f.predicate = 'owned_by'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var sub, obj, status, srcs string
		var from time.Time
		var to *time.Time
		if err := rows.Scan(&sub, &obj, &status, &from, &to, &srcs); err != nil {
			t.Fatal(err)
		}
		end := "open"
		if to != nil {
			end = fmt.Sprint(int(to.UTC().Sub(t0) / time.Minute))
		}
		out = append(out, fmt.Sprintf("%s %s %s [%d,%s) %s", sub, obj, status, from.UTC().Sub(t0)/time.Minute, end, srcs))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func wantOwners(t *testing.T, s *Store, want ...string) {
	t.Helper()
	if got := owners(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("owned_by facts:\ngot  %q\nwant %q", got, want)
	}
}

func TestPutMappingsRefusesABadTemplateNamingTheRuleBeforeStoringIt(t *testing.T) {
	t.Parallel()
	for _, key := range []string{`{{ now }}`, `{{ env "TOKEN" }}`, `{{ randAlpha 4 }}`, `k:team/{{ .team`} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			s := ingestStore(t)
			err := s.PutMappings(t.Context(), []vocab.Mapping{ownerRule("team-label", 1, key, false)}, at(0))
			if err == nil || !strings.Contains(err.Error(), "team-label@1") {
				t.Fatalf("got %v, want a refusal naming team-label@1", err)
			}
			if n := count(t, s, `SELECT count(*) FROM mapping`); n != 0 {
				t.Errorf("got %d mapping rows, want none", n)
			}
		})
	}
}

func TestARuleMakesAFactAndItsSourceNamesTheRuleVersion(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	wantOwners(t, s, "api payments asserted [1,open) o1:team-label@1")
	facts, err := s.Facts(t.Context(), graph.FactFilter{Predicate: "owned_by"})
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || len(facts[0].Sources) != 1 || !reflect.DeepEqual(facts[0].Sources[0].Rules, []string{"team-label@1"}) {
		t.Fatalf("got %+v, want one fact whose source names team-label@1", facts)
	}
	// A rule for another kind does not run.
	ingestOK(t, s, "gh", obs("o2", 2, "Repository", "k:repo/api", team("platform")))
	wantOwners(t, s, "api payments asserted [1,open) o1:team-label@1")
}

func TestARuleMakesNoFactForAnEmptyRenderAMissingFieldOrAnotherSystem(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, key string
		data      func(*modelv1alpha1.ObservationData)
	}{
		{"a missing field", ownerOf, attrs("tier", "1")},
		{"an empty render", `{{ with .team }}k:team/{{ . }}{{ end }}`, team("")},
		{"a key in another system", "other:team/{{ .team }}", team("payments")},
		{"a field that is no attribute", "k:team/{{ .evidence }}", func(d *modelv1alpha1.ObservationData) {
			d.Evidence = &modelv1alpha1.Evidence{Url: "https://example.test/x"}
		}},
		{"not a key", "{{ .team }}", team("payments")},
		{"a value over the cap", "k:team/{{ lower .team }}", team(strings.Repeat("x", vocab.MaxFieldBytes+1))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := ingestStore(t)
			putOK(t, s, 0, ownerRule("team-label", 1, tt.key, false))
			ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, tt.data))
			wantOwners(t, s)
		})
	}
}

func TestANewRuleVersionMakingTheSameFactAddsASource(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	putOK(t, s, 2, ownerRule("team-label", 2, `k:team/{{ .team | lower }}`, false))
	ingestOK(t, s, "gh", obs("o2", 3, "Component", apiKey, team("Payments")))
	wantOwners(t, s, "api payments asserted [1,open) o1:team-label@1 o2:team-label@2")
}

// Sources are counted per observation: one observation that two rules turn
// into the same fact is one Source naming both.
func TestOneObservationWithTwoRulesIsOneSourceNamingBoth(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false), ownerRule("team-copy", 3, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	facts, err := s.Facts(t.Context(), graph.FactFilter{Predicate: "owned_by"})
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 {
		t.Fatalf("got %d facts, want 1", len(facts))
	}
	f := facts[0]
	if f.SourceCount != 1 || len(f.Sources) != 1 || !reflect.DeepEqual(f.Sources[0].Rules, []string{"team-copy@3", "team-label@1"}) {
		t.Errorf("got %d sources %+v, want one naming team-copy@3 and team-label@1", f.SourceCount, f.Sources)
	}
}

func TestAStalePageAfterAWebhookLeavesOneOpenOwner(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		first bool // a page at minute 10 came before the webhook
		want  []string
	}{
		{"after an earlier page", true, []string{
			"api payments asserted [10,30) o1:team-label@1",
			"api platform asserted [30,open) o2:team-label@1",
		}},
		{"with nothing before", false, []string{"api platform asserted [30,open) o2:team-label@1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := ingestStore(t)
			putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
			if tt.first {
				ingestOK(t, s, "gh", obs("o1", 10, "Component", apiKey, team("payments")))
			}
			ingestOK(t, s, "gh", obs("o2", 30, "Component", apiKey, team("platform")))   // the webhook
			ingestOK(t, s, "gh", obs("o3", 20, "Component", apiKey, team("payments")))   // a page read before it
			ingestOK(t, s, "gh", obs("o4", 25, "Component", apiKey, attrs("tier", "1"))) // a stale page with no team
			wantOwners(t, s, tt.want...)
		})
	}
}

func TestARuleThatStopsMakingAFactClosesIt(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	ingestOK(t, s, "gh", obs("o2", 5, "Component", apiKey, team("platform")))
	ingestOK(t, s, "gh", obs("o3", 9, "Component", apiKey, attrs("tier", "1")))
	wantOwners(t, s,
		"api payments asserted [1,5) o1:team-label@1",
		"api platform asserted [5,9) o2:team-label@1")
}

// A fact the observation also states is the same fact, with both sources;
// the rule stopping does not close what the observation still says.
func TestARuleAndAStatementMakeOneFact(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	stated := func(d *modelv1alpha1.ObservationData) {
		d.Relations = append(d.Relations, &modelv1alpha1.Relation{
			Type: "owned_by", End: &modelv1alpha1.Relation_To{To: "k:team/payments"},
			Attributes: map[string]*structpb.Value{"via": structpb.NewStringValue("CODEOWNERS")},
		})
	}
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments"), stated))
	ingestOK(t, s, "gh", obs("o2", 5, "Component", apiKey, attrs("tier", "1")))
	wantOwners(t, s, "api payments asserted [1,open) o1:stated,team-label@1")
	if q := count(t, s, `SELECT count(*) FROM fact WHERE qualifiers->>'via' = 'CODEOWNERS'`); q != 1 {
		t.Errorf("got %d facts with the stated qualifiers, want 1: the rule must not clear them", q)
	}
}

func TestASnapshotKeepsWhatARuleMadeAndClosesTheRest(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, rel("owned_by", "k:team/platform", false)))
	ingestOK(t, s, "gh", obs("o2", 5, "Component", apiKey, team("payments"), snapshot("owned_by")))
	wantOwners(t, s,
		"api payments asserted [5,open) o2:team-label@1",
		"api platform asserted [1,5) o1:stated")
}

func TestADeletedWorkloadsDerivedFactClosesOnItsAdaptersNextCompleteSync(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	// Another source's complete sync says nothing about gh's records.
	if _, err := s.Ingest(t.Context(), graph.IngestRequest{Source: "other", Complete: []model.Kind{"Component"}, SyncStarted: at(10)}); err != nil {
		t.Fatal(err)
	}
	wantOwners(t, s, "api payments asserted [1,open) o1:team-label@1")
	// gh's next complete listing of Components no longer has apiKey.
	if _, err := s.Ingest(t.Context(), graph.IngestRequest{
		Source: "gh", Complete: []model.Kind{"Component"}, SyncStarted: at(20),
		Observations: nil,
	}); err != nil {
		t.Fatal(err)
	}
	wantOwners(t, s, "api payments asserted [1,20) o1:team-label@1")
}

func TestEndingARuleClosesTheFactsOnlyItBacks(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false), ownerRule("team-copy", 1, `k:team/{{ .backup }}`, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, attrs("team", "payments", "backup", "platform")))
	putOK(t, s, 2, ownerRule("team-label", 2, `k:team/{{ .team }}`, false), ownerRule("team-copy", 1, `k:team/{{ .backup }}`, false))
	ingestOK(t, s, "gh",
		obs("o2", 3, "Component", apiKey, attrs("team", "payments", "backup", "platform")),
		obs("o3", 3, "Component", "k:component/db", team("platform"), rel("owned_by", "k:team/platform", false)),
		obs("o4", 3, "Component", "k:component/web", attrs("team", "web", "backup", "web")),
	)
	n, err := s.CloseRuleFacts(t.Context(), "team-label", at(8))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("closed %d facts, want 1", n)
	}
	wantOwners(t, s,
		"api payments asserted [1,8) o1:team-label@1 o2:team-label@2",  // only team-label's versions back it
		"api platform asserted [1,open) o1:team-copy@1 o2:team-copy@1", // another rule's
		"db platform asserted [3,open) o3:stated,team-label@2",         // the observation stated it too
		"web web asserted [3,open) o4:team-copy@1,team-label@2",        // team-copy makes it too
	)
}

// An adapter's suggestions are stored proposed, and do not run until
// accepted. A changed body at a stored id@version refuses all of them,
// naming the adapter, and leaves what is stored alone.
func TestPutSuggestionsRefusesAChangedBodyAsAModule(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	if err := s.PutSuggestions(t.Context(), "kubernetes", []vocab.Mapping{ownerRule("k8s-team", 1, ownerOf, false)}, at(0)); err != nil {
		t.Fatal(err)
	}
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	wantOwners(t, s)
	err := s.PutSuggestions(t.Context(), "kubernetes",
		[]vocab.Mapping{broader(1, "Component"), ownerRule("k8s-team", 1, "k:team/{{ .owner }}", false)}, at(2))
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "adapter kubernetes") || !strings.Contains(err.Error(), "kubernetes/k8s-team@1") {
		t.Fatalf("got %v, want a refusal naming the adapter and kubernetes/k8s-team@1", err)
	}
	if got := mappingRows(t, s, "kubernetes/svc-is-component"); len(got) != 0 {
		t.Errorf("the adapter's other suggestion: got %v, want no rows", got)
	}
	var key, status string
	if err := s.db.QueryRow(`SELECT key_template, status FROM mapping WHERE id = 'kubernetes/k8s-team'`).Scan(&key, &status); err != nil || key != ownerOf || status != "proposed" {
		t.Errorf("got %q %q %v, want the first body, proposed", key, status, err)
	}
}

func proposedRel(typ, to string) func(*modelv1alpha1.ObservationData) {
	return func(d *modelv1alpha1.ObservationData) {
		d.Relations = append(d.Relations, &modelv1alpha1.Relation{Type: typ, End: &modelv1alpha1.Relation_To{To: to}, Proposed: true})
	}
}

// A guess rule only proposes. A proposal and an assertion of the same ends
// stay two facts: neither merges into nor promotes the other, and ending one
// leaves the other.
func TestAGuessOnlyProposesAndNeverMergesWithAnAssertion(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		guess func(*modelv1alpha1.ObservationData)
	}{
		{"from a guess rule", team("payments")},
		{"from a proposed relation", proposedRel("owned_by", "k:team/payments")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := ingestStore(t)
			putOK(t, s, 0, ownerRule("team-guess", 1, ownerOf, true))
			ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, tt.guess))
			ingestOK(t, s, "gh", obs("o2", 2, "Component", apiKey, tt.guess, rel("owned_by", "k:team/payments", false)))
			ingestOK(t, s, "gh", obs("o3", 3, "Component", apiKey, tt.guess, rel("owned_by", "k:team/payments", true)))
			got := owners(t, s)
			if len(got) != 2 || !strings.Contains(got[0], "asserted [2,3) o2:stated") || !strings.Contains(got[1], "proposed [1,open) o1:") {
				t.Fatalf("got %q, want an asserted fact from minute 2 to 3 and a proposed one from 1, open", got)
			}
			asserted, err := s.Facts(t.Context(), graph.FactFilter{Predicate: "owned_by"})
			if err != nil {
				t.Fatal(err)
			}
			all, err := s.Facts(t.Context(), graph.FactFilter{Predicate: "owned_by", WithProposed: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(asserted) != 0 || len(all) != 1 || all[0].Status != graph.Proposed {
				t.Errorf("got %d current asserted and %+v with proposals, want none and the proposal", len(asserted), all)
			}
		})
	}
}

func TestIngestRunsWithoutARuleThatNoLongerParses(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false), ownerRule("team-old", 1, ownerOf, false))
	// A function a later build dropped: the stored template no longer parses.
	execSQL(t, s, `UPDATE mapping SET key_template = '{{ dropped }}' WHERE id = 'team-old'`)
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	wantOwners(t, s, "api payments asserted [1,open) o1:team-label@1")
}

func TestDeriveReportsWhatItCannotReadNamingTheRule(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, broken, want string }{
		{"the rules", `ALTER TABLE mapping RENAME TO mapping_gone`, "load rules"},
		{"the rule's facts", `ALTER TABLE fact_source RENAME TO fact_source_gone`, "rule team-label@1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := ingestStore(t)
			putOK(t, s, 0, ownerRule("team-label", 1, "k:team/payments", false))
			execSQL(t, s, tt.broken)
			_, err := s.Ingest(t.Context(), graph.IngestRequest{Source: "gh", Observations: []*eventv1alpha1.Observation{obs("o1", 1, "Component", apiKey)}})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestCloseRuleFactsReportsAFailureNamingTheRule(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	execSQL(t, s, `ALTER TABLE fact_source RENAME TO fact_source_gone`)
	if _, err := s.CloseRuleFacts(t.Context(), "team-label", at(1)); err == nil || !strings.Contains(err.Error(), "rule team-label") {
		t.Fatalf("got %v, want an error naming the rule", err)
	}
}

func TestANewRuleVersionThatGuessesClosesTheAssertedFact(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	putOK(t, s, 2, ownerRule("team-label", 2, ownerOf, true))
	ingestOK(t, s, "gh", obs("o2", 3, "Component", apiKey, team("payments")))
	wantOwners(t, s,
		"api payments asserted [1,3) o1:team-label@1",
		"api payments proposed [3,open) o2:team-label@2")
}

func TestANewRuleVersionThatChangesTheRelationClosesTheOldFact(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	v2 := ownerRule("team-label", 2, ownerOf, false)
	v2.Object = "approves_changes"
	putOK(t, s, 2, v2)
	ingestOK(t, s, "gh", obs("o2", 3, "Component", apiKey, team("payments")))
	wantOwners(t, s, "api payments asserted [1,3) o1:team-label@1")
	if n := count(t, s, `SELECT count(*) FROM fact WHERE predicate = 'approves_changes' AND valid_to IS NULL`); n != 1 {
		t.Errorf("got %d open approves_changes facts, want 1", n)
	}
}

func TestTwoRulesThatBothStopMakingAFactCloseIt(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false), ownerRule("team-copy", 1, ownerOf, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	ingestOK(t, s, "gh", obs("o2", 5, "Component", apiKey, attrs("tier", "1")))
	wantOwners(t, s, "api payments asserted [1,5) o1:team-copy@1,team-label@1")
}

// A rule that fails on an observation neither makes nor closes: a fact it
// made with another rule stays open when the other rule stops making it.
func TestAFailingRuleKeepsWhatItMade(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false), ownerRule("team-b64", 1, `k:team/{{ .alias | b64dec }}`, false))
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, attrs("team", "payments", "alias", "cGF5bWVudHM="))) // payments
	wantOwners(t, s, "api payments asserted [1,open) o1:team-b64@1,team-label@1")
	ingestOK(t, s, "gh", obs("o2", 5, "Component", apiKey, attrs("team", "platform", "alias", "!!")))
	wantOwners(t, s,
		"api payments asserted [1,open) o1:team-b64@1,team-label@1",
		"api platform asserted [5,open) o2:team-label@1")
}

func TestPutSuggestionsRefusesAnIDThatIsNotASettingsID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"a@1", "a,b", "Upper", ""} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			s := ingestStore(t)
			m := ownerRule(id, 1, ownerOf, false)
			err := s.PutSuggestions(t.Context(), "io.k8s@0.4.0", []vocab.Mapping{m}, at(0))
			if err == nil || !strings.Contains(err.Error(), "io.k8s@0.4.0") {
				t.Fatalf("got %v, want a refusal naming the module", err)
			}
			if n := count(t, s, `SELECT count(*) FROM mapping`); n != 0 {
				t.Errorf("got %d rows, want none", n)
			}
		})
	}
}

// rulesWorld holds an accepted suggested rule, team-label, beside a
// settings rule, team-copy, and three Components: api, whose payments owner
// only team-label makes; db, whose platform owner its observation also
// states; and web, whose owner both rules make.
func rulesWorld(t *testing.T) *Store {
	t.Helper()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-copy", 1, `k:team/{{ .backup }}`, false))
	if err := s.PutSuggestions(t.Context(), "kubernetes", []vocab.Mapping{ownerRule("team-label", 1, ownerOf, false)}, at(0)); err != nil {
		t.Fatal(err)
	}
	decideOK(t, s, "accept", graph.MappingAccept, "kubernetes/team-label", 0)
	ingestOK(t, s, "gh",
		obs("o1", 1, "Component", apiKey, attrs("team", "payments", "backup", "platform")),
		obs("o2", 2, "Component", "k:component/db", attrs("team", "platform"), rel("owned_by", "k:team/platform", false)),
		obs("o3", 3, "Component", "k:component/web", attrs("team", "web", "backup", "web")),
	)
	return s
}

// afterTeamLabelEnds is what is left after the team-label rule, stored as
// id, leaves force at minute 8.
func afterTeamLabelEnds(id string) []string {
	return []string{
		"api payments asserted [1,8) o1:" + id + "@1",   // only team-label backs it
		"api platform asserted [1,open) o1:team-copy@1", // another rule's
		"db platform asserted [2,open) o2:stated," + id + "@1",
		"web web asserted [3,open) o3:" + strings.Join(slices.Sorted(slices.Values([]string{id + "@1", "team-copy@1"})), ","),
	}
}

func TestDecideMappingEndingOrRejectingAnAcceptedRuleClosesTheFactsOnlyItBacks(t *testing.T) {
	t.Parallel()
	for _, kind := range []graph.MappingDecisionKind{graph.MappingEnd, graph.MappingReject} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := rulesWorld(t)
			decideOK(t, s, "out", kind, "kubernetes/team-label", 8)
			wantOwners(t, s, afterTeamLabelEnds("kubernetes/team-label")...)
		})
	}
}

func TestPutMappingsDroppingASettingsRuleClosesTheFactsOnlyItBacks(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false), ownerRule("team-copy", 1, `k:team/{{ .backup }}`, false))
	ingestOK(t, s, "gh",
		obs("o1", 1, "Component", apiKey, attrs("team", "payments", "backup", "platform")),
		obs("o2", 2, "Component", "k:component/db", attrs("team", "platform"), rel("owned_by", "k:team/platform", false)),
		obs("o3", 3, "Component", "k:component/web", attrs("team", "web", "backup", "web")),
	)
	putOK(t, s, 8, ownerRule("team-copy", 1, `k:team/{{ .backup }}`, false)) // team-label dropped from the settings
	wantOwners(t, s, afterTeamLabelEnds("team-label")...)
}
