package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

// mappingRow is a stored mapping row's version and dates, as a test reads it.
type mappingRow struct {
	version  int
	from, to string
}

// mappingRows lists id's rows, oldest version first, with dates as minutes
// after t0 ("-" for an open row).
func mappingRows(t *testing.T, s *Store, id string) []mappingRow {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), `SELECT version, valid_from, valid_to FROM mapping WHERE id = ? ORDER BY version`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	minute := func(v time.Time) string { return v.Sub(t0).String() }
	var out []mappingRow
	for rows.Next() {
		var r mappingRow
		var from time.Time
		var to sql.NullTime
		if err := rows.Scan(&r.version, &from, &to); err != nil {
			t.Fatal(err)
		}
		r.from, r.to = minute(from), "-"
		if to.Valid {
			r.to = minute(to.Time)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func broader(version int, object string) vocab.Mapping {
	return vocab.Mapping{
		ID: "svc-is-component", Version: version, Subject: "io.k8s:Service", Predicate: vocab.Broader,
		Object: object, Author: "settings", Justification: "a Service fronts a component",
	}
}

func teamRule(version int, key string) vocab.Mapping {
	return vocab.Mapping{
		ID: "team-label", Version: version, Subject: "Component", Predicate: vocab.Derives, Object: "owned_by",
		Rule: &vocab.Rule{TargetKind: "Team", Key: key}, Author: "settings", Justification: "the team label names the owner",
	}
}

func putOK(t *testing.T, s *Store, n int, ms ...vocab.Mapping) {
	t.Helper()
	if err := s.PutMappings(t.Context(), ms, at(n)); err != nil {
		t.Fatal(err)
	}
}

func TestPutMappingsKeepsAnUnchangedMappingAsFirstFound(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	for _, n := range []int{1, 2, 3} {
		putOK(t, s, n, broader(1, "Component"), teamRule(1, "{{ .team }}"))
	}
	for _, id := range []string{"svc-is-component", "team-label"} {
		if got, want := mappingRows(t, s, id), []mappingRow{{1, "1m0s", "-"}}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v: finding it again is not a new row", id, got, want)
		}
	}
}

func TestPutMappingsSupersedesAnOldVersionWithANewOne(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 1, broader(1, "Component"), teamRule(1, "{{ .team }}"))
	putOK(t, s, 5, broader(2, "Repository"), teamRule(2, "{{ .owner }}"))
	putOK(t, s, 9, broader(2, "Repository"), teamRule(3, "{{ .squad }}"))
	if got, want := mappingRows(t, s, "svc-is-component"), []mappingRow{{1, "1m0s", "5m0s"}, {2, "5m0s", "-"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("mapping: got %v, want %v", got, want)
	}
	if got, want := mappingRows(t, s, "team-label"), []mappingRow{{1, "1m0s", "5m0s"}, {2, "5m0s", "9m0s"}, {3, "9m0s", "-"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("rule: got %v, want %v", got, want)
	}
	var kind, key, status, author string
	var guess bool
	if err := s.db.QueryRowContext(t.Context(), `SELECT target_kind, key_template, guess, status, author FROM mapping WHERE id = 'team-label' AND version = 3`).
		Scan(&kind, &key, &guess, &status, &author); err != nil {
		t.Fatal(err)
	}
	if kind != "Team" || key != "{{ .squad }}" || guess || status != "asserted" || author != "settings" {
		t.Errorf("rule row: got %q %q %v %q %q, want Team, {{ .squad }}, false, asserted, settings", kind, key, guess, status, author)
	}
}

func TestPutMappingsRefusesAnEditWithoutANewVersion(t *testing.T) {
	t.Parallel()
	guessing := teamRule(1, "{{ .team }}")
	guessing.Rule = &vocab.Rule{TargetKind: "Team", Key: "{{ .team }}", Guess: true}
	reworded := broader(1, "Component")
	reworded.Justification = "reworded"
	for _, tt := range []struct {
		name string
		put  vocab.Mapping
		want string
	}{
		{"another object", broader(1, "Repository"), "svc-is-component@1: vocabulary changed: this version is stored with another"},
		{"another justification", reworded, "give the edit version 2"},
		{"another rule key", teamRule(1, "{{ .owner }}"), "team-label@1: vocabulary changed"},
		{"a rule that now guesses", guessing, "team-label@1: vocabulary changed"},
		{"an older version", broader(1, "Component"), "version 2 is stored, and versions only grow"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := ingestStore(t)
			putOK(t, s, 1, broader(1, "Component"), teamRule(1, "{{ .team }}"))
			if tt.name == "an older version" {
				putOK(t, s, 2, broader(2, "Component"))
			}
			// A new mapping beside the refused one is not written either.
			fresh := broader(1, "Component")
			fresh.ID = "fresh"
			err := s.PutMappings(t.Context(), []vocab.Mapping{fresh, tt.put}, at(3))
			if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want store.ErrVocabularyChanged containing %q", err, tt.want)
			}
			if got := mappingRows(t, s, "fresh"); len(got) != 0 {
				t.Errorf("the batch's other mapping: got %v, want no rows", got)
			}
		})
	}
}

func TestPutMappingsKeepsAVersionBeyondThirtyTwoBits(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	const big = 3000000000
	putOK(t, s, 1, broader(big, "Component"))
	putOK(t, s, 2, broader(big, "Component")) // found again: compared at full width
	if got, want := mappingRows(t, s, "svc-is-component"), []mappingRow{{big, "1m0s", "-"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The core's name wins over a mapped one, and of two mapped ones the first by
// name, so a record is never named by map order.
func TestIngestNamesARecordTheSameWhicheverNamesItGives(t *testing.T) {
	t.Parallel()
	str := func(n string) model.Predicate {
		return model.Predicate{Name: n, Domain: []model.Kind{model.KindTeam}, Type: modelv1alpha1.ValueType_VALUE_TYPE_STRING, Cardinality: modelv1alpha1.Cardinality_CARDINALITY_ONE, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE}
	}
	reg, err := model.Core().Extend(nil, []model.Predicate{str("com.acme:name"), str("org.acme:label")})
	if err != nil {
		t.Fatal(err)
	}
	s := newStore(t, Config{})
	syncOK(t, s, reg, 1)
	name := func(id, subject string) vocab.Mapping {
		return vocab.Mapping{ID: id, Version: 1, Subject: subject, Predicate: vocab.ExactMatch, Object: "name", Author: vocab.SettingsAuthor, Justification: "its name"}
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{name("a", "com.acme:name"), name("b", "org.acme:label")}, at(1)); err != nil {
		t.Fatal(err)
	}
	for i := range 20 { // map order varies per run of the loop
		both, mapped := fmt.Sprintf("a:team/%d", i), fmt.Sprintf("b:team/%d", i)
		ingestOK(t, s, "src",
			obs(fmt.Sprintf("x%d", i), 0, "Team", both, attrs("org.acme:label", "label", "name", "core", "com.acme:name", "acme")),
			obs(fmt.Sprintf("y%d", i), 0, "Team", mapped, attrs("org.acme:label", "label", "com.acme:name", "acme")))
		for key, want := range map[string]string{both: "core", mapped: "acme"} {
			if e, err := s.Entity(t.Context(), key); err != nil || e.Name != want {
				t.Fatalf("%s: got name %q, %v, want %q", key, e.Name, err, want)
			}
		}
	}
}

// Accepting an exact_match onto name turns an adapter's attribute from a fact
// into the record's name, so the fact stored before it ends.
func TestIngestEndsAMappedNamesFactOnceItsExactMatchIsInForce(t *testing.T) {
	t.Parallel()
	reg, err := model.Core().Extend(nil, []model.Predicate{{
		Name: "com.acme:name", Domain: []model.Kind{model.KindTeam}, Type: modelv1alpha1.ValueType_VALUE_TYPE_STRING,
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_ONE, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE,
	}})
	if err != nil {
		t.Fatal(err)
	}
	s := newStore(t, Config{})
	syncOK(t, s, reg, 1)
	open := func() int {
		return count(t, s, `SELECT count(*) FROM fact WHERE predicate = 'com.acme:name' AND valid_to IS NULL`)
	}
	ingestOK(t, s, "src", obs("o1", 1, "Team", "a:team/1", attrs("com.acme:name", "sre")))
	if open() != 1 {
		t.Fatalf("got %d open name facts before the mapping, want 1", open())
	}
	putOK(t, s, 2, vocab.Mapping{ID: "n", Version: 1, Subject: "com.acme:name", Predicate: vocab.ExactMatch, Object: "name", Author: vocab.SettingsAuthor, Justification: "its name"})
	ingestOK(t, s, "src", obs("o2", 3, "Team", "a:team/1", attrs("com.acme:name", "Reliability")))
	if e, err := s.Entity(t.Context(), "a:team/1"); err != nil || e.Name != "Reliability" || open() != 0 {
		t.Fatalf("got name %q, %v and %d open name facts, want Reliability and none", e.Name, err, open())
	}
}
