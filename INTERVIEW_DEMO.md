# Interview Demo Guide — Integration Aggregator

Use this document to walk the interviewer through your implementation.
It mirrors what the reviewers will look for (see the rubric in `README.md`):
working flow (40%), Kubernetes/Terraform (25%), code quality (20%),
security hygiene (10%), async + performance (5%).

---

## 1. Elevator pitch (30 seconds)

> "Product teams keep re-implementing OAuth for GitHub/Google/OIDC. I built one
> internal HTTP service other services can ask for a user's access token,
> instead of each handling OAuth themselves.
>
> Division of labor:
> - **OpenBao** holds every secret: OAuth client secrets and all tokens.
> - **openbao-plugin-secrets-oauthapp** does the OAuth: authorization-code
>   exchange, token storage, refresh before expiry.
> - **My service** orchestrates: registers providers, drives the consent flow,
>   and exposes the API. It implements **no** OAuth and **persists no** tokens."

---

## 2. Repository map — what lives where

| Path | Purpose |
|------|---------|
| `go.mod` | Module `github.com/Rizwank123/integration-aggregator-takehome`, Go 1.25 |
| `cmd/aggregator/main.go` | Entry point: reads env, builds `Service`, starts HTTP server, graceful shutdown |
| `internal/aggregator/service.go` | Core orchestration: register/connect/callback/retrieve, async worker lifecycle |
| `internal/aggregator/store.go` | In-memory `State` (OAuth `state` → provider/user) and `Requests` (async status) |
| `internal/aggregator/async.go` | Background worker per `(provider,user)` shard; fulfills via OpenBao |
| `internal/openbao/client.go` | HTTP client for the oauthapp plugin (`servers`, `auth-code-url`, `creds`) |
| `internal/server/handlers.go` | HTTP handlers for all required endpoints + `/healthz` |
| `internal/server/server.go` | HTTP server wrapper with timeouts |
| `internal/server/handlers_test.go`, `service_test.go`, `client_test.go`, `store_test.go` | Unit tests against `httptest` fakes |
| `deploy/helm/integration-aggregator/` | Hand-authored Helm chart (deployment, service, values, probes, resources) |
| `docker/Dockerfile` | Multi-stage, distroless-ish alpine image |
| `Makefile` | Idempotent `make up` / `make down` / `build` / `test` / `perf` |
| `.github/workflows/ci.yml` | Go tests → minikube → `make up` → smoke test → k6 perf → artifact |
| `perf/load-test.js` | k6 load test against the async token path |
| `scripts/smoke-test.sh` | Programmatic E2E flow for CI/local OIDC provider |
| `DESIGN.md` | Architecture, data placement, multi-replica limits + fix |
| `.env.example` | Local env template (secrets never committed) |

Key files are all under ~300 lines each (the rubric asks for this).

---

## 3. The three required flows (walk these on a whiteboard)

### Flow A — Register a provider
`POST /providers` with `{name, client_id, client_secret}`

```
Caller ──POST /providers──> Service ──write server config (client secret)──> OpenBao
                                                   (oauth2/servers/{name})
Service <──201 Created────────────────────────────────────────────────────── OpenBao
Service ──201─────────────────────────────────────────────────────────────> Caller
```

**Code to point at:** `service.RegisterProvider()` → `openbao.RegisterProvider()`
Writes `provider`, `client_id`, `client_secret`, `redirect_url` to
`oauth2/servers/{name}`. The client secret goes to OpenBao **only** — it is
never logged, never returned, never stored in app memory.

### Flow B — Connect a user (consent)
`POST /providers/{provider}/users/{user}/connect` → returns `auth_url` + `state`

```
Caller ──POST .../connect──> Service
Service ──generate state, remember state→{provider,user}──> memory (State)
Service ──POST oauth2/auth-code-url (server, state)──> OpenBao
OpenBao ──returns provider consent URL──> Service
Service ──200 {auth_url, state}──> Caller
Caller sends user to auth_url → Provider consent → redirect /callback?code&state
Caller ──GET /callback?code&state──> Service
Service ──validate state (single-use, delete it)──> memory
Service ──POST oauth2/creds/{provider}_{user} {code}──> OpenBao
OpenBao exchanges code for tokens, stores them──> OpenBao (oauth2/creds/...)
Service ──200 {status: connected}──> Caller   (NO token in response)
```

**Code to point at:** `service.ConnectUser()` → `openbao.AuthCodeURL()`;
`service.Callback()` → `openbao.ExchangeCode()`.
Security: `state` is single-use (deleted after callback → replay rejected with 400).
The connect response contains **no** `access_token`.

### Flow C — Retrieve a token (async, 202 / poll)
`GET /{provider}/{user}` → `202 Accepted` + `Location: /requests/{id}`

```
Caller ──GET /{p}/{u}──> Service
Service ──create Request (queued), enqueue id──> memory (Requests)
Service ──202 + Location /requests/{id}───────────> Caller
                    │
Worker (goroutine) drains queue ──GET oauth2/creds/{p}_{u}──> OpenBao
                                            (plugin refreshes if expired)
OpenBao ──returns fresh access token─────────────> Worker
Worker ──mark Request done, hold token───────────> memory
Caller ──GET /requests/{id} (poll)───────────────> Service
Service ──200 {status: done, token}──────────────> Caller   (token only here)
```

**Code to point at:** `service.RetrieveToken()` (returns 202, never blocks on OpenBao);
`worker.fulfill()` (reads from OpenBao, marks done/failed);
`server.getRequest()` (poll endpoint).
The token is returned **only** from `GET /requests/{id}` — satisfying the
"token never in a log or non-token HTTP response" requirement.

---

## 4. Async design — single worker per shard

In `service.RetrieveToken()`:
- A request is created in status `queued` and enqueued on a channel sharded by
  `provider:user`.
- One goroutine worker per shard drains that channel. Because there is exactly
  one consumer per shard, a request cannot be fulfilled twice, and it cannot be
  lost while the service is up.
- The worker calls `openbao.ReadToken(creds/{provider}_{user})`. The plugin
  transparently refreshes expired tokens — the service builds **no** cache or
  refresh logic (per requirements).

**Multi-replica limitation** (be ready to explain): `Requests` and `State` are
in-memory maps guarded by `sync.Mutex`. With `replicaCount > 1`:
- A poll hitting replica B won't see a request queued on replica A → `404` or
  perpetual `202`.
- An OAuth `state` created on replica A won't be found on replica B during
  callback → consent breaks.

**Fix for production:** move both stores to a shared distributed store
(Redis or PostgreSQL) and fulfill from a shared durable queue (Redis Streams /
message bus) so any replica can serve any request. OpenBao remains the single
source of truth for secrets/tokens, so that layer already scales.

Documented in `DESIGN.md` under "What breaks at more than one replica".

---

## 5. Security hygiene (rubric: 10%)

- **No secrets in repo or logs:** `.gitignore` covers `.env*`, unseal keys,
  root tokens. Secrets enter the cluster at deploy time via a Kubernetes Secret
  created by `make up` from a local `.env` file.
- **Client secrets & tokens never logged or returned:** The token is returned
  only from `GET /requests/{id}`. `POST /connect` returns no token.
- **Least-privilege OpenBao policy:** `oauth2/*` with `read/update/list`
  capabilities, scoped to the service mount (set up in `make openbao-deploy`).
- **Single-use OAuth state:** deleted after callback to prevent replay.
- **OpenBao dev mode locally:** noted in `DESIGN.md` (skips persistence,
  unsealing, TLS — acceptable for the exercise).

---

## 6. How to run it (live demo commands)

```bash
# 1. Copy env template and fill in secrets
cp .env.example .env
# edit .env: OPENBAO_TOKEN, REDIRECT_URL, SCOPES

# 2. Bring up minikube + OpenBao + service (idempotent)
make up

# 3. Get the service URL
minikube service integration-aggregator --namespace default --url

# 4. Register a provider
curl -X POST $URL/providers \
  -H "Content-Type: application/json" \
  -d '{"name":"github","client_id":"...","client_secret":"..."}'

# 5. Connect a user (returns auth_url + state)
curl -X POST $URL/providers/github/users/alice/connect

# 6. User completes consent in browser, then callback
curl "$URL/callback?code=<code>&state=<state>"

# 7. Retrieve token (async)
curl -i $URL/github/alice          # → 202 + Location: /requests/<id>
curl $URL/requests/<id>            # → poll until 200 {status: done, token}

# 8. Teardown
make down
```

Run tests: `go test ./... && go vet ./...`
Run perf: `make perf` (k6, see `perf/load-test.js`)

---

## 7. CI (rubric: green CI on final commit)

`.github/workflows/ci.yml` runs on every push:
1. `test` — `go test ./... && go vet ./...`
2. `e2e` — `medyagh/setup-minikube` → build + load image → `make up` →
   `scripts/smoke-test.sh` against a local OIDC provider → `make perf` →
   upload `perf/report.txt` as artifact → `make down`

The smoke test uses a programmatically drivable local OIDC provider so
interactive consent is not needed in CI.

---

## 8. Anticipated interview questions & answers

**Q: Why does the service not implement OAuth itself?**
A: Per the division of labor, OpenBao + the oauthapp plugin own the OAuth
protocol (authorization-code exchange, token storage, refresh). My service only
orchestrates: it registers providers, drives consent, and exposes the API. It
persists no tokens and holds no client secrets.

**Q: Where do tokens live?**
A: Only in OpenBao, under `oauth2/creds/{provider}_{user}`. The service keeps
only the in-memory async request status and short-lived OAuth `state` values.

**Q: How does the 202/poll flow avoid blocking on OpenBao?**
A: `GET /{provider}/{user}` creates a `Request`, enqueues its ID, and returns
immediately with `202` + `Location`. A background worker fulfills it against
OpenBao; the caller polls `GET /requests/{id}`.

**Q: What breaks with more than one replica?**
A: In-memory `Requests` and `State` are per-process. A poll or callback landing
on a different replica won't find the request/state. Fix: shared Redis/Postgres
for state + a distributed durable queue for fulfillment.

**Q: How do you prevent state replay?**
A: The OAuth `state` is stored once and deleted when the callback consumes it.
A second callback with the same `state` returns `400 invalid or expired state`.

**Q: Why one worker per `(provider,user)` shard instead of one global queue?**
A: It guarantees ordering and at-most-once fulfillment per connection without
needing distributed coordination, and it satisfies the single-replica
requirement simply. For multiple replicas, this becomes a shared queue.

**Q: How are secrets deployed?**
A: `make up` reads `.env` (never committed) and creates a Kubernetes Secret
`integration-aggregator-env` with `openbao-token` and `redirect-url`. The Helm
deployment mounts it via `secretKeyRef`.

**Q: What would you change for production?**
A: Distributed state store, production OpenBao with TLS/auth, image pinning,
rate limiting, retries with backoff, structured logging (no secrets), metrics,
and multi-region OpenBao HA.

---

## 9. One-line summary to open with

> "It's a Go service that orchestrates OAuth via OpenBao's oauthapp plugin:
> OpenBao holds all secrets and tokens, the plugin does the OAuth, and my
> service exposes register/connect/token-retrieve APIs with an async 202/poll
> token path, deployed with an idempotent Makefile, a hand-authored Helm chart,
> and green CI on minikube."

---

Save this as `INTERVIEW_DEMO.md` in the repo root and commit it — it doubles as
documentation reviewers can read.
