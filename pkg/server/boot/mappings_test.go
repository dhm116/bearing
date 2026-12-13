package boot

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"bearing.example/internal/testkit"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

// svcBroader is a settings mapping of the configured com.acme:Service, written
// with a short name.
func svcBroader(version int, object string) MappingSettings {
	return MappingSettings{ID: "svc-is-component", Version: version, Subject: "acme:Service", Predicate: "broader", Object: object, Justification: "a Service fronts a component"}
}

func teamRule(version int, key string) RuleSettings {
	return RuleSettings{ID: "team-topic", Version: version, Kind: "Repository", Relation: "core:owned_by", TargetKind: "Team", Key: key, Justification: "the team- topic names the owner"}
}

func TestSettingsMappingsResolveNamesAndMarkTheSettingsAsAuthor(t *testing.T) {
	t.Parallel()
	s := kindsSettings()
	s.Mappings = []MappingSettings{svcBroader(1, "core:Component"), {ID: "ip-is-name", Version: 1, Subject: "acme:cluster_ip", Predicate: "close_match", Object: "name", Justification: "j"}}
	s.Rules = []RuleSettings{teamRule(2, "{{ .team }}")}
	reg, err := registryOf(s, k8sService)
	if err != nil {
		t.Fatal(err)
	}
	got, err := mappingsOf(s, reg)
	if err != nil {
		t.Fatal(err)
	}
	want := []vocab.Mapping{
		{ID: "svc-is-component", Version: 1, Subject: "com.acme:Service", Predicate: vocab.Broader, Object: "Component", Author: "settings", Justification: "a Service fronts a component"},
		{ID: "ip-is-name", Version: 1, Subject: "com.acme:cluster_ip", Predicate: vocab.CloseMatch, Object: "name", Author: "settings", Justification: "j"},
		{ID: "team-topic", Version: 2, Subject: "Repository", Predicate: vocab.Derives, Object: "owned_by", Rule: &vocab.Rule{TargetKind: "Team", Key: "{{ .team }}"}, Author: "settings", Justification: "the team- topic names the owner"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestSettingsMappingsRefuseWhatNoTermBacks(t *testing.T) {
	t.Parallel()
	m := func(edit func(*MappingSettings)) func(*Settings) {
		return func(s *Settings) {
			ms := svcBroader(1, "Component")
			edit(&ms)
			s.Mappings = []MappingSettings{ms}
		}
	}
	r := func(edit func(*RuleSettings)) func(*Settings) {
		return func(s *Settings) {
			rs := teamRule(1, "{{ .team }}")
			edit(&rs)
			s.Rules = []RuleSettings{rs}
		}
	}
	for _, tt := range []struct {
		name string
		edit func(*Settings)
		want string
	}{
		{"an id that is not a name", m(func(ms *MappingSettings) { ms.ID = "Svc Is" }), `mappings[0]: id "Svc Is" must be lowercase`},
		{"no version", m(func(ms *MappingSettings) { ms.Version = 0 }), "mappings[0]: version must be 1 or more"},
		{"no justification", m(func(ms *MappingSettings) { ms.Justification = " " }), "mappings[0]: justification is required"},
		{"an unknown predicate", m(func(ms *MappingSettings) { ms.Predicate = "narrower" }), `predicate must be broader, exact_match or close_match, not "narrower"`},
		{"a derives mapping", m(func(ms *MappingSettings) { ms.Predicate = "derives" }), "put it in rules"},
		{"an unloaded namespace", m(func(ms *MappingSettings) { ms.Subject = "com.example:Thing" }), `mappings[0]: subject: vocab: name "com.example:Thing": unknown namespace`},
		{"a term that does not exist", m(func(ms *MappingSettings) { ms.Object = "Componnet" }), `broader relates two kinds, and "com.acme:Service" or "Componnet" is not one`},
		{"broader between predicates", m(func(ms *MappingSettings) { ms.Subject, ms.Object = "cluster_ip", "name" }), "broader relates two kinds"},
		{"exact_match from a kind to a predicate", m(func(ms *MappingSettings) { ms.Predicate, ms.Object = "exact_match", "name" }), "exact_match relates two kinds or two predicates"},
		{"a term mapped to itself", m(func(ms *MappingSettings) { ms.Object = "com.acme:Service" }), `subject and object are both "com.acme:Service"`},
		{"an id used by a mapping and a rule", func(s *Settings) {
			s.Mappings = []MappingSettings{svcBroader(1, "Component")}
			rs := teamRule(1, "{{ .team }}")
			rs.ID = "svc-is-component"
			s.Rules = []RuleSettings{rs}
		}, `rules[0]: the id "svc-is-component" is used twice`},
		{"a rule from a predicate", r(func(rs *RuleSettings) { rs.Kind = "name" }), `rules[0]: kind "name" is not a kind`},
		{"a rule making an attribute", r(func(rs *RuleSettings) { rs.Relation = "name" }), `relation "name" is not a relation`},
		{"a rule to a predicate", r(func(rs *RuleSettings) { rs.TargetKind = "owned_by" }), `target_kind "owned_by" is not a kind`},
		{"a rule outside the relation's range", r(func(rs *RuleSettings) { rs.TargetKind = "Repository" }), "relation owned_by does not go from Repository to Repository"},
		{"a rule with no key", r(func(rs *RuleSettings) { rs.Key = "" }), "key is required"},
		{"a rule with no justification", r(func(rs *RuleSettings) { rs.Justification = "" }), "rules[0]: justification is required"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := kindsSettings()
			tt.edit(s)
			reg, err := registryOf(s, k8sService)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := mappingsOf(s, reg); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

// Boot asserts the settings' mappings and rules when it first finds them,
// finds them again without a new row, and supersedes a version with the next.
func TestAssembleLoadsSettingsMappingsAndSupersedesANewVersion(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "bearing.duckdb")
	epoch := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) // noon, so the day is the same in any session time zone
	boot := func(day int, mapping MappingSettings, rule RuleSettings) error {
		w := newWorld(t, func(s *Settings) {
			s.Store.URL = "duckdb://" + file
			s.Mappings, s.Rules = []MappingSettings{mapping}, []RuleSettings{rule}
		})
		// No extends: it would be a second broader beside the mapping's.
		w.useOperator(t, strings.Replace(k8sService, "    extends: Component\n", "", 1))
		writeDecl(t, w, svcDecl(true))
		r, err := Assemble(t.Context(), w.settings, w.boot(testkit.NewClock(epoch.AddDate(0, 0, day))))
		if err == nil {
			r.Close()
		}
		return err
	}
	for _, b := range []struct {
		day     int
		mapping MappingSettings
		rule    RuleSettings
	}{
		{1, svcBroader(1, "Component"), teamRule(1, "{{ .team }}")},
		{2, svcBroader(1, "Component"), teamRule(1, "{{ .team }}")},
		{3, svcBroader(2, "Repository"), teamRule(1, "{{ .team }}")},
	} {
		if err := boot(b.day, b.mapping, b.rule); err != nil {
			t.Fatalf("boot on day %d: %v", b.day, err)
		}
	}
	db, err := sql.Open("duckdb", file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), `SELECT id || '@' || version || ' ' || object || ' ' || status || ' ' || author || ' from ' ||
		strftime(valid_from, '%d') || ' to ' || coalesce(strftime(valid_to, '%d'), '-') FROM mapping ORDER BY id, version`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := []string{
		"svc-is-component@1 Component asserted settings from 02 to 04",
		"svc-is-component@2 Repository asserted settings from 04 to -",
		"team-topic@1 owned_by asserted settings from 02 to -",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mapping rows:\n got %q\nwant %q", got, want)
	}
	// Editing a version in place stops the start, naming the mapping.
	err = boot(4, svcBroader(2, "Component"), teamRule(1, "{{ .team }}"))
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "svc-is-component@2") {
		t.Errorf("got %v, want a refusal naming svc-is-component@2", err)
	}
}

// A rule's template parses at boot, before the rule is stored, and a stored
// operator rule edited without a new version stops the start; each error
// names the rule.
func TestAssembleStopsOnABadTemplateOrAnEditedRuleNamingTheRule(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "bearing.duckdb")
	boot := func(rule RuleSettings) error {
		w := newWorld(t, func(s *Settings) {
			s.Store.URL = "duckdb://" + file
			s.Rules = []RuleSettings{rule}
		})
		w.useOperator(t, k8sService)
		writeDecl(t, w, svcDecl(true))
		r, err := Assemble(t.Context(), w.settings, w.boot(testkit.NewClock(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))))
		if err == nil {
			r.Close()
		}
		return err
	}
	if err := boot(teamRule(1, `{{ now }}`)); err == nil || !strings.Contains(err.Error(), "team-topic@1") || !strings.Contains(err.Error(), `"now" not defined`) {
		t.Fatalf("got %v, want a refusal naming team-topic@1 and now", err)
	}
	if err := boot(teamRule(1, `github:team/acme/{{ first .topics }}`)); err != nil {
		t.Fatalf("a good template: %v", err)
	}
	err := boot(teamRule(1, `github:team/acme/{{ last .topics }}`))
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "team-topic@1") {
		t.Errorf("got %v, want store.ErrVocabularyChanged naming team-topic@1", err)
	}
}

// regNamespaces are the namespaces of reg's terms, as the modules behind reg
// would name them.
func regNamespaces(reg *model.Registry) []string {
	var out []string
	for _, k := range reg.Kinds() {
		if ns, _, ok := strings.Cut(string(k), ":"); ok {
			out = append(out, ns)
		}
	}
	for _, p := range reg.Predicates() {
		if ns, _, ok := strings.Cut(p.Name, ":"); ok {
			out = append(out, ns)
		}
	}
	return out
}

// mappingsOf is s.mappings with the names of reg's namespaces loaded.
func mappingsOf(s *Settings, reg *model.Registry) ([]vocab.Mapping, error) {
	names, err := s.names(regNamespaces(reg)...)
	if err != nil {
		return nil, err
	}
	ms, _, err := s.mappings(reg, names, nil)
	return ms, err
}
