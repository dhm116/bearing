package match

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
)

// Config tunes a Run. Zero fields take the defaults below.
type Config struct {
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Matchers score candidate pairs; nil means []Matcher{Transparent{}}.
	Matchers []Matcher
	// ProposeAt is the score at which a pair becomes a proposal (default 0.6,
	// so an exact name alone qualifies and a near name alone does not).
	ProposeAt float64
	// Floor closes a proposal whose strength falls below it (default 0.1).
	Floor float64
	// ReviewAt puts a proposal at or above this strength in Result.Review
	// (default 0.3).
	ReviewAt float64
	// HalfLife is how fast evidence fades, by the kind of the linked records
	// (default 30 days).
	HalfLife map[model.Kind]time.Duration
	// Rules assert links from key patterns.
	Rules []KeyRule
	// Registry knows the kind hierarchy; nil means model.Core(). Run uses the
	// graph's own instead when it has a Vocabulary method, as the store does.
	Registry *model.Registry
}

const defaultHalfLife = 30 * 24 * time.Hour

func (c Config) withDefaults() Config {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Matchers == nil {
		c.Matchers = []Matcher{Transparent{}}
	}
	if c.ProposeAt == 0 {
		c.ProposeAt = 0.6
	}
	if c.Floor == 0 {
		c.Floor = 0.1
	}
	if c.ReviewAt == 0 {
		c.ReviewAt = 0.3
	}
	return c
}

// halfLife is the setting for k, else the nearest ancestor's, else the default.
func (c Config) halfLife(k model.Kind) time.Duration {
	if len(c.HalfLife) == 0 {
		return defaultHalfLife
	}
	for ; k != ""; k = c.Registry.Parent(k) {
		if h, ok := c.HalfLife[k]; ok {
			return h
		}
	}
	return defaultHalfLife
}

// HalfLifeOf is how fast evidence for records of kind k fades: the setting
// for the kind or its nearest ancestor that has one, else the default.
func (c Config) HalfLifeOf(k model.Kind) time.Duration { return c.halfLife(k) }

// ShortestHalfLife is the fastest any kind's evidence fades: the default
// half-life, or a shorter one set for a kind.
func (c Config) ShortestHalfLife() time.Duration {
	h := defaultHalfLife
	for _, d := range c.HalfLife {
		if d > 0 && d < h {
			h = d
		}
	}
	return h
}

// Result is what one Run did.
type Result struct {
	// Asserted counts the links the rules wrote. Proposed counts the new
	// proposal links a matcher opened; Reinforced the deposits it added to
	// proposals that already existed.
	Asserted, Proposed, Reinforced int
	// Closed counts proposals that decayed below the floor.
	Closed int
	// Review lists open proposals at or above ReviewAt, strongest first. They
	// are never promoted here.
	Review []Reviewable
}

// Reviewable is a proposal waiting for a person, with its working.
type Reviewable struct {
	Link  graph.Link
	Score Score
}

// Validate checks the rules and, once defaults apply, that
// 0 <= Floor < ReviewAt <= ProposeAt <= 1.
func (c Config) Validate() error {
	for _, r := range c.Rules {
		if err := r.validate(); err != nil {
			return fmt.Errorf("match: %w", err)
		}
	}
	d := c.withDefaults()
	if d.Floor < 0 || d.Floor >= d.ReviewAt || d.ReviewAt > d.ProposeAt || d.ProposeAt > 1 {
		return fmt.Errorf("match: scores must satisfy 0 <= floor (%v) < review_at (%v) <= propose_at (%v) <= 1, with unset scores taking their defaults", d.Floor, d.ReviewAt, d.ProposeAt)
	}
	return nil
}

// Run applies the key rules, proposes links for candidate pairs, then closes
// proposals whose evidence has decayed. Running twice on unchanged evidence
// adds nothing the second time.
func Run(ctx context.Context, g IdentityGraph, cfg Config) (Result, error) {
	if err := cfg.Validate(); err != nil {
		return Result{}, err
	}
	cfg = cfg.withDefaults()
	reg := cfg.Registry
	// A store's vocabulary has today's mappings (ADR 13), which put each
	// adapter's kinds under the terms they mean.
	if v, ok := g.(interface{ Vocabulary() *model.Registry }); ok {
		reg = v.Vocabulary()
		cfg.Registry = reg // so half-lives follow the kinds' terms too
	}
	now := cfg.Now()
	recs, err := g.Records(ctx, "")
	if err != nil {
		return Result{}, fmt.Errorf("match: records: %w", err)
	}
	facts, err := g.Facts(ctx, graph.FactFilter{})
	if err != nil {
		return Result{}, fmt.Errorf("match: facts: %w", err)
	}
	links, err := g.Links(ctx, graph.LinkFilter{WithClosed: true})
	if err != nil {
		return Result{}, fmt.Errorf("match: links: %w", err)
	}

	// joined: pairs not worth a new link; last: newest same_as deposit per pair,
	// open or closed, so a closed proposal stays closed on the same evidence.
	joined, known := map[pair]bool{}, map[pair]bool{}
	last := map[pair]graph.Deposit{}
	// undone: when a person last undid their distinct_from for the pair; the
	// matcher judges the pair afresh after that, whatever it proposed before.
	undone := map[pair]time.Time{}
	for _, l := range links {
		p := pairOf(l.A, l.B)
		open := l.ValidTo.IsZero()
		if l.Kind == graph.DistinctFrom && l.Rule == graph.PersonRule && !open {
			undone[p] = laterOf(undone[p], l.ValidTo)
		}
		// known: pairs with an open same_as link, so a deposit reinforces it
		// rather than opening a new one (the store matches open links only).
		if l.Kind == graph.SameAs && open {
			known[p] = true
		}
		if open && (l.Kind == graph.DistinctFrom || l.Status == graph.Asserted) {
			joined[p] = true
		}
		for _, d := range l.Deposits {
			if l.Kind == graph.SameAs && d.At.After(last[p].At) {
				last[p] = d
			}
		}
	}
	skip := func(a, b graph.EntityID) bool { return joined[pairOf(a, b)] }

	var res Result
	var ps []graph.Proposal
	seen := map[pair]bool{}
	for _, r := range cfg.Rules {
		for _, c := range r.apply(recs) {
			p := pairOf(c.A.ID, c.B.ID)
			if skip(c.A.ID, c.B.ID) || seen[p] {
				continue
			}
			seen[p] = true
			ps = append(ps, graph.Proposal{
				A: c.A.ID, B: c.B.ID, Kind: graph.SameAs, Status: graph.Asserted,
				Rule: "rule/" + r.Name, Deposit: graph.Deposit{At: now, Weight: 1},
			})
		}
	}
	res.Asserted = len(ps)

	ev := gather(reg, facts)
	cands := Candidates(reg, recs, ev.Members, func(a, b graph.EntityID) bool { return skip(a, b) || seen[pairOf(a, b)] })
	for _, m := range cfg.Matchers {
		js, err := m.Match(ctx, cands, ev)
		if err != nil {
			return Result{}, fmt.Errorf("match: %s: %w", m.Rule(), err)
		}
		for _, j := range js {
			c := j.Candidate
			f := map[string]float64{"score": j.Score}
			for k, v := range j.Features {
				f[k] = v
			}
			// A deposit needs observations newer than the pair's last one, and
			// then either changed features or a half-life since: a matcher never
			// reinforces its own unchanged judgement.
			// After an undo, earlier deposits no longer count, and the fresh one
			// is dated no earlier than the undo so it counts on the next run.
			at, prev := dated(j, ev), last[pairOf(c.A.ID, c.B.ID)]
			if u := undone[pairOf(c.A.ID, c.B.ID)]; !at.IsZero() && prev.At.Before(u) {
				prev, at = graph.Deposit{}, laterOf(at, u)
			}
			if j.Score < cfg.ProposeAt || at.IsZero() || !at.After(prev.At) ||
				maps.Equal(f, prev.Features) && at.Sub(prev.At) < cfg.halfLife(reg.ClusterKind([]model.Kind{c.A.Kind, c.B.Kind})) {
				continue
			}
			ps = append(ps, graph.Proposal{
				A: c.A.ID, B: c.B.ID, Kind: graph.SameAs, Status: graph.Proposed,
				Rule: m.Rule(), Deposit: graph.Deposit{At: at, Weight: j.Score, Features: f},
			})
			if p := pairOf(c.A.ID, c.B.ID); known[p] {
				res.Reinforced++
			} else {
				known[p] = true
				res.Proposed++
			}
		}
	}
	if len(ps) > 0 {
		if _, err := g.Link(ctx, ps); err != nil {
			return Result{}, fmt.Errorf("match: link: %w", err)
		}
	}

	open, err := g.Links(ctx, graph.LinkFilter{Kind: graph.SameAs, Status: graph.Proposed})
	if err != nil {
		return Result{}, fmt.Errorf("match: open proposals: %w", err)
	}
	kinds := map[graph.EntityID]model.Kind{}
	for _, r := range recs {
		kinds[r.ID] = r.Kind
	}
	for _, l := range open {
		s := ScoreOf(l.Deposits, now, cfg.halfLife(reg.ClusterKind([]model.Kind{kinds[l.A], kinds[l.B]})))
		switch {
		case s.Strength < cfg.Floor:
			if err := g.CloseLink(ctx, l.ID, now); err != nil {
				return Result{}, fmt.Errorf("match: close link %s: %w", l.ID, err)
			}
			res.Closed++
		case s.Strength >= cfg.ReviewAt:
			res.Review = append(res.Review, Reviewable{l, s})
		}
	}
	slices.SortStableFunc(res.Review, func(x, y Reviewable) int {
		switch {
		case x.Score.Strength > y.Score.Strength:
			return -1
		case x.Score.Strength < y.Score.Strength:
			return 1
		}
		return 0
	})
	return res, nil
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
