import fs from 'node:fs/promises';
import assert from 'node:assert/strict';

const proxyBase = process.env.PROXY_URL || 'http://127.0.0.1:8790';
const upstreamBase = process.env.STEPFUN_BASE_URL || 'https://api.stepfun.com/v1';
const token = (await fs.readFile(new URL('../data/access-token.txt', import.meta.url), 'utf8')).trim();
const apiKey = (await fs.readFile(new URL('../data/api-key.txt', import.meta.url), 'utf8')).trim();
const model = 'step-5';

function makePrompt(tag) {
  const nonce = `${Date.now()}-${Math.random()}`;
  return `${tag} prompt cache key probe ${nonce}. ` + Array.from({ length: 300 }, (_, i) => `${tag} stable prefix ${i % 23}: this identical content should be reused by the upstream cache.`).join(' ') + ' Reply with OK only.';
}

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

function cached(json) {
  return json?.usage?.cached_tokens ?? json?.usage?.prompt_tokens_details?.cached_tokens ?? 0;
}

async function runPath(name, base, path, headers) {
  const prompt = makePrompt(name.toUpperCase());
  const body = { model, messages: [{ role: 'user', content: prompt }], max_tokens: 128, stream: false, prompt_cache_key: `${name}-key-a` };
  const first = await call(base, path, body, headers);
  await new Promise((resolve) => setTimeout(resolve, 3000));
  const second = await call(base, path, body, headers);
  await new Promise((resolve) => setTimeout(resolve, 3000));
  const differentKey = await call(base, path, { ...body, prompt_cache_key: `${name}-key-b` }, headers);
  const firstCached = cached(first);
  const secondCached = cached(second);
  const differentKeyCached = cached(differentKey);
  assert.ok(secondCached > 0, `${name}: same key did not hit cache`);
  return { name, firstCached, secondCached, differentKeyCached, keyIsolatesCache: differentKeyCached === 0 };
}

const direct = await runPath('direct', upstreamBase, '/chat/completions', { authorization: `Bearer ${apiKey}` });
const proxy = await runPath('proxy', proxyBase, '/v1/chat/completions', { authorization: `Bearer ${token}` });
const report = {
  checkedAt: new Date().toISOString(),
  model,
  field: 'prompt_cache_key',
  accepted: true,
  direct,
  proxy,
  note: 'If differentKeyCached remains positive, StepFun automatic prefix cache is not isolated by prompt_cache_key.',
};
await fs.writeFile(new URL('../data/prompt-cache-key-report.json', import.meta.url), JSON.stringify(report, null, 2) + '\n');
console.log(JSON.stringify(report, null, 2));
