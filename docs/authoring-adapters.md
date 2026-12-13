# Writing an adapter for an API with an OpenAPI spec

Bearing's generic adapter reads any HTTP API that has an OpenAPI (or
Swagger) spec. You don't write Go. You write a short YAML file that says
which routes to read and which fields to send, and Bearing checks it against
the spec before anything runs. The design is
[ADR 12](adr/0012-generic-openapi-adapter.md) and
[ADR 14](adr/0014-adapter-authoring-golden-path.md).

The loop:

```
bearing adapter init <name> --spec <file or https URL>   # writes the directory
  edit adapter_mapping.yaml                              # your editor checks it as you type
bearing adapter check <dir>                              # offline: against the pinned spec
bearing adapter test <dir> --explain <Kind>              # offline: what is sent, what is dropped
bearing adapter test <dir> -update                       # offline: write the golden
bearing adapter sync ...                                 # last: runs against the real API
```

Only `init` (when `--spec` is a URL) and `sync` use the network.

## 1. `init`

```
bearing adapter init payments --spec https://api.example.com/openapi.json --token-env SPEC_TOKEN
bearing adapter init payments --spec ./openapi.json --route /v1/services --route /v1/teams
```

It writes `adapters/payments/` (change it with `--dir`) and refuses to
overwrite one:

| File | What it is |
| --- | --- |
| `adapter_mapping.yaml` | What to read and send. The first line names the JSON Schema, pinned to a release tag, so an editor completes and validates it |
| `spec.lock` | Where the spec came from, and the sha256 of `spec.json` |
| `spec.json` | The spec, trimmed to the routes the mapping reads. Commit it |
| `fixtures/` | Responses that `test` replays |
| `testdata/` | The golden observations |
| `middleware.go` | Only with `--middleware`: the directory as a Go package, for what a mapping can't say |

The spec must be JSON. A URL must be https, with no user name or query
string (put a credential in an environment variable and name it with
`--token-env`). `--route` limits which list routes become kinds; without it
every list route does, which is a lot for a big API.

`init` guesses; you decide. It finds the routes that list items, names a
kind for each, builds a key from an `id` or `name` field (and from the
parameters that scope the route), finds where a path parameter's values come
from, how the API pages, and which fields hold another kind's record.

- **Only identity fields are ticked** (names, IDs). Every other field is a
  commented line: remove the `#` to send it. A map is listed one key at a
  time, as in `metadata.labels.team`.
- **Secret-looking fields are flagged**, and left unticked. `apiKey`,
  `x-api-key` and `clientSecret` all match: names are split at camelCase, `-`
  and `_`, and compared whole, case-insensitively (`token`, `secret`,
  `password`, `credential`, `auth`, `api_key`, `private_key`, `env`, `args`).
- **Kinds that hold stored payloads** (a `data` map) and kinds with secret
  names are left out. `init` says so.
- **`TODO` marks what it couldn't guess**, such as the namespace of your terms
  when the spec names no server. `check` fails until you replace each.
- **`init` never writes a `reason:`.** That is yours to give.

## 2. `check`

```
bearing adapter check adapters/payments
```

No network. It fails when the mapping:

- names a route, view, items field, paging field or field that the pinned
  spec doesn't have;
- reads a route with a method the spec doesn't describe (the adapter reads
  with `GET` or `QUERY`, and `POST` only when named);
- lacks a `reason:` where one is required, or the reason is empty or `TODO`:
  a secret-looking field, a whole map or list of objects, a named `POST`;
- is out of step with `spec.lock`: it names both sums.

```yaml
fields:
  - path: metadata.labels                # fails: a whole map
  - path: spec.containers[].env          # fails: secret-looking
    reason: "names only; values are never read"   # passes
```

## 3. `test`

```
bearing adapter test adapters/payments
bearing adapter test adapters/payments -update
bearing adapter test adapters/payments --explain Deployment
```

It runs `check` first (so `-update` can't bless a field `check` refuses),
then replays `fixtures/` through the same engine `sync` uses, with no
network, prints the observations and compares them with
`testdata/observations.jsonl`. The same command is the adapter's CI test.

A fixture is one JSON file per response in `fixtures/`:

```json
{"path": "/v1/services", "query": "limit=100", "body": {"items": []}}
```

`method` (default `GET`), `status` (default 200) and `headers` (such as
`Link`) are optional. A request matches a fixture by method, path and query,
exactly: the first page's query is `limit=100`, the next page's
`limit=100&continue=abc`. A request with no fixture fails the test and names
the missing path and the query's parameter names. `fixtures/config.json`,
`{"params": {"org": "acme"}}`, holds the Source's `params`. A paging link in a
fixture must point at `https://fixtures.invalid`.

Put values that must never leave (a password in an environment variable, a
token in an argument) in the fixtures: that is how you see them stay behind.

`--explain <Kind>` says, with no values:

```
fields sent (path -> term):
  metadata.name -> io.k8s:name (string, one)
dropped, not listed in the mapping (schema path, times):
  metadata.labels.*  6
  spec.template.spec.containers.env.value  6
```

Each dropped field is named by its path in the pinned spec, with map keys as
`*`, or `other` when the spec doesn't describe it.

## Middleware

If a mapping can't say it (a relation read from a URL inside an env var),
`init --middleware` writes `middleware.go`. It embeds the three runtime files
by name, and you register Go functions with `a.Use("Kind", handler)`. A
small `main` serves it with `adapter.Main`. Whatever a handler adds is
checked against the mapping again before it leaves.

## Limits

- Fixtures are written by hand for now. `test --record`, a hosted schema and a
  spec cache are later (ADR 14); the cases `init` and `check` don't cover are in
  [`edge-cases.md`](edge-cases.md).
- The secret heuristic misses some names. Nothing is sent unless you tick it,
  so a miss leaves a field unflagged, never sent.
