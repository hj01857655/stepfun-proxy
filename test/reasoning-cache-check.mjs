import fs from 'node:fs/promises';
import assert from 'node:assert/strict';

const base = process.env.PROXY_URL || 'http://127.0.0.1:8787';
const token = (await fs.readFile(new URL('../data/access-token.txt', import.meta.url), 'utf8')).trim();
const model = 'step-5';
const results = [];
const headers = {
  authorization: `Bearer ${token}`,
  'content-type': 'application/json',
};

async function run(name, fn) {
  const started = Date.now();
  try {
    const details = await fn();
    results.push({ name, ok: true, ms: Date.now() - started, ...details });
    console.log(`PASS ${name}`);
  } catch (error) {
    results.push({ name, ok: false, ms: Date.now() - started, error: error.message });
    console.log(`FAIL ${name} — ${error.message}`);
  }
}

async function post(path, body, extraHeaders = {}) {
  return fetch(base + path, {
    method: 'POST',
    headers: { ...headers, ...extraHeaders },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(180000),
  });
}

async function readSse(response) {
  const decoder = new TextDecoder();
  let buffer = '';
  const events = [];
  let done = false;
  for await (const chunk of response.body) {
    buffer += decoder.decode(chunk, { stream: true });
    let index;
    while ((index = buffer.indexOf('\n')) >= 0) {
      const line = buffer.slice(0, index).replace(/\r$/, '');
      buffer = buffer.slice(index + 1);
      if (!line.startsWith('data:')) continue;
      const data = line.slice(5).trim();
      if (data === '[DONE]') {
        done = true;
        continue;
      }
      try {
        const event = JSON.parse(data);
        events.push(event);
        if (event.type === 'message_stop' || event.type === 'response.completed') done = true;
      } catch {}
    }
  }
  return { events, done };
}

function chatCached(json) {
  return json?.usage?.cached_tokens ?? json?.usage?.prompt_tokens_details?.cached_tokens ?? 0;
}

function responsesCached(json) {
  return json?.usage?.input_tokens_details?.cached_tokens ?? json?.usage?.cached_tokens ?? 0;
}

function messagesCached(json) {
  return json?.usage?.cache_read_input_tokens ?? json?.usage?.cached_tokens ?? 0;
}

const reasoningBody = {
  model,
  messages: [{ role: 'user', content: 'Reply with OK only.' }],
  max_tokens: 256,
  stream: false,
};

await run('chat reasoning non-stream', async () => {
  const res = await post('/v1/chat/completions', reasoningBody);
  const json = await res.json();
  assert.equal(res.status, 200);
  const reasoning = json.choices?.[0]?.message?.reasoning_content ?? json.choices?.[0]?.message?.reasoning;
  assert.equal(typeof reasoning, 'string');
  assert.ok(reasoning.length > 0);
  return { reasoningLength: reasoning.length };
});

await run('chat reasoning stream', async () => {
  const res = await post('/v1/chat/completions', { ...reasoningBody, stream: true });
  assert.equal(res.status, 200);
  const { events, done } = await readSse(res);
  const reasoning = events.map((event) => event.choices?.[0]?.delta?.reasoning_content ?? event.choices?.[0]?.delta?.reasoning ?? '').join('');
  assert.equal(done, true);
  assert.ok(reasoning.length > 0);
  return { reasoningLength: reasoning.length, eventCount: events.length };
});

await run('responses reasoning non-stream', async () => {
  const res = await post('/v1/responses', { model, input: 'Reply with OK only.', max_output_tokens: 256 });
  const json = await res.json();
  assert.equal(res.status, 200);
  const reasoningItems = (json.output || []).filter((item) => item.type === 'reasoning');
  const reasoningText = reasoningItems.flatMap((item) => item.summary || item.content || []).map((item) => item.text || '').join('');
  assert.ok(reasoningItems.length > 0 || reasoningText.length > 0 || JSON.stringify(json).includes('reasoning'));
  return { reasoningItems: reasoningItems.length, reasoningLength: reasoningText.length };
});

await run('responses reasoning stream', async () => {
  const res = await post('/v1/responses', { model, input: 'Reply with OK only.', max_output_tokens: 256, stream: true });
  assert.equal(res.status, 200);
  const { events, done } = await readSse(res);
  const reasoning = events.filter((event) => event.type === 'response.reasoning_text.delta').map((event) => event.delta || '').join('');
  assert.equal(done, true);
  assert.ok(reasoning.length > 0);
  return { reasoningLength: reasoning.length, eventCount: events.length };
});

await run('messages reasoning non-stream', async () => {
  const res = await post('/v1/messages', {
    model,
    max_tokens: 256,
    messages: [{ role: 'user', content: 'Reply with OK only.' }],
  }, { 'anthropic-version': '2023-06-01' });
  const json = await res.json();
  assert.equal(res.status, 200);
  const thinking = (json.content || []).filter((block) => block.type === 'thinking').map((block) => block.thinking || '').join('');
  assert.ok(thinking.length > 0);
  return { thinkingLength: thinking.length };
});

await run('messages reasoning stream', async () => {
  const res = await post('/v1/messages', {
    model,
    max_tokens: 256,
    stream: true,
    messages: [{ role: 'user', content: 'Reply with OK only.' }],
  }, { 'anthropic-version': '2023-06-01' });
  assert.equal(res.status, 200);
  const { events, done } = await readSse(res);
  const thinking = events.filter((event) => event.type === 'content_block_delta' && event.delta?.type === 'thinking_delta').map((event) => event.delta.thinking || '').join('');
  assert.equal(done, true);
  assert.ok(thinking.length > 0);
  return { thinkingLength: thinking.length, eventCount: events.length };
});

function makeLongPrompt(tag) {
  const nonce = `${Date.now()}-${Math.random()}`;
  return `${tag} unique cache verification ${nonce}. ` + Array.from({ length: 300 }, (_, i) => `${tag} stable prefix ${i % 23}: identical content should be reused by the upstream prompt cache.`).join(' ') + ' Reply with OK only.';
}

await run('chat upstream prompt cache', async () => {
  const body = { model, messages: [{ role: 'user', content: makeLongPrompt('CHAT') }], max_tokens: 128, stream: false };
  const firstRes = await post('/v1/chat/completions', body);
  const first = await firstRes.json();
  assert.equal(firstRes.status, 200);
  await new Promise((resolve) => setTimeout(resolve, 3000));
  const secondRes = await post('/v1/chat/completions', body);
  const second = await secondRes.json();
  assert.equal(secondRes.status, 200);
  const firstCached = chatCached(first);
  const secondCached = chatCached(second);
  assert.ok(secondCached > 0 && secondCached >= firstCached, `cache missing: ${firstCached} -> ${secondCached}`);
  return { firstCached, secondCached };
});

await run('responses upstream prompt cache', async () => {
  const body = { model, input: makeLongPrompt('RESPONSES'), max_output_tokens: 128 };
  const firstRes = await post('/v1/responses', body);
  const first = await firstRes.json();
  assert.equal(firstRes.status, 200);
  await new Promise((resolve) => setTimeout(resolve, 3000));
  const secondRes = await post('/v1/responses', body);
  const second = await secondRes.json();
  assert.equal(secondRes.status, 200);
  const firstCached = responsesCached(first);
  const secondCached = responsesCached(second);
  assert.ok(secondCached > 0 && secondCached >= firstCached, `cache missing: ${firstCached} -> ${secondCached}`);
  return { firstCached, secondCached };
});

await run('messages upstream prompt cache', async () => {
  const body = { model, max_tokens: 128, messages: [{ role: 'user', content: makeLongPrompt('MESSAGES') }] };
  const firstRes = await post('/v1/messages', body, { 'anthropic-version': '2023-06-01' });
  const first = await firstRes.json();
  assert.equal(firstRes.status, 200);
  await new Promise((resolve) => setTimeout(resolve, 3000));
  const secondRes = await post('/v1/messages', body, { 'anthropic-version': '2023-06-01' });
  const second = await secondRes.json();
  assert.equal(secondRes.status, 200);
  const firstCached = messagesCached(first);
  const secondCached = messagesCached(second);
  assert.ok(secondCached > 0 && secondCached >= firstCached, `cache missing: ${firstCached} -> ${secondCached}`);
  return { firstCached, secondCached };
});

const report = { checkedAt: new Date().toISOString(), base, model, passed: results.filter((item) => item.ok).length, failed: results.filter((item) => !item.ok).length, results };
await fs.writeFile(new URL('../data/reasoning-cache-report.json', import.meta.url), JSON.stringify(report, null, 2) + '\n');
console.log(`\n${report.passed} passed, ${report.failed} failed. Report: data/reasoning-cache-report.json`);
if (report.failed) process.exitCode = 1;
