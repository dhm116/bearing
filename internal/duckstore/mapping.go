package duckstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

// PutMappings asserts the mappings the settings hold (ADR 13) at now, in one
// transaction. A new id opens a row. An id stored at the same version with
// the same record is unchanged, so finding it again at the next boot is not
// a new event. A higher version closes the id's open rows at now and opens
// its own: it supersedes them. A lower version, or the same version with
// another record, is refused, wrapping store.ErrVocabularyChanged and naming
// the mapping: editing a mapping is a new version.
func (s *Store) PutMappings(ctx context.Context, ms []vocab.Mapping, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("duckstore: put mappings: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, m := range ms {
		if err := putMapping(ctx, tx, m, now.UTC()); err != nil {
			return fmt.Errorf("duckstore: put mappings: mapping %s@%d: %w", model.Clip(m.ID), m.Version, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("duckstore: put mappings: %w", err)
	}
	return nil
}

func putMapping(ctx context.Context, tx *sql.Tx, m vocab.Mapping, now time.Time) error {
	old, err := newestMapping(ctx, tx, m.ID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case old.Version > m.Version:
		return fmt.Errorf("%w: version %d is stored, and versions only grow: give the mapping version %d or later", store.ErrVocabularyChanged, old.Version, old.Version+1)
	case old.Version == m.Version && !sameMapping(old, m):
		return fmt.Errorf("%w: this version is stored with another subject, object, rule, author or justification: give the edit version %d", store.ErrVocabularyChanged, m.Version+1)
	case old.Version == m.Version:
		return nil
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE mapping SET valid_to = ? WHERE id = ? AND valid_to IS NULL`, now, m.ID); err != nil {
			return fmt.Errorf("supersede: %w", err)
		}
	}
	var r vocab.Rule
	if m.Rule != nil {
		r = *m.Rule
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mapping (id, version, subject, predicate, object, target_kind, key_template, guess,
		status, author, justification, valid_from) VALUES (?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), ?, 'asserted', ?, ?, ?)`,
		m.ID, m.Version, m.Subject, string(m.Predicate), m.Object, r.TargetKind, r.Key, r.Guess, m.Author, m.Justification, now); err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	return nil
}

// newestMapping is id's highest stored version, or sql.ErrNoRows.
func newestMapping(ctx context.Context, tx *sql.Tx, id string) (vocab.Mapping, error) {
	var m vocab.Mapping
	var pred string
	var kind, key sql.NullString
	var guess bool
	err := tx.QueryRowContext(ctx, `SELECT id, version, subject, predicate, object, target_kind, key_template, guess, author, justification
		FROM mapping WHERE id = ? ORDER BY version DESC LIMIT 1`, id).
		Scan(&m.ID, &m.Version, &m.Subject, &pred, &m.Object, &kind, &key, &guess, &m.Author, &m.Justification)
	if err != nil {
		return m, err
	}
	m.Predicate = vocab.MappingPredicate(pred)
	if m.Predicate == vocab.Derives {
		m.Rule = &vocab.Rule{TargetKind: kind.String, Key: key.String, Guess: guess}
	}
	return m, nil
}

// sameMapping reports whether a and b are one record.
func sameMapping(a, b vocab.Mapping) bool {
	if (a.Rule == nil) != (b.Rule == nil) || a.Rule != nil && *a.Rule != *b.Rule {
		return false
	}
	a.Rule, b.Rule = nil, nil
	return a == b
}
