# DESIGN.md — Integration Aggregator

## Architecture

A single HTTP service that orchestrates OAuth 2.0 authorization-code flows for
public providers (GitHub, Google, GitLab, and any OIDC-compatible provider)
through the [OpenBao](https://openbao.org) `oauthapp` secrets engine plugin.

Division of labor (as required):

| Component | Responsibility |
|-----------|----------------|
| **OpenBao** | Holds every secret: OAuth client secrets and all access/refresh tokens. |
| **oauthapp plugin** | Does the OAuth: builds authorization URLs, exchanges codes for tokens, stores tokens, refreshes expired tokens transparently. |
| **This service** | Registers providers, drives the consent flow, exposes the API. Implements **no** OAuth and **persists no** tokens. |

## Where things live

| Data | Location | Rationale |
|------|----------|-----------|
| OAuth client secrets | OpenBao (`oauth2/servers/{name}`) | Secrets never live in app files, logs, or the repo. |
| Access / refresh tokens | OpenBao (`oauth2/creds/{provider}_{user}`) | Plugin owns token lifecycle incl. refresh. |
| OAuth `state` values (`state → {provider, user}`) | Service memory (`State`) | Short-lived nonce; only needed during consent. |
| Async request status (`id → status/token/error`) | Service memory (`Requests`) | Satisfies the 202/poll requirement; single replica OK. |
| Provider metadata | OpenBao server config + service memory | OpenBao holds the secret; service holds runtime connection state. |

Nothing in service memory is ever written to disk.

## API

| Endpoint | Behavior |
|----------|----------|
| `POST /providers` | Register a provider (name, client ID, client secret). Secret → OpenBao only. |
| `POST /providers/{provider}/users/{user}/connect` | Generate state, remember `state → {provider, user}`, return the provider's authorization URL + state. |
| `GET /callback?code&state` | Validate state (single-use, then deleted), hand the code to the plugin for exchange, return `connected`. No token in the response. |
| `GET /{provider}/{user}` | Async: queue the request, return `202 Accepted` + `Location: /requests/{id}`. Does **not** block on OpenBao. |
| `GET /requests/{id}` | Poll for status/result. Returns `202` while queued/in-progress, `200` with the token when done. |
| `GET /healthz` | Liveness/readiness probe (never touches OpenBao). |

## Async flow (202 / poll)

`GET /{provider}/{user}` creates a `Request` in status `queued`, enqueues an id on a
per-`(provider,user)` shard channel, and returns immediately. A background
goroutine worker drains the shard queue, calls OpenBao `GET oauth2/creds/{provider}_{user}`
(the plugin refreshes expired tokens transparently), and marks the request
`done` (token) or `failed` (error). Polling `GET /requests/{id}` returns the
result. A single worker per shard guarantees no lost or duplicate fulfillment.

## What breaks at more than one replica (and the fix)

All async state (`Requests`) and OAuth `state` values live in **in-memory**
maps guarded by a `sync.Mutex`. With `replicaCount > 1`:

- A request queued on replica A can only be fulfilled by replica A's worker.
- A poll hitting replica B will never see replica A's request → `404` or
  perpetual `202`.
- OAuth `state` created on replica A won't be found on replica B during
  callback → consent flow breaks.

**Fix for production:** move both state stores to a shared, distributed store
(Redis, or a database such as PostgreSQL), and make request fulfillment
consume from a shared queue (e.g. Redis streams / a durable message bus) so any
replica can fulfill any request. OpenBao remains the single source of truth for
secrets/tokens, so that layer already scales.

## Security hygiene

- Client secrets and tokens are never logged and never returned by the service.
  The token is returned **only** from `GET /requests/{id}`, the token endpoint.
- The OAuth `state` is single-use (deleted after the callback) to prevent
  replay.
- OpenBao is accessed with a least-privilege policy (`oauth2/*`: read/update/list)
  scoped to the service's mount.
- Secrets enter the cluster at deploy time via a Kubernetes Secret created by
  `make up` from a local `.env` file; `.gitignore` excludes `.env*`, unseal
  keys, and root tokens.

## OpenBao dev mode

The local setup runs OpenBao in dev mode (unsealed, in-memory, no TLS, fixed
token). Dev mode skips persistence, unsealing, and TLS — acceptable for this
exercise; production would use a production OpenBao deployment with TLS,
authentication, and a sealed/HA backend.

## Production changes beyond replica scaling

- Replace in-memory state with Redis/PostgreSQL (multi-replica safety).
- Run OpenBao in production mode with TLS and a real auth method.
- Add request timeouts, retries with backoff, and rate limiting.
- Add structured logging (without secrets) and metrics/tracing.
- Pin container image tags; sign/verify images.
