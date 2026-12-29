// S9, as contagens de uma Publication de 2M Deliveries (docs/specs/benchmark.md, S8 e S9): 20 GET
// /v1/publications/{PUBLICATION} em sequencia, depois da semente. Confere o 200 e que as contagens somam o recipient_count.
import http from 'k6/http';
import { check } from 'k6';
import { API, handleSummary as writeJSON, setupBench } from './lib.js';

const id = __ENV.PUBLICATION;
const gets = 'http_req_duration{scenario:counts}';
export const options = {
  scenarios: { counts: { executor: 'per-vu-iterations', vus: 1, iterations: 20, maxDuration: '30m' } },
  thresholds: { [gets]: ['p(99)>=0'] }, // so para a submetrica entrar no summary
  summaryTrendStats: ['avg', 'min', 'med', 'max', 'p(90)', 'p(95)', 'p(99)'],
};

export function setup() {
  return setupBench();
}

export default function (data) {
  const res = http.get(`${API}/publications/${id}`, { headers: { Authorization: `Bearer ${data.key}` } });
  check(res, {
    counted: (r) => r.status === 200 &&
      r.json('delivery_counts').reduce((n, c) => n + c.count, 0) === r.json('recipient_count'),
  });
}

// Alem do JSON, p50, p99 e os GET conferidos em k6.txt, chave=valor.
export function handleSummary(data) {
  const v = (data.metrics[gets] || {}).values || {};
  const ms = (x) => (x === undefined ? '' : x.toFixed(1));
  return {
    ...writeJSON(data),
    [`${__ENV.OUT}/k6.txt`]: `ok=${((data.metrics.checks || {}).values || {}).passes || 0}\n` +
      `p50_ms=${ms(v.med)}\np99_ms=${ms(v['p(99)'])}\n`,
  };
}
