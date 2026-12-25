# How Bearing works inside

A tour of the running server for someone new to the code. Each section has a
diagram and the packages to read next. The decisions behind it are in
[`docs/adr/`](adr/); the words (observation, record, fact, link) are in
[concepts](spec/concepts.md).

## The big picture

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/server-flow-dark.svg">
  <img src="diagrams/server-flow.svg" alt="Architecture of the Bearing server with a sync traced through it: a schedule or bearing source sync asks the API, which logs a request in the event log; the source's apply worker takes it in order and calls the adapter's Sync over gRPC; the adapter reads the source system and returns a page, which is logged and then ingested into the DuckDB store, the last page closing what the source stopped listing; the worker then signals the matcher, which writes identity links. Webhooks take the same path after the webhook route checks and logs them, and the CLI and MCP read asserted facts through the API.">
</picture>

- **Adapters** (`adapters/*`, `pkg/adapter`) only read a source and turn
  what they see into observations. The server starts each one as its own
  process and talks to it over gRPC on a private Unix socket, or reaches a
  remote one over mutual TLS (each side checks the other's certificate).
- **The event log** (`pkg/store`, `internal/duckstore/eventlog.go`) is the
  server's to-do list. Everything that will change the graph is written there
  first, so nothing is lost if the server stops halfway.
- **Apply workers** (`pkg/server`) take events off the log in order, one
  worker per source, and do the work: call the adapter, then ingest what it
  returned.
- **The store** (`internal/duckstore`, behind `pkg/store` and `pkg/graph`)
  keeps observations, records, identity links and facts, and answers
  questions.
- The numbers trace one sync, 1 to 6; 7 is a webhook joining the same path
  and 8 a question.
- **The matcher** (`pkg/match`) looks for records that describe the same
  thing after each sync and proposes links between them.

## A sync

A sync reads everything a source has, page by page. It starts on a schedule
or when someone runs `bearing source sync`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/sync-dark.svg">
  <img src="diagrams/sync.svg" alt="Sequence of a sync. A SyncRequested event goes into the event log and the apply worker takes it. For each page it calls the adapter's Sync with a cursor, gets observations and the next cursor back and appends the page to the log. It then ingests each page into the store; only the last page carries sync_started, from the adapter's clock, so only then does the store close what the source stopped listing. Last, the worker signals the matcher without waiting, and the matcher writes identity links to the store.">
</picture>

- Pages are logged before they are ingested, so a crash replays them; the
  store skips an observation it already has.
- Only the **last page of a full sync** says "this is everything", and only
  then does the store close what the source stopped listing. Its time comes
  from the adapter's own clock (the earliest observation of the sync).
- Matching runs on its own goroutine, so a slow match never holds up the
  next sync.

Read next: `pkg/server/events.go` (`handleSync`, `handleObservations`),
`pkg/server/apply.go`, `internal/duckstore/ingest.go`.

## A webhook

A source can also push a change as it happens. The server checks the
delivery, logs it and answers at once; the adapter turns it into
observations later.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/webhook-dark.svg">
  <img src="diagrams/webhook.svg" alt="Sequence of a webhook. GitHub posts to /webhooks/{source}. The route checks, in order, a per-peer rate limit, the body size limit, the HMAC signature in constant time and a per-source rate limit, logs the delivery and only then answers 202 Accepted. Later the apply worker takes the event, has the adapter's Handle turn it into observations, appends that page to the log and ingests it into the store.">
</picture>

- **The server owns verification.** The route uses the signature scheme the
  adapter's declaration names and the secret from the server's settings. A
  bad or missing signature and an unknown source get the same `401`, so a
  stranger learns nothing.
- **The adapter never needs the webhook secret.** By the time it sees a
  delivery, the server has checked it and logged it.
- A webhook page is never a full sync, so it doesn't close anything and
  doesn't start matching.

Read next: `pkg/server/ingest.go` (`serve`), `pkg/server/verify.go`,
`pkg/server/events.go` (`handleWebhook`).

## Inside an ingest: records, links and facts

Each `Ingest` call is one transaction: everything in it lands, or nothing
does.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/ingest-dark.svg">
  <img src="diagrams/ingest.svg" alt="Flowchart of one ingest. An observation whose ID was seen before is skipped. Otherwise it is logged in the observation table and its record is found or created by key and aliases. Linked IDs become an asserted same_as link when the source vouches for them and a proposed link, which joins nothing yet, when it does not. Facts are opened, refreshed or closed, and clusters of records joined by asserted links are recomputed.">
</picture>

- A **record** is one thing as one source described it. An **entity** is a
  cluster of records joined by **asserted** `same_as` links; answers are
  about entities.
- A **proposed** link joins nothing until a rule in the settings asserts it
  or a person accepts it (`bearing link accept`; the decision goes through
  the event log). Answers about ownership and dependencies read asserted facts
  only.
- Closing a link splits the cluster again, and every fact stays on the record
  that observed it, so a wrong join can be undone.

Read next: `internal/duckstore/ingest.go`, `links.go`, ADR 7.

## The vocabulary: kinds

Every record has a **kind** (`Person`, `Team`, `Repository`). The kinds, and
the relations and attributes that go with them, are the **vocabulary**
([ADR 10](adr/0010-configured-namespaced-kinds.md)).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/vocabulary-dark.svg">
  <img src="diagrams/vocabulary.svg" alt="A kind tree beside the lifecycle of a kind. Tree: io.k8s:Deployment and io.k8s:StatefulSet, from an adapter's module, each have a broader mapping, from the settings or a person, to com.acme:Workload, from the operator module, which extends Component, from the core module; a question about an upper kind covers the lower ones. Lifecycle, which changes only at a start: an inactive kind is optional and was never in the vocabulary, and its observations are dropped; added, it becomes active, meaning declared by the adapter and in the vocabulary, and its observations are kept; removed, or left out because its adapter did not answer or its module was refused, it becomes retired, its observations are dropped and its old facts still answer, marked as_of; added back, it is active again. Where it is checked, in order: the start refuses a missing required kind and retires a removed one; the adapter host drops and counts observations of kinds that are not active; the applier drops them again, for pages already on the log; the store lets only active kinds close facts.">
</picture>

- **Core kinds** come from the core module, `pkg/vocab/core.yaml`
  ([ADR 13](adr/0013-vocabulary-as-data.md)), and are stored bare:
  `Person`. Config may also write them `core:Person`.
- **Configured kinds** come from the operator module, a pinned and verified
  YAML file in the settings' `vocabulary.operator_module`, written
  `<namespace>:<Kind>`: `com.acme:Workload`. The
  namespace is a reverse domain naming the vocabulary the kind comes from;
  nothing reads meaning from it. Config may refer to a
  kind by a short name, `acme:Workload`, while only one namespace ends in
  `acme`; once a second does, the short name is refused, naming both, unless
  an alias in `vocabulary.aliases` settles it.
- **Adapter terms** come from each adapter's module, which it publishes in
  `Describe`: kinds, relations and attributes in the adapter's own namespace
  (`com.github:Team`), plus the mappings it suggests. The first adapter to
  publish a namespace holds it; another adapter may take it over only when
  the settings pin the namespace to it (`vocabulary.namespaces`). The core's
  and the operator module's namespaces are never an adapter's.
- **Start order.** Bearing starts every configured source's adapter (so its
  secrets must resolve) and asks it to `Describe` itself before it builds the
  vocabulary, since the modules decide it. Then it checks the modules, then
  the declarations, the settings' mappings and the sources' active kinds. A
  source whose adapter does not answer, or whose module is refused (it
  defines core terms, sits in another owner's namespace, or narrows a stored
  term), is logged with the reason and stays idle until the next start; the
  rest of Bearing starts as usual. Settings that name such a module's terms
  (mappings, rules, aliases, half-lives) are held with a warning: not stored,
  not refused, and not ended, so they are in force again once the module is
  back. Pins and aliases of an adapter's namespace resolve only after
  `Describe`, so an alias of a namespace no adapter publishes fails at that
  point, not at the first check.
- **Suggestions** are stored as proposed, under the adapter's name
  (`github/team-is-team`), until a person accepts them.
- **Which kinds can join.** Records of two kinds can be one thing when one
  kind is an ancestor of the other, or when their nearest shared ancestor
  carries identity ([ADR 15](adr/0015-kinds-join-through-an-identity-ancestor.md)). GitHub's `com.github:User` and authentik's
  `io.goauthentik:User` meet at `Person`, so they can be one person. Every
  core kind carries identity; an operator kind does when its term says
  `identity: true`, and an adapter can't set it. The check covers every kind
  in both clusters. Matching and record names read an adapter's predicates through
  `exact_match`, as answers do.
- **A parent** (`extends`) says what a configured kind is a kind of: a
  `com.acme:Service` extending `Component` is a `Component`. A question about a
  kind also covers its descendants, so question 1 about components answers
  for services too. A kind with no parent works for lookups, search and
  history, but never answers the five MVP questions. The store keeps each
  `extends` as a dated `broader` mapping, so a kind can gain, change or lose
  its parent at any start.
- **Mappings** relate terms ([ADR 13](adr/0013-vocabulary-as-data.md)):
  `broader` (a parent, from `extends`, the settings' `mappings` or a person),
  `exact_match` (an adapter's predicate means a core one) and rules. Answers
  read the mappings in force when they are asked, as they read clusters. A
  person reviews proposed ones with `bearing vocab review` and decides with
  `bearing vocab accept|reject|end`; the decision goes through the event log
  like a link decision, and accepting or ending a `broader` recomputes the
  clusters below it in the same transaction. `bearing changes` lists every
  decision. A kind has at most one `broader` in force.
- **Active, inactive, retired.** An adapter declares the kinds it emits, each
  required or `optional`. A kind the vocabulary holds is *active* for that
  source. An optional kind nobody configured is *inactive*: its observations
  are dropped and counted, never rejected. A configured kind the operator later
  removes is *retired*: the store remembers it, so its facts still answer
  (marked `as_of` the retirement) and its observations are dropped like an
  inactive one's. An adapter's kinds are retired the same way when the adapter
  does not answer at a start or its module is refused, until a later start
  loads the module again. Dropping never closes facts: a kind that is off is
  not read as deleted. Adding the kind back un-retires it, and a full sync
  brings its facts up to date.

Where each rule is checked:

| When | What | Where |
| --- | --- | --- |
| Start | The operator module is pinned to a full commit and verified; its names, parents and shapes are valid; a required declared kind exists | `pkg/vocab/operator.go`, `pkg/server/boot` |
| Start | A term only grows: a changed shape, a narrowed domain or range, or a core term the core module dropped refuses the start, naming the term | `Store.SyncVocabulary`, `internal/duckstore/vocabulary.go` |
| Start | An adapter's module holds only its own terms, in a namespace no one else holds (unless pinned to it), and narrows nothing stored; a refused module idles its sources and Bearing boots | `Store.CheckModules`, `internal/duckstore/modules.go`, `pkg/server/boot/modules.go` |
| Start, and each mapping decision | One `broader` per kind, no cycle, every mapping ends at a core or operator term, an `exact_match` has one shape at both ends | `Store.PutMappings`, `Store.DecideMapping`, `internal/duckstore/mapping.go` |
| Each page | Observations of kinds the source does not keep are dropped | `adapter.DropInactive`, `server.StoreApplier` |
| Each page | What is left is validated against the vocabulary | `pkg/model` |
| Each page | A source whose adapter published a module names only that module's terms, at the version it published; a source with no module names no adapter's terms | `server.StoreApplier` |
| Complete sync | Only active kinds close what the source stopped listing | `internal/duckstore/ingest.go` |

A refused start names the kind, predicate or mapping. If an attribute's shape
(type, cardinality, conflict policy) changed, restore the shape or use a new
attribute name. If a domain or range narrowed, add the kind back to it.

Config changes take a restart. The server builds the vocabulary once at start
and hands it to the store, the matcher and the queries; mapping decisions
change what the store and the queries read without one.

Read next: `pkg/model/vocabulary.go`, `pkg/server/boot/assemble.go`.

## A question

The CLI, or any client, asks the API, for example
`GET /v1/owner?ref=github:repo/acme/payments`. The API checks the caller
(the peer's UID on the socket; a bearer token, TLS and rate limits on TCP),
and `pkg/query` reads only asserted facts from the store and answers in JSON
with one fact per statement and every source behind it.

Read next: `pkg/server/api.go`, `pkg/query`, [the API spec](spec/api.md).

## What is planned

The parts on the [roadmap](../ROADMAP.md) plug into the same flow. Dashed
boxes are not built yet.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/server-planned-dark.svg">
  <img src="diagrams/server-planned.svg" alt="Today's flow, adapters to the event log and workers to the DuckDB store to the API, with the matcher writing links, and the planned parts around it: inference reads READMEs and runbooks and sends proposed facts into ingest; search indexes the store for lookups through the API; automation acts on fact changes; a model matcher adds same-or-not judgements to the matcher. Also planned are an HTTP MCP endpoint, OIDC and GraphQL on the API, and attestation of provenance.">
</picture>

- **Inference** reads text (READMEs, runbooks) and sends **proposed** facts,
  with the quoted span as evidence, through ingest like any other page.
  Proposals never become answers on their own.
- **A model matcher** is one more matcher: its judgements feed the same
  proposals a person reviews.
- **Search** and **automation** read the store; neither changes how facts get
  in.

## Where new parts plug in

Bearing grows at two seams, so new sources and stores don't change the
server.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/server-extension-dark.svg">
  <img src="diagrams/server-extension.svg" alt="The two seams where Bearing grows: the AdapterService gRPC contract (Describe, Sync, Handle), which today's GitHub, Authentik and Kubernetes adapters speak and later AWS, PagerDuty and Backstage adapters, sandboxed or remote, will speak too; and the store interface, which DuckDB implements today and Quack or DuckLake could implement for more than one writer. Clients ask the server through the API: the CLI, REST and MCP over stdio today, and an HTTP MCP endpoint, GraphQL and OIDC later.">
</picture>

- **A new source is a new adapter.** It speaks the `AdapterService` gRPC
  contract (`proto/bearing/adapter`), locally or remotely over mutual TLS.
- **A new store implements the store interface** (`pkg/store`,
  `pkg/graph`). DuckDB is the only one today ([ADR 8](adr/0008-ducklake-not-now.md)).
- **New clients ask the same API.**

Open [`diagrams/server-flow.html`](diagrams/server-flow.html) in a browser to
step through the numbered sync above one stage at a time.
