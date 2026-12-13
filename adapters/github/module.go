package github

import (
	"time"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"

	"google.golang.org/protobuf/types/known/structpb"
)

// Namespace is the namespace of the terms the adapter emits (ADR 13): it
// never emits a core term.
const Namespace = "com.github"

// ModuleVersion is the version of the module the adapter publishes. Raise
// it when a term is added; a term's shape never changes.
const ModuleVersion = "1.0.0"

func term(name string) string { return Namespace + ":" + name }

// The adapter's kinds and relations.
var (
	kindRepository     = term("Repository")
	kindTeam           = term("Team")
	kindUser           = term("User")
	relApprovesChanges = term("approves_changes")
	relMemberOf        = term("member_of")
)

const (
	tString = modelv1alpha1.ValueType_VALUE_TYPE_STRING
	one     = modelv1alpha1.Cardinality_CARDINALITY_ONE
	many    = modelv1alpha1.Cardinality_CARDINALITY_MANY
	noneC   = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE
	oneC    = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_ONE
)

// module and suggestions are what Describe publishes: each term with the
// shape of the core term it suggests it means.
var module, suggestions = adapter.Module(Namespace, ModuleVersion,
	adapter.Kind("Repository", "Repository"),
	adapter.Kind("Team", "Team"),
	adapter.Kind("User", "Person"),
	adapter.Attribute("name", tString, one, noneC, []string{kindRepository, kindTeam, kindUser}, "name"),
	adapter.Attribute("full_name", tString, one, noneC, []string{kindRepository}, "full_name"),
	adapter.Attribute("url", tString, one, noneC, []string{kindRepository}, "url"),
	adapter.Attribute("default_branch", tString, one, oneC, []string{kindRepository}, "default_branch"),
	adapter.Attribute("language", tString, one, noneC, []string{kindRepository}, "language"),
	adapter.Attribute("topics", tString, many, noneC, []string{kindRepository}, "topics"),
	adapter.Attribute("archived", modelv1alpha1.ValueType_VALUE_TYPE_BOOL, one, oneC, []string{kindRepository}, "archived"),
	adapter.Attribute("description", tString, one, noneC, []string{kindRepository, kindTeam}, "description"),
	adapter.Attribute("codeowners_rules", modelv1alpha1.ValueType_VALUE_TYPE_FLOAT, one, noneC, []string{kindRepository}, ""),
	adapter.Attribute("runtime", modelv1alpha1.ValueType_VALUE_TYPE_JSON, many, noneC, []string{kindRepository}, "runtime"),
	adapter.Attribute("slug", tString, one, noneC, []string{kindTeam}, "slug"),
	adapter.Attribute("login", tString, one, noneC, []string{kindUser}, "login"),
	adapter.Attribute("verified_email", tString, many, noneC, []string{kindUser}, "verified_email"),
	adapter.Relation("approves_changes", many, noneC, []string{kindRepository}, []string{kindTeam, kindUser}, "approves_changes"),
	adapter.Relation("member_of", many, noneC, []string{kindUser, kindTeam}, []string{kindTeam}, "member_of"),
)

// Module is the vocabulary module the adapter publishes in Describe.
func Module() *adapterv1alpha1.VocabularyModule { return module }

// observe is an observation of the adapter's at at, naming its module's
// version, with each attribute under its term's full name.
func observe(at time.Time, d *modelv1alpha1.ObservationData) *eventv1alpha1.Observation {
	if e := d.GetEntity(); len(e.GetAttributes()) > 0 {
		attrs := make(map[string]*structpb.Value, len(e.Attributes))
		for k, v := range e.Attributes {
			attrs[term(k)] = v
		}
		e.Attributes = attrs
	}
	o := model.NewObservation(Source, at, d)
	o.ModuleVersion = ModuleVersion
	return o
}
