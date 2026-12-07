package duckstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"bearing.example/pkg/graph"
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
// the mapping: editing a mapping is a new version. A rule whose key template
// does not parse is refused too, before anything is stored.
func (s *Store) PutMappings(ctx context.Context, ms []vocab.Mapping, now time.Time) error {
	if err := putMappings(ctx, s.db, ms, graph.Asserted, now); err != nil {
		return fmt.Errorf("duckstore: put mappings: %w", err)
	}
	return nil
}

// PutSuggestions stores the mappings and rules an adapter module suggests,
// proposed until the operator accepts them (ADR 13), with the same version
// rules as PutMappings. Any refusal refuses the whole module: nothing of it
// is written, and the error names the module, so the caller reports it and
// boots without the module's suggestions. A changed body at a stored
// id@version wraps store.ErrVocabularyChanged.
func (s *Store) PutSuggestions(ctx context.Context, module string, ms []vocab.Mapping, now time.Time) error {
	for _, m := range ms {
		if !suggestionID.MatchString(m.ID) {
			// An @ or , would break how fact_source.rule names a version.
			return fmt.Errorf("duckstore: put suggestions: module %s refused: id %q must be lowercase letters, digits, - and _, as a settings id", model.Clip(module), model.Clip(m.ID))
		}
	}
	if err := putMappings(ctx, s.db, ms, graph.Proposed, now); err != nil {
		return fmt.Errorf("duckstore: put suggestions: module %s refused: %w", model.Clip(module), err)
	}
	return nil
}

// suggestionID is the settings' id pattern (pkg/server/boot resourceName).
var suggestionID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// putMappings writes ms with status in one transaction.
func putMappings(ctx context.Context, db *sql.DB, ms []vocab.Mapping, status graph.Status, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, m := range ms {
		if err := putMapping(ctx, tx, m, status, now.UTC()); err != nil {
			return fmt.Errorf("mapping %s@%d: %w", model.Clip(m.ID), m.Version, err)
		}
	}
	return tx.Commit()
}

func putMapping(ctx context.Context, tx *sql.Tx, m vocab.Mapping, status graph.Status, now time.Time) error {
	if m.Rule != nil {
		if _, err := vocab.ParseKey(m.Ref(), m.Rule.Key); err != nil {
			return err
		}
	}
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
		status, author, justification, valid_from) VALUES (?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), ?, ?, ?, ?, ?)`,
		m.ID, m.Version, m.Subject, string(m.Predicate), m.Object, r.TargetKind, r.Key, r.Guess, string(status), m.Author, m.Justification, now); err != nil {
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
