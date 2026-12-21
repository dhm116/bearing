# Spike plan: graph and embedding evidence for joining records

Status: proposed · Date: 2026-12-21 · Branch: `spike/graph-matcher`
(a spike: it is never merged; anything adopted lands through an ADR. This
plan is marked done, with a link to `FINDINGS.md`, when the spike reports.)

## Why

[ADR 15](../adr/0015-kinds-join-through-an-identity-ancestor.md) widens
which kinds may join. It says nothing about which records *should*. Today
that comes from authoritative keys, a person's decision, or ADR 7's
transparent matcher: a weighted score over name similarity, shared members
and email, over candidate pairs blocked by kind and normalized name.

Two kinds of evidence are unused:

- **Graph structure.** Two records that share many neighbours (the same
  repository, owning team, image, on-call schedule) are likely one thing,
  or closely related. Matches can also reinforce each other ("collective"
  entity resolution).
- **Similarity of text and neighbourhood.** Records whose names and
  surroundings are alike, but share no key, are never paired by today's
  blocking.

The spike measures whether either helps, on data we can label, before
anything is built for real.

## Questions

1. Do graph-neighbour features raise precision and recall of proposals over
   the transparent matcher? Candidates: Jaccard and Adamic–Adar over typed
   edges, and personalized PageRank from each record.
2. Do they find the **trail** case ADR 13 left open (payments-api → a
   monitor → a PagerDuty service), where no single pair shares a key?
3. Does similarity-based candidate generation (character n-gram vectors,
   then a learned embedding) raise **candidate recall** without flooding
   reviewers?
4. For related-but-not-the-same things (two deployments of one
   application), does a `realizes` relation to a shared `Component`
   answer Q1, Q4 and Q5 at least as well as joining the workloads would?

## How

Everything runs in Go, against DuckDB `:memory:` and the Acme fakes, with
no network.

- **Data.**
  - `internal/identityeval` already generates labelled sets and reports
    `PrecisionRecall`, `CandidateRecall`, `StaleLag` and `Flapping`. Today
    it generates only `Team` and `Person` records joined by `member_of`, and
    its metrics score only `same_as` pairs.
  - Extend the generated sets:
    - use namespaced adapter kinds with `broader` mappings, so ADR 15's
      rule is exercised;
    - give records at least two other relations (repository, owner,
      image), so neighbour features measure something the members feature
      does not;
    - add the same application as a Deployment on one cluster and a
      StatefulSet on another, teams renamed in one system only, near-miss
      names (`pay`, `payments`, `payment-svc`), and a synthetic trail
      across a monitoring and a paging system.
  - Label every pair as same, related or unrelated. Related pairs keep
    `Same: false` with `Group: "related"`, so the package's complete-labels
    rule holds.
  - Add a precision and recall metric for proposed relations (question 2).
    Answer question 4 with golden answers in `internal/e2e`, which
    needs the two-deployment scenario added to the Acme Kubernetes fake
    too.
  - Reviewer load is the number of candidate or proposed pairs not
    labelled same.
- **E1, neighbour features.** Add Jaccard and Adamic–Adar over typed
  neighbours as features of the transparent matcher. Each feature's
  contribution is kept as evidence, as today. Compare with and without.
- **E2, propagation.** Personalized PageRank (or SimRank on small graphs)
  from each record, used to rank candidates and to score trails. Measure
  question 2, and its cost on the largest generated set.
- **E3, similarity candidates.**
  - First, character trigram vectors of names and descriptions, compared
    by brute-force cosine in Go. This needs no model and no dependency.
  - Then, behind the same interface, embeddings from a local model
    endpoint (the System One/Kev pattern from ADR 7's spike), faked in
    tests.
  - Measure candidate recall and reviewer load. The spike uses brute force
    only: DuckDB's vector extension downloads at install, which tests
    can't do, and any vector search in the store would amend ADR 5.
- **E4, related things.** A `derives` rule (`app` label → `realizes`
  Component) on the two-deployment scenario. Compare the five answers
  against a forced join.

## Rules the spike keeps

- Anything a graph or embedding score finds is a **proposal** with its
  score and features as evidence, never an asserted join (ADR 2, ADR 7).
- Graph features and propagation read only asserted facts and asserted
  links, so Bearing's own proposals never reinforce each other (ADR 7).
- Joins still pass ADR 15's kind rule.
- Only independent observations deposit (ADR 7); a score never reinforces
  itself.
- Tests stay fast and offline. The model endpoint is optional and faked.

## What it produces

- `spike/graph-matcher/FINDINGS.md`: one table per question, against the
  transparent matcher, with precision, recall, candidate recall, reviewer
  load and run time on the generated sets.
- A recommendation for each experiment: adopt, drop, or test again. An
  adoption becomes its own ADR (graph features as matcher features; vector
  search would amend ADR 5).

## Out of scope

- Training a graph neural network.
- An external vector database.
- Promoting proposals without a person.
- Joins across kinds that ADR 15 forbids.

## Who

One Opus implementer on the spike branch. It is a research spike with
judgement calls on features and metrics, and it starts once ADR 15 is
accepted. A data reviewer and the ponytail reviewer read `FINDINGS.md`,
not the spike code.
