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
// Rejecting or ending a derives rule in force closes, in the transaction,
// the facts only its versions back.
func (s *Store) DecideMapping(ctx context.Context, d graph.MappingDecision) error {
	if d.ID == "" || d.Actor == "" || d.MappingID == "" || d.Version < 1 {
		return fmt.Errorf("mapping decision: %w: an ID, an actor, a mapping and its version are required", graph.ErrInvalidDecision)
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
	var shape *shapeError
	if d.Kind != graph.MappingAccept && errors.As(err, &shape) {
		err = fmt.Errorf("%w: exact_match %s needs it: end exact_match %s first", graph.ErrInvalidDecision, model.Clip(shape.id), model.Clip(shape.id))
	}
	if err != nil {
		return fmt.Errorf("mapping %s: %w", model.Clip(d.MappingID), err)
	}
	return nil
}

func (s *Store) decideMapping(ctx context.Context, tx *sql.Tx, d graph.MappingDecision, at time.Time) error {
	m, err := openVersion(ctx, tx, d.MappingID, d.Version)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var open string
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(string_agg(version::VARCHAR, ' and ' ORDER BY version), '') FROM mapping WHERE id = ? AND valid_to IS NULL`, d.MappingID).Scan(&open); err != nil {
			return err
		}
		if open != "" {
			return fmt.Errorf("%w: version %s is open, not %d: review it again", graph.ErrInvalidDecision, open, d.Version)
		}
		return fmt.Errorf("%w: no version is open", graph.ErrNotFound)
	case err != nil:
		return err
	case m.Author == vocab.SettingsAuthor:
		return fmt.Errorf("%w: it is in the settings, and changes only when they do", graph.ErrInvalidDecision)
	case at.Before(m.ValidFrom):
		return fmt.Errorf("%w: the decision is dated before the open version, %s", graph.ErrInvalidDecision, m.ValidFrom.Format(time.RFC3339Nano))
	}
	switch d.Kind {
	case graph.MappingAccept:
		if !m.Proposed {
			return fmt.Errorf("%w: it is already in force (%w)", graph.ErrInvalidDecision, graph.ErrUnchanged)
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
		end := endMapping
		if m.Proposed {
			end = closeProposed // an accepted version beside it stays in force
		}
		if err := end(ctx, tx, m.Mapping, at); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: decision must be accept, reject or end, not %q", graph.ErrInvalidDecision, model.Clip(string(d.Kind)))
	}
	return s.noteDecision(ctx, tx, d.ID, m.Mapping, d.Kind, d.Actor, d.Reason, at)
}

// openVersion is id's open row at version, or sql.ErrNoRows. An id may have
// two open rows: the version in force and a newer proposal beside it.
func openVersion(ctx context.Context, tx *sql.Tx, id string, version int) (storedMapping, error) {
	return scanMapping(tx.QueryRowContext(ctx, `SELECT `+mappingCols+` FROM mapping WHERE id = ? AND version = ? AND valid_to IS NULL`, id, version))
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
