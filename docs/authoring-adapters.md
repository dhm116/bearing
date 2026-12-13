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
  when the spec names no server. `check` fails until you replace each. A
  namespace it did guess (from the spec's server) has a comment above it: use a
  domain you own.
- **`init` never writes a `reason:`.** That is yours to give.
- **Keys.** The key is built from the parameters that scope the route (a field
  the item carries, such as the namespace, or else a `config:` part you supply
  in the Source's `params`), then the first of these fields the item has:
  `id`, `uid`, `name`, `metadata.name`, `metadata.uid`, `slug`, `login`, else
  `TODO`. It never picks `key`, which may be key material, and never
  `full_name`, since a key part can't hold a `/`.
- **Suggestions.** For a kind named like a core kind (`Team`, `Repository`),
  `init` writes a suggestion that it is `broader` than the core kind. A
  suggestion stays proposed until an operator accepts it (`bearing vocab
  accept`); nothing in your mapping gives a term meaning by itself.

## 2. `check`

```
bearing adapter check adapters/payments
```

No network. `check` and `test` use the current directory when you give none.
It fails when the mapping:

- names a route, view, items field, paging field or field that the pinned
  spec doesn't have;
- reads a route with a method the spec doesn't describe (the adapter reads
  with `GET` or `QUERY`, and `POST` only when named);
- lacks a `reason:` where one is required, or the reason is empty or `TODO`:
  a secret-looking field, a whole map or list of objects, a named `POST`. A
  secret-looking key part or reference needs a `fields` entry for the same
  path with a reason;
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

A fixture's `path` is the real request path with its parameters filled in
(`/orgs/acme/repos`), not the spec's template (`/orgs/{org}/repos`).

Put values that must never leave (a password in an environment variable, a
token in an argument) in the fixtures: that is how you see them stay behind.
They must be made-up secret-looking values, never real ones. Replace anything
real before you commit (see "Fixtures pasted from real API output" in
[`edge-cases.md`](edge-cases.md)).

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

## 4. Middleware

If a mapping can't say it (a relation read from a URL inside an env var),
`init --middleware` writes `middleware.go`. It embeds the three runtime files
by name, and you register Go functions with `a.Use("Kind", handler)`. A
small `main` serves it with `adapter.Main`. Whatever a handler adds is
checked against the mapping again before it leaves.

## 5. Run it

`sync` is the only step that needs credentials (`init` needs one only for a
spec behind a login). Until now you have used the files alone.

1. Commit the directory (`adapter_mapping.yaml`, `spec.lock`, `spec.json`,
   `fixtures/`, `testdata/`).
2. The server runs the generic adapter, `bearing-adapter-openapi`. Add an entry
   for it to the settings file's `adapters`, and a Source that names your
   directory. Credentials go in `secrets`, never in `settings`:

   ```json
   "adapters": [{"name": "openapi", "command": "/usr/local/bin/bearing-adapter-openapi",
                 "declaration": "/etc/bearing/declarations/openapi.json", "env": ["SSL_CERT_FILE"]}],
   "sources": [{"apiVersion": "bearing/v1alpha1", "kind": "Source", "metadata": {"name": "payments"},
     "spec": {"adapter": "openapi", "adapter_mapping": "adapters/payments", "schedule": "PT1H",
              "secrets": {"PAYMENTS_TOKEN": "env:BEARING_SECRET_PAYMENTS_TOKEN"},
              "settings": {"base_url": "https://payments.example.com", "token_env": "PAYMENTS_TOKEN",
                           "params": {"org": "acme"}}}}]
   ```

   The `declaration` file lists the kinds the adapter may emit and the access it
   needs, for the server to check at boot (see "Point a source at an adapter
   directory" and the declaration section in [`demo.md`](demo.md)).

   `base_url` is where the token goes, and only there. `params` holds the
   values your mapping's `config:` parameters and key parts read.
3. `adapter_mapping` is a path, relative to the settings file or absolute. At
   start the server checks the directory and its three runtime files: each must
   be owned by the service user or root, and not writable by group or others
   (C-OPS-3; `chmod -R go-w adapters/payments`). It then passes the adapter the
   checked absolute path in `BEARING_ADAPTER_MAPPING_DIR`. The adapter reads
   the three files only, and refuses a `spec.json` that doesn't match
   `spec.lock`.
4. To try it by hand first, set `BEARING_ADAPTER_MAPPING_DIR` to the directory
   and run `bearing adapter sync --config payments.json -- bin/bearing-adapter-openapi`.

If you wrote middleware (`init --middleware`), the adapter is your own binary
instead of `bearing-adapter-openapi`, and its Source sets no `adapter_mapping`:
the files are embedded in the binary. Its `main` is a few lines:

```go
package main

import (
	"os"

	"bearing.example/adapters/payments" // the directory's package
	"bearing.example/pkg/adapter"
)

func main() {
	a, err := payments.New()
	if err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(adapter.Main("payments", "0.1.0", a))
}
```

Build it with `go build -o bin/bearing-adapter-payments ./cmd/bearing-adapter-payments`
and put that path in the settings' `adapters[].command`.

## Limits

- Fixtures are written by hand for now. `test --record`, a hosted schema and a
  spec cache are later (ADR 14); the cases `init` and `check` don't cover are in
  [`edge-cases.md`](edge-cases.md).
- The secret heuristic misses some names. Nothing is sent unless you tick it,
  so a miss leaves a field unflagged, never sent.
