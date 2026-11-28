package openapi

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"bearing.example/internal/fakes"
	"bearing.example/internal/testkit"
)

type k8sRig struct {
	a   *Adapter
	srv *fakes.Kubernetes
	cfg Config
}

func newK8s(t *testing.T) *k8sRig {
	t.Helper()
	cluster := fakes.NewCluster(testkit.NewClock(fakes.ClusterCreatedAt))
	srv := fakes.NewKubernetes(t, cluster, fakes.KubernetesOptions{Token: testToken})
	a := openDir(t, fixtureDir(t, "k8s"), func(a *Adapter) { a.HTTP = srv.Client() })
	return &k8sRig{a: a, srv: srv, cfg: Config{BaseURL: srv.URL, TokenEnv: "TEST_TOKEN", Params: map[string]string{"cluster": fakes.ClusterID}}}
}

func TestSyncReadsNamespacesThenTheirWorkloadsFromTheAcmeCluster(t *testing.T) {
	t.Parallel()
	r := newK8s(t)
	obs, res := syncAll(t, r.a, r.cfg)
	byKind := map[string]int{}
	var billingCore map[string]any
	for _, o := range obs {
		e := o.GetData().GetEntity()
		byKind[e.GetKind()]++
		if strings.HasSuffix(e.GetKey(), "/billing/billing-core") {
			billingCore = attrs(o)
		}
	}
	if byKind["io.test.k8s:Namespace"] < 3 || byKind["io.test.k8s:Workload"] < 6 || len(byKind) != 2 {
		t.Errorf("observations by kind = %v, want namespaces and workloads only", byKind)
	}
	want := map[string]any{
		"io.test.k8s:name": "billing-core", "io.test.k8s:namespace": "billing", "io.test.k8s:team": "billing",
		"io.test.k8s:replicas": float64(2), "io.test.k8s:image": []any{"ghcr.io/acme/billing-core:2.3.0"},
		"io.test.k8s:created": "2026-09-01T00:00:00.000000Z",
	}
	for k, v := range want {
		if got := billingCore[k]; !equalJSON(got, v) {
			t.Errorf("billing-core %s = %v, want %v", k, got, v)
		}
	}
	if !res.Done || len(res.CompleteSync.GetKinds()) != 2 {
		t.Errorf("last page = done %v, complete kinds %v; want both kinds complete", res.Done, res.CompleteSync.GetKinds())
	}
	for _, rq := range r.srv.Requests() {
		if rq.Method != http.MethodGet {
			t.Errorf("the adapter sent %s %s; it only reads", rq.Method, rq.Path)
		}
	}
}

// listBodies GETs every list the fixture mapping reads, raw, as the adapter's
// own client would.
func (r *k8sRig) listBodies(t *testing.T) string {
	t.Helper()
	paths := []string{"/api/v1/namespaces"}
	for _, ns := range fakes.NewCluster(testkit.NewClock(fakes.ClusterCreatedAt)).Namespaces() {
		for _, res := range []string{"deployments", "statefulsets", "daemonsets"} {
			paths = append(paths, "/apis/apps/v1/namespaces/"+ns.Name+"/"+res)
		}
	}
	var all strings.Builder
	for _, p := range paths {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.srv.URL+p, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := r.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
	}
	return all.String()
}

func TestTheFixtureHoldsEveryAcmeCanaryAndNoneLeavesTheProcess(t *testing.T) {
	t.Parallel()
	r := newK8s(t)
	// The test below proves nothing unless the canaries are in what the API
	// returns: check each one is there.
	raw := r.listBodies(t)
	for i, c := range fakes.Canaries() {
		if len(testkit.FindLeaks(raw, c)) == 0 {
			t.Errorf("canary %d (%q) is not in the fake's responses, so a leak test of it could not fail", i, c)
		}
	}
	obs, res := syncAll(t, r.a, r.cfg)
	var out strings.Builder
	for _, o := range obs {
		b, err := protojson.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(b)
	}
	out.WriteString(res.NextCursor)
	out.WriteString(logs.all())
	testkit.AssertNoLeaks(t, out.String(), fakes.Canaries()...)
	testkit.AssertNoLeaks(t, out.String(), testToken)
}

func TestWithTeamListedTheCostCenterLabelsValueNeverLeavesTheProcess(t *testing.T) {
	t.Parallel()
	r := newK8s(t)
	obs, _ := syncAll(t, r.a, r.cfg)
	var seen bool
	for _, o := range obs {
		a := attrs(o)
		if !strings.HasSuffix(o.GetData().GetEntity().GetKey(), "/billing/billing-core") {
			continue
		}
		seen = true
		if a["io.test.k8s:team"] != "billing" {
			t.Errorf("billing-core team = %v, want the listed label's value", a["io.test.k8s:team"])
		}
		b, _ := protojson.Marshal(o)
		testkit.AssertNoLeaks(t, b, fakes.CanaryLabel)
		if strings.Contains(string(b), "cost-center") {
			t.Errorf("the key of the unlisted label cost-center left the process: %s", b)
		}
	}
	if !seen {
		t.Fatal("billing-core was not observed")
	}
}

func TestDroppedFieldsAreCountedByKindAndLabelledOnlyBySpecPathsOrOther(t *testing.T) {
	// Not parallel: it reads process-wide metrics, as the change in them.
	const kind = "io.test.k8s:Workload"
	cluster := fakes.NewCluster(testkit.NewClock(fakes.ClusterCreatedAt))
	if err := cluster.SetLabel(fakes.Ref{Kind: fakes.KindStatefulSet, Namespace: "billing", Name: "billing-core"}, "canary-key-zz91-label", "v"); err != nil {
		t.Fatal(err)
	}
	srv := fakes.NewKubernetes(t, cluster, fakes.KubernetesOptions{Token: testToken})
	a := openDir(t, fixtureDir(t, "k8s"), func(a *Adapter) { a.HTTP = srv.Client() })
	cfg := Config{BaseURL: srv.URL, TokenEnv: "TEST_TOKEN", Params: map[string]string{"cluster": fakes.ClusterID}}
	readBefore := counter(t, "bearing.openapi.items.read", attrKind.String(kind))
	sentBefore := counter(t, "bearing.openapi.observations.sent", attrKind.String(kind))
	obs, _ := syncAll(t, a, cfg)

	var workloads int64
	for _, o := range obs {
		if o.GetData().GetEntity().GetKind() == kind {
			workloads++
		}
	}
	if got := counter(t, "bearing.openapi.observations.sent", attrKind.String(kind)) - sentBefore; got != workloads || workloads == 0 {
		t.Errorf("observations sent for %s = %d, want %d (the observations returned)", kind, got, workloads)
	}
	// Every item the fake lists has a key, so each is sent.
	if got := counter(t, "bearing.openapi.items.read", attrKind.String(kind)) - readBefore; got != workloads {
		t.Errorf("items read for %s = %d, want exactly %d", kind, got, workloads)
	}

	// The labels are the spec's paths, map keys as *, or other: nothing more.
	allowed := a.spec.pathsFor(a.m.byName["Workload"].routes[0])
	allowed["other"] = true
	got := labelsOf(t, kind)
	for label := range got {
		if !allowed[label] {
			t.Errorf("dropped-field label %q is neither a path of the pinned spec nor other", label)
		}
		for _, leak := range []string{"cost-center", "canary", "zz91", "billing-core"} {
			if strings.Contains(label, leak) {
				t.Errorf("label %q carries text from a response (%q)", label, leak)
			}
		}
	}
	for _, want := range []string{"metadata.labels.*", "metadata.annotations.*", "spec.template.spec.containers.args", "other"} {
		if got[want] == 0 {
			t.Errorf("dropped-field labels = %v, want %q among them", got, want)
		}
	}
	// A listed leaf is not dropped, and neither is a key part.
	for _, listed := range []string{"metadata.name", "spec.replicas", "metadata.labels.team"} {
		if got[listed] != 0 {
			t.Errorf("%q is listed in the mapping but counted as dropped", listed)
		}
	}
}

func TestAWholeMapIsSentOnlyWithAReasonAndOtherwiseDropped(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, reason string
		want         bool
	}{
		{"no reason", "", false},
		{"a TODO reason", "reason: TODO", false},
		{"a reason", "reason: Labels are the team's own tags; reviewed.", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cluster := fakes.NewCluster(testkit.NewClock(fakes.ClusterCreatedAt))
			srv := fakes.NewKubernetes(t, cluster, fakes.KubernetesOptions{Token: testToken})
			m, err := os.ReadFile("testdata/k8s/adapter_mapping.yaml")
			if err != nil {
				t.Fatal(err)
			}
			s, err := os.ReadFile("testdata/k8s/spec.json")
			if err != nil {
				t.Fatal(err)
			}
			ym := strings.Replace(string(m), "        - path: metadata.labels.team\n          name: team\n",
				"        - path: metadata.labels\n          name: labels\n          type: json\n          "+c.reason+"\n", 1)
			a := openDir(t, adapterDir(t, ym, string(s)), func(a *Adapter) { a.HTTP = srv.Client() })
			obs, _ := syncAll(t, a, Config{BaseURL: srv.URL, TokenEnv: "TEST_TOKEN", Params: map[string]string{"cluster": fakes.ClusterID}})
			var out strings.Builder
			for _, o := range obs {
				b, _ := protojson.Marshal(o)
				out.Write(b)
			}
			if got := strings.Contains(out.String(), fakes.CanaryLabel); got != c.want {
				t.Errorf("canary label sent = %v, want %v", got, c.want)
			}
		})
	}
}

func TestAListOfObjectsIsSentOnlyWithAReason(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, reason string
		want         bool
	}{
		{"no reason", "", false},
		{"a reason", "reason: Containers are reviewed whole for this API.", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := fakes.NewKubernetes(t, fakes.NewCluster(testkit.NewClock(fakes.ClusterCreatedAt)), fakes.KubernetesOptions{Token: testToken})
			m, err := os.ReadFile("testdata/k8s/adapter_mapping.yaml")
			if err != nil {
				t.Fatal(err)
			}
			s, err := os.ReadFile("testdata/k8s/spec.json")
			if err != nil {
				t.Fatal(err)
			}
			ym := strings.Replace(string(m), "        - path: metadata.labels.team\n          name: team\n",
				"        - path: spec.template.spec.containers\n          name: containers\n          type: json\n          "+c.reason+"\n", 1)
			a := openDir(t, adapterDir(t, ym, string(s)), func(a *Adapter) { a.HTTP = srv.Client() })
			obs, _ := syncAll(t, a, Config{BaseURL: srv.URL, TokenEnv: "TEST_TOKEN", Params: map[string]string{"cluster": fakes.ClusterID}})
			var out strings.Builder
			for _, o := range obs {
				b, _ := protojson.Marshal(o)
				out.Write(b)
			}
			if c.want {
				if !strings.Contains(out.String(), fakes.CanaryEnvPassword) {
					t.Error("with a reason the containers were not sent")
				}
				return
			}
			// Env values, arguments and the secret names are all in containers.
			testkit.AssertNoLeaks(t, out.String(), fakes.Canaries()...)
			if !strings.Contains(out.String(), "billing-core") {
				t.Error("the observations are missing: the test would pass on nothing")
			}
		})
	}
}
