// Command bearing-adapter-openapi serves the generic OpenAPI adapter over the
// Bearing adapter service where BEARING_ADAPTER_LISTEN says. It reads the
// adapter directory (ADR 14) that BEARING_ADAPTER_MAPPING_DIR names: an
// adapter_mapping.yaml, the spec.json it was written against, and the
// spec.lock that pins it. The server sets the variable from the Source's
// adapter_mapping, after checking the directory and its files (C-OPS-3). It
// refuses to start when the directory is missing or unreadable, or when
// spec.json does not match spec.lock, naming the path.
//
// The binary only reads those files. It never compiles or runs anything from
// the directory. An adapter that needs middleware is its own small main that
// imports adapters/openapi, registers its handlers with Use and calls
// adapter.Main.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"bearing.example/adapters/openapi"
	"bearing.example/pkg/adapter"
)

func main() {
	os.Exit(run(os.Getenv, os.Stderr, adapter.Main))
}

// run opens the adapter directory and serves it with serve, and returns the
// exit code. A directory that cannot be opened is reported on stderr, since
// telemetry is not set up yet.
func run(getenv func(string) string, stderr io.Writer, serve func(name, version string, a adapter.Adapter) int) int {
	if getenv(adapter.EnvMappingDir) == "" {
		// Serve Describe alone, so the server can refuse a Source that left
		// adapter_mapping unset, naming the source and this adapter.
		return serve("bearing-adapter-openapi", openapi.Version, unset{})
	}
	a, err := open(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bearing-adapter-openapi:", err) // nowhere else to report
		return 1
	}
	return serve("bearing-adapter-openapi", openapi.Version, a)
}

// open reads the adapter directory the environment names.
func open(getenv func(string) string) (*openapi.Adapter, error) {
	dir := getenv(adapter.EnvMappingDir)
	if dir == "" {
		return nil, fmt.Errorf("%s must name the adapter directory", adapter.EnvMappingDir)
	}
	return openapi.Open(dir)
}

// unset is the adapter of a Source with no adapter_mapping: it says it takes
// one and does nothing else.
type unset struct{}

var errUnset = &adapter.Error{Code: adapter.CodeInvalidParams, Message: "the Source sets no adapter_mapping: this adapter reads an adapter directory"}

func (unset) Describe(context.Context) (adapter.DescribeResult, error) {
	return adapter.DescribeResult{Name: "openapi", Version: openapi.Version, TakesAdapterMapping: true}, nil
}

func (unset) Sync(context.Context, adapter.SyncParams) (adapter.SyncResult, error) {
	return adapter.SyncResult{}, errUnset
}

func (unset) Handle(context.Context, adapter.HandleParams) (adapter.HandleResult, error) {
	return adapter.HandleResult{}, errUnset
}
