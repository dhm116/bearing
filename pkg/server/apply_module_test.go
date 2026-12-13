package server

import (
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/internal/duckstore"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

// An adapter that published a module may name only its own namespace, at the
// version it published; one that published none may not name an adapter's.
func TestApplyRefusesWhatIsOutsideTheSourcesModule(t *testing.T) {
	t.Parallel()
	const thing = "com.example:Thing"
	reg, err := model.Core().Extend([]model.KindDef{{Name: thing}, {Name: "com.other:Thing"}}, []model.Predicate{{
		Name: "com.example:size", Type: modelv1alpha1.ValueType_VALUE_TYPE_STRING,
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_ONE, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE,
	}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := duckstore.Open(t.Context(), duckstore.Config{Now: time.Now, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	a := StoreApplier{Store: d, Registry: reg, Modules: map[string]vocab.Module{testSource: {Namespace: "com.example", Version: "0.2.0"}}}
	obs := func(kind, version string, attrs map[string]*structpb.Value, rels ...*modelv1alpha1.Relation) []*eventv1alpha1.Observation {
		o := validObservation(t)
		o.ModuleVersion = version
		o.GetData().GetEntity().Kind, o.GetData().GetEntity().Attributes = kind, attrs
		o.GetData().Relations, o.GetData().Snapshots = rels, nil
		return []*eventv1alpha1.Observation{o}
	}
	owner := &modelv1alpha1.Relation{Type: "owned_by", End: &modelv1alpha1.Relation_To{To: "github:team/acme/payments"}}
	size := map[string]*structpb.Value{"com.example:size": structpb.NewStringValue("l")}
	for _, tt := range []struct {
		name   string
		source string
		page   []*eventv1alpha1.Observation
		ok     bool
	}{
		{"its own terms at its version", testSource, obs(thing, "0.2.0", size), true},
		{"another version", testSource, obs(thing, "0.1.0", size), false},
		{"no version", testSource, obs(thing, "", size), false},
		{"another namespace's kind", testSource, obs("com.other:Thing", "0.2.0", nil), false},
		{"a core kind", testSource, obs("Team", "0.2.0", nil), false},
		{"a core relation", testSource, obs(thing, "0.2.0", nil, owner), false},
		{"a module-less source naming an adapter's namespace", "other", obs(thing, "", nil), false},
		{"a module-less source naming core and other terms", "other", obs("com.other:Thing", "", nil), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := a.Apply(t.Context(), tt.source, tt.page, Completion{})
			switch {
			case tt.ok && err != nil:
				t.Errorf("got %v, want it applied", err)
			case !tt.ok && !errors.Is(err, ErrOutsideModule):
				t.Errorf("got %v, want ErrOutsideModule", err)
			}
		})
	}
}
