// S8, o Postgres sob carga longa (docs/specs/benchmark.md, S8 e S9): o S2 com um Idempotency-Key novo em cada POST.
// TICK_AT (epoch ms) e o primeiro tick do job do worker: a tag tick e yes no minuto que comeca nele.
import http from 'k6/http';
import { check } from 'k6';
import { API } from './lib.js';
import { options as s2, body, handleSummary as s2Summary } from './s2.js';

export { setup } from './s2.js';

const tickAt = Number(__ENV.TICK_AT);
if (!(tickAt > 0)) throw new Error(`TICK_AT ${__ENV.TICK_AT}: use o epoch em ms do primeiro tick`);

// Uma submetrica so entra no summary com threshold: estes nao reprovam nada. Sem requisicao, a Trend da 0:
// a contagem de http_reqs diz se houve amostra.
const p99 = (tick) => `http_req_duration{scenario:plateau,expected_response:true,tick:${tick}}`;
const reqs = (tick) => `http_reqs{scenario:plateau,expected_response:true,tick:${tick}}`;
const noop = (tick) => ({ [p99(tick)]: ['p(99)>=0'], [reqs(tick)]: ['count>=0'] });
export const options = { ...s2, thresholds: { ...s2.thresholds, ...noop('yes'), ...noop('no') } };

export default function (data) {
  const now = Date.now();
  const res = http.post(`${API}/direct-messages`, body, {
    headers: { Authorization: `Bearer ${data.key}`, 'Content-Type': 'application/json', 'Idempotency-Key': crypto.randomUUID() },
    tags: { tick: now >= tickAt && now < tickAt + 60000 ? 'yes' : 'no' },
  });
  check(res, { accepted: (r) => r.status === 202 });
}

// O k6.txt do S2 mais o p99 da API no minuto do tick e no resto do patamar.
export function handleSummary(data) {
  const out = s2Summary(data);
  const values = (name) => (data.metrics[name] || {}).values || {};
  const ms = (tick) => (values(reqs(tick)).count > 0 ? values(p99(tick))['p(99)'].toFixed(1) : '');
  out[`${__ENV.OUT}/k6.txt`] += `tick_p99_ms=${ms('yes')}\nrest_p99_ms=${ms('no')}\n`;
  return out;
}
