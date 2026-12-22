package store_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	_ "bearing.example/internal/duckstore" // registers mem and duckdb
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

// bareStore is a backend without a vocabulary.
type bareStore struct{}

func (bareStore) Graph() graph.Graph         { return nil }
func (bareStore) Events() store.EventLog     { return nil }
func (bareStore) Ping(context.Context) error { return nil }
func (bareStore) Close() error               { return nil }

func init() {
	store.Register("novocab", func(context.Context, *url.URL) (store.Store, error) { return bareStore{}, nil })
}

func syncer(t *testing.T, s store.Store) func(context.Context, *model.Registry, time.Time, vocab.Pins, ...vocab.Module) (*model.Registry, error) {
	t.Helper()
	v, ok := s.(interface {
		SyncVocabulary(context.Context, *model.Registry, time.Time, vocab.Pins, ...vocab.Module) (*model.Registry, error)
	})
	if !ok {
		t.Fatal("the opened store does not expose SyncVocabulary")
	}
	return v.SyncVocabulary
}

func TestSyncVocabularyThroughTheWrapperReturnsRegUnchangedWithoutABackendMethod(t *testing.T) {
	t.Parallel()
	s, err := store.Open(t.Context(), store.Config{URL: "novocab://"})
	if err != nil {
		t.Fatal(err)
	}
	reg := model.Core()
	got, err := syncer(t, s)(t.Context(), reg, time.Unix(1, 0), nil)
	if err != nil || got != reg {
		t.Fatalf("got %p, %v, want the same registry %p", got, err, reg)
	}
}

func TestSyncVocabularyThroughTheWrapperKeepsErrVocabularyChanged(t *testing.T) {
	t.Parallel()
	s, err := store.Open(t.Context(), store.Config{URL: "mem://"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	attr := model.Predicate{
		Name: "pager_rota", Type: modelv1alpha1.ValueType_VALUE_TYPE_STRING,
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_ONE, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_ONE,
	}
	first, err := model.Core().Extend(nil, []model.Predicate{attr})
	if err != nil {
		t.Fatal(err)
	}
	attr.Cardinality, attr.Conflict = modelv1alpha1.Cardinality_CARDINALITY_MANY, modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET
	second, err := model.Core().Extend(nil, []model.Predicate{attr})
	if err != nil {
		t.Fatal(err)
	}
	sync := syncer(t, s)
	if _, err := sync(t.Context(), first, time.Unix(1, 0), nil, vocab.Module{Namespace: "com.acme", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := sync(t.Context(), second, time.Unix(2, 0), nil, vocab.Module{Namespace: "com.acme", Version: "1"}); !errors.Is(err, store.ErrVocabularyChanged) {
		t.Fatalf("got %v, want ErrVocabularyChanged", err)
	}
}

func TestPutMappingsThroughTheWrapperRefusesMappingsABackendCannotKeep(t *testing.T) {
	t.Parallel()
	s, err := store.Open(t.Context(), store.Config{URL: "novocab://"})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := s.(interface {
		PutMappings(context.Context, []vocab.Mapping, time.Time, ...string) error
	})
	if !ok {
		t.Fatal("the opened store does not expose PutMappings")
	}
	if err := p.PutMappings(t.Context(), nil, time.Unix(1, 0)); err != nil {
		t.Errorf("no mappings: got %v, want nil", err)
	}
	if err := p.PutMappings(t.Context(), []vocab.Mapping{{ID: "m", Version: 1}}, time.Unix(1, 0)); err == nil || !strings.Contains(err.Error(), "keeps no mappings") {
		t.Errorf("got %v, want a refusal", err)
	}
}

// The wrapper passes adapter modules and suggestions to a backend that keeps
// a vocabulary, and refuses them for one that does not, rather than drop them.
func TestModulesAndSuggestionsThroughTheWrapper(t *testing.T) {
	t.Parallel()
	type modular interface {
		CheckModules(context.Context, vocab.Pins, []vocab.Module) []error
		PutSuggestions(context.Context, string, []vocab.Mapping, time.Time) error
	}
	m := []vocab.Module{{Namespace: "com.example", Version: "1", Adapter: "ex"}}
	sg := []vocab.Mapping{{ID: "x", Version: 1, Subject: "Team", Predicate: vocab.CloseMatch, Object: "Person", Justification: "j"}}
	for _, tt := range []struct {
		url string
		ok  bool
	}{{"mem://", true}, {"novocab://", false}} {
		s, err := store.Open(t.Context(), store.Config{URL: tt.url})
		if err != nil {
			t.Fatal(err)
		}
		w, ok := s.(modular)
		if !ok {
			t.Fatalf("%s: the opened store does not expose CheckModules and PutSuggestions", tt.url)
		}
		errs, err := w.CheckModules(t.Context(), nil, m), w.PutSuggestions(t.Context(), "ex", sg, time.Unix(1, 0))
		if (errs[0] == nil) != tt.ok || (err == nil) != tt.ok {
			t.Errorf("%s: got %v and %v, want taken %v", tt.url, errs, err, tt.ok)
		}
		if !tt.ok && w.PutSuggestions(t.Context(), "ex", nil, time.Unix(1, 0)) != nil {
			t.Errorf("%s: got no suggestions refused, want nothing to do", tt.url)
		}
		_ = s.Close()
	}
}
