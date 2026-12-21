# 15. Kinds join when their nearest shared ancestor carries identity

Date: 2026-12-21 · Status: proposed

## Context

ADR 10 lets a cluster hold only kinds on one line of descent: a kind and
its ancestors. ADR 13 then gave every adapter kinds of its own, linked to
the core by `broader` mappings. Joining the same thing across two systems
now breaks: `com.github:User` and `io.goauthentik:User` are both `broader`
than `Person`, so they are siblings, off one line, and never join. Five
Acme end-to-end tests fail without a fix (people and teams joined across
GitHub and authentik). PR 355 loosened the rule by reading an adapter kind
as its parent. That also lets any two siblings join, for example two kinds
of one adapter.

A tree-shaped rule asks the wrong question. Whether two records can be one
thing depends on what kind of thing they share, not on where they sit in a
tree. Formal ontology (OntoClean) calls a kind that says what makes two of
its instances the same an *identity-carrying* kind: a person, a team, a
repository. Kinds that only group things ("resource", "workload class")
carry none.

Two needs are also mixed together. Two records of *one* thing (Alice in
GitHub and in authentik) belong in one cluster. Two *related* things (a
Deployment on one cluster and a StatefulSet on another that both run
`payments`) do not: each is its own running workload, and merging them
loses which one is healthy. They should both point at the one `Component`.

| Option | Pros | Cons |
| --- | --- | --- |
| Keep one line of descent | Strict | Cross-system people and teams never join |
| Siblings join through any shared parent (PR 355) | Simple | Removes the guard for any two kinds under one parent |
| Siblings join only across adapters | Covers today's tests | A fixed rule; misses a real same-adapter case, and the reason is "which adapter", not "what thing" |
| **Kinds join when their nearest shared ancestor carries identity** | Says why two kinds may join; set per kind, as data; works for any vocabulary graph | One flag to keep right per kind; a change reclusters |

## Decision

- **A kind may carry identity.** A kind term gains `identity: true` in its
  module. Every core kind carries identity. Operator and adapter kinds do
  not unless their module says so.
- **The join rule.** Two kinds may share a cluster when one is an ancestor
  of the other (today's rule), or when their lowest common ancestor
  carries identity. This replaces ADR 10's "one line of descent" and
  PR 355's anchoring. Examples:
  - `com.github:User` and `io.goauthentik:User`: ancestor `Person`, which
    carries identity, so they may join.
  - `io.k8s:Deployment` and `io.k8s:StatefulSet`: ancestor `Component`,
    which carries identity, so they may join when the evidence says they
    are one thing. An operator who wants them kept apart puts them under an
    operator kind with no identity, such as `com.acme:Workload`.
  - `Team` and `Person`: no shared ancestor, so never.
- **A cluster's kind** is the lowest kind every member reaches: the deeper
  kind on one line, the shared ancestor for siblings. It never depends on
  which record joined first.
- **Computed once per vocabulary.** The registry builds a table of which
  kinds may join which when the vocabulary changes, from the `broader`
  rows in force and the identity flags. The cluster check, matcher
  blocking and person decisions read the table.
- **A change reclusters.** Changing a kind's flag, like a `broader` change
  (ADR 13), recomputes the clusters of that kind and the kinds below it
  in the same transaction, and is listed in Q3. Retired kinds keep their
  flag on their term row, so a down adapter's records stay joined.
- **Same thing versus related things.** Clusters are only for records of
  one thing. Things that belong together without being one (two
  deployments of an application) are linked by relations to a shared
  entity (`realizes` a `Component`), made by a `derives` rule or a matcher
  proposal, never by a cluster join.

## Consequences

- ADR 10 is amended: its line-of-descent rule becomes the rule above.
- PR 355 drops its anchoring for this rule, and `Registry.OneLine` gives
  way to a `Joinable` lookup in `internal/duckstore/{links,decide,read}.go`,
  `pkg/match/run.go`, `pkg/server/apilinks.go` and `pkg/query`.
- The guard still holds where it matters: a join still needs an asserted
  link (an authoritative key or a person), and matchers only propose
  (ADR 7). The flag only widens which pairs evidence may join.
- Operators can tune joins in their own module without code.
- How to find and score candidates across this wider set (graph
  neighbours, embeddings) is a separate question:
  [`docs/plans/matcher-graph-spike.md`](../plans/matcher-graph-spike.md).
