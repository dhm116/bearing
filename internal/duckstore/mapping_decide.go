package duckstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

// DecideMapping implements graph.Graph. It notes the decision's ID in the
// transaction, so a replayed decision finds the note and changes nothing.
// Accepting closes the proposed row and opens an asserted one at the
// decision's time; rejecting and ending close the open row. A settings
// mapping is changed only by editing the settings.
//
// shortcut: rejecting or ending a derives rule does not yet close the facts
// only it backs; stream D's CloseRuleFacts is called here once it lands.
func (s *Store) DecideMapping(ctx context.Context, d graph.MappingDecision) error {
	if d.ID == "" || d.Actor == "" || d.MappingID == "" {
		return fmt.Errorf("mapping decision: %w: an ID, an actor and a mapping are required", graph.ErrInvalidDecision)
	}
	at := d.At
	if at.IsZero() {
		at = s.now()
	}
	at = at.UTC().Truncate(time.Microsecond)
	err := s.vocabTx(ctx, d.DryRun, graph.ErrInvalidDecision, func(tx *sql.Tx) (*model.Registry, error) {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM mapping_decision WHERE id = ?`, d.ID).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, nil // applied before
		}
		return nil, s.decideMapping(ctx, tx, d, at)
	})
	if err != nil {
		return fmt.Errorf("mapping %s: %w", model.Clip(d.MappingID), err)
	}
	return nil
}

func (s *Store) decideMapping(ctx context.Context, tx *sql.Tx, d graph.MappingDecision, at time.Time) error {
	m, err := newestMapping(ctx, tx, d.MappingID)
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && !m.ValidTo.IsZero():
		return fmt.Errorf("%w: no version is open", graph.ErrNotFound)
	case err != nil:
		return err
	case m.Author == vocab.SettingsAuthor:
		return fmt.Errorf("%w: it is in the settings, and changes only when they do", graph.ErrInvalidDecision)
	}
	switch d.Kind {
	case graph.MappingAccept:
		if !m.Proposed {
			return nil // already in force
		}
		if err := checkEnd(ctx, tx, m.Mapping, graph.ErrInvalidDecision); err != nil {
			return err
		}
		if err := closeMapping(ctx, tx, m.ID, at); err != nil {
			return err
		}
		if err := insertMapping(ctx, tx, m.Mapping, graph.Asserted, at); err != nil {
			return err
		}
	case graph.MappingEnd:
		if m.Proposed {
			return fmt.Errorf("%w: it is proposed, not in force: reject it instead", graph.ErrInvalidDecision)
		}
		fallthrough
	case graph.MappingReject:
		if err := closeMapping(ctx, tx, m.ID, at); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: decision must be accept, reject or end, not %q", graph.ErrInvalidDecision, model.Clip(string(d.Kind)))
	}
	return s.noteDecision(ctx, tx, d.ID, m.Mapping, d.Kind, d.Actor, d.Reason, at)
}

// MappingChanges implements graph.Graph.
func (s *Store) MappingChanges(ctx context.Context, since, until time.Time, limit int) ([]graph.MappingChange, error) {
	if limit <= 0 {
		limit = 1000
	}
	return read(ctx, s, func(db querier) ([]graph.MappingChange, error) {
		// Rows of one id and version share a body, so any one names it.
		rows, err := db.QueryContext(ctx, `SELECT d.id, d.decision, d.decided_at, d.actor, d.reason, `+strings.ReplaceAll("m."+mappingCols, ", ", ", m.")+`
			FROM mapping_decision d JOIN (SELECT DISTINCT ON (id, version) * FROM mapping) m ON m.id = d.mapping_id AND m.version = d.version
			WHERE d.decided_at >= ? AND d.decided_at < ? ORDER BY d.decided_at DESC, m.id, d.id LIMIT ?`,
			since.UTC(), until.UTC(), limit)
		if err != nil {
			return nil, fmt.Errorf("mapping changes: %w", err)
		}
		out, err := collect(rows, func(sc scanner) (graph.MappingChange, error) {
			var c graph.MappingChange
			var kind string
			var r storedMapping
			err := sc.Scan(&c.Decision, &kind, &c.At, &c.Actor, &c.Reason,
				&r.ID, &r.Version, &r.Subject, &r.Predicate, &r.Object, new(sql.NullString), new(sql.NullString), new(bool),
				&r.Author, &r.Justification, new(string), new(time.Time), new(sql.NullTime))
			c.Kind, c.At, c.Mapping = graph.MappingDecisionKind(kind), c.At.UTC(), r.Mapping
			return c, err
		})
		return out, wrapErr("mapping changes", err)
	})
}
