# Edge cases

Cases found during work or review that were deliberately left for later,
so the common case could ship. Add one when a fix would cost more than it's
worth now. Remove it when it's fixed, naming the PR in the commit.

Each entry:

```markdown
## Short name

- **Found in:** PR or issue link
- **Area:** package or feature
- **Example:** a concrete input or sequence that triggers it
- **Impact:** what goes wrong, and how often it's likely to happen
- **Proposed fix:** the approach, and anything already known about it
```

## An adapter that does not answer at start publishes no module

- **Found in:** stream A, adapter modules (`pkg/server/boot/assemble.go`)
- **Area:** vocabulary, adapters
- **Example:** a remote GitHub adapter is restarting when Bearing starts, or
  a local one fails to start. Its `Describe` fails, so `com.github` is not
  loaded.
- **Impact:** its sources stay idle, with a warning, until Bearing restarts;
  settings naming its terms are held. Before modules, the first sync retried
  the `Describe`. While it is absent, its kinds are retired: their facts stay
  open, and answers show them `as_of` the start that found it missing.
- **Proposed fix:** load the stored terms of the adapter's namespace (the
  term table keeps them) when its `Describe` fails, and take the module on the
  first sync that reaches it.

## Sources of one adapter on different module versions

- **Found in:** stream A, adapter modules (`pkg/server/boot/modules.go`)
- **Area:** vocabulary
- **Example:** two remote GitHub adapters, one at module 0.3.0 and one at
  0.4.0, serve two sources.
- **Impact:** the start takes every term either publishes, and the prefix row
  records the first source's version. Each source is still held to its own
  version at ingest. Rare: it needs two builds of one adapter at once.
- **Proposed fix:** record the highest version, once versions are compared
  as versions rather than text.

## A record's name reads the mappings in force when it is observed

- **Found in:** stream A, GitHub and authentik on their own terms (`internal/duckstore/ingest.go`)
- **Area:** vocabulary, identity
- **Example:** an adapter's `com.example:name` becomes an `exact_match` of
  `name` by a decision after its records were stored.
- **Impact:** those records keep the last segment of their key as their name,
  and `com.example:name` stays a fact, until each is observed again. The demo
  asserts its mappings at the first start, so it never sees this.
- **Proposed fix:** when an `exact_match` onto `name` is accepted, rename the
  records of the subject's facts in the same transaction.

## An edited settings mapping waits while its module is absent

- **Found in:** PR 353 review, round 2 (`pkg/server/boot/settings.go`)
- **Area:** vocabulary
- **Example:** an operator raises `github-team` to version 2 while the GitHub
  adapter is down at start.
- **Impact:** a held mapping is left as stored, so version 1 stays in force
  until a start finds the module again and asserts version 2.
- **Proposed fix:** none needed unless it confuses someone; the warning names
  the held mapping.

## Adapters start before boot knows they run

- **Found in:** PR 353 review (`pkg/server/boot/assemble.go`)
- **Area:** secrets, adapters
- **Example:** a source whose adapter's module is later refused, or that has
  no active kinds, still has its adapter started, with its secrets, to answer
  `Describe`.
- **Impact:** the adapter holds its source's secrets for the few moments
  until boot closes it. It never syncs.
- **Proposed fix:** a `Describe` that runs before secrets are handed over,
  once the protocol has a way to give them later.

## Two sources of one generic adapter with different mappings

- **Found in:** PR 353 review (`pkg/server/boot/modules.go`)
- **Area:** vocabulary, generic adapter
- **Example:** two Sources run the `openapi` adapter entry, one with a
  PagerDuty mapping and one with a Datadog mapping.
- **Impact:** a namespace belongs to an adapter, so the second module, in
  another namespace, is refused and its source idles.
- **Proposed fix:** one `adapters` entry per mapping, or key a generic
  adapter's namespace by its mapping as well as its name.

## Old pages after an adapter's module version changes

- **Found in:** PR 353 review (`pkg/server/apply.go`)
- **Area:** ingest
- **Example:** a remote adapter is upgraded from module 0.3.0 to 0.4.0
  while pages it sent at 0.3.0 wait on the event log, or during a rolling
  upgrade.
- **Impact:** those pages name another version than the one published at
  start, are refused, and are dead-lettered; the next complete sync replaces
  them.
- **Proposed fix:** accept a version whose terms are a subset of the
  published module's, once versions are compared.

## Suggestions an adapter stops sending

- **Found in:** PR 353 review (`internal/duckstore/mapping.go`)
- **Area:** vocabulary
- **Example:** an adapter's new build drops a suggestion it sent before.
- **Impact:** the proposal stays in `bearing vocab review` until a person
  rejects it.
- **Proposed fix:** close, at start, the open proposals of an adapter that
  its module no longer suggests.

## The mappings list has no truncation flag

- **Found in:** PR 353 review (`GET /v1/vocab/mappings`, `bearing vocab review`)
- **Area:** API, CLI
- **Example:** more than 1,000 open mappings.
- **Impact:** the answer stops at `limit` without saying so, and the CLI has
  no `--limit`.
- **Proposed fix:** a `truncated` field, as other limited answers have, and
  a `--limit` flag.

## Keys of different kinds in one observation

- **Found in:** step 2 ingest (`internal/duckstore/ingest.go`)
- **Area:** identity
- **Example:** an observation's primary key `a:x/2` is bound to a Team and its alias `a:x/1` to a Component.
- **Impact:** no merge; the primary key's entity is used and the other key stays where it is, silently. Rare: needs a source to reuse an ID across kinds.
- **Proposed fix:** count conflicts in `IngestResult`, or record a proposed `distinct_from` fact for review.

## Stale entity names

- **Found in:** step 2 ingest
- **Area:** identity
- **Example:** an observation older than the last one renames the entity back.
- **Impact:** a wrong display name until the next observation. Answers are unaffected.
- **Proposed fix:** keep the name's observed time and skip older names.

## linked_ids_complete is ignored

- **Found in:** step 2 ingest; still true after ADR 7 (linked IDs now open `same_as` links, not merges)
- **Area:** identity
- **Example:** a GitHub user unlinks an email; the next observation sends the remaining `linked_ids` with `linked_ids_complete`, but the link to the old email stays open.
- **Impact:** an asserted link the source withdrew keeps two records joined until someone closes it. A proposed one decays.
- **Proposed fix:** when `linked_ids_complete` is set, close this source's `linked_ids` links to keys no longer listed.

## Claims with valid_to before valid_from

- **Found in:** step 2 ingest
- **Area:** facts
- **Example:** an adapter sends a relation whose `valid_to` is earlier than its `valid_from`.
- **Impact:** an empty interval is stored as given.
- **Proposed fix:** reject it in `pkg/model` validation.

## Evidence keeps one prefix per fact, so a back-edge can be lost

- **Found in:** PR #318 review (`internal/duckstore/evidence.go`)
- **Area:** dependency evidence (`graph.Evidence`)
- **Example:** `S->D`, `S->E`, `D->X`, `E->X`, `X->C`, `C->D` from S. `X->C` keeps one prefix (say through D), and `C->D` then returns to D's cluster, so the `C->D` claim is dropped although the path through E allows it.
- **Impact:** a claim can be missing in graphs with several routes into a cycle; rare in practice.
- **Proposed fix:** drop the per-path cluster rule and rely on each fact being claimed once for termination. Evidence then no longer matches Walk, which hides a fact that returns to a cluster on its path.

## Walk on dense graphs, and edges that close a cycle

- **Found in:** step 2 reads (`internal/duckstore/read.go`)
- **Area:** dependency walks
- **Example:** layered services where each depends on every service in the next layer; or `api -> ledger -> db -> ledger`, where `db -> ledger` is not returned.
- **Impact:** the recursive CTE enumerates paths, so time can grow quickly on dense graphs; a cycle's closing edge is hidden.
- **Proposed fix:** walk level by level with a visited set, and emit edges to visited entities without expanding them.

## Large IN lists in reads

- **Found in:** step 2 reads
- **Area:** reads
- **Example:** loading sources for tens of thousands of facts in one call.
- **Impact:** very long `IN (?, ?, …)` lists.
- **Proposed fix:** pass one list parameter and use `list_contains`, or a temporary table.

## Find scans every name and key

- **Found in:** step 2 reads
- **Area:** search
- **Example:** `Find` computes Jaro-Winkler similarity for every row.
- **Impact:** fine at MVP sizes; slow at hundreds of thousands of entities.
- **Proposed fix:** prefilter by prefix or trigram before scoring.

## Event log trim and read at scale

- **Found in:** step 2 event log (`internal/duckstore/eventlog.go`)
- **Area:** event log
- **Example:** thousands of partitions; or a read of 1,000 events of 8 MiB each.
- **Impact:** Trim runs one query per group per partition; Read may buffer more rows than the 32 MiB it returns.
- **Proposed fix:** one grouped query over `event_commit` for Trim; page the Read query.

## Slow adapter starts hold the source's lock

- **Found in:** step 3 host
- **Area:** adapters
- **Example:** an adapter takes 8 s to answer `Describe` after a restart.
- **Impact:** calls to that source wait up to 10 s, ignoring their own context.
- **Proposed fix:** start the process outside the lock and let callers wait on their context.

## Long socket paths

- **Found in:** step 3 host
- **Area:** adapters
- **Example:** a long source name under macOS's long `TMPDIR` exceeds the 103-byte socket path limit.
- **Impact:** `Start` refuses with a clear error.
- **Proposed fix:** hash long names, or use a shorter base directory.

## Remote adapters retry without backoff

- **Found in:** step 3 host
- **Area:** adapters
- **Example:** a remote adapter is down for an hour.
- **Impact:** each scheduled call dials again at once; no backoff between failures.
- **Proposed fix:** the restart backoff local adapters use, applied to dials.

## Manifest parsing limits

- **Found in:** step 3 GitHub (`adapters/github/manifests.go`)
- **Area:** language versions
- **Example:** `go 1.22rc1`; `project.requires-python` as a dotted key outside `[project]`; manifests in a monorepo's subdirectories; a push that only changes a manifest.
- **Impact:** pre-releases order wrongly, the dotted key and subdirectories are missed, and `runtime` refreshes only at the next sync.
- **Proposed fix:** `golang.org/x/mod/semver`, a TOML parser, reading known subdirectories, and refreshing on pushes that touch manifests.
- **Also:** the query layer reads Go pre-releases such as `1.22rc1` as unknown (listed under `unknown`, never guessed), so a service on a release candidate is not reported as below 1.22 even when it is.

## Stores synced before per-declaration runtime facts

- **Found in:** q2 runtimes (`internal/duckstore`)
- **Area:** store
- **Example:** a store synced before this change holds one list-valued `runtime` fact per repository.
- **Impact:** the query skips those facts until the next sync closes them and opens one fact per declaration. No such store exists yet.
- **Proposed fix:** none needed unless one turns up; a one-off SQL close would also do.

## Runtime declarations cite the wrong evidence URL

- **Found in:** q2 runtimes (`adapters/github/github.go`)
- **Area:** adapters
- **Example:** `payments-api` declares Go 1.21 in `go.mod`; the `runtime` fact's source evidence URL is the observation's (the CODEOWNERS file's), not `go.mod`'s.
- **Impact:** a reader following the evidence of a runtime answer lands on the wrong file. The declaration's `file` field names the manifest, but the link does not.
- **Proposed fix:** have the GitHub adapter set the evidence URL per manifest (one observation per manifest, or an evidence URL on each declaration).

## Kubernetes adapter limits

- **Found in:** step 3 Kubernetes (`adapters/kubernetes`)
- **Area:** Kubernetes
- **Example:** team labels in mixed case; a repository annotation like `TODO`; several `ghcr.io` images; objects created or deleted mid-sync; other registries.
- **Impact:** label values are used as written; a bad annotation silently falls back to the image; the first image wins; a sync can see a half-changed list; only `ghcr.io` images hint at a repository.
- **Proposed fix:** normalize label values; report bad annotations; consistent reads with `resourceVersion`; a configurable registry-to-repository mapping.

## Kubernetes dependencies the adapter can't see

- **Found in:** step 3 dependencies (`adapters/kubernetes`)
- **Area:** dependencies
- **Example:** `DATABASE_URL` in a ConfigMap (`envFrom`) or a Secret (`valueFrom`); an `ExternalName` Service pointing at RDS; `postgres-0.postgres.billing` (a StatefulSet pod's DNS name); a non-default cluster domain; references into an excluded namespace; init containers and command-line arguments.
- **Impact:** those dependencies are missing; external databases and managed services never appear.
- **Proposed fix:** read ConfigMap values the same way (never Secrets); emit `ExternalName` targets as `CloudResource`s; match pod DNS names and a configured cluster domain.

## Broad Service selectors

- **Found in:** step 3 dependencies
- **Area:** dependencies
- **Example:** a Service selecting `app: billing` also matches a second workload carrying that label.
- **Impact:** a false `depends_on` to every workload the selector matches.
- **Proposed fix:** prefer the workload whose labels match the selector most exactly, or propose rather than assert when several match.

## The Kubernetes sync lists workloads twice

- **Found in:** step 3 dependencies
- **Area:** Kubernetes
- **Example:** a cluster with thousands of workloads and Services.
- **Impact:** an index pass and an emit pass double workload list requests, and the index travels in the sync cursor, which grows with the cluster.
- **Proposed fix:** keep the index in the adapter process between pages, or read Services and workloads into one pass per namespace.

## Qualifiers after a merge

- **Found in:** step 3 qualifiers (`internal/duckstore`)
- **Area:** facts
- **Example:** two merged entities both held `depends_on ledger`, with different ports.
- **Impact:** the surviving fact keeps the oldest copy's qualifiers, not the newest. Numbers read back as floats.
- **Proposed fix:** take the newest source's qualifiers when collapsing, as the query layer does when folding.

## Reverse alias fold

- **Found in:** identity review (`internal/duckstore/ingest.go`, `resolve`)
- **Area:** identity
- **Example:** record A (a Team) lists `x:team/1` as an alias. Later a source observes `x:team/1` as a primary key.
- **Impact:** the new observation lands on A, because a key already bound to a record is never moved. It is order-dependent and cannot be undone. No adapter emits this today.
- **Proposed fix:** make a new record for the primary key and open an asserted `shared_key` link to A. This needs a decision on whether the key binding moves.

## Observation IDs collide across sources

- **Found in:** identity review (`pkg/model/model.go`)
- **Area:** ingest
- **Example:** two sources observe `x:repo/1` at the same instant; the ID is `key@time`.
- **Impact:** the second observation is dropped as a duplicate, with its facts and sources. Rare: needs the same key and the same timestamp.
- **Proposed fix:** put the source in the ID (`source/key@time`).

## Aliases never move

- **Found in:** identity review
- **Area:** identity
- **Example:** team `@acme/old` is renamed `@acme/new`, and a new team takes the name `@acme/old`. CODEOWNERS lines with `@acme/old` still resolve to the renamed team.
- **Impact:** owner answers name the wrong team until the alias is dropped from the first record.
- **Proposed fix:** when a new primary key claims a name that is another record's alias, propose a `distinct_from` link and let the claim win once the old record stops listing it.

## Ingest cost per observation

- **Found in:** identity review
- **Area:** store
- **Example:** an hourly sync of a large org: tens of thousands of observations.
- **Impact:** about 8 ms per observation (about 0.4 ms per DuckDB statement), so 50,000 observations take about 7 minutes.
- **Proposed fix:** batch statements (one insert per table per page, not per observation) before big orgs sync hourly.

## The API's TLS certificate is read once

- **Found in:** security review (`pkg/server/apilisten.go`)
- **Area:** TLS
- **Example:** the API certificate is renewed on disk.
- **Impact:** the server keeps the old one until restarted, so an expired certificate needs a restart. (Remote adapter certificates are reloaded, `pkg/adapter/tls.go`.)
- **Proposed fix:** a `GetCertificate` callback that re-reads the files when they change.

## Kubernetes Secret mounts are group-readable by default

- **Found in:** security review (`pkg/server/boot/assemble.go`, `checkTLSFiles`)
- **Area:** deployment
- **Example:** a Secret volume's `defaultMode` is 0644, so a mounted adapter key is readable by others.
- **Impact:** `Dial` refuses the key until the volume sets `defaultMode: 0400`. The failure is loud, but the operator has to know why.
- **Proposed fix:** say it in the operations doc, with a manifest snippet.

## Refused TLS handshakes are logged at Debug only

- **Found in:** security review (`pkg/server/apilisten.go`, `newHTTPServer`)
- **Area:** API
- **Example:** a scanner opens connections and fails the TLS handshake over and over.
- **Impact:** the handshake error goes to the Debug log, not to Info or a metric, so nobody sees a scan. The log is not flooded either, and the per-peer connection caps already bound the cost, so there is no rate-limit worry now.
- **Proposed fix:** if scans matter, count refused handshakes in a metric (never labelled with the peer).

## Remote adapter trust and protocol limits

- **Found in:** security review
- **Area:** adapters
- **Example:** (a) a remote adapter in a Kubernetes cluster is trusted through its own CA file only; the cluster CA and service accounts are not used; (b) there is a short window between creating a local adapter's socket and setting its mode (the directory is already 0700); (c) a webhook is replayed after the log's retention has dropped its first copy; (d) the API is HTTP/1.1 only, and this is not tested against every client.
- **Impact:** (a) operators manage CAs by hand; (b) none while the directory stays private; (c) the replay is applied again; (d) unknown.
- **Proposed fix:** (a) accept the cluster CA; (b) set the umask around `Listen`; (c) keep delivery IDs longer than events; (d) test the clients that matter.

## Related makes one query per step

- **Found in:** security review (`pkg/query/query.go`)
- **Area:** queries
- **Example:** `related` at depth 5 on a service with many dependencies.
- **Impact:** one `Entity` query for each distinct entity the walk reaches (N+1; repeats are cached). It is bounded by the slow-read cap and the 15 s deadline, but it is slow on a wide walk.
- **Proposed fix:** load all the entities a walk names in one query.

## Pages can go stale during a long sync

- **Found in:** sync review (`pkg/server/events.go`)
- **Area:** sync
- **Example:** an adapter pages a large org over several minutes; a repository changes between page 1 and page 9.
- **Impact:** the sync mixes times, and a late page can show an older state than an earlier page. The next sync fixes it.
- **Proposed fix:** have the adapter report one `sync_started` time and skip items changed after it, or read from a consistent snapshot where the source has one.

## Deposits mixing rules on one link

- **Found in:** matcher review (`internal/duckstore/links.go`, `upsertLink`)
- **Area:** identity
- **Example:** a key rule and the name matcher both support the same pair of records.
- **Impact:** a pair has one open `same_as` link, so both rules' deposits go on it and are scored together. The link's `rule` is the one that opened it (or the one that promoted it to asserted), so the rule name does not say who did most of the work.
- **Proposed fix:** keep the rule on each deposit, and show it in the link's evidence.

## Concurrent DuckDB queries crash the process

- **Found in:** step 4 (a `pkg/server` test under load)
- **Area:** store
- **Example:** an event-log read (`Partitions`) while a worker commits an offset in a write transaction on the same store; SIGSEGV inside `duckdb_execute_pending` (duckdb-go v2.10506.0), about 1 in 20 race-detector runs of the server tests, on the commit before step 4 as well.
- **Impact:** the whole server process dies. Worked around by limiting the store to one connection (`internal/duckstore/duckstore.go`): no crash in 20 runs, but every query now waits for the one before it, so a long sync write delays API reads.
- **Proposed fix:** reproduce outside Bearing (two goroutines, one database, a read during a write transaction, with and without context cancellation) to tell DuckDB from the driver's interrupt handling; report upstream; then restore a pool, or keep one writer connection and a pool of readers.
- **Tried:** the duckdb-go 2.0 preview (v2.20000.0-6.preview, the newest, from 2026-08-28) with the pool restored crashed in 2 of 40 race-detector runs of the server tests; the current driver with the pool crashed in 0 of 40 on the same quiet machine, 1 of 20 earlier, and 12 of 20 under heavy load. The crash depends on load and timing; the preview doesn't fix it.
- **See also:** [ADR 8](adr/0008-ducklake-not-now.md) keeps the single connection. Its DuckLake spike saw no crash in 13 runs, which hints the bug is in DuckDB's storage layer, but proves nothing.

## A rule or ingest can push a record out of its cluster

- **Found in:** link review, round 2 (`internal/duckstore/links.go`, `recluster`)
- **Area:** identity
- **Example:** a person joins A and B, then splits B from C. A key rule later asserts A ~ C with evidence older than the join. Clustering takes links oldest first, so A ~ C wins, and A ~ B is then blocked by B's `distinct_from` against C: B leaves A's cluster.
- **Impact:** B's answers change and nothing records why; the person's join is still open but no longer holds. A person's join, accept or undo of a `distinct_from` is refused when it would do this, but `Link`, `CloseLink` and `Ingest` are not: closing a link can change which of the remaining links wins, as undoing a `distinct_from` can.
- **Proposed fix:** have `Link`, `CloseLink` and `Ingest` compare cluster membership before and after, as `Decide` does, and put a link that would push a record out on the review queue instead of asserting it; or order clustering by when a link became asserted rather than when it opened.

## Processes running as the service user can decide links

- **Found in:** link review, round 2 (`pkg/server/apilisten.go`, C-API-8)
- **Area:** security
- **Example:** a local adapter (same UID as the server) double-forks a process that re-parents to init and connects to the API socket.
- **Impact:** the socket admits it as an administrator and, with `api.link_decisions: socket`, it can join or split records. The server refuses its own descendants by PID (Linux and macOS), but a detached one is no longer a descendant. macOS widens this a little: an ancestor that is still exiting already reads as gone, and the peer's PID is the last process to use its socket, so an adapter can hand a connected socket to a detached process.
- **Proposed fix:** run local adapters under their own UID (`SysProcAttr.Credential`), so the socket's UID check refuses them outright. A cheaper partial fix is to make the server a child subreaper (`PR_SET_CHILD_SUBREAPER`), so a detached process is re-parented to the server and stays its descendant.

## A bad CI cache entry can outlive its revert

- **Found in:** [issue 322](https://github.com/dhm116/bearing/issues/322) (the threat model's CI section)
- **Area:** CI (`.github/workflows`)
- **Example:** a merged change, or a compromised dependency or action, runs on `main` and edits a cached file. The change is then reverted.
- **Impact:** `ci.yml` restores its Go module, build and lint caches by key prefix and saves them again, so the edit can ride into later runs. `bin/tools` and the Pages job's `setup-go` cache match one exact key, so a bad entry is used until that key changes. A pull request cannot plant one: its runs cannot write `main`'s caches.
- **Proposed fix:** merge the revert and merge nothing else until this is done. Let the runs on `main` finish, run `gh cache delete --all`, then run Pages again by hand.

## Role history is not versioned

- **Found in:** owner-people review (`internal/duckstore/ingest.go`, `refresh`)
- **Area:** store
- **Example:** Jane is promoted from `member` to `maintainer`; the `member_of` fact is refreshed in place with the new role.
- **Impact:** a role lives in the fact's qualifiers, so `--as-of` and `changes` show today's role for any past time, and the promotion is not a change.
- **Proposed fix:** close the fact and open a new one when a qualifier that matters (role) changes, so the history keeps both.

## A deleted described record keeps naming its cluster

- **Found in:** owner-people review (`internal/duckstore/read.go`, `entities`)
- **Area:** store
- **Example:** a cluster is named by its oldest record with a kind and a name; that source deletes the record, or the person is renamed there.
- **Impact:** the cluster keeps the old name while any record of it remains, even if newer records carry the current name.
- **Proposed fix:** name a cluster from records that still exist and are current, with source precedence.

## As-of answers list sources observed after the as-of time

- **Found in:** owner-people review (`internal/duckstore/read.go`, fact sources)
- **Area:** store
- **Example:** `owner --as-of` a date in March for a fact that a later sync in June observed again.
- **Impact:** the answer's values are right for March, but its sources and observed times include the June observation. Pre-existing.
- **Proposed fix:** limit the sources of an as-of answer to observations recorded at or before the as-of time (or label the later ones).

## An abstract record linked to two kinds that can't share a cluster

- **Found in:** [ADR 10](adr/0010-configured-namespaced-kinds.md) review ([dhm116/bearing#301](https://github.com/dhm116/bearing/pull/301))
- **Area:** identity
- **Example:** a Vault record of a parent kind (say a principal) has asserted `same_as` links to `ana` (a Person) and to `payments` (a Team).
- **Impact:** the cluster takes whichever link is older (`internal/duckstore/links.go`, oldest first) and silently skips the other; if the older link closes, the record moves to the other side. Records without a kind already behave this way. Needs an adapter that emits parent kinds.
- **Proposed fix:** show skipped asserted links as conflicts in `Links`, for review.

## A kind enabled later starts its history late

- **Found in:** [ADR 10](adr/0010-configured-namespaced-kinds.md) review ([dhm116/bearing#301](https://github.com/dhm116/bearing/pull/301))
- **Area:** ingest
- **Example:** an operator enables `systemd.Service` a month after the adapter started; until then its observations were dropped.
- **Impact:** after the next full sync its facts open at the sync time, not when they began, and a webhook-only source can't backfill at all.
- **Proposed fix:** accept and document it, or keep dropped pages so they can be replayed once the kind is enabled.

## A cluster of a retired-kind record and an active one labels every fact as_of

- **Found in:** [#310](https://github.com/dhm116/bearing/pull/310) review (`pkg/query`, `labeler.fact`)
- **Area:** query
- **Example:** a Vault `com.acme:Api` record (kind retired) shares a cluster with an active `io.k8s:Service` record through `same_as`; the cluster's kind is its deepest, so it reads as the retired one.
- **Impact:** every fact of the cluster, including ones the active record's source keeps current, carries `as_of` the retirement time, which understates how fresh they are.
- **Proposed fix:** label only facts whose sending record has a retired kind, not facts of the whole cluster.

## Adapter-declared attributes are any-kind on purpose

- **Found in:** [ADR 10](adr/0010-configured-namespaced-kinds.md) review (stream B, `pkg/server/boot/assemble.go`)
- **Area:** vocabulary
- **Example:** the GitHub adapter declares `zone` on Team. A Person observation carrying `zone` is accepted, because a declared attribute has no domain.
- **Impact:** the shape (type, cardinality) is checked, the kind is not. Declarations carry no per-kind domain, and facts carry no kind, so a stray attribute lands on whichever kind sent it.
- **Proposed fix:** if it matters, give declared attributes a domain of the kinds that declare them, and refuse an observation that sends one elsewhere.

## An adapter unreachable at boot skips the emits check

- **Found in:** [ADR 10](adr/0010-configured-namespaced-kinds.md) review (stream B, `checkProtocols`)
- **Area:** boot
- **Example:** a remote adapter is down when the server starts; its `Describe` fails, so `emits` is never compared with its declaration.
- **Impact:** the server starts, and an adapter that emits an undeclared kind is only caught when its observations are rejected on ingest.
- **Proposed fix:** repeat the emits check on the first sync's `Describe`, and refuse that sync.

## A source dropped for no active kinds reports "unknown source" when synced by name

- **Found in:** [ADR 10](adr/0010-configured-namespaced-kinds.md) review (stream B, `Assemble`)
- **Area:** boot, API
- **Example:** `bearing source sync` for a source whose adapter declares only optional kinds, none enabled.
- **Impact:** the source is not registered with the server, so the answer says the source is unknown instead of that it has no active kinds. The start log names the cause once.
- **Proposed fix:** keep such a source registered but paused, and answer "no active kinds" with the kind to enable.

## The API join check reads the registry at one moment

- **Found in:** [dhm116/bearing#308](https://github.com/dhm116/bearing/pull/308) review (`pkg/server/apilinks.go`)
- **Area:** API, identity
- **Example:** a person asks to join two records. The API checks that their clusters' kinds can join and accepts; before the worker applies the decision, a sync gives one record a kind that can't.
- **Impact:** the store refuses the join when it applies it, and because applying is asynchronous the decision is dead-lettered, not answered to the person who made it. Rare: a record's kind seldom changes.
- **Proposed fix:** accept it, or report a dead-lettered decision back through the link's status.

## A removed adapter's attribute shape outlives it

- **Found in:** [#316](https://github.com/dhm116/bearing/pull/316) review (`internal/duckstore/vocabulary.go`)
- **Area:** vocabulary
- **Example:** an adapter declared `tags` as strings and was removed from the settings. A new adapter declares `tags` as a bool.
- **Impact:** the store keeps the old shape for reading old facts and adds it to the read registry, so the new adapter's `tags` observations are rejected and dead-lettered, and the refusal does not say why.
- **Proposed fix:** name the stored shape in the refusal and say how to drop it (a command that forgets an attribute no fact uses).

## Facts backed only by a kind that is now inactive never close

- **Found in:** [ADR 10](adr/0010-configured-namespaced-kinds.md) ingest review ([dhm116/bearing#312](https://github.com/dhm116/bearing/pull/312))
- **Area:** ingest
- **Example:** `vault.Group` was active and sent a membership; the operator then disables it. Its group is deleted at the source.
- **Impact:** complete and snapshot closing exempt a fact unless an observation of an active kind backs it, and the check goes by the kind each observation was sent with. Facts only the old, now inactive kind backed stay open until the kind is enabled again.
- **Proposed fix:** accept it (the kind is off, so Bearing does not watch it), or close such facts when a kind is disabled at boot.

## Link effects are relative to the transaction's start

- **Found in:** [ADR 11](adr/0011-answers-show-each-evidence-path.md) link history ([dhm116/bearing#319](https://github.com/dhm116/bearing/pull/319))
- **Area:** identity, `internal/duckstore/linkhistory.go`
- **Example:** one Ingest or Link batch opens asserted `same_as` links A–B, B–C and A–C.
- **Impact:** each row's effect is read against the clusters before the batch's `recluster`, so all three record `joined`, though the third joined nothing. Q3 would list three joins for one. Rare: needs one batch to close a triangle.
- **Proposed fix:** classify each noted row in (`valid_from`, `id`) order during `recluster`'s union-find, so a later row sees the earlier ones.

## Effects are recorded only on rows a write opened or closed

- **Found in:** [ADR 11](adr/0011-answers-show-each-evidence-path.md) link history ([dhm116/bearing#319](https://github.com/dhm116/bearing/pull/319))
- **Area:** identity, `internal/duckstore/linkhistory.go`
- **Example:** an asserted `same_as` X–T was refused because X sat in a Person cluster with A–X. Closing A–X lets the refused X–T apply.
- **Impact:** the closing row gets its `split`, but X–T keeps `refused` as its open effect though it now applies; Q3 shows no join for it. Rare.
- **Proposed fix:** compare `recluster`'s moved records with the noted pairs and record the change on the affected links.

## A slow test package that doesn't exist at the merge base

- **Found in:** [#320](https://github.com/dhm116/bearing/pull/320) review
- **Area:** CI coverage shards (`Makefile`, `SLOW_PKGS`)
- **Example:** a pull request renames `internal/duckstore` and updates `SLOW_PKGS`. covergate runs the `slow` shard's list from the head's Makefile in the merge base's tree, where the new directory doesn't exist, so `go test` fails there.
- **Impact:** that pull request's `baseline (slow)` job fails, and so does the gate. Its `rest` list comes from `go list` in the base's tree and is unaffected. Only a pull request that renames or adds a slow package hits this, and the next pull request after it merges works.
- **Proposed fix:** land the rename and the `SLOW_PKGS` change in separate pull requests, or build the `slow` list from `go list` filtered to directories that exist.

## A restored settings rule reopens its facts only on new observations

- **Found in:** [#331](https://github.com/dhm116/bearing/pull/331), round 3
- **Area:** vocabulary (ADR 13), derive rules
- **Example:** the operator removes rule `r-team` from the settings and reboots, so its facts close. Then the rule is put back and Bearing reboots again.
- **Impact:** a fact reopens only when its subject is observed again, so Q3 shows a gap, and a webhook-only source never reopens it. That is correct for what the operator did, and it is rare.
- **Proposed fix:** when a rule is asserted, rerun it over each matching subject's latest observation. This is the same backfill a newly enabled kind needs (ADR 10).

## Fixtures pasted from real API output

- **Found in:** [PR #336](https://github.com/dhm116/bearing/pull/336), security review
- **Area:** adapter authoring (ADR 14)
- **Example:** an adopter saves `curl` output as a fixture, and it holds a real token in `env[].value`.
- **Impact:** the token is committed to the adopter's repo. The adapter never sends it, since the field is unticked, but the repo now holds a secret. This is likely for a first-time author.
- **Proposed fix:** the authoring guide says to replace values. `check` warns about a fixture value at a secret-looking path. `test --record` (ROADMAP "Later") writes placeholders itself.

## A remote generic adapter's mapping directory

- **Found in:** [PR #336](https://github.com/dhm116/bearing/pull/336), ponytail referee
- **Area:** adapter authoring (ADR 14), remote adapters (ADR 4)
- **Example:** `bearing-adapter-openapi` runs on another host, and its adapter mapping directory lives there.
- **Impact:** the server can't resolve the path or run C-OPS-3's check on it, so a writable directory on that host could widen what the adapter sends. Today boot refuses it: `adapter_mapping` is refused for an adapter at an address, and a remote adapter that says it takes an adapter mapping is refused, with "a remote adapter can't take an adapter mapping yet".
- **Proposed fix:** the remote adapter embeds its adapter mapping, as a middleware build already does, or checks the owner and mode of its own `--adapter-mapping` path at start.

## A name lookup caps entities, not records

- **Found in:** ADR 11 answers review (`pkg/query/answer.go`, `subjects`)
- **Area:** query
- **Example:** `bearing owner payments` matches 20 entities, each with several records named `payments`.
- **Impact:** `MaxSubjects` bounds the entities, so an answer can start from more than 20 records, and `limit_hit` says nothing about records.
- **Proposed fix:** count records against the limit, or cap the records per entity, when a name ever matches that widely.

## A name that looks like a key is never looked up

- **Found in:** ADR 11 answers review (`pkg/query/answer.go`, `subjects`)
- **Area:** query
- **Example:** `bearing owner 'sre: oncall'` is read as a key (it has a `:`), finds nothing and answers not found, though a team is named that.
- **Impact:** a name with a colon can be asked about only by its key or ID.
- **Proposed fix:** fall back to a name lookup when a key-shaped ref names nothing and the namespace is not a known one.

## An owner argument with a slash is read as a repository

- **Found in:** ADR 11 answers review (`cmd/bearing/query.go`, `repoRef`)
- **Area:** command line
- **Example:** `bearing owner payments/api` asks for `github:repo/payments/api`, not for something named `payments/api`.
- **Impact:** a name with a slash can't be looked up through `bearing owner`; the API and MCP take it as given.
- **Proposed fix:** look the name up when the repository key names nothing, or take `--name` to say which is meant.

## A deeper fact newly reached is not listed as changed

- **Found in:** ADR 11 answers review (`pkg/query/answer.go`, `answer`)
- **Area:** query
- **Example:** as of last week payments depended on ledger. Since then payments→cache opened, and cache→redis, valid since long before, is now reached at depth 2. The past answer's `changed_since` lists payments→cache but not cache→redis, which today's answer shows.
- **Impact:** at depth > 1, today's answer can hold claims that neither the past answer nor `changed_since` mentions.
- **Proposed fix:** list today's claims whose fact is not among the past claims, with kind `reached`.

## An absent field is not an empty value (generic OpenAPI adapter)

- **Found in:** the generic OpenAPI adapter (`adapters/openapi`)
- **Area:** observations built from a mapping
- **Example:** a Deployment's `spec.template.spec.containers[].image` or `metadata.labels.team` is listed; a response that lacks the field reads as "not read", so the attribute is omitted and the old value stays. A list that is present but empty is sent as an empty list.
- **Impact:** a stale value until the field is present again. Rare: Kubernetes sends `containers` always, and a removed label usually leaves its parent map.
- **Proposed fix:** let the mapping say per field that an absent value means none.

## Parameter values over 1 MiB fail the sync (generic OpenAPI adapter)

- **Found in:** PR 344 review, round 1
- **Area:** `adapters/openapi` cursor
- **Example:** a route takes `{namespace}` from a kind with tens of thousands of items; the values ride in the cursor, which is capped at 1 MiB, and de-duplicating them is quadratic.
- **Impact:** the sync fails with a cursor-too-large error; none of the data is wrong.
- **Proposed fix:** keep the values in host state, or take the parameter from `params` in the Source's settings.

## Relations a handler declares are never closed by snapshot (generic OpenAPI adapter)

- **Found in:** PR 344 review
- **Area:** `adapters/openapi`, snapshots
- **Example:** `depends_on` is declared for middleware (a reference with no field), and a workload's env no longer names a Service. The mapping cannot say which views a handler reads it from, so no snapshot lists it. A complete sync closes only facts whose subject or object went unobserved, so the removed `depends_on` stays open while the workload is still listed.
- **Impact:** a middleware relation that stops being sent stays open until its subject or object disappears.
- **Proposed fix:** let a reference with no field name the views (routes) it is read from, and snapshot it there.

## cursor.Seen grows with every page (generic OpenAPI adapter)

- **Found in:** PR 344 review, round 2
- **Area:** `adapters/openapi` paging guard
- **Example:** `Seen` holds 16 hex characters per page of the current route, so about 60,000 pages reach the 1 MiB cursor cap.
- **Impact:** the sync fails with a cursor error; it fails safe, and no list that large is expected.
- **Proposed fix:** keep the last N hashes, or add a `page_limit` stop reason.

## A route whose view is missing from the pinned spec gets no snapshot (generic OpenAPI adapter)

- **Found in:** PR 344 review, round 2
- **Area:** `adapters/openapi` snapshots
- **Example:** a trimmed `spec.json` without `/services`: the route describes no fields, so its observations carry no snapshot and a removed relation is never closed.
- **Impact:** stale relations, quietly. `check` (stream I) should catch it.
- **Proposed fix:** `New` fails when a reference's field is in none of its kind's views.

## Ingest validates against the booted vocabulary

- **Found in:** stream M, mapping decisions (ADR 13)
- **Area:** vocabulary, ingest
- **Example:** a person accepts `io.k8s:Namespace broader Environment` while the server runs. Answers read it at once, but an observation of a Namespace carrying `region` (domain `Environment`) is still refused as a domain mismatch until the server restarts, because the applier validates with the registry it booted with.
- **Impact:** a new observation that only a runtime decision makes valid waits for the next restart. Rare in the end state: adapters emit their own terms and core meaning comes from `exact_match` and `derives`, which ingest does not validate against.
- **Proposed fix:** have `server.StoreApplier` validate with `graph.Graph.Vocabulary()` instead of its fixed `Registry`.

## A mapping dry run waits on vocabMu without its context

- **Found in:** PR #350 review (stream M)
- **Area:** vocabulary, API
- **Example:** a boot-time `PutMappings` or an applied `broader` recomputes the clusters of a hundred thousand records while holding `vocabMu`; a `bearing vocab accept` arriving then waits for the mutex past its request deadline, because `sync.Mutex` ignores the context.
- **Impact:** a slow decision request, not a wrong answer: the request's own deadline ends the HTTP answer, and the dry run finishes later and writes nothing. Only with large recomputes.
- **Proposed fix:** make `vocabMu` a one-slot channel and select on it with `ctx.Done()`.

## SyncVocabulary commits before PutMappings checks

- **Found in:** PR #350 review (stream M)
- **Area:** vocabulary, boot
- **Example:** a settings file adds `extends: Component` to `io.k8s:Service` and keeps a settings mapping `io.k8s:Service broader Repository`. `SyncVocabulary` commits the `extends:` row, then `PutMappings` refuses the second `broader` and boot stops; the store keeps both rows open until the next boot fixes them.
- **Impact:** nothing is served from that state (boot stopped), and the next boot with fixed settings ends the extra row. A reader of the store file between the two boots sees two parents.
- **Proposed fix:** one boot transaction for the vocabulary and the mappings, which needs `assemble.go` to call one store method.

## The live vocabulary is swapped before the commit

- **Found in:** PR #350 review (stream M)
- **Area:** vocabulary, store
- **Example:** `vocabTx` stores the new registry, then commits. A query that read the registry from Go (for descendants) in between and then waits for the connection reads the new vocabulary against the old rows; if the commit then fails, the old registry is put back.
- **Impact:** a read, or an Ingest's cluster recompute, during a failed commit may use a vocabulary that never took effect, and clusters recomputed then persist until their records are touched again. The window is the commit itself, and commits rarely fail.
- **Proposed fix:** swap after the commit, holding a read lock that queries take for their whole read.

## exact_match is followed one hop

- **Found in:** PR #350 review (stream M)
- **Area:** vocabulary, reads
- **Example:** `a exact_match b` and `b exact_match owned_by`: a question about `owned_by` reads facts of `b`, not of `a`.
- **Impact:** facts two hops away do not answer. Rare: adapters' predicates map straight onto core ones.
- **Proposed fix:** close `Registry.matches` transitively in `WithMappings`, refusing a cycle as `broader` does.
## A writable ancestor or symlink-target directory can swap a checked file

- **Found in:** PR 348 review, round 1
- **Area:** adapter directories (C-OPS-3, ADR 14)
- **Example:** `adapters/k8s/spec.json` passes the check, but `adapters/` is writable by another user, who replaces `k8s` with a directory of their own before the adapter reopens the path. Or `spec.json` is a symlink into a directory others can write.
- **Impact:** the check holds at start only, and the adapter reads whatever the path names later, so a field the mapping did not list could leave.
- **Proposed fix:** walk each ancestor's owner and mode up to the root, and refuse symlinks with `Lstat`, or have the server pass an open descriptor.

## The git timeout kills git but not its helpers

- **Found in:** PR 348 review, round 1
- **Area:** operator module (`pkg/vocab/operator.go`)
- **Example:** `git fetch` over ssh starts `ssh` or `git-remote-https`, which keep running after the timeout kills `git`.
- **Impact:** a stray process may hold a connection until it gives up; boot itself is not held.
- **Proposed fix:** start git in its own process group and kill the group.

## An abandoned operator namespace stays owned forever

- **Found in:** PR 348 review, round 1
- **Area:** `prefix` table (ADR 13)
- **Example:** the operator moves its module from `com.acme` to `com.acme.eng`. The old prefix row stays with owner `operator`, and an adapter that later wants `com.acme` is refused.
- **Impact:** an old namespace cannot be reused, which is what "a term only grows" asks for, but nothing says how to release one on purpose.
- **Proposed fix:** a `bearing vocab` command that releases a namespace with no active terms, recorded as an event.

## The same module version with a different commit or sha256 is accepted

- **Found in:** PR 348 review, round 1
- **Area:** `prefix` table (ADR 13)
- **Example:** the operator edits the module file, pins a new commit, and leaves `version: 1.0.0`.
- **Impact:** the prefix row is replaced, and new terms say version 1.0.0 with another commit. Terms keep their own first commit, so nothing is lost, but the version no longer names one body.
- **Proposed fix:** refuse a stored version that arrives with another commit or checksum, as boot refuses a rule version with another body.

## Undeclared handler relations are dropped (generic OpenAPI adapter)

- **Found in:** PR 347 review, round 1
- **Area:** `adapters/openapi` middleware, by design
- **Example:** a handler adds a `watches` relation the mapping doesn't declare. It is dropped and counted in `bearing.openapi.fields.dropped`, even when marked proposed: what the mapping doesn't declare is outside the allow-list.
- **Impact:** none intended; a relation a handler needs must be declared for middleware.
- **Proposed fix:** none; declare the relation in the mapping.

## A derives rule's key is not checked against its target kind

- **Found in:** PR 347 review, round 1
- **Area:** `internal/duckstore` derive, ADR 13
- **Example:** a rule with `target_kind: Team` renders `github:repo/acme/api`, the key of a Repository. The rule makes `owned_by` to the repository.
- **Impact:** a relation whose object is outside the relation's range, until someone fixes the rule.
- **Proposed fix:** refuse a target record whose known kind is outside the relation's range, and count it under `bearing.derive.failures`.

## Derives rules match the exact kind

- **Found in:** PR 347 review, round 1
- **Area:** `internal/duckstore` derive, ADR 13
- **Example:** a rule reads `core:Component`; an observation of `io.k8s:Deployment`, which is `broader` `Component`, does not run it.
- **Impact:** a rule must name each kind it reads.
- **Proposed fix:** run a rule for kinds below its subject through `broader`, read as M reads it at query time.

## A fact stated long ago outlives the rule that makes it now

- **Found in:** PR 347 review, round 2
- **Area:** `internal/duckstore` derive, ADR 13
- **Example:** in January an observation of `api` states `owned_by payments`; the adapter stops stating it, and since February only a rule makes it. In March the rule stops making it, but the fact stays open: its January stated source keeps it out of the closing pass.
- **Impact:** an owner that neither the source nor any rule still names, until a snapshot or complete sync closes it.
- **Proposed fix:** count a stated source only when its observation is the latest from this source for the subject.

## Which records share a cluster can depend on link order

- **Found in:** PR 357 review, round 1
- **Area:** `internal/duckstore` clusters, ADR 15
- **Example:** an operator puts `io.k8s:Deployment` and `io.k8s:StatefulSet` under `com.acme:Workload`, which carries no identity. A catalog `Component` record B gets asserted links to a Deployment D and a StatefulSet S. If B–D is older, B and D join and B–S is skipped, because S may not join D. If B–S is older, S stays in and D is left out.
- **Impact:** the result is deterministic (ordered by `valid_from`, then link ID), as `distinct_from` already is, but which record is left out depends on which link came first.
- **Proposed fix:** report the skipped link in the "why apart" reason, naming the two member kinds that conflict, so a reviewer can choose.

## `init` reads JSON specs only

- **Found in:** adapter authoring (ADR 14), stream I
- **Area:** `adapters/openapi/spec`, `bearing adapter init`
- **Example:** an API publishes only `openapi.yaml`.
- **Impact:** the author converts it to JSON first (`yq -o=json`); the adapter reads `spec.json` as plain JSON, so only `init` is affected.
- **Proposed fix:** decode YAML in `init` with `go.yaml.in/yaml/v3`, which is already a dependency, and write the JSON copy.

## `check` names a kind and field, not a line

- **Found in:** adapter authoring (ADR 14), stream I
- **Area:** `adapters/openapi/spec/check.go`
- **Example:** `kind Deployment, field spec.replicass: "spec.replicass" is not a field of the kind's items in the spec`.
- **Impact:** the loader's own errors carry file and line; `check`'s findings about the spec do not, because they are made from the decoded message.
- **Proposed fix:** keep the `yaml.Node` positions beside the proto and look a finding's field up in them.

## `check` does not ask a reason for a free-form object

- **Found in:** adapter authoring (ADR 14), stream I
- **Area:** `adapters/openapi/spec/check.go`
- **Example:** a field whose schema is `{"type": "object"}` with no properties, listed as `type: json`.
- **Impact:** `check` finds no fields below it, so it does not call it a whole map. Nothing leaks: the engine drops an object with no reason (C-OPENAPI-1), so the field is counted as dropped.
- **Proposed fix:** have `Doc` report free-form objects, and ask for a reason as for any whole map.

## The schema walk has no work bound

- **Found in:** PR 352 review, round 1
- **Area:** `adapters/openapi/spec` (`collect`, `walk`, `properties`)
- **Example:** a spec whose `allOf` lists fan out so that a few kilobytes of JSON expand to billions of visits within the depth cap.
- **Impact:** `init` or `check` of a hostile spec hangs the author's own CLI. The runtime reads a pinned, checksummed spec, so only a spec an author chose to fetch can do it.
- **Proposed fix:** one shared visit budget for the walk, which the runtime's dropped-field labelling (`Doc.ItemPaths`) would use too.

## `test` fixtures match a request's query exactly

- **Found in:** adapter authoring (ADR 14), stream I
- **Area:** `adapters/openapi/authoring.go`
- **Example:** the first page of a list is requested with `limit=100`; its fixture must say `"query": "limit=100"`, and the next page `"limit=100&continue=abc"`.
- **Impact:** an author writes each page's query by hand, and a page with no fixture is an error that names the query's parameter names only, never their values. This is deliberate: a fixture that answered any query would serve the first page again for every later page.
- **Proposed fix:** `test --record` (ADR 14, later) writes the fixtures from a real API, queries included.

## An advisory in a developer tool can fail every PR

- **Found in:** PR 366 review, round 1
- **Area:** `make vuln` (`Makefile`), CI
- **Example:** golangci-lint calls a function with a published advisory, and no release fixes it yet.
- **Impact:** `make vuln` fails, and with it the required check on every open PR, though Bearing ships none of these tools. Rare: govulncheck fails only when the vulnerable function is called, but it has no option to skip one advisory. The root module's scan has the same risk.
- **Proposed fix:** remove the `tools` line from `make vuln` until a fix is released.
