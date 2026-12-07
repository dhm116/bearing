package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/query"
	"bearing.example/pkg/vocab"
)

// An owner a derives rule made names the rule's id@version in the CLI's
// sentence and, the same way, in the CLI's, REST's and MCP's JSON (ADR 13).
func TestTheOwnersAnswerNamesTheRuleVersionInTheCLIRESTAndMCP(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if err := w.store.PutMappings(t.Context(), []vocab.Mapping{{
		ID: "team-topic", Version: 2, Subject: "Repository", Predicate: vocab.Derives, Object: "owned_by",
		Rule:   &vocab.Rule{TargetKind: "Team", Key: `github:team/acme/{{ first .topics | trimPrefix "team-" }}`},
		Author: "settings", Justification: "the team- topic names the owner",
	}}, seedAt); err != nil {
		t.Fatal(err)
	}
	const ledger = "github:repo/acme/ledger"
	w.ingest(githubSource, seedAt.Add(5*time.Minute), entity("Repository", ledger, "ledger", func(d *modelv1alpha1.ObservationData) {
		d.Entity.Attributes["topics"] = structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewStringValue("team-payments")}})
	}))

	human, err := w.cli("owner", ledger)
	if err != nil {
		t.Fatal(err)
	}
	if want := "github-acme says ledger (Repository) owned_by Payments (Team), by rule team-topic@2."; !strings.Contains(human, want) {
		t.Errorf("the CLI says:\n%s\nwant a line containing %q", human, want)
	}
	fromCLI, err := w.cli("owner", ledger, "--members", "--json")
	if err != nil {
		t.Fatal(err)
	}
	fromREST, err := w.cliServer(w.serve(), "owner", ledger, "--members", "--json")
	if err != nil {
		t.Fatal(err)
	}
	mcp := result(t, w.mcpRun("", "", initAt("2025-06-18"), callReq(1, "owners", `{"ref":"`+ledger+`"}`))[1])["structuredContent"]
	var cli, rest any
	for _, j := range []struct {
		raw string
		v   *any
	}{{fromCLI, &cli}, {fromREST, &rest}} {
		if err := json.Unmarshal([]byte(j.raw), j.v); err != nil {
			t.Fatal(err)
		}
	}
	for name, got := range map[string]any{"CLI": cli, "REST": rest, "MCP": mcp} {
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var o query.Ownership
		if err := json.Unmarshal(b, &o); err != nil {
			t.Fatal(err)
		}
		if len(o.Claims) != 1 || len(o.Claims[0].Fact.Sources) != 1 || !reflect.DeepEqual(o.Claims[0].Fact.Sources[0].Rules, []string{"team-topic@2"}) {
			t.Errorf("%s: got claims %+v, want one whose source names team-topic@2", name, o.Claims)
		}
	}
	if !reflect.DeepEqual(cli, rest) || !reflect.DeepEqual(cli, mcp) {
		t.Errorf("the answers differ:\n--- cli\n%s\n--- rest\n%s\n--- mcp\n%v", fromCLI, fromREST, mcp)
	}
}
