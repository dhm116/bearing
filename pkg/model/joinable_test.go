package model

import (
	"slices"
	"testing"
)

// joinRegistry has two adapters' kinds under core terms, and workloads under
// an operator kind with no identity.
func joinRegistry(t *testing.T) *Registry {
	t.Helper()
	reg, err := Core().Extend([]KindDef{
		{Name: "com.example:User"},
		{Name: "org.example:Account"},
		{Name: "org.example:Group"},
		{Name: "com.acme:Workload", Parent: KindComponent},
		{Name: "io.k8s:Deployment"},
		{Name: "io.k8s:StatefulSet"},
		{Name: "io.k8s:Service", Parent: KindComponent},
		{Name: "com.acme:Api", Parent: "io.k8s:Service"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return reg.WithMappings(map[Kind]Kind{
		"com.example:User": KindPerson, "org.example:Account": KindPerson, "org.example:Group": KindTeam,
		"io.k8s:Deployment": "com.acme:Workload", "io.k8s:StatefulSet": "com.acme:Workload",
	}, nil)
}

func TestJoinableNeedsAnAncestorOrASharedOneWithIdentity(t *testing.T) {
	t.Parallel()
	reg := joinRegistry(t)
	unmapped := reg.WithMappings(map[Kind]Kind{"com.example:User": "", "org.example:Account": ""}, nil)
	for _, tt := range []struct {
		name string
		reg  *Registry
		a, b []Kind
		want bool
	}{
		{"a kind and itself", reg, []Kind{"io.k8s:Deployment"}, []Kind{"io.k8s:Deployment"}, true},
		{"a kind and its ancestor's ancestor", reg, []Kind{"io.k8s:Deployment"}, []Kind{KindComponent}, true},
		{"siblings under a kind with identity", reg, []Kind{"com.example:User"}, []Kind{"org.example:Account"}, true},
		{"siblings with no broader in force", unmapped, []Kind{"com.example:User"}, []Kind{"org.example:Account"}, false},
		{"siblings under a kind without identity, below one with it", reg, []Kind{"io.k8s:Deployment"}, []Kind{"io.k8s:StatefulSet"}, false},
		{"cousins whose lowest shared ancestor has identity", reg, []Kind{"io.k8s:Deployment"}, []Kind{"com.acme:Api"}, true},
		{"kinds that share no ancestor", reg, []Kind{"com.example:User"}, []Kind{"org.example:Group"}, false},
		{"a third kind does not bridge two kept apart", reg, []Kind{KindComponent, "io.k8s:Deployment"}, []Kind{"io.k8s:StatefulSet"}, false},
		{"a kindless record joins any", reg, []Kind{""}, []Kind{KindTeam}, true},
		{"a kindless cluster joins any", reg, nil, []Kind{KindTeam}, true},
	} {
		if got := tt.reg.Joinable(tt.a, tt.b); got != tt.want {
			t.Errorf("%s: Joinable(%v, %v) got %v, want %v", tt.name, tt.a, tt.b, got, tt.want)
		}
		if got := tt.reg.Joinable(tt.b, tt.a); got != tt.want {
			t.Errorf("%s: Joinable(%v, %v) got %v, want %v", tt.name, tt.b, tt.a, got, tt.want)
		}
	}
}

func TestClusterKindIsTheSameInAnyOrder(t *testing.T) {
	t.Parallel()
	reg := joinRegistry(t)
	for _, tt := range []struct {
		kinds []Kind
		want  Kind
	}{
		{nil, ""},
		{[]Kind{"", KindTeam, ""}, KindTeam},
		{[]Kind{KindComponent, "com.acme:Api", "io.k8s:Service"}, "com.acme:Api"},
		{[]Kind{"com.example:User", "org.example:Account"}, KindPerson},
		{[]Kind{"com.example:User", "org.example:Account", KindPerson}, KindPerson},
		{[]Kind{"io.k8s:Service", "io.k8s:Deployment", "com.acme:Api"}, KindComponent},
		{[]Kind{KindTeam, KindPerson}, ""},
	} {
		permute(slices.Clone(tt.kinds), 0, func(ks []Kind) {
			if got := reg.ClusterKind(ks); got != tt.want {
				t.Errorf("ClusterKind(%v) got %q, want %q", ks, got, tt.want)
			}
		})
	}
}

// permute calls f with every order of ks.
func permute(ks []Kind, i int, f func([]Kind)) {
	if i >= len(ks)-1 {
		f(ks)
		return
	}
	for j := i; j < len(ks); j++ {
		ks[i], ks[j] = ks[j], ks[i]
		permute(ks, i+1, f)
		ks[i], ks[j] = ks[j], ks[i]
	}
}

func TestEveryCoreKindCarriesIdentityAndAModulesKindsDoNot(t *testing.T) {
	t.Parallel()
	for _, k := range Core().Kinds() {
		if !Core().Identity(k) {
			t.Errorf("%s: got no identity, want it on every core kind", k)
		}
	}
	if joinRegistry(t).Identity("com.example:User") {
		t.Error("com.example:User: got identity, want none unless its definition sets it")
	}
}
