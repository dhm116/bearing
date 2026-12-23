package authentik

import (
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"
)

// Namespace is the namespace of the terms the adapter emits (ADR 13),
// authentik's own reverse domain: it never emits a core term.
const Namespace = "io.goauthentik"

// ModuleVersion is the version of the module the adapter publishes. Raise
// it when a term is added; a term's shape never changes.
const ModuleVersion = "1.0.0"

func term(name string) string { return Namespace + ":" + name }

// The adapter's kinds and relation: authentik's own words.
var (
	kindUser    = term("User")
	kindGroup   = term("Group")
	relMemberOf = term("member_of")
)

const (
	tString = modelv1alpha1.ValueType_VALUE_TYPE_STRING
	one     = modelv1alpha1.Cardinality_CARDINALITY_ONE
	many    = modelv1alpha1.Cardinality_CARDINALITY_MANY
	noneC   = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE
)

// module and suggestions are what Describe publishes: each term with the
// shape of the core term it suggests it means.
var module, suggestions = adapter.Module(Namespace, ModuleVersion,
	adapter.Kind("User", "Person"),
	adapter.Kind("Group", "Team"),
	adapter.Attribute("name", tString, one, noneC, []string{kindUser, kindGroup}, "name"),
	adapter.Attribute("email", tString, many, noneC, []string{kindUser}, "email"),
	adapter.Relation("member_of", many, noneC, []string{kindUser, kindGroup}, []string{kindGroup}, "member_of"),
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
