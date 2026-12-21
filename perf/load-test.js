import http from 'k6/http';
import { check, sleep } from 'k6';

export const options = {
  stages: [
    { duration: '30s', target: 10 },   // ramp up to 10 concurrent users
    { duration: '1m', target: 10 },    // sustain
    { duration: '30s', target: 50 },   // ramp up to 50
    { duration: '1m', target: 50 },    // sustain
    { duration: '30s', target: 0 },    // ramp down
  ],
  thresholds: {
    http_req_duration: ['p(95)<2000'], // p95 under 2s against local minikube
    http_req_failed: ['rate<0.05'],     // error rate under 5%
  },
};

const BASE = __ENV.AGGREGATOR_URL || 'http://localhost:8080';
const PROVIDER = __ENV.PROVIDER || 'github';
const USER = __ENV.USER || 'perf-user';

// Pre-registered provider + established connection assumed (see smoke test).
// Each VU repeatedly: requests a token (202), polls /requests/{id} until done.
export default function () {
  // Kick off async token retrieval.
  let res = http.get(`${BASE}/${PROVIDER}/${USER}`);
  check(res, {
    'retrieve accepted': (r) => r.status === 202,
  });

  const id = res.json().request_id;
  let done = false;
  for (let i = 0; i < 100; i++) {
    sleep(0.2);
    const poll = http.get(`${BASE}/requests/${id}`);
    check(poll, {
      'poll responded': (r) => r.status === 200 || r.status === 202,
    });
    if (poll.status === 200) {
      const body = poll.json();
      if (body.status === 'done') {
        done = true;
        break;
      }
      if (body.status === 'failed') {
        done = true;
        break;
      }
    }
  }
  check(null, { 'token retrieval completed': done });
  sleep(1);
}
