package openapi

import (
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"bearing.example/pkg/telemetry"
)

const pkgName = "adapters/openapi"

var (
	tracer = telemetry.Tracer(pkgName)
	meter  = telemetry.Meter(pkgName)
)

const (
	attrKind   = attribute.Key("bearing.entity.kind")
	attrRoute  = attribute.Key("bearing.openapi.route")
	attrField  = attribute.Key("bearing.openapi.field")
	attrReason = attribute.Key("bearing.reason")
)

// Metric instruments. See docs/telemetry.md for the catalog. Their attributes
// come from the mapping and the pinned spec, never from a response: a field
// the spec does not describe is "other".
var (
	itemsRead = must(meter.Int64Counter("bearing.openapi.items.read",
		metric.WithDescription("Items read from a list, by kind."),
		metric.WithUnit("{item}")))
	observationsSent = must(meter.Int64Counter("bearing.openapi.observations.sent",
		metric.WithDescription("Observations sent to the core, by kind."),
		metric.WithUnit("{observation}")))
	fieldsDropped = must(meter.Int64Counter("bearing.openapi.fields.dropped",
		metric.WithDescription("Response fields that did not leave the process, by kind and schema path (map keys as *, or other)."),
		metric.WithUnit("{field}")))
	kindsStopped = must(meter.Int64Counter("bearing.openapi.kind.stopped",
		metric.WithDescription("Kind syncs stopped by a refused request, by reason."),
		metric.WithUnit("{sync}")))
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
