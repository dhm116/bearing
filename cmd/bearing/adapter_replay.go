package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"bearing.example/adapters/openapi"
	"bearing.example/pkg/model"
)

// goldenFile holds the observations `test` expects, one JSON object per line.
const goldenFile = "observations.jsonl"

// adapterTest runs `bearing adapter test [<dir>]`: it replays fixtures/
// through the adapter, with no network, prints the observations and compares
// them with testdata/. The file is named adapter_replay.go because Go reads
// any file ending in _test.go as a test.
func adapterTest(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("adapter test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	update := fs.Bool("update", false, "write the observations to testdata/"+goldenFile+" instead of comparing")
	explain := fs.String("explain", "", "instead of comparing, say how this kind is read: each field's term and each field dropped (names only, never values)")
	pos, err := parseFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return printHelp(stdout, fs, "bearing adapter test [<dir>] [-update | --explain <kind>]  (default: the current directory)")
	}
	if err != nil {
		return fmt.Errorf("%w: %w", err, errUsage)
	}
	dir, err := dirArg(pos)
	if err != nil {
		return err
	}
	if *update && *explain != "" {
		return fmt.Errorf("give -update or --explain, not both: %w", errUsage)
	}
	// A mapping that fails check is not replayed, so -update cannot bless a
	// field check refuses, such as a secret-looking one with no reason.
	if findings, err := openapi.Check(dir); err != nil {
		return err
	} else if len(findings) > 0 {
		p := &printer{w: stdout}
		for _, f := range findings {
			p.printf("%s: %s\n", dir, f)
		}
		return errors.Join(fmt.Errorf("%d problem(s) in %s; run bearing adapter check and fix them first", len(findings), dir), p.err)
	}
	r, err := openapi.Replay(ctx, dir)
	if err != nil {
		return err
	}
	if *explain != "" {
		e, err := r.Explain(*explain)
		if err != nil {
			return err
		}
		return writeExplanation(stdout, e)
	}
	if len(r.Observations) == 0 {
		return errors.New("no observations: check the fixtures")
	}
	var got bytes.Buffer
	for _, o := range r.Observations {
		b, err := model.EncodeJSON(o)
		if err != nil {
			return err
		}
		got.Write(jsonSafe(b))
		got.WriteByte('\n')
	}
	if _, err := stdout.Write(got.Bytes()); err != nil {
		return err
	}
	path := filepath.Join(dir, "testdata", goldenFile)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // source files, not writable by others
			return err
		}
		if err := os.WriteFile(path, got.Bytes(), 0o644); err != nil { //nolint:gosec // source files, not writable by others
			return err
		}
		p := &printer{w: stderr}
		p.printf("wrote %s (%d observations)\n", path, len(r.Observations))
		return p.err
	}
	want, err := os.ReadFile(path) //nolint:gosec // the author's own directory
	if err != nil {
		return fmt.Errorf("no golden at %s; run bearing adapter test -update %s once you have read the observations above", path, dir)
	}
	if diff := lineDiff(string(want), got.String()); diff != "" {
		return fmt.Errorf("the observations differ from %s (- golden, + replayed); run with -update if the change is wanted:\n%s", path, diff)
	}
	p := &printer{w: stderr}
	p.printf("%s: %d observations match %s\n", dir, len(r.Observations), path)
	return p.err
}

// maxDiffLines bounds how many differing lines are shown.
const maxDiffLines = 10

// lineDiff lists the lines at which want and got differ, or "" if equal.
func lineDiff(want, got string) string {
	if want == got {
		return ""
	}
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	shown := 0
	for i := range max(len(w), len(g)) {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl == gl {
			continue
		}
		if shown++; shown > maxDiffLines {
			b.WriteString("... and more\n")
			break
		}
		fmt.Fprintf(&b, "line %d\n- %s\n+ %s\n", i+1, wl, gl)
	}
	return b.String()
}

// writeExplanation prints names and counts: no value from a fixture reaches
// it.
func writeExplanation(w io.Writer, e *openapi.Explanation) error {
	p := &printer{w: w}
	p.printf("kind %s\n  routes: %s\n  key: %s\n  observations: %d\n", e.Kind, strings.Join(e.Routes, ", "), e.Key, e.Observations)
	p.printf("fields sent (path -> term):\n")
	for _, f := range e.Fields {
		reason := ""
		if f.Reason {
			reason = ", has a reason"
		}
		p.printf("  %s -> %s (%s, %s%s)\n", f.Path, f.Term, f.Type, f.Cardinality, reason)
	}
	if len(e.Relations) > 0 {
		p.printf("relations (path -> term, target):\n")
		for _, r := range e.Relations {
			p.printf("  %s -> %s to %s (%s)\n", r.Path, r.Term, r.Target, r.Style)
		}
	}
	p.printf("dropped, not listed in the mapping (schema path, times):\n")
	for _, d := range e.Dropped {
		p.printf("  %s  %d\n", d.Label, d.Count)
	}
	if len(e.Dropped) == 0 {
		p.printf("  none\n")
	}
	return p.err
}
