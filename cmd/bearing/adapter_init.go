package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"bearing.example/adapters/openapi/spec"
)

// authorEnv is what the authoring commands take from outside the process, so
// tests supply an HTTP client and an environment.
type authorEnv struct {
	HTTP   *http.Client
	Getenv func(string) string
	// Version is the CLI's version; a release tag names the schema `init`
	// pins the mapping's first line to.
	Version string
}

func defaultAuthorEnv(getenv func(string) string) authorEnv {
	return authorEnv{HTTP: spec.NewHTTPClient(), Getenv: getenv, Version: version}
}

var (
	adapterName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	releaseTag  = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)
)

// schemaFile is the JSON Schema `make generate` writes for an adapter mapping.
const schemaFile = "bearing.config.v1alpha1.AdapterMapping.schema.bundle.json"

// schemaURL pins the schema to a release tag, so an editor validates against
// the format this build reads. A build with no release tag (a development
// build) names main, which can move.
func schemaURL(ver string) string {
	ref := "main"
	if releaseTag.MatchString(ver) {
		ref = ver
	}
	return "https://raw.githubusercontent.com/dhm116/bearing/" + ref + "/gen/jsonschema/" + schemaFile
}

// listFlag is a flag that may be given more than once.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// adapterInit runs `bearing adapter init <name> --spec <source>`: it writes
// ADR 14's adapter directory from a spec.
func adapterInit(ctx context.Context, env authorEnv, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("adapter init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	source := fs.String("spec", "", "the OpenAPI spec, as JSON: a file, or an https URL with no userinfo or query string")
	dir := fs.String("dir", "", "the directory to write (default adapters/<name>)")
	tokenEnv := fs.String("token-env", "", "for a URL: the environment variable that holds a bearer token for it")
	middleware := fs.Bool("middleware", false, "also write middleware.go, which makes the directory a Go package (ADR 12)")
	var routes listFlag
	fs.Var(&routes, "route", "read only this list route, such as /orgs/{org}/repos (repeatable; default every list route)")
	pos, err := parseFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return printHelp(stdout, fs, "bearing adapter init <name> --spec <file|https URL> [flags]")
	}
	if err != nil {
		return fmt.Errorf("%w: %w", err, errUsage)
	}
	if len(pos) != 1 || *source == "" {
		return fmt.Errorf("adapter init takes a name and --spec: %w", errUsage)
	}
	name := pos[0]
	if !adapterName.MatchString(name) {
		return fmt.Errorf("adapter name %q must be lowercase letters, digits and hyphens, and start with a letter", name)
	}
	if *middleware && token.IsKeyword(strings.ReplaceAll(name, "-", "")) {
		return fmt.Errorf("--middleware makes the directory a Go package named %q, which is a Go keyword; pick another name", strings.ReplaceAll(name, "-", ""))
	}
	if *dir == "" {
		*dir = filepath.Join("adapters", name)
	}
	raw, err := spec.Fetch(ctx, env.HTTP, *source, *tokenEnv, env.Getenv)
	if err != nil {
		return err
	}
	d, err := spec.Init(raw, spec.InitOptions{Name: name, Source: *source, Routes: routes, SchemaURL: schemaURL(env.Version)})
	if err != nil {
		return fmt.Errorf("adapter init: %w", err)
	}
	files := []struct {
		name string
		data []byte
	}{
		{spec.MappingFile, d.Mapping},
		{spec.LockFile, d.Lock},
		{spec.SpecFile, d.Spec},
		{"fixtures/.gitkeep", nil},
		{"testdata/.gitkeep", nil},
	}
	if *middleware {
		src, err := middlewareSource(name)
		if err != nil {
			return err
		}
		files = append(files, struct {
			name string
			data []byte
		}{"middleware.go", src})
	}
	for _, f := range files { // all or nothing: never overwrite an author's work
		if _, err := os.Lstat(filepath.Join(*dir, f.name)); err == nil {
			return fmt.Errorf("%s already exists; init writes a new directory", filepath.Join(*dir, f.name))
		}
	}
	p := &printer{w: stdout}
	// Remember which directories exist, so a failed run removes only its own.
	var created []string
	for _, d := range []string{filepath.Join(*dir, "fixtures"), filepath.Join(*dir, "testdata"), *dir} {
		if _, err := os.Lstat(d); err != nil {
			created = append(created, d)
		}
	}
	var made []string
	for _, f := range files {
		path := filepath.Join(*dir, f.name)
		err := os.MkdirAll(filepath.Dir(path), 0o755) //nolint:gosec // a directory of source files, read by others
		if err == nil {
			err = os.WriteFile(path, f.data, 0o644) //nolint:gosec // source files, not writable by others
		}
		if err != nil {
			// Leave nothing half written: remove what this run made.
			for _, m := range made {
				_ = os.Remove(m)
			}
			for _, d := range created {
				_ = os.Remove(d) // only if empty
			}
			return fmt.Errorf("adapter init: write %s: %w", path, err)
		}
		made = append(made, path)
		p.printf("wrote %s\n", path)
	}
	for _, n := range d.Notes {
		p.printf("note: %s\n", n)
	}
	p.printf("next: edit %s (each TODO and each unticked field), then run\n  bearing adapter check %s\n", filepath.Join(*dir, spec.MappingFile), *dir)
	return p.err
}

// middlewareSource is middleware.go: the directory as a Go package that embeds
// the three runtime files by name, never by a pattern that could pick up
// fixtures/ or testdata/.
func middlewareSource(name string) ([]byte, error) {
	pkg := strings.ReplaceAll(name, "-", "")
	src := `// Package ` + pkg + ` is the ` + name + ` adapter: an adapter mapping and its pinned spec, with
// middleware for what a mapping cannot say (ADR 12). A small main serves it with
// adapter.Main.
package ` + pkg + `

import (
	_ "embed" // for the three runtime files below

	"bearing.example/adapters/openapi"
	"bearing.example/adapters/openapi/spec"
)

//go:embed adapter_mapping.yaml
var mapping []byte

//go:embed spec.lock
var lock []byte

//go:embed spec.json
var specJSON []byte

// New returns the adapter, with its middleware registered. The spec is
// checked against its lock here.
func New() (*openapi.Adapter, error) {
	a, err := openapi.New(spec.Files{Mapping: mapping, Lock: lock, Spec: specJSON})
	if err != nil {
		return nil, err
	}
	// a.Use("Kind", func(next openapi.Handler) openapi.Handler { ... })
	return a, nil
}
`
	return format.Source([]byte(src))
}
