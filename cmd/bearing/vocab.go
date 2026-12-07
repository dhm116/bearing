package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"bearing.example/pkg/apiclient"
	"bearing.example/pkg/query"
)

// vocabCmd runs `bearing vocab review|accept|reject|end`: list the open
// vocabulary mappings, or record a person's decision on one (ADR 13). Both
// go to a running server, since decisions go through its event log and the
// server checks a decision against the store before logging it.
func vocabCmd(ctx context.Context, env queryEnv, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	sub := args[0]
	switch sub {
	case "review", "accept", "reject", "end":
	default:
		return errUsage
	}
	fs := flag.NewFlagSet("vocab "+sub, flag.ContinueOnError)
	var sf serverFlags
	sf.register(fs)
	store := fs.String("store", "", "not accepted: vocab goes through a running server")
	all := fs.Bool("all", false, "review: list the mappings in force too, not only proposals")
	reason := fs.String("reason", "", "why, as free text kept with the decision (at most 1 KiB)")
	version := fs.Int("version", 0, "the version review listed (id@version); refused if another is open by then")
	asJSON := fs.Bool("json", false, "write JSON instead of text")
	pos, err := parseFlags(fs, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", err, errUsage)
	}
	want := 1
	if sub == "review" {
		want = 0
	}
	if sub == "review" && (*reason != "" || *version != 0) || sub != "review" && *all || *version < 0 {
		return fmt.Errorf("vocab %s: --all goes with review, and --reason and --version with a decision: %w", sub, errUsage)
	}
	if len(pos) != want {
		return fmt.Errorf("vocab %s takes %d argument(s), a mapping id for a decision: %w", sub, want, errUsage)
	}
	server := sf.server
	if server == "" {
		server = env.Getenv(serverEnv)
	}
	if server == "" || *store != "" {
		return fmt.Errorf("vocab %s goes through a running server, so it needs --server (or $%s), not a store: %w", sub, serverEnv, errUsage)
	}
	c, err := sf.client(env, server)
	if err != nil {
		return err
	}
	var raw []byte
	if *asJSON {
		ctx = apiclient.KeepBody(ctx, &raw)
	}
	var o out
	if sub == "review" {
		status := "proposed"
		if *all {
			status = ""
		}
		ms, err := c.Mappings(ctx, status)
		if err != nil {
			return sf.explain(c, err)
		}
		if *asJSON {
			if raw != nil {
				return writeJSONBody(stdout, raw)
			}
			return writeJSON(stdout, struct {
				Mappings []query.Mapping `json:"mappings"`
			}{ms})
		}
		if len(ms) == 0 {
			o.line(0, "no open mappings to review")
		}
		for _, m := range ms {
			o.mapping(0, m)
		}
		return o.flush(stdout)
	}
	acc, err := c.DecideMapping(ctx, apiclient.MappingDecision{Decision: sub, MappingID: pos[0], Version: *version, Reason: *reason})
	if err != nil {
		return sf.explain(c, err)
	}
	if *asJSON {
		if raw != nil {
			return writeJSONBody(stdout, raw)
		}
		return writeJSON(stdout, acc)
	}
	o.line(0, "decision %s logged (event %s, offset %d); the server applies it next", sub, acc.EventID, acc.Offset)
	return o.flush(stdout)
}

// mapping writes one mapping: what it says, then who wrote it and why.
func (o *out) mapping(indent int, m query.Mapping) {
	status := ""
	if m.Status != "" {
		status = " (" + m.Status + ")"
	}
	o.line(indent, "%s@%d%s: %s %s %s", m.ID, m.Version, status, m.Subject, m.Predicate, m.Object)
	if m.Rule != nil {
		o.line(indent+1, "makes %s to the %s whose key is %s", m.Object, m.Rule.TargetKind, m.Rule.Key)
	}
	since := ""
	if !m.ValidFrom.IsZero() {
		since = ", since " + stamp(m.ValidFrom)
	}
	o.line(indent+1, "by %s%s: %s", m.Author, since, m.Justification)
}
