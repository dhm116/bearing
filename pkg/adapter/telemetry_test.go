package adapter

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"bearing.example/pkg/model"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
)

var (
	spans   = tracetest.NewSpanRecorder()
	metrics = sdkmetric.NewManualReader()
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(childEnv); mode != "" {
		os.Exit(serveChild(mode))
	}
	// The package's tracer and meter come from the global providers, which
	// delegate to the first providers installed. Install test ones once.
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	otel.SetLoggerProvider(sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(logs))))
	os.Exit(m.Run())
}

func TestTraceContextCrossesTheProtocol(t *testing.T) {
	c := dialed(t, pager{n: 2})
	// Other tests share the recorder, so scope this test to its own trace.
	ctx, test := otel.Tracer("test").Start(context.Background(), "test")
	_, err := SyncAll(ctx, model.Core(), c, json.RawMessage(`{"Prefix":"x"}`), 10, func(*eventv1alpha1.Observation) error { return nil })
	test.End()
	if err != nil {
		t.Fatal(err)
	}
	traceID := test.SpanContext().TraceID()

	var root trace.SpanContext
	clients := map[trace.SpanID]bool{}
	var servers []sdktrace.ReadOnlySpan
	for _, s := range spans.Ended() {
		if s.SpanContext().TraceID() != traceID {
			continue
		}
		switch {
		case s.Name() == "bearing.adapter.sync":
			root = s.SpanContext()
		case s.SpanKind() == trace.SpanKindClient && strings.HasSuffix(s.Name(), "/Sync"):
			clients[s.SpanContext().SpanID()] = true
		case s.SpanKind() == trace.SpanKindServer && strings.HasSuffix(s.Name(), "/Sync"):
			servers = append(servers, s)
		}
	}
	if !root.IsValid() {
		t.Fatal("no bearing.adapter.sync span")
	}
	if len(servers) != 2 {
		t.Fatalf("got %d server spans, want 2", len(servers))
	}
	for _, s := range servers {
		if s.SpanContext().TraceID() != root.TraceID() {
			t.Errorf("server span is in trace %s, want %s", s.SpanContext().TraceID(), root.TraceID())
		}
		if !clients[s.Parent().SpanID()] {
			t.Errorf("server span's parent %s is not a client span", s.Parent().SpanID())
		}
	}
}

func TestSyncRecordsMetrics(t *testing.T) {
	c := dialed(t, pager{n: 3})
	if _, err := SyncAll(context.Background(), model.Core(), c, json.RawMessage(`{}`), 10, func(*eventv1alpha1.Observation) error { return nil }); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := metrics.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			seen[m.Name] = true
		}
	}
	for _, name := range []string{
		"bearing.adapter.rpc.client.duration",
		"bearing.adapter.rpc.server.duration",
		"bearing.adapter.sync.duration",
		"bearing.adapter.sync.pages",
		"bearing.adapter.observations.emitted",
		"bearing.adapter.observations.received",
	} {
		if !seen[name] {
			t.Errorf("metric %s was not recorded", name)
		}
	}
}

// TestSyncReportsRejectedClaims: rejected claims reach a counter and the
// sync span, as rejected observations already do.
func TestSyncReportsRejectedClaims(t *testing.T) {
	count := func() (n int64) {
		var rm metricdata.ResourceMetrics
		if err := metrics.Collect(context.Background(), &rm); err != nil {
			t.Fatal(err)
		}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "bearing.adapter.claims.rejected" {
					for _, dp := range sum.DataPoints {
						if v, _ := dp.Attributes.Value(attrAdapter); v.AsString() == "pager" {
							n += dp.Value
						}
					}
				}
			}
		}
		return n
	}
	before := count()
	ctx, test := otel.Tracer("test").Start(context.Background(), "test")
	sum, err := SyncAll(ctx, model.Core(), dialed(t, mixed{}), json.RawMessage(`{}`), 10, func(*eventv1alpha1.Observation) error { return nil })
	test.End()
	if err != nil {
		t.Fatal(err)
	}
	if sum.RejectedClaims < 2 {
		t.Fatalf("the fixture rejected %d claims, want at least 2 so the count can't pass by accident", sum.RejectedClaims)
	}
	if got := count() - before; got != int64(sum.RejectedClaims) {
		t.Fatalf("got %d claims counted, want the %d the sync rejected", got, sum.RejectedClaims)
	}
	for _, s := range spans.Ended() {
		if s.Name() != "bearing.adapter.sync" || s.SpanContext().TraceID() != test.SpanContext().TraceID() {
			continue
		}
		got := map[string]int64{}
		for _, a := range s.Attributes() {
			got[string(a.Key)] = a.Value.AsInt64()
		}
		if got["bearing.claims.rejected"] != int64(sum.RejectedClaims) || got["bearing.observations.rejected"] != int64(sum.RejectedObservations) {
			t.Fatalf("got span attributes %v, want %d rejected claims and %d rejected observations", got, sum.RejectedClaims, sum.RejectedObservations)
		}
		return
	}
	t.Fatal("no bearing.adapter.sync span")
}
