// S8, o Postgres sob carga longa (docs/specs/benchmark.md, S8 e S9): o S2 com um Idempotency-Key novo em cada POST.
// TICK_AT (epoch ms) e o primeiro tick do job do worker: a tag tick e yes no minuto que comeca nele.
import { metricValues, postDirectMessage } from './lib.js';
import { options as s2, body, handleSummary as s2Summary } from './s2.js';

export { setup } from './s2.js';

const tickAt = Number(__ENV.TICK_AT);
if (!(tickAt > 0)) throw new Error(`TICK_AT ${__ENV.TICK_AT}: use o epoch em ms do primeiro tick`);

// Uma submetrica so entra no summary com threshold: estes nao reprovam nada. Sem requisicao, a Trend da 0:
// a contagem de http_reqs diz se houve amostra. tick e yes no minuto do tick; tick_min (0 a 9) segue o DELETE,
// que pode passar do minuto.
const p99 = (tag) => `http_req_duration{scenario:plateau,expected_response:true,${tag}}`;
const reqs = (tag) => `http_reqs{scenario:plateau,expected_response:true,${tag}}`;
const minutes = [...Array(10).keys()].map((m) => `tick_min:${m}`);
const noop = (tags) => Object.assign({}, ...tags.map((t) => ({ [p99(t)]: ['p(99)>=0'], [reqs(t)]: ['count>=0'] })));
export const options = { ...s2, thresholds: { ...s2.thresholds, ...noop(['tick:yes', 'tick:no', ...minutes]) } };

export default function (data) {
  const m = Math.floor((Date.now() - tickAt) / 60000);
  const tags = { tick: m === 0 ? 'yes' : 'no' };
  if (m >= 0 && m < 10) tags.tick_min = String(m);
  postDirectMessage(data.key, body, { headers: { 'Idempotency-Key': crypto.randomUUID() }, tags });
}

// O k6.txt do S2 mais o p99 da API no minuto do tick, no resto do patamar e em cada um dos 10 minutos desde o tick.
export function handleSummary(data) {
  const out = s2Summary(data);
  const ms = (tag) => (metricValues(data, reqs(tag)).count > 0 ? metricValues(data, p99(tag))['p(99)'].toFixed(1) : '');
  out[`${__ENV.OUT}/k6.txt`] += `tick_p99_ms=${ms('tick:yes')}\nrest_p99_ms=${ms('tick:no')}\n` +
    `tick_min_p99_ms=${minutes.map((t) => ms(t) || '-').join(' ')}\n`;
  return out;
}
