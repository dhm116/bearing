# Run it: Bearing against the fake Acme org

`docker compose up` starts Bearing and a fake copy of the Acme Corp org (the
GitHub, directory and Kubernetes fakes from `internal/fakes`). Bearing reads
them with its real adapters, and you ask it the five questions of the MVP and
see the evidence behind each answer. Then you change the org, ask again, and
see what changed.

The fake org, the cast of the story below:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/demo-cast-dark.svg">
  <img src="diagrams/demo-cast.svg" alt="The fake Acme org the demo reads: an Authentik directory with five users and the engineering, payments and platform groups; a GitHub org with five users, the engineering, payments, platform, sre and legacy-ops teams and five repositories; and a k3d cluster with the billing and payments namespaces. OAuth connections link Jane Doe, Raj Patel and Mei Chen across the directory and GitHub, Tom Becker only by a recorded login, a join rule matches the groups to the teams, CODEOWNERS points payments-api at the payments team, and the payments-api workload points at its repository and team.">
</picture>

Everything here is for demos: the certificates, tokens and settings are made
up and shared by every copy of this repository
([threat model](security/threat-model.md)). Never point this setup at a real
GitHub, cluster or directory.

You need Docker with Compose, and Go 1.27.5 or later to build the `bearing`
command (`make build` writes `bin/bearing`).

## Start it

```sh
cp .env.example .env              # demo values, not secrets
docker compose up -d --build
docker compose cp fakes:/certs/ca.pem demo-ca.pem   # the demo CA, to trust the server
make build
export BEARING_SERVER=https://localhost:8443
export BEARING_TOKEN=$(grep '^BEARING_API_TOKEN=' .env | cut -d= -f2-)
```

`bearing` (the server) listens on `https://localhost:8443`. The fakes'
control endpoint, which plays the org's story, is on `http://127.0.0.1:9090`;
it has no authentication, which is why Compose publishes it on loopback only.
It also refuses a request without the header `X-Bearing-Demo: 1` and any Host
but loopback (`C-DEMO-1` in the [threat model](security/threat-model.md)).

Each source syncs once a minute. Ask for the first syncs now rather than
wait:

```sh
for s in github-acme directory kubernetes-acme; do
  bin/bearing source sync $s --server-ca demo-ca.pem
done
```

The sync runs in the background; the answers below fill in over a few
seconds. (`docker compose logs bearing` shows the server working.)

## The five questions

Output is trimmed (times, IDs and some evidence lines are dropped) and yours
will differ in those.

Which question Bearing can answer depends on what it has read so far:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/demo-readiness-dark.svg">
  <img src="diagrams/demo-readiness.svg" alt="Matrix of the demo questions against the moments the data arrives. After the first GitHub sync Bearing answers who owns payments-api (payments, from CODEOWNERS) and which services use Go below 1.22 (payments-api, 1.21), and lists team members as GitHub logins only; after the directory sync the people are joined by name; after the Kubernetes sync it answers what billing-api depends on (ledger and postgres) and what depends on postgres (billing-api). &quot;What changed&quot; first has an answer after the codeowners-move step, when ownership moves to platform; the dependency step leaves billing-api depending on postgres only.">
</picture>

**1. Which team owns payments-api?**

```sh
bin/bearing owner github:repo/acme/payments-api --server-ca demo-ca.pem
```

```
owners of payments-api [com.github:Repository …] github:repo/acme/payments-api
as of now

github-acme says payments-api (com.github:Repository) com.github:approves_changes payments.
  com.github:approves_changes payments […] github:team/acme/payments (file .github/CODEOWNERS, line 2, pattern *): asserted 100% valid from …
    github-acme: observed …
      evidence https://github.com/acme/payments-api/blob/main/.github/CODEOWNERS
```

The answer is a claim: a fact from CODEOWNERS, with the file, the line and
the observation it came from. It reads GitHub's own terms
(`com.github:Repository`, `com.github:approves_changes`): adapters never
speak for the core. The demo's settings map them onto the core's
(`com.github:approves_changes` is an `exact_match` of `approves_changes`),
which is how the question about owners finds it. It names GitHub's own record of the team,
`github:team/acme/payments`, whatever another source calls it. The directory
knows the team as a group, joined to GitHub's by a rule in the settings. When
two sources name owners that may be the same team, the answer gives each
source's claim and says how the owners relate, with "likely" for a match no
one has confirmed.

Add `--members` for the people to contact: the people on the owning team,
with their role in it and where each fact came from.

```sh
bin/bearing owner github:repo/acme/payments-api --members --server-ca demo-ca.pem
```

```
people on payments […] github:team/acme/payments
  Jane Doe [io.goauthentik:User …] authentik:user/…: maintainer, since 2026-03-01T00:00:00Z
    github-acme: observed …
    directory: observed …
  Raj Patel [io.goauthentik:User …] authentik:user/…: member, since 2025-06-01T00:00:00Z
    github-acme: observed …
    directory: observed …
```

This lists who is on the team and their role there. It does not say who is
on call or available today; that needs a PagerDuty adapter (on-call
schedules), which is on the [roadmap](../ROADMAP.md). An agent gets the
people by default: `owners` returns them unless called with
`members: false`.

**2. Which services use Go below 1.22?**

```sh
bin/bearing runtimes --language go --below 1.22 --server-ca demo-ca.pem
```

```
go below 1.22

below
  payments-api [com.github:Repository …] github:repo/acme/payments-api: 1.21 (go.mod)

1 at or above
```

The evidence is the `go.mod` the adapter read. A repository whose version
cannot be read (the handbook's `lts/hydrogen`) is listed apart, not guessed.

**3. What changed?** At the start only the first sync's facts exist, so play
the org's story first (below) and ask there.

**4. What does billing-api depend on, and how?**

```sh
bin/bearing related kubernetes:workload/k3d-acme/billing/deployment/billing-api \
  --predicate depends_on --direction out --server-ca demo-ca.pem
```

```
relations of billing-api [Component …] kubernetes:workload/k3d-acme/billing/deployment/billing-api
direction out, as of now

kubernetes-acme says billing-api (Component) depends_on ledger (Component).
  billing-api … depends_on ledger … (http, port 8080, service billing/ledger, via env:LEDGER_URL): asserted 90% valid from …
    kubernetes-acme: observed …
kubernetes-acme says billing-api (Component) depends_on postgres (Component).
  billing-api … depends_on postgres … (postgres, port 5432, service billing/postgres, via env:DATABASE_URL): asserted 90% valid from …
    kubernetes-acme: observed …
```

The how (protocol, port, the Service, and the environment variable that
names it) is kept with the fact. The confidence is below 100% because the
adapter inferred the dependency from a variable's value.

**5. What depends on postgres?**

```sh
bin/bearing related kubernetes:workload/k3d-acme/billing/statefulset/postgres \
  --predicate depends_on --direction in --server-ca demo-ca.pem
```

```
kubernetes-acme says billing-api (Component) depends_on postgres (Component).
  billing-api … depends_on postgres … (postgres, port 5432, service billing/postgres, via env:DATABASE_URL): asserted 90% valid from …
```

## Change the org and ask again

The fakes play the org's story on request, in this order (the dates are the
fakes' clock, not yours):

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/demo-story-dark.svg">
  <img src="diagrams/demo-story.svg" alt="Timeline of the changes the demo fakes play on request, on the fake clock: first syncs on 28 September; on GitHub the payments-api repository is renamed (1 Oct) and its CODEOWNERS moves from payments to platform (2 Oct), sre is renamed Reliability (3 Oct) and legacy-ops is deleted (5 Oct); in Kubernetes payments-api scales to 3 replicas and moves to image 1.4.2 (6 Oct), billing-core loses its team label (7 Oct), payments-api's repository annotation becomes TODO (8 Oct), billing-api drops LEDGER_URL and legacy-billing is deleted (9 Oct); in the directory Lena Fischer's engineering membership ends on 1 November with no event.">
</picture>

Each step is played by name; [`diagrams/demo-story.html`](diagrams/demo-story.html)
steps through them in a browser. Move payments-api's CODEOWNERS
from the payments team to the platform team (this also plays the repository
rename that comes first, and sends GitHub's signed webhook deliveries to
Bearing):

```sh
curl -X POST -H 'X-Bearing-Demo: 1' 'http://127.0.0.1:9090/demo/advance?to=codeowners-move'
curl http://127.0.0.1:9090/demo/steps        # every step, and which are played
bin/bearing source sync github-acme --server-ca demo-ca.pem   # don't wait for the webhook
```

Other steps: `team-rename`, `team-delete`, `membership-end`, `replicas`,
`image`, `team-label`, `annotation`, `dependency` and `workload-delete`; or
`to=2026-10-06T10:00:00Z` for everything up to a time. The story only moves
forward; `docker compose down -v` starts over.

Question 1 again. The old name still finds the repository, which was renamed
to `payments`:

```sh
bin/bearing owner github:repo/acme/payments-api --server-ca demo-ca.pem
```

```
owners of payments [com.github:Repository …] github:repo/acme/payments
as of now

github-acme says payments (com.github:Repository) com.github:approves_changes platform.
  com.github:approves_changes platform […] github:team/acme/platform (file .github/CODEOWNERS, line 2, pattern *): asserted 100% valid from …
    github-acme: observed …
      evidence https://github.com/acme/payments/blob/main/.github/CODEOWNERS
```

Ask with `--as-of` a time before the move and the claim names payments and
says when it closed; the answer then lists platform's claim, opened since,
with the time it took effect.

Question 3: what changed in the last few minutes?

```sh
bin/bearing changes --since 10m github:repo/acme/payments-api --server-ca demo-ca.pem
```

```
changes of github:repo/acme/payments-api from … to …

… closed
  payments [com.github:Repository …] com.github:approves_changes payments […] github:team/acme/payments (file .github/CODEOWNERS, line 2, pattern *): … until …
… opened
  payments [com.github:Repository …] com.github:approves_changes platform […] github:team/acme/platform (file .github/CODEOWNERS, line 2, pattern *): …
… closed
  payments [com.github:Repository …] com.github:url "https://github.com/acme/payments-api": …
… opened
  payments [com.github:Repository …] com.github:url "https://github.com/acme/payments": …
```

The ownership change is one fact closed and one opened, each with the
observation behind it; the rename shows as the repository's name and URL
facts. Without a ref, the answer also lists the joins and splits of entities in
the window (a directory sync joining people to their GitHub logins, a
person's decision), each with what justified it.

## Review an identity link

When Bearing is not sure that two records are one thing, it proposes a link
and waits for a person. Where the directory and GitHub agree on a person
(Jane Doe, Mei Chen) the join is already made, so only the doubtful pair is
in the queue:

```sh
bin/bearing links --proposed --server-ca demo-ca.pem
```

```
1 proposed identity links, strongest first

  01a1…  same_as proposed by linked_ids  strength 50%, certainty 50%
    a: Tom Becker [io.goauthentik:User …] authentik:user/6c7d8e9f-… (directory)
    b: tbecker [com.github:User …] github:user/tbecker
```

The directory records Tom Becker's GitHub login, but the GitHub user
`tbecker` is a different person with the same login; the two are not the
same, so the right call is to reject the proposal. Only a person decides
links, and only on the server's Unix socket (`api.link_decisions: socket`),
so run the command inside the container, as the service user:

```sh
docker compose exec bearing /usr/local/bin/bearing link reject 01a1… \
  --reason "two different people" --server /run/bearing/api.sock
```

Use the ID your queue shows. Ask `bearing links --proposed` again: the queue
is empty, and the two records still answer as two entities.

## Ask in plain English with Claude Code

`bearing mcp` serves the same answers to an agent (see [mcp.md](mcp.md)). Add
it to Claude Code, with the token read from your shell, never written in
the configuration:

```sh
export BEARING_AGENT_TOKEN=$BEARING_TOKEN   # the demo has one token; a real setup gives an agent its own
claude mcp add bearing -- bin/bearing mcp \
  --server https://localhost:8443 --server-ca "$PWD/demo-ca.pem" --token-env BEARING_AGENT_TOKEN
```

Then ask, for example:

- "Which team owns payments-api, and what changed about it in the last hour?"
- "What does billing-api depend on, and how does it reach each one?"

The agent calls `owners`, `changes` and `depends_on` and answers with the
sources it got back. It has no tool that decides a link or starts a sync.

## What is running

- `fakes`: `bearing-demo-fakes`, the three fakes over HTTPS with a throwaway
  CA it writes to the `certs` volume, and the control endpoint.
- `bearing`: `bearing server --settings /etc/bearing/settings.json` (the
  file is [`demo/settings.json`](../demo/settings.json)), which starts the
  three adapters, syncs them every minute, takes GitHub's webhooks, runs the
  matcher after each sync and serves the API on the Unix socket and on the
  TLS port. Its store is the `data` volume.

Secrets reach the containers as the environment variables in `.env`
(`BEARING_SECRET_*`); the settings name them and never hold them.

Stop it with `docker compose down`, or `docker compose down -v` to forget
everything it learned.

To check that the whole stack works, run `BEARING_TEST_COMPOSE=1 go test
./cmd/bearing-demo-fakes -run Compose`. It builds the image, starts Compose
(ports 8443 and 9090 must be free), asks the five questions and tears it
down. Without Docker, `go test ./cmd/bearing-demo-fakes` runs the same
questions against a server started in-process from the same settings file.

## Add a kind of your own

Your own kinds, relations and attributes come from an **operator module**
([ADR 13](adr/0013-vocabulary-as-data.md)): one YAML file, kept in a git
repository, in your org's namespace (`com.acme`). The settings pin it, and
the server reads it only after checking it.

```json
{
  "vocabulary": {
    "operator_module": {
      "repo": "https://github.com/acme/vocab",
      "path": "vocab/acme.yaml",
      "commit": "0123456789abcdef0123456789abcdef01234567",
      "sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
      "file": "vocab/acme.yaml"
    }
  },
  "sources": [ ... ]
}
```

- `repo` is an `https` or `ssh` URL with no user name or password in it.
  Credentials belong in git's own configuration.
- `commit` is the full 40-character SHA. A branch, a tag or a short SHA is
  refused, since each can name other bytes tomorrow.
- `file` is the local copy the server reads: absolute, or relative to the
  settings file's directory.
- The server checks the copy against the commit by running git (no
  prompts, a 30 second limit), and against `sha256` when you give one. If
  git can't reach the repository, the checksum has to carry it. If no check
  can run, or one fails, the server doesn't start. To pin a new version,
  commit it, then change `commit` and `sha256`.

The module file lists terms, in the layout of `pkg/vocab/core.yaml` with an
`extends` for a kind's parent:

```yaml
namespace: com.acme
version: 1.0.0
terms:
  - name: Workload
    is: kind
    extends: Component        # questions about Component include it
  - name: shift
    is: attribute
    type: string
    cardinality: one
    conflict: none
    domain: [com.acme:Workload]
  - name: fronts
    is: relation
    cardinality: many
    conflict: none
    domain: [com.acme:Workload]
    range: [Component]
```

Names inside the file are written as in the settings: a core term bare or
as `core:Component`, a term of the module as `com.acme:Workload` (or
`acme:Workload`, while one namespace ends in `acme`). A term is stored
under its full name, `com.acme:Workload`, and each one's row records the
repository, commit, checksum and which check passed. A namespace ending in
`core` is the core module's alone.

A kind can also say `identity: true`: two records of different kinds under
it can then be one thing. Leave it out for a kind that only groups others,
such as `Workload` above, and records of two kinds under it (a Deployment and
a StatefulSet) are never joined. It is fixed once the server has stored the
kind; to change it, use a new name.

Three more settings go beside it, under `vocabulary`:

```json
"namespaces": [{"namespace": "io.k8s", "adapter": "kubernetes"}],
"aliases": {"k8s": "io.k8s"}
```

- `namespaces` pins a namespace to the one adapter that may publish it. An
  adapter's own module is claimed by whichever adapter asks first, unless
  you pin it.
- `aliases` give a namespace a short name of your choosing. An alias wins
  over a namespace's last segment, so it settles a short name that two
  namespaces share.

The adapter has to declare the kind too, in the declaration file the
settings name. Add an entry to its `kinds`:

```json
{"kind": "com.acme:Workload", "optional": true}
```

A declared kind the server does not hold is refused at start unless it is
`optional`. To see the refusal, drop `optional` from the entry and remove the
operator module: the kind is then required and not held, and the start
stops with:

```
boot: settings: adapters[0].declaration: ... kinds[3].kind: "com.acme:Workload" is not a registered kind: define it in the operator module, or mark it optional
```

An optional one is accepted and logged as inactive: its records are dropped
until the kind is defined. A source whose adapter has no active kinds is
neither synced nor sent webhooks; the server logs it once at start. Changes
take a restart.

Every source's adapter is still started at boot, with its secrets, to answer
`Describe`: its module is part of the vocabulary the kinds are checked
against. An adapter that doesn't answer, or whose module is refused, leaves
its sources idle until the next start, with a warning naming them, and
settings that name its terms wait for it. See
[the architecture](architecture.md#the-vocabulary-kinds).

`bearing adapter sync --settings FILE` builds the vocabulary from the same
operator module and checks the adapter's observations against it. It does
not read adapter declarations or run the active-kind checks. See
[ADR 10](adr/0010-configured-namespaced-kinds.md).

## Point a source at an adapter directory

An adapter that reads its API from a mapping, such as the generic OpenAPI
adapter, takes a directory ([ADR 14](adr/0014-adapter-authoring-golden-path.md))
holding `adapter_mapping.yaml`, `spec.lock` and `spec.json`. A Source names
it in `adapter_mapping`, next to `adapter`, never inside `settings`:

```json
"spec": {
  "adapter": "openapi",
  "adapter_mapping": "adapters/payments",
  "settings": {"base_url": "https://payments.example.com"}
}
```

- It is a local path, relative to the settings file's directory or
  absolute. A URL is refused, and so is anything that isn't a directory.
- Before the adapter starts, the server checks the directory and each of
  the three files: the owner must be the service user or root, and neither
  the group nor others may write them. Write access to these files decides
  what leaves your systems. The error names the path
  ([C-OPS-3](security/threat-model.md)).
- The server passes the adapter the checked, absolute path in
  `BEARING_ADAPTER_MAPPING_DIR`. Nothing else sets it.
- The adapter says in `Describe` whether it takes a directory. A Source that
  sets `adapter_mapping` for one that doesn't, or leaves it out for one that
  does, stops the start, naming the source and the adapter. An adapter at an
  address (`address` in `adapters`) can't have one: it reads its own files.

## Map terms and add rules

`mappings` and `rules` sit at the top level of the settings file too
([ADR 13](adr/0013-vocabulary-as-data.md)). A mapping relates two terms:
`broader` between two kinds, `exact_match` or `close_match` between two
kinds or two predicates. A rule says how to make a relation from each
observation of a kind: `key` is a Go template that renders the key of the
record the relation points at. A rule with `"guess": true` guesses, so
its facts are only proposed ([ADR 2](adr/0002-facts-carry-provenance.md)).
Names are written as in the operator module; the example's mapping uses a
`com.acme:Workload` kind defined there.

```json
{
  "mappings": [{
    "id": "svc-is-component", "version": 1,
    "subject": "acme:Workload", "predicate": "broader", "object": "Component",
    "justification": "Every Service fronts one of our components"
  }],
  "rules": [{
    "id": "team-label", "version": 1,
    "kind": "Component", "relation": "owned_by", "target_kind": "Team",
    "key": "catalog:team/{{ .team }}",
    "justification": "The team label names the owner"
  }]
}
```

The server records each one, with `settings` as its author, the first time
it starts with it. Starting again with the same entry records nothing new.
To change an entry, raise its `version`: the new version replaces the old
from that start on, and the old one stays on record with the time it ended.
Editing an entry without raising its version, or lowering a version, stops
the start and names the entry. An `id` names one entry across mappings and
rules. Removing an entry ends it at the next start.

Rules run as each observation arrives, inside the same write. What a
`key` template can read:

- `.kind` and `.key`: the observation's kind and key.
- The entity's attributes, by name. An attribute in the kind's own
  namespace is also there by its short name: `.labels` for `io.k8s:labels`.
  Use `index` for any other name with a colon: `{{ index . "com.other:owner" }}`.
- Nothing else: not the relations, the evidence link or other records.

Templates may use Go's built-in template functions and a copied subset of
[Sprig](https://masterminds.github.io/sprig/): `lower`, `upper`, `trim`,
`trimPrefix`, `trimSuffix`, `contains`, `hasPrefix`, `hasSuffix`,
`replace`, `trunc`, `quote`, `toString`, `splitList`, `join`, `b64enc`,
`b64dec`, `sha256sum`, `default`, `empty`, `coalesce`, `toJson`, `first`,
`last`, `has`, `regexMatch`, `regexFind` and `regexReplaceAll`. Nothing
reads the clock, the environment or randomness, so `now` or `env` stops
the start, naming the rule. So do `range`, `template`, `define`,
`block` and `printf`, and a template over 4 KiB: a template has no loops.

The key must be a full key in the observation's own system
(`catalog:team/payments` for a `catalog:` observation): a rule never joins
two systems; identity links do that. When the template renders nothing, or
reads a field the observation doesn't have, the rule quietly makes no fact.
Any other failure (a function's error, a field of the wrong type, a string
over 8 KiB passed to or returned by a function, a key over 2 KiB, a result
that is not a key or is in another system) also makes no fact, and is
logged as a warning naming the rule and counted in
`bearing.derive.failures`; the fact the rule made before stays open. When it
renders a different key than last time, or nothing, the fact it made before
closes, as one the adapter stopped sending would. An answer names the rule
behind each fact: `catalog-acme says pay (Component) owned_by payments
(Team), by rule team-label@1.`

Answers read the mappings in force when they are asked.

### The demo's mappings

GitHub and authentik publish their own terms in `Describe`, in their own
namespaces (`com.github`, `io.goauthentik`), and suggest how they map onto
the core's. `demo/settings.json` asserts those mappings so the five questions
answer from the first start: each adapter kind is `broader` than a core kind
(`com.github:User` and `io.goauthentik:User` are both a `Person`), and each
predicate with a core counterpart is an `exact_match` of it. Two adapters'
kinds under one core kind can join, because core kinds carry identity, so
GitHub's user and authentik's user can be one person. The suggestions wait in
`bearing vocab review`; accepting one the settings already assert is
refused as a second `broader`, so leave them, or reject them.
