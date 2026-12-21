# 15. Kinds join when their nearest shared ancestor carries identity

Date: 2026-12-21 · Status: proposed

## Context

ADR 10 lets a cluster hold only kinds on one line of descent: a kind and
its ancestors. ADR 13 then gave every adapter kinds of its own, linked to
the core by `broader` mappings. Joining one thing across two systems now
breaks: `com.github:User` and `io.goauthentik:User` are both `broader`
than `Person`, so they are siblings, off one line, and never join. PR 355's
end-to-end tests for people and teams joined across GitHub and authentik
fail without a fix. PR 355 loosened the rule by reading an adapter kind as
its parent, which lets any two siblings join.

Whether two records can be one thing depends on what kind of thing they
share, not on where they sit in a tree. Some kinds say what makes two of
their records the same thing: a person, a team, a repository. Call those
**identity-carrying**. Others only group things, such as "account" or
"workload", and say nothing about sameness.

Two needs are also mixed together. Two records of one thing (Alice in
GitHub and in authentik) belong in one cluster. Two related things may or
may not be one. A Deployment on one Kubernetes cluster and a StatefulSet on
another can be the same application deployed two ways, or two running
workloads worth keeping apart. An operator should be able to say which.

| Option | Pros | Cons |
| --- | --- | --- |
| Keep one line of descent | Strict | Cross-system people and teams never join |
| Siblings join through any shared parent (PR 355) | Simple | Removes the guard for any two kinds under one parent |
| Siblings join only across adapters | Covers today's tests | A fixed rule that turns on "which adapter", not "what thing" |
| **Kinds join when their nearest shared ancestor carries identity** | Says why two kinds may join; set as data; works for any vocabulary graph | One more property of a kind; a per-cluster check |

## Decision

- **Identity is part of a kind's shape.** A kind term gains
  `identity: true`, fixed when the term is first stored. It never
  changes: a module that changes it is refused by ADR 13's term check,
  which gains this comparison for kinds. Every core kind carries
  identity. Only the core and operator modules may set it. An adapter
  module that sets it is refused as a module, since adapters never decide
  meaning (ADR 13).
- **Two kinds may join** when one is an ancestor of the other (today's
  rule), or when their lowest common ancestor carries identity.
  - `com.github:User` and `io.goauthentik:User`: ancestor `Person`, which
    carries identity, so they may join.
  - `io.k8s:Deployment` and `io.k8s:StatefulSet` under `Component`: they
    may join, but only through an asserted link. Their key types differ,
    so nothing links them unless an authoritative linked key (ADR 7) or a
    person does. A matcher may propose the pair for review.
  - An operator who wants workloads never joined puts them under an
    operator kind with no identity, such as `com.acme:Workload broader
    Component`.
  - `Team` and `Person` share no ancestor, so never.
- **The check is per cluster.** A link joins two clusters only when every
  kind in one may join every kind in the other. Pairs alone aren't enough:
  a `Component` record linked to both a Deployment and a StatefulSet under
  a `Workload` with no identity must not put those two together. A
  cluster holds few distinct kinds, so this is cheap.
- **A cluster's kind** is the deepest kind on one line with every member:
  the deepest member when all members are on one line, otherwise their
  lowest common ancestor. It never depends on link order.
- **Tuning is a mapping decision.** Operators change which kinds join by
  moving `broader` mappings, which are dated, listed in Q3, and recluster
  in the same transaction (ADR 13). A retired kind keeps its shape and its
  `broader` row, so a down adapter's records stay joined.
- **Related things stay apart unless they are one.** Things that belong
  together without being the same can point at a shared entity instead,
  for example an operator-module relation `realizes` (domain: workload
  kinds, range: `Component`) made by a `derives` rule. The rule renders
  the application's key from a field both workloads carry (an `app` label)
  and leaves the Kubernetes cluster out of it, so both point at one
  `Component`. Choosing that relation is the operator's, not this ADR's.

## Consequences

- ADR 10's line-of-descent rule becomes the rule above. ADR 7's "never
  across kinds" and ADR 13's recompute sentence now read it.
- PR 355 drops its anchoring. `Registry.OneLine` and `Registry.Deeper` give
  way to a per-cluster `Joinable` check and a cluster-kind function, used by
  `internal/duckstore/{links,decide,read}.go`, `pkg/match/run.go`,
  `pkg/query/{answer,links}.go` and `pkg/server/apilinks.go`. Matcher
  blocking (`pkg/match/candidates.go`) pairs siblings the rule allows.
- The guard holds: a join still needs an asserted link, and matchers only
  propose (ADR 7). The rule only widens which pairs evidence may join.
- Which records end up together can depend on which link came first, as
  with `distinct_from` today; `docs/edge-cases.md` records it.
- Finding and scoring candidates across this wider set is a separate
  question: [`docs/plans/matcher-graph-spike.md`](../plans/matcher-graph-spike.md).
