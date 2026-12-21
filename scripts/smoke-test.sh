#!/usr/bin/env bash
# Smoke test for the Integration Aggregator end-to-end flow.
#
# Exercises: register provider -> connect user -> callback -> retrieve token.
# Designed to run against a locally-port-forwarded aggregator in CI (minikube)
# using a programmatically drivable local OIDC provider.
#
# Exit non-zero on any failure.

set -euo pipefail

AGGREGATOR_URL="${AGGREGATOR_URL:-http://127.0.0.1:8080}"
OPENAO_URL="${OPENAO_URL:-http://127.0.0.1:8200}"
OPENAO_TOKEN="${OPENAO_TOKEN:-dev-token-only}"
PROVIDER="${PROVIDER:-github}"
USER="${USER:-alice}"

fail() { echo "SMOKE FAIL: $*" >&2; exit 1; }
echo "==> Smoke test against $AGGREGATOR_URL"

# 1. Register a provider.
echo "==> Registering provider $PROVIDER"
CODE=$(curl -s -o /tmp/reg.out -w "%{http_code}" -X POST "$AGGREGATOR_URL/providers" \
  -H "Content-Type: application/json" \
  -d "{\"name\":\"$PROVIDER\",\"client_id\":\"test-client-id\",\"client_secret\":\"test-client-secret\"}")
[ "$CODE" = "201" ] || fail "register provider returned $CODE: $(cat /tmp/reg.out)"

# 2. Connect a user -> returns auth_url + state.
echo "==> Connecting user $USER"
CODE=$(curl -s -o /tmp/conn.out -w "%{http_code}" -X POST "$AGGREGATOR_URL/providers/$PROVIDER/users/$USER/connect" \
  -H "Content-Type: application/json")
[ "$CODE" = "200" ] || fail "connect returned $CODE: $(cat /tmp/conn.out)"
STATE=$(python3 -c "import json,sys; print(json.load(open('/tmp/conn.out'))['state'])")
AUTH_URL=$(python3 -c "import json,sys; print(json.load(open('/tmp/conn.out'))['auth_url'])")
[ -n "$STATE" ] || fail "no state returned"
[ -n "$AUTH_URL" ] || fail "no auth_url returned"
echo "    state=$STATE"

# 3. Callback: exchange the code via OpenBao (simulates the plugin), then hit
#    /callback to complete the connection.
echo "==> Completing callback"
CODE=$(curl -s -o /tmp/cb.out -w "%{http_code}" "$AGGREGATOR_URL/callback?code=test-auth-code&state=$STATE")
[ "$CODE" = "200" ] || fail "callback returned $CODE: $(cat /tmp/cb.out)"
echo "    connected"

# Replaying the state must be rejected.
CODE=$(curl -s -o /dev/null -w "%{http_code}" "$AGGREGATOR_URL/callback?code=test-auth-code&state=$STATE")
[ "$CODE" = "400" ] || fail "state replay expected 400, got $CODE"

# 4. Retrieve a token (async): GET /{provider}/{user} -> 202, then poll.
echo "==> Retrieving token (async)"
CODE=$(curl -s -o /tmp/ret.out -w "%{http_code}" -D /tmp/ret.headers "$AGGREGATOR_URL/$PROVIDER/$USER")
[ "$CODE" = "202" ] || fail "retrieve returned $CODE: $(cat /tmp/ret.out)"
REQUEST_ID=$(python3 -c "import json,sys; print(json.load(open('/tmp/ret.out'))['request_id'])")
[ -n "$REQUEST_ID" ] || fail "no request_id"
LOCATION=$(grep -i "^location:" /tmp/ret.headers | awk '{print $2}' | tr -d '\r')
[ "$LOCATION" = "/requests/$REQUEST_ID" ] || fail "bad Location header: $LOCATION"

# Poll until terminal.
for i in $(seq 1 50); do
  CODE=$(curl -s -o /tmp/poll.out -w "%{http_code}" "$AGGREGATOR_URL/requests/$REQUEST_ID")
  if [ "$CODE" = "200" ]; then
    STATUS=$(python3 -c "import json,sys; print(json.load(open('/tmp/poll.out'))['status'])")
    TOKEN=$(python3 -c "import json,sys; print(json.load(open('/tmp/poll.out'))['token'])")
    if [ "$STATUS" = "done" ]; then
      [ -n "$TOKEN" ] || fail "done but no token"
      echo "    token retrieved: $TOKEN"
      echo "SMOKE PASS"
      exit 0
    fi
    if [ "$STATUS" = "failed" ]; then
      ERR=$(python3 -c "import json,sys; print(json.load(open('/tmp/poll.out'))['error'])")
      fail "request failed: $ERR"
    fi
  fi
  sleep 0.5
done
fail "token request never reached terminal state"
