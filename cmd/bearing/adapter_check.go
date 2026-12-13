package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"bearing.example/adapters/openapi"
)

// adapterCheck runs `bearing adapter check [<dir>]`: it validates an adapter
// directory against its pinned spec, with no network.
func adapterCheck(_ context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("adapter check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pos, err := parseFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return printHelp(stdout, fs, "bearing adapter check [<dir>]  (default: the current directory)")
	}
	if err != nil {
		return fmt.Errorf("%w: %w", err, errUsage)
	}
	dir, err := dirArg(pos)
	if err != nil {
		return err
	}
	return checkDir(dir, stdout)
}

// printHelp prints a command's usage and its flags' defaults to stdout.
func printHelp(stdout io.Writer, fs *flag.FlagSet, usage string) error {
	fmt.Fprintln(stdout, "usage:", usage) //nolint:errcheck // help text on stdout
	fs.SetOutput(stdout)
	fs.PrintDefaults()
	return nil
}

func dirArg(pos []string) (string, error) {
	switch len(pos) {
	case 0:
		return ".", nil
	case 1:
		return pos[0], nil
	}
	return "", fmt.Errorf("want one adapter directory: %w", errUsage)
}

// checkDir prints each finding and fails if there is one.
func checkDir(dir string, stdout io.Writer) error {
	findings, err := openapi.Check(dir)
	if err != nil {
		return err
	}
	p := &printer{w: stdout}
	for _, f := range findings {
		p.printf("%s: %s\n", dir, f)
	}
	if len(findings) > 0 {
		return errors.Join(fmt.Errorf("%d problem(s) in %s", len(findings), dir), p.err)
	}
	p.printf("%s: ok\n", dir)
	return p.err
}

// printer writes lines to a writer and keeps the first error.
type printer struct {
	w   io.Writer
	err error
}

func (p *printer) printf(format string, args ...any) {
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.w, format, args...)
	}
}
