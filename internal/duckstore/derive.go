package duckstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/telemetry"
	"bearing.example/pkg/vocab"
)

var log = telemetry.Logger("internal/duckstore")

// rule is a derives rule in force (ADR 13), parsed.
type rule struct {
	id, ref string // ref is id@version, as fact_source.rule names it
	pred    string
	guess   bool
	key     *vocab.KeyTemplate
}

// loadRules reads the derives rules in force, by the kind they read. A
// proposed rule (an adapter's suggestion not yet accepted) does not run.
func loadRules(ctx context.Context, tx *sql.Tx) (map[string][]rule, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, version, subject, object, key_template, guess FROM mapping
		WHERE predicate = 'derives' AND status = 'asserted' AND valid_to IS NULL ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("load rules: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]rule{}
	for rows.Next() {
		var m vocab.Mapping
		var key string
		var r rule
		if err := rows.Scan(&m.ID, &m.Version, &m.Subject, &r.pred, &key, &r.guess); err != nil {
			return nil, fmt.Errorf("load rules: %w", err)
		}
		r.id, r.ref = m.ID, m.Ref()
		// Every stored template parsed when it was put; one that no longer
		// does (a function a later build dropped) must not stop all ingest.
		if r.key, err = vocab.ParseKey(r.ref, key); err != nil {
			log.WarnContext(ctx, "a derives rule no longer parses; it does not run", "rule", r.ref, "error", err)
			continue
		}
		out[m.Subject] = append(out[m.Subject], r)
	}
	return out, rows.Err()
}

// derive runs the rules for e's kind, as if the observation had stated what
// they make: the same matching, last-writer-wins and stale-page guard as a
// relation it carries.
func (g *ingest) derive(ctx context.Context, e *modelv1alpha1.Entity) error {
	rules := g.rules[e.GetKind()]
	if len(rules) == 0 {
		return nil
	}
	attrs := make(map[string]any, len(e.GetAttributes()))
	for k, v := range e.GetAttributes() {
		attrs[k] = v.AsInterface()
	}
	fields := vocab.Fields(e.GetKind(), e.GetKey(), attrs)
	ns, _, _, err := model.Key(e.GetKey()).Parse()
	if err != nil {
		return err
	}
	for _, r := range rules {
		if err := g.deriveOne(ctx, r, fields, ns); err != nil {
			return fmt.Errorf("rule %s: %w", r.ref, err)
		}
	}
	return nil
}

// ruleFact is an open fact a rule made for this subject.
type ruleFact struct {
	id, obj string
	newest  time.Time // the latest observation behind it
	only    bool      // every source is a version of the rule
}

// deriveOne makes the fact r renders a key for, and closes what r made
// before for this subject and no longer makes: a rule's output is one value
// per observation, as a single-valued attribute is.
func (g *ingest) deriveOne(ctx context.Context, r rule, fields map[string]any, ns string) error {
	key, err := r.key.Render(fields)
	if err == nil && key != "" {
		// A rule keys records in its observation's own system (ADR 13).
		if kns, _, _, perr := model.Key(key).Parse(); perr != nil {
			err = perr
		} else if kns != ns {
			err = fmt.Errorf("the key is in namespace %q, not the observation's %q", model.Clip(kns), ns)
		}
	}
	if err != nil {
		// Not the rule's to say: neither make nor close anything.
		log.WarnContext(ctx, "a derives rule made no key", "rule", r.ref, "observation", g.obsID, "error", err)
		return nil
	}
	var obj string
	if key != "" {
		if obj, err = g.target(ctx, key); err != nil {
			return err
		}
	}
	c := claim{subject: g.entity, pred: r.pred, obj: obj, conf: 1, proposed: r.guess}
	open, err := g.ruleFacts(ctx, r.id, c)
	if err != nil {
		return err
	}
	for _, f := range open {
		if f.obj != obj && f.newest.After(g.observed) {
			return nil // stale: a newer observation already said what the rule makes
		}
	}
	for _, f := range open {
		if f.obj != obj && f.only && !g.touched[f.id] {
			if err := g.closeFact(ctx, f.id); err != nil {
				return err
			}
		}
	}
	if obj == "" {
		return nil
	}
	g.rule = r.ref
	defer func() { g.rule = "" }()
	return g.assert(ctx, c)
}

// ruleFacts are the open facts of c's subject, predicate and status from
// this source that a version of rule id backs.
func (g *ingest) ruleFacts(ctx context.Context, id string, c claim) ([]ruleFact, error) {
	prefix := id + "@"
	rows, err := g.tx.QueryContext(ctx, `SELECT f.id, f.object_id,
		(SELECT max(o.observed_at) FROM fact_source fs JOIN observation o ON o.id = fs.observation_id WHERE fs.fact_id = f.id),
		NOT EXISTS (SELECT 1 FROM fact_source fs WHERE fs.fact_id = f.id AND NOT starts_with(fs.rule, ?))
		FROM fact f WHERE f.valid_to IS NULL AND f.subject_id = ? AND f.predicate = ? AND f.source = ? AND f.status = ?
		AND EXISTS (SELECT 1 FROM fact_source fs WHERE fs.fact_id = f.id AND starts_with(fs.rule, ?))`,
		prefix, c.subject, c.pred, g.source, c.status(), prefix)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ruleFact
	for rows.Next() {
		var f ruleFact
		if err := rows.Scan(&f.id, &f.obj, &f.newest, &f.only); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CloseRuleFacts closes, at at, the open facts whose every source is a
// version of the rule with this id (not id@version): ending a rule, by
// rejecting it once accepted, ending it, or deprecating it with no
// successor, takes back what only it said (ADR 13). A fact an observation
// stated, or another rule also makes, stays open. A fact opened after at
// closes at its own start. It returns how many facts it closed.
//
// The decision that ends the rule should close them in its own transaction,
// through closeRuleFacts; this is the same for a caller with none.
func (s *Store) CloseRuleFacts(ctx context.Context, id string, at time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("duckstore: close rule facts: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := closeRuleFacts(ctx, tx, id, at)
	if err != nil {
		return 0, fmt.Errorf("duckstore: close rule facts: rule %s: %w", model.Clip(id), err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("duckstore: close rule facts: %w", err)
	}
	return n, nil
}

// closeRuleFacts is CloseRuleFacts in tx.
func closeRuleFacts(ctx context.Context, tx *sql.Tx, id string, at time.Time) (int, error) {
	prefix := id + "@"
	r, err := tx.ExecContext(ctx, `UPDATE fact SET valid_to = greatest(valid_from, ?) WHERE valid_to IS NULL
		AND EXISTS (SELECT 1 FROM fact_source fs WHERE fs.fact_id = fact.id AND starts_with(fs.rule, ?))
		AND NOT EXISTS (SELECT 1 FROM fact_source fs WHERE fs.fact_id = fact.id AND NOT starts_with(fs.rule, ?))`,
		at.UTC().Truncate(time.Microsecond), prefix, prefix)
	if err != nil {
		return 0, err
	}
	n, err := r.RowsAffected()
	return int(n), err
}
