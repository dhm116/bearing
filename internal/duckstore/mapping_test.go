package duckstore

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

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
