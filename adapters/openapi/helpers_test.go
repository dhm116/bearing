package openapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"bearing.example/adapters/openapi/spec"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"
)

// logs and metrics hold what the adapter's telemetry wrote in this process.
// Tests that look at them use a kind or a string of their own, so parallel
// tests do not see each other's.
var (
	logs    = &logCapture{}
	reader  = sdkmetric.NewManualReader()
	setOnce sync.Once
)

func TestMain(m *testing.M) {
	setOnce.Do(func() {
		otel.SetLoggerProvider(sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(logs))))
		otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	})
	os.Exit(m.Run())
}

type logCapture struct {
	mu   sync.Mutex
	text []string
}

func (c *logCapture) Export(_ context.Context, recs []sdklog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range recs {
		var b strings.Builder
		b.WriteString(recs[i].Body().String())
		recs[i].WalkAttributes(func(kv attribute.KeyValue) bool {
			fmt.Fprintf(&b, " %s=%s", kv.Key, kv.Value.String())
			return true
		})
		c.text = append(c.text, b.String())
	}
	return nil
}

func (c *logCapture) Shutdown(context.Context) error   { return nil }
func (c *logCapture) ForceFlush(context.Context) error { return nil }

func (c *logCapture) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.text, "\n")
}

// counter returns the value of a metric's data points whose attributes include
// every one in want.
func counter(t *testing.T, name string, want ...attribute.KeyValue) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != name || !ok {
				continue
			}
			for _, dp := range sum.DataPoints {
				match := true
				for _, w := range want {
					if v, ok := dp.Attributes.Value(w.Key); !ok || v != w.Value {
						match = false
					}
				}
				if match {
					total += dp.Value
				}
			}
		}
	}
	return total
}

// labelsOf returns the schema-path labels of a kind's dropped-field metric.
func labelsOf(t *testing.T, kind string) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != "bearing.openapi.fields.dropped" || !ok {
				continue
			}
			for _, dp := range sum.DataPoints {
				if k, _ := dp.Attributes.Value(attrKind); k.AsString() != kind {
					continue
				}
				f, _ := dp.Attributes.Value(attrField)
				out[f.AsString()] += dp.Value
			}
		}
	}
	return out
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// adapterDir writes an adapter directory with a lock that matches its spec.
func adapterDir(t *testing.T, mappingYAML, specJSON string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		spec.MappingFile: mappingYAML,
		spec.SpecFile:    specJSON,
		spec.LockFile:    "source: https://example.test/spec.json\nsha256: " + sha([]byte(specJSON)) + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fixtureDir returns a copy of testdata/<name> with a spec.lock for it.
func fixtureDir(t *testing.T, name string) string {
	t.Helper()
	m, err := os.ReadFile(filepath.Join("testdata", name, spec.MappingFile)) //nolint:gosec // a test fixture
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.ReadFile(filepath.Join("testdata", name, spec.SpecFile)) //nolint:gosec // a test fixture
	if err != nil {
		t.Fatal(err)
	}
	return adapterDir(t, string(m), string(s))
}

// openDir opens dir with an HTTP client and no token.
func openDir(t *testing.T, dir string, mod func(*Adapter)) *Adapter {
	t.Helper()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.Now = func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }
	a.Getenv = func(k string) string {
		if k == "TEST_TOKEN" {
			return testToken
		}
		return ""
	}
	if mod != nil {
		mod(a)
	}
	return a
}

const testToken = "test-token-3f9a" //nolint:gosec // a fake

// syncAll pages through a sync and returns every observation and the last
// result.
func syncAll(t *testing.T, a *Adapter, cfg Config, enabled ...string) (adapter.Observations, adapter.SyncResult) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var all adapter.Observations
	cur := ""
	for range 200 {
		res, err := a.Sync(context.Background(), adapter.SyncParams{Config: raw, Cursor: cur, EnabledKinds: toKinds(enabled)})
		if err != nil {
			t.Fatalf("Sync: %v", err)
		}
		all = append(all, res.Observations...)
		if res.Done {
			return all, res
		}
		cur = res.NextCursor
	}
	t.Fatal("sync did not finish in 200 pages")
	return nil, adapter.SyncResult{}
}

func toKinds(ss []string) []model.Kind {
	var out []model.Kind
	for _, s := range ss {
		out = append(out, model.Kind(s))
	}
	return out
}

// attrs returns an observation's entity attributes as plain values, by name.
func attrs(o interface {
	GetData() *modelv1alpha1.ObservationData
},
) map[string]any {
	out := map[string]any{}
	for k, v := range o.GetData().GetEntity().GetAttributes() {
		out[k] = v.AsInterface()
	}
	return out
}

// equalJSON compares two decoded JSON values.
func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// fixtureDirNS is fixtureDir with the mapping's namespace changed, so a test
// that reads metrics sees only its own.
func fixtureDirNS(t *testing.T, name, ns string) string {
	t.Helper()
	m, err := os.ReadFile(filepath.Join("testdata", name, spec.MappingFile)) //nolint:gosec // a test fixture
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.ReadFile(filepath.Join("testdata", name, spec.SpecFile)) //nolint:gosec // a test fixture
	if err != nil {
		t.Fatal(err)
	}
	return adapterDir(t, strings.ReplaceAll(string(m), "io.test.k8s", ns), string(s))
}

// syncParams makes the parameters of one Sync call.
func syncParams(cfg Config, cursor string) adapter.SyncParams {
	raw, err := json.Marshal(cfg)
	if err != nil {
		panic(err)
	}
	return adapter.SyncParams{Config: raw, Cursor: cursor}
}
