import fs from 'node:fs/promises';
import assert from 'node:assert/strict';

const proxyBase = process.env.PROXY_URL || 'http://127.0.0.1:8790';
const upstreamBase = process.env.STEPFUN_BASE_URL || 'https://api.stepfun.com/v1';
const token = (await fs.readFile(new URL('../data/access-token.txt', import.meta.url), 'utf8')).trim();
const apiKey = (await fs.readFile(new URL('../data/api-key.txt', import.meta.url), 'utf8')).trim();
const model = 'step-5';

async function call(base, path, body, headers) {
  const res = await fetch(base + path, {
    method: 'POST',
    headers: { 'content-type': 'application/json', ...headers },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(180000),
  });
  const json = await res.json();
  assert.equal(res.status, 200, JSON.stringify(json.error || {}));
  return json;
}

function text(json) {
  return (json.output || []).flatMap((item) => item.content || []).map((part) => part.text || '').join('');
}

async function runPath(name, base, path, headers) {
  const rows = [];
  for (const store of [false, true]) {
    const secret = store ? '8426' : '9527';
    const initial = await call(base, path, {
      model,
      input: `Remember the secret number ${secret}.`,
      max_output_tokens: 512,
      ...(store ? { store: true } : {}),
    }, headers);
    const chained = await call(base, path, {
      model,
      previous_response_id: initial.id,
      input: 'What was the secret number? Reply with only the number.',
      max_output_tokens: 512,
      ...(store ? { store: true } : {}),
    }, headers);
    rows.push({ store, initialId: initial.id, initialStored: initial.store ?? null, chainedText: text(chained), preserved: text(chained).includes(secret) });
  }
  return { name, rows };
}

const direct = await runPath('direct', upstreamBase, '/responses', { authorization: `Bearer ${apiKey}` });
const proxy = await runPath('proxy', proxyBase, '/v1/responses', { authorization: `Bearer ${token}` });
const report = { checkedAt: new Date().toISOString(), model, direct, proxy };
await fs.writeFile(new URL('../data/previous-response-id-report.json', import.meta.url), JSON.stringify(report, null, 2) + '\n');
console.log(JSON.stringify(report, null, 2));
