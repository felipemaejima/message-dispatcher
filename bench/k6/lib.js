// Setup, POST e summary comuns aos cenarios (docs/specs/benchmark.md). Roda na rede do projeto dispatcher-bench.
import http from 'k6/http';
import { check } from 'k6';

export const API = 'http://api:8080/v1';

export const summaryTrendStats = ['avg', 'min', 'med', 'max', 'p(90)', 'p(95)', 'p(99)'];

// post cria um recurso pela API e devolve o JSON do 201; outro status aborta o setup.
function post(path, key, body) {
  const res = http.post(API + path, JSON.stringify(body), {
    headers: { Authorization: `Bearer ${key}`, 'Content-Type': 'application/json' },
  });
  if (res.status !== 201) throw new Error(`POST ${path}: ${res.status} ${res.body}`);
  return res.json();
}

// postDirectMessage manda o body a POST /v1/direct-messages com a Project key e confere o 202 no check accepted.
// headers soma cabecalhos aos de sempre; o resto vai como params do k6 (tags).
export function postDirectMessage(key, body, { headers = {}, ...params } = {}) {
  const res = http.post(`${API}/direct-messages`, body, {
    ...params,
    headers: { Authorization: `Bearer ${key}`, 'Content-Type': 'application/json', ...headers },
  });
  check(res, { accepted: (r) => r.status === 202 });
}

// metricValues devolve os values de uma metrica do summary, {} sem ela.
export const metricValues = (data, name) => (data.metrics[name] || {}).values || {};

// checksPassed devolve os checks que passaram, 0 sem nenhum.
export const checksPassed = (data) => metricValues(data, 'checks').passes || 0;

// Os Channels fake de cada cenario (S), com address_label email: nome, settings e rate_limit. Fora do mapa, o
// Channel fake do perfil de referencia: latency 100, jitter 50, error 0, sem rate_limit.
const reference = { latency_ms: 100, jitter_ms: 50, error_rate: 0 };
const scenarioChannels = {
  s5: [{ name: 'fake-a' }, { name: 'fake-b' }, { name: 'fake-c' }],
  s6: [{ name: 'fake', settings: { ...reference, error_rate: 0.1 } }],
  s7: [{ name: 'fake', rate_limit: 100 }],
};

// setupBench monta o cenario pela API real: Project bench, Project key admin e os Channels do cenario.
// Devolve a Project key e os nomes dos Channels.
export function setupBench() {
  const instanceKey = __ENV.INSTANCE_KEY;
  post('/projects', instanceKey, { slug: 'bench' });
  const { key } = post('/projects/bench/keys', instanceKey, { scope: 'admin' });
  const channels = scenarioChannels[__ENV.S] || [{ name: 'fake' }];
  for (const { name, settings = reference, rate_limit = null } of channels) {
    post('/channels', key, { name, provider: 'fake', address_label: 'email', settings, rate_limit });
  }
  return { key, channels: channels.map((c) => c.name) };
}

// payloadHTML devolve o html do content no tamanho de PAYLOAD. No 1m, o que cabe em 1 MiB menos 4 KiB.
export function payloadHTML() {
  const size = { '1k': 1024, '64k': 65536, '1m': 1048576 - 4096 }[__ENV.PAYLOAD];
  if (!size) throw new Error(`PAYLOAD ${__ENV.PAYLOAD}: use 1k, 64k ou 1m`);
  return 'x'.repeat(size);
}

// handleSummary grava o summary do k6 em JSON na pasta da rodada (OUT).
export function handleSummary(data) {
  return { [`${__ENV.OUT}/k6-summary.json`]: JSON.stringify(data, null, 2) };
}
