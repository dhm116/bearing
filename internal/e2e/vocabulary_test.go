package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/internal/fakes"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/query"
	"bearing.example/pkg/server"
	"bearing.example/pkg/server/boot"
	"bearing.example/pkg/vocab"
)

const k8sService = model.Kind("com.acme:Service")

// vocabRun is the Kubernetes source of Acme booted the way pkg/server/boot
// boots it, once per call to boot: the vocabulary (core, configured kinds and
// the adapter's declared attributes) is written to the store's term table,
// the registry it returns is what the store and the queries read with, and
// the kinds the source keeps come from the booted vocabulary, not the read
// one. The same store lives across boots.
type vocabRun struct {
	*cluster
	applier server.StoreApplier
	q       *query.Querier
	decl    *modelv1alpha1.AdapterDeclaration
	read    *model.Registry
	active  []model.Kind
}

// newVocabRun is a cluster whose adapter, as the e2e fixture has it, emits
// its workloads as com.acme:Service, a configured kind extending Component. The
// declaration lists com.acme:Service as optional beside the adapter's own kinds.
func newVocabRun(t *testing.T) *vocabRun {
	t.Helper()
	c := newCluster(t)
	b, err := os.ReadFile("../../testdata/declarations/kubernetes.json")
	if err != nil {
		t.Fatal(err)
	}
	decl := &modelv1alpha1.AdapterDeclaration{}
	if err := model.DecodeJSON(b, decl); err != nil {
		t.Fatal(err)
	}
	decl.Kinds = append(decl.Kinds, &modelv1alpha1.KindDeclaration{Kind: string(k8sService), Optional: true})
	return &vocabRun{cluster: c, decl: decl}
}

// k8sModule is the operator module the Acme org publishes for its workloads.
const k8sModule = `namespace: com.acme
version: 1.0.0
terms:
  - name: Service
    is: kind
    extends: Component
`

// operatorModule writes yaml to a file and loads it as boot does: pinned
// to a commit and checked against its sha256, git being out of reach.
func (v *vocabRun) operatorModule(yaml string) vocab.Module {
	v.t.Helper()
	file := filepath.Join(v.t.TempDir(), "k8s.yaml")
	if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
		v.t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(yaml))
	l := vocab.OperatorLoader{Git: func(context.Context, string, []string, ...string) ([]byte, error) {
		return nil, errors.New("no network in an e2e test")
	}}
	m, err := l.Load(v.t.Context(), vocab.OperatorPin{
		Repo: "https://github.com/acme/vocab", Path: "k8s.yaml", Commit: strings.Repeat("a", 40), SHA256: hex.EncodeToString(sum[:]), File: file,
	})
	if err != nil {
		v.t.Fatal(err)
	}
	return m
}

// boot syncs the vocabulary (with com.acme:Service configured or not) and builds
// the applier and the querier.
func (v *vocabRun) boot(configured bool) {
	v.t.Helper()
	module := ""
	if configured {
		module = k8sModule
	}
	v.bootModule(module)
}

// bootModule is boot with the operator module text yaml; empty for none.
func (v *vocabRun) bootModule(yaml string) {
	v.t.Helper()
	reg := model.Core()
	var modules []vocab.Module
	if yaml != "" {
		// The kind comes from an operator module, read and verified the way
		// boot reads it, and turned into a registry by the settings.
		mod := v.operatorModule(yaml)
		var err error
		if reg, err = (&boot.Settings{}).Registry(&mod); err != nil {
			v.t.Fatal(err)
		}
		modules = append(modules, mod)
	}
	// The adapter's declared attributes join the vocabulary, as extendDeclared does.
	var attrs []model.Predicate
	for _, p := range model.DeclaredAttributes(reg, v.decl) {
		p.Conflict = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE
		attrs = append(attrs, p)
	}
	reg, err := reg.Extend(nil, attrs)
	if err != nil {
		v.t.Fatal(err)
	}
	read, err := v.store.SyncVocabulary(v.t.Context(), reg, v.clock.Now(), nil, modules...)
	if err != nil {
		v.t.Fatal(err)
	}
	v.store.SetRegistry(read)
	v.read, v.active = read, nil
	for _, k := range v.decl.GetKinds() {
		if reg.Valid(model.Kind(k.GetKind())) {
			v.active = append(v.active, model.Kind(k.GetKind()))
		}
	}
	v.applier = server.StoreApplier{
		Store: v.store, Registry: read, Authority: map[string]func(model.Key) bool{"kubernetes-acme": authoritative(v.t, "kubernetes")},
		Active: map[string][]model.Kind{"kubernetes-acme": v.active},
	}
	for _, m := range modules {
		v.applier.Operator = m.Namespace // as boot sets it
	}
	v.q = &query.Querier{Graph: v.store, Now: v.clock.Now}
}

// fullSync reads the whole cluster and applies it as one complete sync.
func (v *vocabRun) fullSync() {
	v.t.Helper()
	var all []*eventv1alpha1.Observation
	var done *modelv1alpha1.CompleteSync
	cur := ""
	for range 100 {
		res, err := v.a.Sync(v.t.Context(), adapter.SyncParams{Config: v.cfg, Cursor: cur})
		if err != nil {
			v.t.Fatal(err)
		}
		all = append(all, res.Observations...)
		if res.Done {
			done = res.CompleteSync
			break
		}
		cur = res.NextCursor
	}
	if done == nil {
		v.t.Fatal("sync did not finish")
	}
	for _, o := range all {
		// The fixture's adapter emits its workloads as com.acme:Service.
		if e := o.GetData().GetEntity(); e.GetKind() == string(model.KindComponent) {
			e.Kind = string(k8sService)
		}
	}
	// As the host does: sync_started comes from the observations it keeps.
	var started time.Time
	for _, o := range adapter.DropInactive(v.t.Context(), v.read, "kubernetes-acme", all, v.active) {
		if t := o.GetTime().AsTime(); started.IsZero() || t.Before(started) {
			started = t
		}
	}
	var kinds []model.Kind
	for _, k := range done.GetKinds() {
		kinds = append(kinds, model.Kind(k))
	}
	if err := v.applier.Apply(v.t.Context(), "kubernetes-acme", all, server.Completion{Kinds: kinds, Started: started}); err != nil {
		v.t.Fatal(err)
	}
}

func (v *vocabRun) owners() *query.Ownership {
	v.t.Helper()
	o, err := v.q.Owners(v.t.Context(), workload("deployment", "payments", "payments-api"), v.clock.Now(), false)
	if err != nil {
		v.t.Fatal(err)
	}
	return o
}

// TestAcmeConfiguredKindAnswersQuestionOneAndSurvivesBeingDisabled walks a
// configured kind through ADR 10: used, disabled by a reboot without it (its
// observations dropped, its facts kept and shown as of the retirement) and
// enabled again (un-retired, restored by a full sync).
func TestAcmeConfiguredKindAnswersQuestionOneAndSurvivesBeingDisabled(t *testing.T) {
	t.Parallel()
	v := newVocabRun(t)
	team := func(o *query.Ownership) []string {
		var out []string
		for _, c := range o.Claims {
			out = append(out, c.Fact.Object.Key)
		}
		return out
	}

	v.boot(true)
	v.fullSync()
	o := v.owners()
	if o.Subjects[0].Kind != string(k8sService) {
		t.Fatalf("payments-api is a %s, want %s", o.Subjects[0].Kind, k8sService)
	}
	if want := []string{"kubernetes:team/payments"}; !slices.Equal(team(o), want) || o.Claims[0].Fact.AsOf != nil {
		t.Fatalf("question 1 through com.acme:Service: got owners %v (as_of %v), want %v with no as_of", team(o), o.Claims[0].Fact.AsOf, want)
	}

	// Reboot without the kind, some time later: the service observations are
	// dropped and a complete sync does not read them as deleted.
	v.clock.Set(v.clock.Now().Add(24 * time.Hour))
	retiredAt := v.clock.Now()
	v.boot(false)
	// Meanwhile the cluster clears billing-core's team label. Were its
	// observation kept, the next sync would close that owned_by fact.
	v.playUntil(fakes.TeamLabelClearedAt)
	before := v.facts(graph.FactFilter{Predicate: "owned_by"})
	seen := v.lastObserved("cluster")
	v.fullSync()
	if got := v.lastObserved("cluster"); !got.After(seen) {
		t.Fatalf("an Environment's cluster was last observed %v, want after %v: active kinds must still be ingested", got, seen)
	}
	if after := v.facts(graph.FactFilter{Predicate: "owned_by"}); len(after) != len(before) {
		t.Fatalf("owned_by facts now %d, want the %d from before: a disabled kind closed facts", len(after), len(before))
	}
	o = v.owners()
	if want := []string{"kubernetes:team/payments"}; !slices.Equal(team(o), want) {
		t.Fatalf("after disabling: got owners %v, want %v still answered", team(o), want)
	}
	if got := o.Claims[0].Fact.AsOf; got == nil || !got.Equal(retiredAt) {
		t.Fatalf("after disabling: got as_of %v, want the retirement %v", got, retiredAt)
	}

	// Enable it again: un-retired, and a full sync restores it.
	v.clock.Set(v.clock.Now().Add(24 * time.Hour))
	v.boot(true)
	v.fullSync()
	if got := len(v.facts(graph.FactFilter{Predicate: "owned_by"})); got != len(before)-1 {
		t.Fatalf("after enabling: %d owned_by facts, want %d: the full sync should close the cleared label", got, len(before)-1)
	}
	o = v.owners()
	if o.Claims[0].Fact.AsOf != nil || o.Subjects[0].Kind != string(k8sService) {
		t.Fatalf("after enabling: got kind %s, as_of %v, want %s and none", o.Subjects[0].Kind, o.Claims[0].Fact.AsOf, k8sService)
	}
}

func (v *vocabRun) facts(f graph.FactFilter) []graph.Fact {
	v.t.Helper()
	f.At = v.clock.Now()
	fs, err := v.store.Facts(v.t.Context(), f)
	if err != nil {
		v.t.Fatal(err)
	}
	return fs
}

// lastObserved is the latest observation behind any current fact of predicate.
func (v *vocabRun) lastObserved(predicate string) time.Time {
	v.t.Helper()
	var last time.Time
	for _, f := range v.facts(graph.FactFilter{Predicate: predicate}) {
		for _, s := range f.Sources {
			if s.ObservedAt.After(last) {
				last = s.ObservedAt
			}
		}
	}
	return last
}

// TestAcmeBroaderAfterTheFirstBootAnswersAtOnceAndQ3ListsIt boots Acme's
// Kubernetes Services as a configured kind extending Component, then reboots
// with the extends dropped: the dated broader row it became ends, and the
// Services are no longer Components. A person then accepts the adapter's
// suggestion that a Service is narrower than a Component (ADR 13): the same
// store, with no reboot and no sync, answers with them as Components again,
// and Q3 lists both decisions with author and justification, never the
// proposal.
func TestAcmeBroaderAfterTheFirstBootAnswersAtOnceAndQ3ListsIt(t *testing.T) {
	t.Parallel()
	v := newVocabRun(t)
	since := v.clock.Now()
	v.boot(true)
	v.fullSync()
	components := func() int {
		t.Helper()
		ms, err := v.q.Find(t.Context(), "payments-api", string(model.KindComponent), 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(ms)
	}
	if n := components(); n == 0 {
		t.Fatal("got no Component named payments-api while the kind extends Component")
	}
	v.clock.Set(v.clock.Now().Add(time.Hour))
	v.bootModule(strings.Replace(k8sModule, "    extends: Component\n", "", 1)) // the operator module drops extends
	if n := components(); n != 0 {
		t.Fatalf("got %d Components named payments-api after the extends was dropped, want 0", n)
	}
	if err := v.store.PutMappings(t.Context(), []vocab.Mapping{{
		ID: "service-component", Version: 1, Subject: string(k8sService), Predicate: vocab.Broader, Object: string(model.KindComponent),
		Author: "kubernetes-acme", Justification: "a Service fronts a component", Proposed: true,
	}}, v.clock.Now()); err != nil {
		t.Fatal(err)
	}
	v.clock.Set(v.clock.Now().Add(time.Minute))
	if err := v.store.DecideMapping(t.Context(), graph.MappingDecision{
		ID: "core/identity/1", Kind: graph.MappingAccept, MappingID: "service-component", Version: 1, Actor: "local:501", Reason: "our Services are components",
	}); err != nil {
		t.Fatal(err)
	}
	if n := components(); n == 0 {
		t.Fatal("got no Component named payments-api after the broader was accepted, want the Service")
	}
	ch, err := v.q.Changes(t.Context(), "", since, v.clock.Now().Add(time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range ch.Mappings {
		got = append(got, m.Kind+" "+m.Mapping.ID+" by "+m.Actor+": "+m.Reason)
	}
	want := []string{
		"accept service-component by local:501: our Services are components",
		"end extends:com.acme:Service by settings: the kind's definition no longer extends Component",
		"assert extends:com.acme:Service by settings: the kind's definition extends Component",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got mapping changes\n%q, want\n%q", got, want)
	}
}
