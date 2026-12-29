// S7, chegada acima do rate limit (docs/specs/benchmark.md, S5, S6 e S7): Direct messages de 100 Recipients pela API
// num Channel com rate_limit 100, a RATE Deliveries/s (padrao 200: 2 Publications/s) por PLATEAU s (padrao 600).
import http from 'k6/http';
import { check } from 'k6';
import { API, handleSummary as writeJSON, payloadHTML, setupBench } from './lib.js';

const rate = Number(__ENV.RATE);
const plateau = Number(__ENV.PLATEAU || 600);
if (!(rate > 0) || !Number.isInteger(rate) || !(plateau > 0)) {
  throw new Error(`RATE ${__ENV.RATE}, PLATEAU ${__ENV.PLATEAU}: use inteiro positivo e numero positivo`);
}

// RATE Deliveries/s de 100 Recipients sao RATE Publications a cada 100 s.
export const options = {
  scenarios: {
    arrival: {
      executor: 'constant-arrival-rate', rate, timeUnit: '100s', duration: `${plateau}s`,
      preAllocatedVUs: 10, maxVUs: 100,
    },
  },
};

const to = Array.from({ length: 100 }, (_, i) => ({ addresses: { email: `bench${i}@example.com` } }));
const body = JSON.stringify({ content: { fake: { subject: 'bench', html: payloadHTML() } }, to });

export function setup() {
  return setupBench();
}

export default function (data) {
  const res = http.post(`${API}/direct-messages`, body, {
    headers: { Authorization: `Bearer ${data.key}`, 'Content-Type': 'application/json' },
  });
  check(res, { accepted: (r) => r.status === 202 });
}

// Alem do JSON, as Publications aceitas em k6.txt, para o run.sh conferir sent = 100 x accepted sem jq.
export function handleSummary(data) {
  return { ...writeJSON(data), [`${__ENV.OUT}/k6.txt`]: `accepted=${((data.metrics.checks || {}).values || {}).passes || 0}\n` };
}
