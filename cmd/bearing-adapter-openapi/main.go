// Command bearing-adapter-openapi serves the generic OpenAPI adapter over the
// Bearing adapter service where BEARING_ADAPTER_LISTEN says. It reads the
// adapter directory (ADR 14) that BEARING_ADAPTER_MAPPING_DIR names: an
// adapter_mapping.yaml, the spec.json it was written against, and the
// spec.lock that pins it. It refuses to start when the directory is missing or
// unreadable, or when spec.json does not match spec.lock, naming the path.
//
// The binary only reads those files. It never compiles or runs anything from
// the directory. An adapter that needs middleware is its own small main that
// imports adapters/openapi, registers its handlers with Use and calls
// adapter.Main.
package main

import (
	"fmt"
	"io"
	"os"

	"bearing.example/adapters/openapi"
	"bearing.example/pkg/adapter"
)

// EnvMappingDir names the adapter directory. Until the server passes a Source's
// adapter_mapping to the adapters it starts, the operator sets it.
const EnvMappingDir = "BEARING_ADAPTER_MAPPING_DIR"

func main() {
	os.Exit(run(os.Getenv, os.Stderr, adapter.Main))
}

// run opens the adapter directory and serves it with serve, and returns the
// exit code. A directory that cannot be opened is reported on stderr, since
// telemetry is not set up yet.
func run(getenv func(string) string, stderr io.Writer, serve func(name, version string, a adapter.Adapter) int) int {
	a, err := open(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bearing-adapter-openapi:", err) // nowhere else to report
		return 1
	}
	return serve("bearing-adapter-openapi", openapi.Version, a)
}

// open reads the adapter directory the environment names.
func open(getenv func(string) string) (*openapi.Adapter, error) {
	dir := getenv(EnvMappingDir)
	if dir == "" {
		return nil, fmt.Errorf("%s must name the adapter directory", EnvMappingDir)
	}
	return openapi.Open(dir)
}
