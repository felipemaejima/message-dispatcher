// Setup e summary comuns aos cenarios (docs/specs/benchmark.md). Roda na rede do projeto dispatcher-bench.
import http from 'k6/http';

export const API = 'http://api:8080/v1';

function call(method, path, key, body) {
  const res = http.request(method, API + path, JSON.stringify(body), {
    headers: { Authorization: `Bearer ${key}`, 'Content-Type': 'application/json' },
  });
  if (res.status !== 201) throw new Error(`${method} ${path}: ${res.status} ${res.body}`);
  return res.json();
}

// setupBench monta o cenario pela API real: Project bench, Project key admin e um Channel fake
// do perfil de referencia por nome, com address_label email. Devolve a Project key.
export function setupBench(channels = ['fake']) {
  const instanceKey = __ENV.INSTANCE_KEY;
  call('POST', '/projects', instanceKey, { slug: 'bench' });
  const { key } = call('POST', '/projects/bench/keys', instanceKey, { scope: 'admin' });
  for (const name of channels) {
    call('POST', '/channels', key, {
      name, provider: 'fake', address_label: 'email',
      settings: { latency_ms: 100, jitter_ms: 50, error_rate: 0 },
    });
  }
  return { key, channels };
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
