package duckstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/telemetry"
	"bearing.example/pkg/vocab"
)

var (
	log            = telemetry.Logger("internal/duckstore")
	deriveFailures = must(telemetry.Meter("internal/duckstore").Int64Counter("bearing.derive.failures",
		metric.WithDescription("Observations a derives rule made no key for because it failed: its template returned an error (render), met a value or output over its size cap (too_long), rendered something that is not a key (not_a_key), or a key in another system (other_namespace)."),
		metric.WithUnit("{observation}")))
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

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
// relation it carries. Every rule asserts first; then one pass closes what
// the rules made for this subject before and none makes now.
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
	ns, _, _ := strings.Cut(e.GetKey(), ":") // validated before ingest
	var ran, failed []string
	for _, r := range rules {
		ok, err := g.deriveOne(ctx, r, fields, ns)
		if err != nil {
			return fmt.Errorf("rule %s: %w", r.ref, err)
		}
		if ok {
			ran = append(ran, r.id)
		} else {
			failed = append(failed, r.id)
		}
	}
	return g.closeUnmade(ctx, ran, failed)
}

// Why a rule made no key, as the derive failures metric labels it.
const (
	failRender    = "render"
	failTooLong   = "too_long"
	failNotAKey   = "not_a_key"
	failNamespace = "other_namespace"
)

// deriveOne asserts the fact r renders a key for. ok is false when the rule
// failed: it then neither makes nor closes anything. The log and the metric
// carry a fixed reason, never the key or the error, which can quote data.
func (g *ingest) deriveOne(ctx context.Context, r rule, fields map[string]any, ns string) (ok bool, err error) {
	key, rerr := r.key.Render(fields)
	reason := ""
	switch {
	case errors.Is(rerr, vocab.ErrTooLong):
		reason = failTooLong
	case rerr != nil:
		reason = failRender
	case key == "":
	default:
		// A rule keys records in its observation's own system (ADR 13).
		if kns, _, _, perr := model.Key(key).Parse(); perr != nil {
			reason = failNotAKey
		} else if kns != ns {
			reason = failNamespace
		}
	}
	if reason != "" {
		deriveFailures.Add(ctx, 1, metric.WithAttributes(attribute.String("bearing.reason", reason)))
		log.WarnContext(ctx, "a derives rule made no key", "rule", r.ref, "observation", g.obsID, "reason", reason)
		return false, nil
	}
	if key == "" {
		return true, nil
	}
	obj, err := g.target(ctx, key)
	if err != nil {
		return false, err
	}
	c := claim{subject: g.entity, pred: r.pred, obj: obj, conf: 1, proposed: r.guess}
	stale, err := g.staleFor(ctx, r.id, c)
	if err != nil || stale {
		return true, err // stale: a newer observation already said what the rule makes
	}
	g.rule = r.ref
	defer func() { g.rule = "" }()
	return true, g.assert(ctx, c)
}

// staleFor reports whether a version of rule id backs an open fact of this
// subject and source, other than the one c names, that an observation newer
// than this one supports.
func (g *ingest) staleFor(ctx context.Context, id string, c claim) (bool, error) {
	n, err := g.count(ctx, `SELECT count(*) FROM fact f WHERE f.valid_to IS NULL AND f.subject_id = ? AND f.source = ?
		AND NOT (f.predicate = ? AND f.object_id IS NOT DISTINCT FROM ? AND f.status = ?)
		AND EXISTS (SELECT 1 FROM fact_source fs WHERE fs.fact_id = f.id AND starts_with(fs.rule, ?))
		AND (SELECT max(o.observed_at) FROM fact_source fs JOIN observation o ON o.id = fs.observation_id WHERE fs.fact_id = f.id) > ?`,
		g.entity, g.source, c.pred, c.obj, c.status(), id+"@", g.observed)
	return n > 0, err
}

// closeUnmade closes the open facts of this subject and source that a
// version of a rule in ran backs, that this observation did not make, and
// that no observation stated or a rule in failed backs: what the rules made
// before and none makes now, whatever its relation or status. A fact a newer
// observation supports is left open.
func (g *ingest) closeUnmade(ctx context.Context, ran, failed []string) error {
	if len(ran) == 0 {
		return nil
	}
	where := `subject_id = ? AND source = ?
		AND EXISTS (SELECT 1 FROM fact_source fs WHERE fs.fact_id = fact.id AND split_part(fs.rule, '@', 1) IN (` + placeholders(len(ran)) + `))
		AND NOT EXISTS (SELECT 1 FROM fact_source fs WHERE fs.fact_id = fact.id AND (fs.rule = ''`
	args := append([]any{g.entity, g.source}, anySlice(ran)...)
	if len(failed) > 0 {
		where += ` OR split_part(fs.rule, '@', 1) IN (` + placeholders(len(failed)) + `)`
		args = append(args, anySlice(failed)...)
	}
	where += `))
		AND NOT EXISTS (SELECT 1 FROM fact_source fs JOIN observation o ON o.id = fs.observation_id
			WHERE fs.fact_id = fact.id AND o.observed_at > ?)`
	return g.closeUntouched(ctx, false, where, append(args, g.observed)...)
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
