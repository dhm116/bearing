package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/query"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

// mappingDecisions are the MappingDecided events on the world's log.
func (w *world) mappingDecisions() []*eventv1alpha1.MappingDecided {
	w.t.Helper()
	es, err := w.store.Read(context.Background(), "core/identity", 0, store.MaxReadEntries)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []*eventv1alpha1.MappingDecided
	for _, e := range es {
		m := &eventv1alpha1.MappingDecided{}
		if err := model.DecodeJSON(e.Data, m); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestVocabReviewsAndDecidesThroughTheServer(t *testing.T) {
	w := newWorld(t)
	if err := w.store.PutMappings(context.Background(), []vocab.Mapping{{
		ID: "team-slug", Version: 1, Subject: "slug", Predicate: vocab.CloseMatch, Object: "name",
		Author: "github-acme", Justification: "a slug is a short name", Proposed: true,
	}}, seedAt); err != nil {
		t.Fatal(err)
	}
	addr := w.serve()
	run := func(args ...string) string {
		t.Helper()
		out, err := w.cliWith(map[string]string{tokenEnv: apiToken}, append(append([]string{"vocab"}, args...), "--server", addr)...)
		if err != nil {
			t.Fatalf("vocab %v: %v", args, err)
		}
		return out
	}
	if out := run("review"); !strings.Contains(out, "team-slug@1 (proposed): slug close_match name") || !strings.Contains(out, "by github-acme, since 2026-10-01T00:00:00Z: a slug is a short name") {
		t.Errorf("review: got %q, want the proposal with its author and justification", out)
	}
	if out := run("accept", "team-slug", "--version", "1", "--reason", "checked"); !strings.Contains(out, "logged") {
		t.Errorf("accept: got %q, want the decision logged", out)
	}
	ds := w.mappingDecisions()
	if len(ds) != 1 || ds[0].GetMappingId() != "team-slug" || ds[0].GetDecision() != eventv1alpha1.MappingDecided_DECISION_ACCEPT || ds[0].GetReason() != "checked" || ds[0].GetVersion() != 1 {
		t.Errorf("got %v, want the accept with its reason", ds)
	}
	// The server checks before it logs: ending a proposal names the fix.
	_, err := w.cliWith(map[string]string{tokenEnv: apiToken}, "vocab", "end", "team-slug", "--server", addr)
	if err == nil || !strings.Contains(err.Error(), "reject it instead") {
		t.Errorf("end: got %v, want the store's refusal", err)
	}
	if out := run("review", "--json"); !strings.Contains(out, `"mappings"`) {
		t.Errorf("review --json: got %q", out)
	}
}

func TestVocabIsRefusedBeforeItIsSent(t *testing.T) {
	w := newWorld(t)
	addr := w.serve()
	for name, args := range map[string][]string{
		"no subcommand":       {"vocab"},
		"an unknown one":      {"vocab", "promote", "x"},
		"accept with none":    {"vocab", "accept", "--server", addr},
		"review with one":     {"vocab", "review", "x", "--server", addr},
		"a store":             {"vocab", "accept", "x", "--store", "mem://"},
		"no server":           {"vocab", "review"},
		"--all on accept":     {"vocab", "accept", "x", "--all", "--server", addr},
		"--reason on review":  {"vocab", "review", "--reason", "x", "--server", addr},
		"--version on review": {"vocab", "review", "--version", "1", "--server", addr},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := w.cliWith(nil, args...); !errors.Is(err, errUsage) {
				t.Fatalf("got %v, want a usage error", err)
			}
		})
	}
	if n := len(w.mappingDecisions()); n != 0 {
		t.Errorf("%d decisions were sent, want none", n)
	}
}

func TestChangesTextListsMappingDecisions(t *testing.T) {
	var b strings.Builder
	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	c := &query.Changes{Since: at, Until: at.Add(time.Hour), Mappings: []query.MappingChange{{
		Decision: "core/identity/1", Kind: "accept", At: at,
		Mapping: query.Mapping{ID: "ns-env", Version: 1, Subject: "io.k8s:Namespace", Predicate: "broader", Object: "Environment", Author: "k8s", Justification: "suggested"},
		Actor:   "local:501", Reason: "our namespaces are environments",
	}}}
	if err := renderChanges(&b, c, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mapping accepted", "ns-env@1: io.k8s:Namespace broader Environment", `decided by local:501: "our namespaces are environments"`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("got %q, want it to contain %q", b.String(), want)
		}
	}
}
