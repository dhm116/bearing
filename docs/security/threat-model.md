# Threat model

Who and what Bearing trusts, where input enters, and which controls stand
between the two. One page, for the code on `pivot`; the design before the
restart is at the [`pre-pivot`](https://github.com/dhm116/bearing/blob/pre-pivot/docs/security/threat-model.md)
tag. To report a vulnerability, see [`SECURITY.md`](../../SECURITY.md).

Control IDs (`C-<AREA>-<n>`) are cited in code comments. Every ID in this
file is defined here, and an ID in code that is not defined here is a bug in
one or the other. The numbers are not consecutive: they keep the numbering
the code already uses.

## What is protected

- **The graph**: what Bearing says about owners and dependencies. Wrong data
  is as bad as leaked data.
- **Source credentials**: the tokens adapters use to read GitHub, Kubernetes
  and the directory.
- **The server's own secrets**: the API token, webhook secrets, TLS keys.

## Trust boundaries

| Boundary | Who is on the other side | What stands between |
| --- | --- | --- |
| API Unix socket | A process on the server's host | The kernel's report of the peer's UID: only the service user and root are served (C-API-1), and not a process the server started (C-API-8) |
| API TCP listener | Anyone who can reach the port | TLS, a bearer token of at least 32 bytes, per-peer connection and request limits before the token is checked (C-API-2, C-API-3, C-API-6) |
| Webhook route (`POST /webhooks/{source}`) | A source system, or anyone pretending to be one | The source's HMAC signature, checked before the body is parsed or logged (C-INGEST-1, C-INGEST-2) |
| `bearing mcp` (stdin and stdout) | The agent that launched it, and the model behind it | The launcher's own rights: the same socket or token as any `bearing` command, and no write tools (C-MCP-1) |
| Local adapter | A process the server starts | A private socket directory (mode 0700) and an environment the server builds (C-SECRET-3) |
| Remote adapter | A process on another host | Mutual TLS 1.3, each side's certificate from a CA it trusts and, optionally, holding the SPIFFE ID it expects (below) |
| Vocabulary module and suggestions in `Describe` | An adapter, local or remote | Bounds and shape checks, then the store's ownership and growth checks; a refused module idles its sources and never stops the start; suggestions are stored proposed under the adapter's name (C-INGEST-15) |
| Settings file, adapter commands and adapter mapping directories | An operator | File ownership and mode checks at start (C-OPS-3); the operator module is pinned and verified before it is parsed (C-OPS-6) |

The Docker Compose demo (`compose.yaml`, `demo/settings.json`,
`cmd/bearing-demo-fakes`, [`docs/demo.md`](../demo.md)) is for demos only.
Its CA and certificates are generated into a shared volume by the fakes, its
tokens are the made-up values of `.env.example`, the fakes' control endpoint
has no authentication (Compose publishes it on loopback only; C-DEMO-1
below), and the adapters trust the demo CA through `SSL_CERT_FILE`. Do not point it at a real
source system, and do not reuse any of it in a deployment.

Adapter output is untrusted even from first-party adapters: the server
validates every observation with `pkg/model` before it is stored. Observations of a kind the source does not keep are dropped unvalidated and never stored; the dropped counter labels only registered kinds.

Adapters are trusted code. They run as the service user's child processes,
not in a sandbox (WASM sandboxing is deferred, see the roadmap), and they are
read-only against their source by convention, not by enforcement.

## Remote adapters

The core and a remote adapter each present a certificate that the other
checks against a CA it was configured with, never the system roots, over
TLS 1.3. There is no shared secret. Bearing issues no certificates: SPIRE
(through `spiffe-helper`) or any other CA does
([ADR 9](../adr/0009-spiffe-compatible-mtls.md)).

Without a peer ID, any certificate the CA issues is accepted, so the
adapter's client CA must issue only Bearing core certificates (any of them
can call `Sync` and `Handle`). With a peer ID (`tls.peer_id` on the server,
`BEARING_ADAPTER_TLS_PEER_ID` on the adapter), a shared CA such as a SPIRE
trust domain is safe: each side also requires the other's certificate to
hold exactly one URI SAN, the SPIFFE ID it expects. The core then checks the
ID in place of a host name, verifying the chain itself (C-ADAPTER-1).

Both sides re-read their CA, certificate and key when a file changes, at
most once a second, so short-lived certificates rotate without a restart. A
file that fails to load (half written, unsafe mode) leaves the last good one
in use and logs a warning naming the setting and path, never the contents.
The server refuses a CA, certificate or key file that group or others can
write, or that someone other than the service user or root owns, and every
load, first or reload, refuses a key others can read.

## What an adapter is given

The server builds an adapter's whole environment (C-SECRET-3): a fixed
`PATH` (`/usr/bin:/bin`), the secrets its source names, and the variables the
operator allowed for that adapter. The webhook secret, the store password and
everything else the server started with stay behind. Loader and runtime
variables (such as `LD_PRELOAD`, `GODEBUG`) and `BEARING_*` names are refused.

Secrets reach an adapter as environment variables, named by the key under the
source's `secrets`. This is a deliberate choice for now: it is simple and
needs no files, but anyone who can read the adapter's process environment
(the same user, or root) can read them. A remote adapter holds its own
credentials; the server never sends it any.

## Controls

**Remote adapters**

- **C-ADAPTER-1** With a peer ID set, a certificate must hold exactly one URI
  SAN, equal to it byte for byte as written in the certificate (so `#`, `?`
  or user info that parsing would drop is refused). Neither side accepts a
  peer certificate marked as a CA. The core verifies the adapter's chain against its CA
  (intermediates from the handshake, server-auth usage, the current time)
  before the ID, since it turns off crypto/tls's host name check. A peer ID
  that is not a SPIFFE ID, or one given with a server name, stops the start
  without echoing the value.
- **C-ADAPTER-2** TLS files are re-read when their inode, size or modification
  time changes. At start and on every reload, in the core and in the
  adapter, each file is opened without blocking and checked on the open
  descriptor: a regular file, not writable by group or others, a key not
  readable by them, at most 1 MiB, and owned by the process's user or root.
  A failed reload keeps the last good files, is retried, and is logged once
  per change of the files; other handshakes go on with the last good files
  while one reloads. The adapter issues no session tickets, so a session
  from before a CA rotation cannot be resumed after it.
  The directories holding the files are not checked: they must be writable
  only by the service user or root, or a symlink there can point at any
  root-owned file (the system trust bundle, for one).

**API**
- **C-API-1** The socket's directory is mode 0700 and the service user's, the
  socket is 0600, and a peer whose UID is neither the service user's nor
  root's is closed before it sends anything. The caller is recorded as
  `local:<uid>`.
- **C-API-2** The TCP listener is off unless `auth.token_env` names a variable
  holding a token of at least 32 bytes without whitespace or control
  characters. There is no setting for open access. The token is compared in
  constant time.
- **C-API-3** The TCP listener uses TLS 1.2 or later. Plaintext is allowed only
  on a literal loopback IP, or elsewhere with `insecure_api_plaintext`, which
  logs a warning. The command line sends the token only over TLS or to a
  literal loopback IP and follows no redirect.
- **C-API-6** Limits before and after authentication: connection caps per peer
  and in all (closed before the TLS handshake), a per-peer request rate, a
  per-caller rate, a lower per-caller rate for decisions (30 a minute, one
  bucket that link and mapping decisions share), a cap on requests in
  flight, a deadline per request, and header and body limits: no route takes
  a body except a link or mapping decision, at most 8 KiB, read
  strictly (`application/json`, known keys once each). See
  [the API spec](../spec/api.md#limits).
- **C-API-7** Errors carry a code, a generic message and a request ID. Details
  go to the logs, never the answer. Two exceptions. A refused mapping
  decision's 400 says what the mapping needs (`it needs a mapping
  io.k8s:Namespace broader Environment first`), so it names stored mapping
  ids and terms, the operator's own vocabulary. It never repeats the
  caller's text beyond the `mapping_id` it sent. A refused join or accept's
  400 may name the kinds of the two entities.
- **C-API-8** Who may decide identity links and vocabulary mappings is
  `api.link_decisions`: `socket`
  (the default) takes decisions only from callers on the Unix socket,
  `token` from API token holders too, `off` from no one. Anyone else gets a
  403 before the body is read, and a caller marked as an agent never decides.
  A decision is an assertion of identity that ownership answers then rest on,
  so by default only a person on the server's host makes one. The same gate
  fits a mapping decision: accepting or ending a mapping changes what every
  answer means (a `broader` decides which records are one thing, so
  accepting one can at once apply asserted links that were skipped until
  then; an
  `exact_match` which facts answer a question), so by default only a person
  on the host decides that too. In `socket`
  mode that means any process running as the service user or root: the
  kernel names the peer's UID, not the person. The local adapters the server
  starts run as the service user too, so the socket refuses a peer whose
  line of parents reaches the server (an adapter or its child), and one whose
  parents it cannot read (Linux, from `/proc/<pid>/status`; macOS, from
  `sysctl kern.proc.pid`). The walk stops
  at the first process owned by another user (the server's adapters run as
  the service user; a root server walks on), at one it cannot see, and after
  4,096 steps, which refuses the peer. The `reason`
  that comes with a decision is the caller's own text, which people and agents
  later read in `bearing links`; it is kept as given, never interpreted,
  clipped to 1 KiB, and refused if it holds control characters other than
  newline and tab.

**Ingest**

- **C-INGEST-1** The webhook route is served by the TCP listener only, ahead of
  the token check, and answers 2xx only after the event is on the log (503 if
  the log refuses). Sync requests follow the same rule.
- **C-INGEST-2** The server, not the adapter, checks the delivery's HMAC-SHA256
  signature in constant time, with the source's secret, before anything else
  is stored. The adapter never sees the secret.
- **C-INGEST-4** A delivery is bounded: body size (default 1 MiB), deliveries in
  flight (default 256), and the headers kept (64 headers, 16 KiB).
- **C-INGEST-5** A delivery's event ID is the SHA-256 of its body, so a repeat is
  a duplicate on the log and does nothing twice.
- **C-INGEST-7** Answers are a status code and a request ID, with no body. An
  unknown source is answered like a known one with a bad signature.
- **C-INGEST-8** Per-peer and per-source rate limits (default 1,200 a minute,
  burst 200) answer 429. The per-peer limit comes before the signature check.
- **C-INGEST-9** Nothing but the signature check looks at a delivery's body,
  and nothing is stored, until the signature has been verified.
- **C-INGEST-10** `X-Forwarded-For` and similar headers are ignored: the peer is
  the connection's address, because a forwarded header is the sender's claim.
- **C-INGEST-11** What is logged of a delivery leaves out `Authorization`,
  `Proxy-Authorization`, `Cookie` and `Set-Cookie`, and error text is cleaned
  before it is logged or stored.
- **C-INGEST-12** The apply workers read each partition in order. An event that
  keeps failing is retried with a growing pause and then recorded as a dead
  letter, so one bad event does not stop the others.
- **C-INGEST-13** Observations of a kind a source does not keep (inactive,
  retired, or from a source no longer configured) are dropped before
  validation and never stored, whatever is on the log. A configured source's
  drops of inactive kinds are counted per source and kind, with unknown kinds
  counted as `other`; a page from an idle or unconfigured source is dropped
  whole, uncounted.
- **C-INGEST-14** A derives rule's key template (ADR 13) runs inside the
  ingest transaction, so it is bounded and cannot reach beyond its
  observation. It may call only a fixed, deterministic set of functions
  (`pkg/vocab/funcs.go`: no clock, environment, randomness, key generation or
  `printf`). It has no loops or recursion: `range`, `template`, `define` and
  `block` are refused when the rule is stored, as are the built-ins that
  build strings without a cap (`print`, `println`, `html`, `js`,
  `urlquery`) and `call`. Its text is at most 4 KiB. Having no loops does
  not bound what it builds, since template variables chain calls (`replace
  "" s s` grows as |s|²), so every function fails when a string it takes or
  returns, or a string in a list it takes or returns, is over 8 KiB, and the
  rendered key fails past 2 KiB. A template stops at the first oversized
  value, so one call's result is the most it allocates. It reads only the
  observation's kind, key and attributes, and a key it renders outside the
  observation's own key namespace makes no fact. A template that fails is
  logged and counted with a fixed reason, never the rendered key.
- **C-INGEST-15** What an adapter publishes in `Describe` (ADR 13) is
  untrusted. Its module is bounded (5,000 terms; a namespace of 253 bytes;
  names of 64; 64 kinds per domain or range) and checked by shape: a
  reverse-domain namespace that is not the core's or the operator's and does
  not end in `core`, well-formed terms, and a source shaped like an operator
  pin, recorded as `self-reported` since nothing verifies it. The store then
  refuses a namespace another adapter holds unless the settings pin it, and a
  term whose stored shape would change or narrow. A refused or absent module
  is logged, naming its sources, which stay idle; settings that name its
  terms are held, not ended. Suggestions are bounded (5,000; justifications
  of 1 KiB), checked as settings mappings are, and stored proposed with the
  adapter's settings name as author and id prefix, so a suggestion can never
  pass as, or take the id of, a settings mapping or another adapter's. At
  ingest a source whose adapter published a module may name only that
  module's terms at the version it published; one without a module may name
  only core terms and the operator module's registered terms. An adapter's
  kinds never carry identity: only the core and the operator module set it,
  and the store keeps it for good. Two entities join only when every kind in
  one may join every kind in the other (ADR 15).

**Secrets**

- **C-SECRET-1** A field that takes a secret takes only an `env:NAME` reference,
  never a value. `NAME` must match the allowlist (default `BEARING_SECRET_*`),
  which cannot cover the server's own variables.
- **C-SECRET-2** A reference that does not resolve stops the start. The error
  names the field and the variable, never a value.
- **C-SECRET-3** An adapter gets only the environment described above. The
  server marks itself non-dumpable at start (Linux, `PR_SET_DUMPABLE`), so an
  adapter running as the same user can neither ptrace it nor read its
  `/proc/<pid>/environ`. macOS has no such flag, so there a same-user adapter
  can read the server's environment; run a server with real secrets on Linux.
- **C-SECRET-4** The bundled adapters' HTTP spans and request errors carry no
  URL query, fragment or userinfo (`pkg/telemetry/http.go`). The path is kept.
- **C-SECRET-5** No bundled adapter follows a redirect to another origin, so a
  token or a paging cursor goes only to the configured server. The generic
  OpenAPI adapter follows one within its origin; the others follow none.

**MCP**
- **C-MCP-1** `bearing mcp` has no authority of its own: its caller is whoever
  launched it, with that user's rights on the socket or token it is given.
  A request line is at most 1 MiB (a longer one is dropped), a JSON-RPC
  batch is accepted only under protocol 2025-03-26, arguments are decoded
  strictly and bounded (unknown fields, a zero count, `find_entities` text
  over 256 bytes and ids that are not strings or numbers are refused), and
  each call runs under the server's request deadline. There are no write
  tools: no link decision and no sync request. Stored text (names,
  attributes, link reasons) is labelled as data in the instructions and tool
  descriptions; Bearing cannot stop a model from following it. Errors carry a
  code and a message (fixed for not_found, timeout and internal_error; the
  query layer's reason for invalid_request; the server's message and hint
  for others). The token comes from a variable the host sets, never from the
  client's configuration. An agent's `--store` must never be the live store
  file (whoever can write it can change links); use a copy or a demo store.

**Generic OpenAPI adapter**

- **C-OPENAPI-1** What the generic adapter (`adapters/openapi`, ADR 12 and
  ADR 14) reads, sends and emits is decided by an adapter mapping and a pinned
  spec, and three rules hold whatever the mapping says.
  *Method rule:* every request it builds is a `GET` or `QUERY`, or a `POST`
  only when the mapping names that route with a reason; the check runs where
  the request is built and again on each redirect, so no `PUT`, `PATCH` or
  `DELETE` can be sent.
  *Field check:* nothing is emitted unless the mapping lists it, map by map
  and key by key (`metadata.labels.team`, never all of `metadata.labels`). The
  check runs again after middleware: an attribute the mapping does not
  declare, an alias, linked ID or attribute claim, a snapshot or evidence a
  handler rewrote, a qualifier a reference does not list, and any term outside
  the mapping's namespace (the core's included) are removed. Every attribute
  is checked against its declared type, and a JSON field holding an object, or
  a list that holds one, leaves only when the mapping gives a `reason:`. The
  mapping's own relations are cloned before a handler sees them, so a handler
  cannot rewrite one; a relation a handler adds without the mapping declaring
  it for middleware is dropped and counted. A reference guessed from a name
  is sent proposed, so it never answers ownership or dependency questions
  (ADR 2). A
  middleware may read a secret to parse it, but cannot send it on by
  accident; it is Go code in the adapter's own process, so reviewing it is
  reviewing the adapter.
  *Origin rule:* the base URL comes from the Source's settings, never from the
  spec or the mapping, and the token is sent only to its origin (scheme, host
  and port). A URL taken from a response (a paging `Link`, a next URL, a
  cursor the core hands back) that names another origin, another scheme
  downgraded from https, or carries userinfo stops that kind's sync before any
  request is made, and a redirect to another origin is never followed. The log
  and the error give the reason and the URL without its query or userinfo, and
  the kind is left out of the sync's completeness, so nothing is closed on a
  partial read.
  The adapter reads `adapter_mapping.yaml`, `spec.lock` and `spec.json` only,
  each size-limited, and refuses a `spec.json` that does not match its lock,
  naming both sums. Who may write them is C-OPS-3's check on the directory
  and those files, since write access to them decides what leaves a system.
  The server runs that check at start, on the directory a Source names in
  `adapter_mapping`, and passes the adapter the checked absolute path.

**Adapter authoring**

- **C-AUTHOR-1** `bearing adapter init --spec <url>` is the one command of the
  authoring path (ADR 14) that touches the network; `check` and `test` read
  the adapter directory and the fixtures in it only. The URL must be https
  (http only to a loopback address) with no userinfo, query string or
  fragment, so no credential sits in a shell history, a span's `url.full` or
  `spec.lock`. A token comes from the environment variable `--token-env`
  names, is sent to the URL's origin only, and a redirect to another origin is
  refused. The fetch is traced (otelhttp), bounded by a timeout and a size
  limit, and never echoes its query or userinfo in an error. `init` never writes a `reason:`,
  so a field that needs one fails `check` until a person writes it, and
  `test -update` replays only a mapping `check` passes, so a golden cannot
  bless a field `check` refuses.

**Operations and store**

- **C-OPS-3** The settings file, each adapter command and each adapter
  mapping directory must be owned by the service user or root and not writable
  by others, because write access to any of them is code execution or decides
  what leaves a system. For an adapter mapping directory (a Source's
  `adapter_mapping`, ADR 14) the check covers the directory and each of the
  three files the adapter reads, `adapter_mapping.yaml`, `spec.lock` and
  `spec.json`. Each is opened, and the owner and mode are read from the open
  file after symlinks are resolved, so a link to a file others can write is
  refused; an error names the path. The check is made at start and the adapter
  reopens the files by path later, so the operator must keep every directory
  above the adapter directory, and the directory a symlinked file's target
  lives in, writable by the service user and root only; the server does not
  check them (see `docs/edge-cases.md`). The directory the adapter is given is the resolved one. The path
  is local: a URL is refused, a path is resolved against the settings file's
  directory, and a Source for an adapter at an address cannot set one. A
  Source whose `adapter_mapping` does not match what its adapter's `Describe`
  says (`takes_adapter_mapping`) is refused, naming both. The check runs at
  start; a restart does not repeat it.
- **C-OPS-6** The operator module (ADR 13) defines terms, so it is read only
  after it is verified. It is pinned to a repository, a path and a full commit
  SHA (a branch, a tag or a short SHA is refused, since each can name other
  bytes later), plus an optional sha256. The local copy is checked against the
  commit through git when git can reach the repository, and against the
  checksum when it is pinned; boot stops if neither check can run or one
  fails, and the file is not parsed before then. git is run with an argument
  list and `--`, never through a shell, with no terminal prompt, only the
  https and ssh transports, a timeout, and a fixed environment that leaves out
  the server's secrets. Only `https` and `ssh` URLs without userinfo are
  accepted. Each term's module records the repository, commit, checksum and the
  check that passed. A namespace belongs to one owner, and `core` and any
  namespace ending in `core` are the core module's alone.
- **C-OPS-5** An adapter that fails to start or answer is restarted with a pause
  that doubles from one second to one minute, so a broken adapter cannot spin.
- **C-STORE-9** Reads that scan or walk many rows (`changes`, `find`,
  `links`, `owner` and `related` given a name, and `related` deeper than one
  hop) share a per-caller cap and a
  shorter deadline. `links` scores at most the 5,000 links with the newest
  evidence.
- **C-STORE-11** Trim removes only events that are not marked to keep and that
  every required group has applied, so a stopped worker never loses work. The
  `bearing.worker.oldest_unapplied.age` metric shows it falling behind.

**Demo**

- **C-DEMO-1** The fakes' control endpoint (`POST /demo/advance`) refuses a
  request without the header `X-Bearing-Demo: 1`, which a web page cannot
  send cross-site without a CORS preflight that nothing answers, and any
  request whose Host is not `127.0.0.1`, `localhost` or `fakes` (the service
  name in the Compose network), which stops DNS rebinding. Neither is
  authentication: anything that can reach the loopback port can still play
  the story, which is why Compose publishes it on loopback only.

**Secrets never appear in** config values, URLs, logs, span attributes, metric
labels or error text. Tests plant canary values and scan for them
(`internal/testkit`).

## CI and supply chain

[`ci.yml`](../../.github/workflows/ci.yml) and
[`pages.yml`](../../.github/workflows/pages.yml) run on pull requests and on
`main`; Pages also runs daily and by hand. A pull request runs its own copy of
them, so a condition in a workflow does not bind a pull request that edits it.

- **Cache scope protects `main`.** A run
  [restores caches only](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching#restrictions-for-accessing-a-cache)
  from its own branch, its base branch and the default branch. A pull request's
  runs save under its merge ref (`refs/pull/.../merge`), which neither `main`
  nor another pull request can restore.
- **Who saves.** `ci.yml` saves only on `main`, so as written its pull request
  runs save nothing. `pages.yml` saves on pull requests too, through
  `setup-go`'s default cache.
- **A cache is used as found.** GitHub
  [does not sign or verify](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching#best-practices-for-using-caches-securely)
  it. Go hashes a module against `go.sum` when it downloads it, but does not
  rehash the files of a cached one, and nothing checks cached tool binaries.
- **Pins.** Actions are pinned to full commit SHAs and Go modules by `go.sum`.
  Both workflows run `govulncheck`.
- **Permissions** default to `contents: read`, and checkouts keep no
  credentials. Only the Pages deploy job can write.
- **Who is limited.** No workflow has a `pull_request_target` trigger, so before
  a merge a fork's code gets
  [no secrets and a read-only token](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflows-in-forked-repositories).
  A branch pushed to this repository is not limited this way: its pull request
  can ask for a write token and secrets, so push access is trusted.

Check these again when a change:

- **saves a cache** in a new place or on a looser condition: can unmerged code
  now write `main`'s scope?
- **adds a trigger or a `cache-mode`**: does that run check out or execute
  unmerged code? `push`, `schedule`, `workflow_dispatch`,
  `repository_dispatch`, `delete`, `registry_package` and `page_build` runs on
  `main` can write its caches. `pull_request_target`, `workflow_run` and
  `issue_comment` runs can hold secrets or a write token, and only read them
  [unless `cache-mode` allows writes](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching#cache-access-for-low-trust-workflow-triggers).
- **widens a permission**: does that job run unmerged code or restore a cache?
- **adds or moves an action**: pin a full SHA of code you are willing to run
  with the job's token.

## Known gaps

Each is in [`edge-cases.md`](../edge-cases.md) with an example and a fix.

- **Agents are not marked.** MCP calls look like the launching user's own, so
  only the absence of write tools keeps an agent from deciding identity links
  (C-MCP-1). An agent run on the API socket as the service user or root, or holding a
  token while `api.link_decisions` is `token`, can decide links and
  vocabulary mappings by running `bearing link` or `bearing vocab` itself.

- **Stored text can inject prompts.** Names, attributes and link reasons come
  from people and source systems and reach the model in answers. The server
  labels them as data; a model may still follow instructions planted in them.

- **No roles or per-caller identity.** Every authenticated API caller may call
  every route but link and mapping decisions (C-API-8), and every holder of
  the API token is the same caller. With `api.link_decisions: token`, anyone
  holding the token, an agent included, can assert or break an identity link
  or accept, reject or end a mapping (`bearing vocab`), and the decision is
  attributed to `token`, not to a person.
- **The socket trusts the service account.** Every process running as the
  service user is an administrator on the socket and, in `socket` mode, may
  decide identity links and vocabulary mappings. The server refuses its own descendants, but a local
  adapter that detaches a process from the server's tree (its parent exits
  and it is re-parented) is not caught. Nor is a reused PID: a descendant can
  pass its connection to another process over `SCM_RIGHTS` and exit, and the
  kernel still names the connecting PID, which may later belong to someone
  else. Both come from adapters running as the service user; the real fix is
  to run them under their own UID.
- **The API's TLS material is read once.** A renewed API certificate needs a
  restart. (A remote adapter's files are reloaded.)
- **Secret volumes.** A Kubernetes Secret mounted with the default mode 0644 is
  refused until `defaultMode` is 0400.
- **Handshake failures are logged at Debug only.** A TLS scan is bounded by the
  connection caps but is not visible at the default log level.
- **Webhook replay** after the log's retention has dropped the first copy is
  applied again.
- **A short window** exists between creating an adapter's socket and setting
  its mode (its directory is already private).
- **Remote adapters** are redialled without a backoff. Their protocol
  version (`Describe` carries it; absent means 1) is checked at boot, on
  first use of a connection and at each full sync, so a redeploy is caught
  within one sync interval.
- **CI trusts what ran on `main`.** Code that has already run there (a merged
  change, or a compromised dependency or action) can change what the run caches,
  and a revert does not empty the cache. Later pull requests can restore it, and
  the Pages build restores one for the site it publishes.
