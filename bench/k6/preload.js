// Pre-carga da fila direta pelo endpoint de publish do management (docs/specs/benchmark.md, Pre-carga).
import http from 'k6/http';
import { check } from 'k6';
import { randomBytes } from 'k6/crypto';
import encoding from 'k6/encoding';
import { setupBench } from './lib.js';

export { handleSummary } from './lib.js';

export const options = {
  scenarios: {
    preload: { executor: 'shared-iterations', vus: 20, iterations: Number(__ENV.PRELOAD), maxDuration: '2h' },
  },
  thresholds: { checks: ['rate==1'] },
};

// No 1m, o html ocupa o que cabe em 1 MiB menos 4 KiB. Montado uma vez, no init.
const size = { '1k': 1024, '64k': 65536, '1m': 1048576 - 4096 }[__ENV.PAYLOAD];
if (!size) throw new Error(`PAYLOAD ${__ENV.PAYLOAD}: use 1k, 64k ou 1m`);
const html = 'x'.repeat(size);

const url = 'http://rabbitmq:15672/api/exchanges/%2F/amq.default/publish';
const headers = {
  Authorization: `Basic ${encoding.b64encode(`app:${__ENV.RABBITMQ_PASSWORD}`)}`,
  'Content-Type': 'application/json',
};

// uuid4 monta um UUID v4 (RFC 9562) dos 16 bytes aleatorios do k6/crypto.
function uuid4() {
  const b = new Uint8Array(randomBytes(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

export function setup() {
  return setupBench();
}

export default function (data) {
  const content = {};
  for (const name of data.channels) content[name] = { subject: 'bench', html };
  const envelope = {
    version: 2, type: 'direct_message', project: 'bench', id: uuid4(),
    occurred_at: new Date().toISOString(), content,
    to: [{ addresses: { email: 'bench@example.com' } }],
  };
  const res = http.post(url, JSON.stringify({
    properties: { delivery_mode: 2, content_type: 'application/json' },
    routing_key: __ENV.QUEUE, payload: JSON.stringify(envelope), payload_encoding: 'string',
  }), { headers });
  check(res, { routed: (r) => r.status === 200 && r.json('routed') === true });
}
