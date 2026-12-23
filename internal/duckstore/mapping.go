package duckstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

// extendsPrefix starts the id of the broader row a kind's extends becomes. A
// settings id holds no ':', so the two never collide.
const extendsPrefix = "extends:"

// PutMappings asserts the mappings the settings hold (ADR 13) at now, in one
// transaction, and ends the settings mappings it no longer finds. A new id
// opens a row, and so does a version boot finds again after it was ended. An
// id stored at the same version with the same record is unchanged, so finding
// it again at the next boot is not a new event. A higher version closes the
// id's open rows at now and opens its own: it supersedes them. Each mapping
// asserted or ended is a settings decision that Q3 lists.
//
// It refuses, wrapping store.ErrVocabularyChanged and naming the mapping: a
// lower version, or the same version with another record (editing a mapping
// is a new version); a version from another author; a mapping that ends at
// an adapter's term; and a set of mappings in force, settings and decided
// alike, that gives a kind two broader terms, makes a cycle, or holds an
// exact_match whose shapes differ. Accepting or ending a broader recomputes,
// in the transaction, the clusters of the records below it.
//
// A suggestion (Mapping.Proposed) is stored proposed, waits for a person's
// decision and is never ended here. A rule whose key template does not
// parse is refused too, before anything is stored.
//
// held are ids of settings mappings boot holds while the module they name is
// refused or absent: they are left as they are, never ended.
func (s *Store) PutMappings(ctx context.Context, ms []vocab.Mapping, now time.Time, held ...string) error {
	now = now.UTC().Truncate(time.Microsecond)
	err := s.vocabTx(ctx, false, store.ErrVocabularyChanged, func(tx *sql.Tx) (*model.Registry, error) {
		found := map[string]bool{}
		for _, id := range held {
			found[id] = true
		}
		for _, m := range ms {
			found[m.ID] = true
			if err := s.putMapping(ctx, tx, m, now); err != nil {
				return nil, fmt.Errorf("mapping %s@%d: %w", model.Clip(m.ID), m.Version, err)
			}
		}
		return nil, s.endDropped(ctx, tx, found, now)
	})
	if err != nil {
		return fmt.Errorf("duckstore: put mappings: %w", err)
	}
	return nil
}

// PutSuggestions stores the mappings and rules adapter suggests, proposed
// until the operator accepts them (ADR 13), with the same version rules as
// PutMappings. adapter is the settings name of the adapter that sent them:
// each is stored as adapter/<id> with adapter as its author, whatever the
// suggestion says, so no suggestion can take a settings id or another
// adapter's. The settings' own author is refused as an adapter.
//
// A suggestion never ends an asserted or settings row: a new version of an
// accepted suggestion waits beside the version in force until a person
// decides on it. Any refusal refuses all of adapter's suggestions: nothing is
// written, and the error names the adapter, so the caller reports it and
// boots without them. A changed body at a stored id@version wraps
// store.ErrVocabularyChanged.
func (s *Store) PutSuggestions(ctx context.Context, adapter string, ms []vocab.Mapping, now time.Time) error {
	refused := func(format string, args ...any) error {
		return fmt.Errorf("duckstore: put suggestions: adapter %s refused: "+format, append([]any{model.Clip(adapter)}, args...)...)
	}
	if !suggestionID.MatchString(adapter) || adapter == vocab.SettingsAuthor {
		return refused("an adapter's name is a settings name other than %s", vocab.SettingsAuthor)
	}
	out := make([]vocab.Mapping, len(ms))
	for i, m := range ms {
		if !suggestionID.MatchString(m.ID) {
			// An @ or , would break how fact_source.rule names a version.
			return refused("id %q must be lowercase letters, digits, - and _, as a settings id", model.Clip(m.ID))
		}
		m.ID, m.Author, m.Proposed = adapter+"/"+m.ID, adapter, true
		out[i] = m
	}
	now = now.UTC().Truncate(time.Microsecond)
	err := s.vocabTx(ctx, false, store.ErrVocabularyChanged, func(tx *sql.Tx) (*model.Registry, error) {
		for _, m := range out {
			if err := s.putMapping(ctx, tx, m, now); err != nil {
				return nil, fmt.Errorf("mapping %s@%d: %w", model.Clip(m.ID), m.Version, err)
			}
		}
		return nil, nil
	})
	if err != nil {
		return refused("%w", err)
	}
	return nil
}

// suggestionID is the settings' id pattern (pkg/server/boot resourceName).
var suggestionID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// putMapping writes one mapping, as PutMappings says.
func (s *Store) putMapping(ctx context.Context, tx *sql.Tx, m vocab.Mapping, now time.Time) error {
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
	case old.Author != m.Author:
		return fmt.Errorf("%w: the id is %s's, and only its author versions it: choose another id", store.ErrVocabularyChanged, model.Clip(old.Author))
	case old.Version > m.Version:
		return fmt.Errorf("%w: version %d is stored, and versions only grow: give the mapping version %d or later", store.ErrVocabularyChanged, old.Version, old.Version+1)
	case old.Version == m.Version && !sameMapping(old.Mapping, m):
		return fmt.Errorf("%w: this version is stored with another subject, object, rule, author or justification: give the edit version %d", store.ErrVocabularyChanged, m.Version+1)
	case old.Version == m.Version && (old.ValidTo.IsZero() || m.Author != vocab.SettingsAuthor):
		return nil // unchanged; or a suggestion decided on, which is not proposed again
	case m.Proposed:
		// A proposal supersedes only proposals: the version in force stays so
		// until a person accepts this one.
		if err := closeProposed(ctx, tx, m, now); err != nil {
			return err
		}
	default:
		if err := closeMapping(ctx, tx, m.ID, now); err != nil {
			return err
		}
	}
	if err := checkEnd(ctx, tx, m, store.ErrVocabularyChanged); err != nil {
		return err
	}
	status := graph.Asserted
	if m.Proposed {
		status = graph.Proposed
	}
	if err := insertMapping(ctx, tx, m, status, now); err != nil {
		return err
	}
	if m.Proposed {
		return nil // a proposal is not a decision
	}
	return s.noteDecision(ctx, tx, "", m, graph.MappingAssert, m.Author, m.Justification, now)
}

// endDropped ends, at now, the open settings mappings that are not in found,
// other than the rows kinds' extends become.
func (s *Store) endDropped(ctx context.Context, tx *sql.Tx, found map[string]bool, now time.Time) error {
	open, err := openMappings(ctx, tx, graph.MappingFilter{})
	if err != nil {
		return err
	}
	for _, r := range open {
		if r.Author != vocab.SettingsAuthor || found[r.ID] || strings.HasPrefix(r.ID, extendsPrefix) {
			continue
		}
		if err := s.endSettingsRow(ctx, tx, r.Mapping, "no longer in the settings", now); err != nil {
			return err
		}
	}
	return nil
}

// endSettingsRow closes a settings row boot no longer finds, as a decision,
// and for a derives rule the facts only it backs (ADR 13).
func (s *Store) endSettingsRow(ctx context.Context, tx *sql.Tx, m vocab.Mapping, why string, now time.Time) error {
	if err := endMapping(ctx, tx, m, now); err != nil {
		return err
	}
	return s.noteDecision(ctx, tx, "", m, graph.MappingEnd, vocab.SettingsAuthor, why, now)
}

// putExtends keeps the broader rows that kinds' extends become (ADR 13): one
// per configured kind of reg with a parent, versioned by the store as the
// parent changes. A kind reg holds with no parent ends its row; a retired
// kind keeps its row, so its stored facts still read their parent.
func (s *Store) putExtends(ctx context.Context, tx *sql.Tx, reg *model.Registry, now time.Time) error {
	for _, k := range reg.Kinds() {
		p := reg.Parent(k)
		if model.Core().Valid(k) {
			continue
		}
		if _, retired := reg.Retired(k); retired {
			continue
		}
		id := extendsPrefix + string(k)
		old, err := newestMapping(ctx, tx, id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("mapping %s: %w", model.Clip(id), err)
		}
		if p == "" {
			if err == nil && old.ValidTo.IsZero() {
				if err := s.endSettingsRow(ctx, tx, old.Mapping, "the kind's definition no longer extends "+old.Object, now); err != nil {
					return fmt.Errorf("mapping %s: %w", model.Clip(id), err)
				}
			}
			continue
		}
		m := vocab.Mapping{
			ID: id, Version: 1, Subject: string(k), Predicate: vocab.Broader, Object: string(p),
			Author: vocab.SettingsAuthor, Justification: "the kind's definition extends " + string(p),
		}
		if err == nil {
			m.Version = old.Version
			if !sameMapping(old.Mapping, m) {
				m.Version++
			}
		}
		if err := s.putMapping(ctx, tx, m, now); err != nil {
			return fmt.Errorf("mapping %s: %w", model.Clip(id), err)
		}
	}
	return nil
}

// checkEnd refuses, wrapping refuse, a mapping that does not end at a core
// or operator term (ADR 13): one whose object's namespace an adapter holds or
// no module does. It also refuses a broader from a core kind: the core module
// sets a core kind's place (issue #351).
func checkEnd(ctx context.Context, tx *sql.Tx, m vocab.Mapping, refuse error) error {
	if m.Predicate == vocab.Broader && model.Core().Valid(model.Kind(m.Subject)) {
		return fmt.Errorf("%w: %s is a core kind, and the core module sets its place: a broader may not re-parent it (issue #351)", refuse, m.Subject)
	}
	ns := namespaceOf(m.Object)
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT owner FROM prefix WHERE namespace = ?`, ns).Scan(&owner)
	switch {
	case errors.Is(err, sql.ErrNoRows) && ns == vocab.CoreNamespace:
		return nil // the core is always loaded, before its prefix row is written
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: %s is in a namespace no module holds, and a mapping ends at a core or operator term", refuse, model.Clip(m.Object))
	case err != nil:
		return fmt.Errorf("prefix: %w", err)
	case owner != ownerCore && owner != ownerOperator:
		return fmt.Errorf("%w: %s is an adapter's term, and a mapping ends at a core or operator term", refuse, model.Clip(m.Object))
	}
	return nil
}

// storedMapping is one stored row.
type storedMapping = graph.MappingRow

const mappingCols = `id, version, subject, predicate, object, target_kind, key_template, guess, author, justification, status, valid_from, valid_to`

// scanMapping reads a row of mappingCols.
func scanMapping(sc scanner) (storedMapping, error) {
	var r storedMapping
	var pred, status string
	var kind, key sql.NullString
	var guess bool
	var to sql.NullTime
	err := sc.Scan(&r.ID, &r.Version, &r.Subject, &pred, &r.Object, &kind, &key, &guess, &r.Author, &r.Justification, &status, &r.ValidFrom, &to)
	r.Predicate, r.Status, r.ValidFrom = vocab.MappingPredicate(pred), graph.Status(status), r.ValidFrom.UTC()
	r.Proposed = r.Status == graph.Proposed
	if to.Valid {
		r.ValidTo = to.Time.UTC()
	}
	if r.Predicate == vocab.Derives {
		r.Rule = &vocab.Rule{TargetKind: kind.String, Key: key.String, Guess: guess}
	}
	return r, err
}

// newestMapping is id's newest row (highest version, then the open one, then
// the latest opened: an accept at the instant a proposal arrived closes the
// proposal and opens a row with the same valid_from), or sql.ErrNoRows.
func newestMapping(ctx context.Context, tx *sql.Tx, id string) (storedMapping, error) {
	return scanMapping(tx.QueryRowContext(ctx, `SELECT `+mappingCols+` FROM mapping WHERE id = ? ORDER BY version DESC, valid_to IS NULL DESC, valid_from DESC LIMIT 1`, id))
}

// openMappings returns the open mapping rows matching f, by id.
func openMappings(ctx context.Context, db querier, f graph.MappingFilter) ([]storedMapping, error) {
	limit := any(nil) // LIMIT NULL is no limit
	if f.Limit > 0 {
		limit = f.Limit
	}
	rows, err := db.QueryContext(ctx, `SELECT `+mappingCols+` FROM mapping WHERE valid_to IS NULL
		AND (? = '' OR id = ?) AND (? = '' OR status = ?) ORDER BY id, version LIMIT ?`, f.ID, f.ID, string(f.Status), string(f.Status), limit)
	if err != nil {
		return nil, fmt.Errorf("mappings: %w", err)
	}
	out, err := collect(rows, scanMapping)
	return out, wrapErr("mappings", err)
}

// Mappings implements graph.Graph.
func (s *Store) Mappings(ctx context.Context, f graph.MappingFilter) ([]graph.MappingRow, error) {
	return read(ctx, s, func(db querier) ([]graph.MappingRow, error) { return openMappings(ctx, db, f) })
}

// endMapping closes m's open asserted row at at, taking a derives rule out of force:
// the facts only its versions back close in the same transaction.
func endMapping(ctx context.Context, tx *sql.Tx, m vocab.Mapping, at time.Time) error {
	// Only what is in force ends: a proposal beside it still waits.
	if _, err := tx.ExecContext(ctx, `UPDATE mapping SET valid_to = ? WHERE id = ? AND valid_to IS NULL AND status = 'asserted'`, at, m.ID); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	if m.Predicate != vocab.Derives || m.Proposed {
		return nil
	}
	if _, err := closeRuleFacts(ctx, tx, m.ID, at); err != nil {
		return fmt.Errorf("close the rule's facts: %w", err)
	}
	return nil
}

// closeProposed closes m's open proposed rows at at.
func closeProposed(ctx context.Context, tx *sql.Tx, m vocab.Mapping, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE mapping SET valid_to = ? WHERE id = ? AND valid_to IS NULL AND status = 'proposed'`, at, m.ID); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	return nil
}

func closeMapping(ctx context.Context, tx *sql.Tx, id string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE mapping SET valid_to = ? WHERE id = ? AND valid_to IS NULL`, at, id); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	return nil
}

func insertMapping(ctx context.Context, tx *sql.Tx, m vocab.Mapping, status graph.Status, at time.Time) error {
	var r vocab.Rule
	if m.Rule != nil {
		r = *m.Rule
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mapping (id, version, subject, predicate, object, target_kind, key_template, guess,
		status, author, justification, valid_from) VALUES (?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), ?, ?, ?, ?, ?)`,
		m.ID, m.Version, m.Subject, string(m.Predicate), m.Object, r.TargetKind, r.Key, r.Guess, string(status), m.Author, m.Justification, at); err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	return nil
}

// noteDecision records a decision on m's version; an empty id is minted.
func (s *Store) noteDecision(ctx context.Context, tx *sql.Tx, id string, m vocab.Mapping, kind graph.MappingDecisionKind, actor, reason string, at time.Time) error {
	if id == "" {
		id = "settings/" + s.newID()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mapping_decision VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, m.ID, m.Version, string(kind), actor, reason, at); err != nil {
		return fmt.Errorf("decision: %w", err)
	}
	return nil
}

// sameMapping reports whether a and b are one record; whether either is
// proposed does not matter.
func sameMapping(a, b vocab.Mapping) bool {
	if (a.Rule == nil) != (b.Rule == nil) || a.Rule != nil && *a.Rule != *b.Rule {
		return false
	}
	a.Rule, b.Rule = nil, nil
	a.Proposed, b.Proposed = false, false
	return a == b
}

// mapped is what the asserted mappings in force say: each kind's broader
// term, and each predicate's exact_match, with the ids that say so.
type mapped struct {
	broader map[model.Kind]model.Kind
	exact   map[string]string
	ids     map[string]string // subject and predicate -> mapping id
	extra   []storedMapping   // a second broader or exact_match for a subject
}

// loadMapped reads the asserted broader and exact_match rows in force.
func loadMapped(ctx context.Context, db querier) (mapped, error) {
	m := mapped{broader: map[model.Kind]model.Kind{}, exact: map[string]string{}, ids: map[string]string{}}
	rows, err := openMappings(ctx, db, graph.MappingFilter{Status: graph.Asserted})
	if err != nil {
		return m, err
	}
	for _, r := range rows {
		switch r.Predicate {
		case vocab.Broader:
			if _, dup := m.broader[model.Kind(r.Subject)]; dup {
				m.extra = append(m.extra, r)
				continue
			}
			m.broader[model.Kind(r.Subject)] = model.Kind(r.Object)
		case vocab.ExactMatch:
			if _, dup := m.exact[r.Subject]; dup {
				m.extra = append(m.extra, r)
				continue
			}
			m.exact[r.Subject] = r.Object
		default:
			continue
		}
		m.ids[string(r.Predicate)+" "+r.Subject] = r.ID
	}
	return m, nil
}

// vocabTx runs fn in a transaction that may change the mappings in force,
// and the booted vocabulary when fn returns one. Then it reads the mappings, checks them (unless it is boot's vocabulary sync,
// which PutMappings follows), recomputes the clusters below every kind whose
// broader term changed, and swaps the live vocabulary as it commits. A
// refusal wraps refuse. A dry run checks and writes nothing.
func (s *Store) vocabTx(ctx context.Context, dryRun bool, refuse error, fn func(*sql.Tx) (*model.Registry, error)) error {
	s.vocabMu.Lock()
	defer s.vocabMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	base, err := fn(tx)
	if err != nil {
		return err
	}
	if base == nil {
		base = s.base
	}
	in, err := loadMapped(ctx, tx)
	if err != nil {
		return err
	}
	// The broader rows decide what moved: a kind's extends is one too, and
	// its parent is in base already, so comparing registries would miss it.
	before := base.WithMappings(s.inForce.broader, s.inForce.exact)
	reg := base.WithMappings(in.broader, in.exact)
	if refuse != nil {
		if err := checkMapped(in, reg, refuse); err != nil {
			return err
		}
	}
	if dryRun {
		return nil
	}
	if err := reclusterBelow(ctx, tx, before, reg, movedKinds(s.inForce.broader, in.broader)); err != nil {
		return err
	}
	// The one connection is this transaction's until it ends, so nothing
	// reads the store between the swap and the commit.
	old, prevBase, prev := s.registry(), s.base, s.inForce
	s.base, s.inForce = base, in
	s.live.Store(reg)
	if err := tx.Commit(); err != nil {
		s.base, s.inForce = prevBase, prev
		s.live.Store(old)
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// checkMapped refuses, wrapping refuse, mappings in force that give a kind a
// second broader term or a cycle, or hold an exact_match whose two ends have
// different shapes under reg. It names the mappings, and for an exact_match,
// the broader mapping it needs first.
func checkMapped(in mapped, reg *model.Registry, refuse error) error {
	for _, r := range in.extra {
		key := string(r.Predicate) + " " + r.Subject
		return fmt.Errorf("%w: %s has two %s mappings in force, %s and %s; a term has at most one: end one first",
			refuse, model.Clip(r.Subject), r.Predicate, model.Clip(in.ids[key]), model.Clip(r.ID))
	}
	for _, k := range slices.Sorted(maps.Keys(in.broader)) {
		seen := map[model.Kind]bool{}
		for p := k; p != ""; p = in.broader[p] {
			if seen[p] {
				return fmt.Errorf("%w: broader mapping %s makes a cycle: %s is below itself", refuse, model.Clip(in.ids["broader "+string(k)]), k)
			}
			seen[p] = true
		}
	}
	for _, sub := range slices.Sorted(maps.Keys(in.exact)) {
		if err := checkShape(reg, sub, in.exact[sub]); err != nil {
			id := in.ids["exact_match "+sub]
			return &shapeError{id: id, err: fmt.Errorf("%w: exact_match mapping %s: %w", refuse, model.Clip(id), err)}
		}
	}
	return nil
}

// shapeError is an exact_match in force that fails its shape check, so a
// decision that caused it can name the mapping to end first.
type shapeError struct {
	id  string
	err error
}

func (e *shapeError) Error() string { return e.err.Error() }
func (e *shapeError) Unwrap() error { return e.err }

// checkShape refuses an exact_match of sub onto obj unless both are
// predicates of one shape and sub's domain and range lie within obj's under
// reg's broader terms (ADR 13). It names the broader mapping that is missing.
func checkShape(reg *model.Registry, sub, obj string) error {
	ps, okS := reg.Predicate(sub)
	po, okO := reg.Predicate(obj)
	switch {
	case !okS || !okO:
		return fmt.Errorf("%s and %s must both be predicates: relate kinds with broader", model.Clip(sub), model.Clip(obj))
	case ps.Relation != po.Relation || ps.Type != po.Type || ps.Cardinality != po.Cardinality || ps.Conflict != po.Conflict:
		return fmt.Errorf("%s and %s have different shapes: relation, type, cardinality and conflict policy must match", sub, obj)
	}
	within := func(side string, mine, theirs []model.Kind) error {
		if theirs == nil {
			return nil
		}
		if mine == nil {
			return fmt.Errorf("%s takes any kind as its %s, and %s only %s", sub, side, obj, kindNames(theirs))
		}
		for _, k := range mine {
			if !reg.InDomain(model.Predicate{Domain: theirs}, k) {
				return fmt.Errorf("%s's %s %s is not within %s's; it needs a mapping %s broader %s first", sub, side, k, obj, k, kindNames(theirs))
			}
		}
		return nil
	}
	if err := within("domain", ps.Domain, po.Domain); err != nil {
		return err
	}
	if ps.Relation {
		return within("range", ps.Range, po.Range)
	}
	return nil
}

// kindNames names kinds for a message: "A", or "one of A, B".
func kindNames(ks []model.Kind) string {
	if len(ks) == 1 {
		return string(ks[0])
	}
	names := make([]string, len(ks))
	for i, k := range ks {
		names[i] = string(k)
	}
	return "one of " + strings.Join(names, ", ")
}

// movedKinds are the kinds whose broader row in force differs between was
// and now; a row appearing or disappearing counts.
func movedKinds(was, now map[model.Kind]model.Kind) []model.Kind {
	var out []model.Kind
	for k, p := range now {
		if q, ok := was[k]; !ok || q != p {
			out = append(out, k)
		}
	}
	for k := range was {
		if _, ok := now[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// reclusterBelow recomputes, with reg, the clusters of every record of a
// moved kind or of a kind below one, under old or reg: which
// kinds may join (ADR 15) reads them.
func reclusterBelow(ctx context.Context, tx *sql.Tx, old, reg *model.Registry, moved []model.Kind) error {
	var kinds []model.Kind
	for _, k := range moved {
		kinds = append(kinds, old.Descendants(k)...)
		kinds = append(kinds, reg.Descendants(k)...)
	}
	if len(kinds) == 0 {
		return nil
	}
	slices.Sort(kinds)
	kinds = slices.Compact(kinds)
	//nolint:gosec // only "?" lists are joined; values are bound
	rows, err := tx.QueryContext(ctx, `SELECT id FROM entity WHERE kind IN (`+placeholders(len(kinds))+`)`, anySlice(kinds)...)
	if err != nil {
		return fmt.Errorf("cluster: %w", err)
	}
	seeds, err := collect(rows, func(sc scanner) (string, error) {
		var id string
		return id, sc.Scan(&id)
	})
	if err != nil {
		return fmt.Errorf("cluster: %w", err)
	}
	_, err = recluster(ctx, tx, reg, seeds)
	return err
}

// matching is preds with the predicates an exact_match in force maps onto
// them: answers read today's mappings (ADR 13).
func (s *Store) matching(preds []string) []string {
	reg := s.registry()
	var out []string
	for _, p := range preds {
		out = append(out, reg.Matching(p)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
