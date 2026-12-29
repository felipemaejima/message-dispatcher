// S2, o gate (docs/specs/benchmark.md, S2): Direct messages pela API a RATE Publications/s, 1 Recipient x 1 Channel,
// em dois scenarios: warmup (WARMUP s, padrao 120) e plateau (PLATEAU s, padrao 600). Sem Idempotency-Key.
import http from 'k6/http';
import { check } from 'k6';
import { API, handleSummary as writeJSON, payloadHTML, setupBench } from './lib.js';

const rate = Number(__ENV.RATE);
const warmup = Number(__ENV.WARMUP || 120);
const plateau = Number(__ENV.PLATEAU || 600);
if (!(rate > 0) || !(warmup >= 0) || !(plateau > 0)) {
  throw new Error(`RATE ${__ENV.RATE}, WARMUP ${__ENV.WARMUP}, PLATEAU ${__ENV.PLATEAU}: use numeros positivos`);
}

// O k6 perde a iteracao enquanto inicia um VU alem dos pre-alocados: RATE/4 cobrem 250 ms de requisicoes em voo
// (uns 0,5 MiB por VU). Ate RATE VUs: uma API que leva mais de 1 s por requisicao ja reprova o gate.
const vus = Math.max(100, Math.ceil(rate / 4));
const arrival = (start, duration) => ({
  executor: 'constant-arrival-rate', rate, timeUnit: '1s', startTime: `${start}s`, duration: `${duration}s`,
  preAllocatedVUs: vus, maxVUs: Math.max(vus, rate),
});

// Os thresholds valem so no plateau e nao interrompem a rodada (sem abortOnFail).
const dropped = 'dropped_iterations{scenario:plateau}';
const api = 'http_req_duration{scenario:plateau,expected_response:true}';
export const options = {
  scenarios: { warmup: arrival(0, warmup), plateau: arrival(warmup, plateau) },
  thresholds: { [dropped]: ['count==0'], [api]: ['p(99)<100'] },
  summaryTrendStats: ['avg', 'min', 'med', 'max', 'p(90)', 'p(95)', 'p(99)'],
};

export const body = JSON.stringify({
  content: { fake: { subject: 'bench', html: payloadHTML() } },
  to: [{ addresses: { email: 'bench@example.com' } }],
});

export function setup() {
  return setupBench();
}

export default function (data) {
  const res = http.post(`${API}/direct-messages`, body, {
    headers: { Authorization: `Bearer ${data.key}`, 'Content-Type': 'application/json' },
  });
  check(res, { accepted: (r) => r.status === 202 });
}

// Alem do JSON, as leituras do gate em k6.txt, chave=valor, para o run.sh nao depender de jq.
// Sem iteracao perdida, o k6 pode nao trazer a submetrica: conta 0.
export function handleSummary(data) {
  const values = (name) => (data.metrics[name] || {}).values || {};
  const p99 = values(api)['p(99)'];
  return {
    ...writeJSON(data),
    [`${__ENV.OUT}/k6.txt`]: `dropped=${values(dropped).count || 0}\n` +
      `api_p99_ms=${p99 === undefined ? '' : p99.toFixed(1)}\naccepted=${values('checks').passes || 0}\n`,
  };
}
