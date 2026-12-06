'use strict';

const fs = require('node:fs');
const path = require('node:path');
const assert = require('node:assert/strict');

const BASE_URL = process.env.STEPFUN_PROXY_TEST_URL || 'http://127.0.0.1:8787';
const TOKEN_FILE = path.join(__dirname, '..', 'data', 'access-token.txt');
const KEY_FILE = path.join(__dirname, '..', 'data', 'api-key.txt');
const RESULT_FILE = path.join(__dirname, '..', 'data', 'real-test-results.json');
const MODEL = 'step-5';
const token = fs.readFileSync(TOKEN_FILE, 'utf8').trim();
const authHeaders = { authorization: `Bearer ${token}`, 'content-type': 'application/json' };
const results = [];

function record(name, ok, details = {}) {
  results.push({ name, ok, ...details });
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${details.note ? ` — ${details.note}` : ''}`);
}

async function run(name, fn) {
  try {
    const details = await fn();
    record(name, true, details || {});
  } catch (error) {
    record(name, false, { error: error.message });
  }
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

function chatText(json) {
  return json?.choices?.[0]?.message?.content || '';
}

function responsesText(json) {
  const texts = [];
  for (const item of json?.output || []) {
    for (const content of item.content || []) {
      if (content.text) texts.push(content.text);
    }
  }
  return texts.join('\n');
}

function messagesText(json) {
  return (json?.content || []).filter((item) => item.type === 'text').map((item) => item.text).join('\n');
}

(async () => {
  await run('health without auth', async () => {
    const res = await fetch(`${BASE_URL}/health`);
    assert.equal(res.status, 200);
    assert.equal((await res.json()).ok, true);
    return { status: res.status };
  });

  await run('unauthorized request rejected', async () => {
    const res = await fetch(`${BASE_URL}/v1/models`);
    assert.equal(res.status, 401);
    return { status: res.status };
  });

  await run('models only exposes step-5', async () => {
    const res = await fetch(`${BASE_URL}/v1/models`, { headers: authHeaders });
    assert.equal(res.status, 200);
    const json = await res.json();
    const ids = (json.data || json).map((item) => item.id);
    assert.deepEqual(ids, [MODEL]);
    return { status: res.status, modelIds: ids };
  });

  await run('disallowed model rejected on all protocols', async () => {
    const payloads = [
      ['/v1/chat/completions', { model: 'other-model', messages: [] }],
      ['/v1/responses', { model: 'other-model', input: 'hi' }],
      ['/v1/messages', { model: 'other-model', max_tokens: 8, messages: [] }],
    ];
    for (const [endpoint, payload] of payloads) {
      const res = await fetch(`${BASE_URL}${endpoint}`, { method: 'POST', headers: authHeaders, body: JSON.stringify(payload) });
      assert.equal(res.status, 400, endpoint);
      assert.match((await res.json()).error.message, /Only model "step-5" is allowed/);
    }
    return { status: 400 };
  });

  await run('invalid JSON rejected', async () => {
    const res = await fetch(`${BASE_URL}/v1/chat/completions`, { method: 'POST', headers: authHeaders, body: '{bad json' });
    assert.equal(res.status, 400);
    return { status: res.status };
  });

  await run('chat non-stream', async () => {
    const res = await fetch(`${BASE_URL}/v1/chat/completions`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({ model: MODEL, messages: [{ role: 'user', content: 'Reply with OK only.' }], max_tokens: 64, stream: false }),
    });
    const json = await res.json();
    assert.equal(res.status, 200);
    assert.match(chatText(json), /OK/);
    assert.equal(json.usage.total_tokens > 0, true);
    return { status: res.status, usage: json.usage };
  });

  await run('chat stream', async () => {
    const res = await fetch(`${BASE_URL}/v1/chat/completions`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({ model: MODEL, messages: [{ role: 'user', content: 'Reply with STREAM_OK only.' }], max_tokens: 64, stream: true, stream_options: { include_usage: true } }),
    });
    assert.equal(res.status, 200);
    assert.match(res.headers.get('content-type'), /text\/event-stream/);
    const { events, done } = await readSse(res);
    const text = events.map((event) => event.choices?.[0]?.delta?.content || '').join('');
    assert.equal(done, true);
    assert.match(text, /STREAM_OK/);
    return { status: res.status, eventCount: events.length, done };
  });

  await run('responses non-stream', async () => {
    const res = await fetch(`${BASE_URL}/v1/responses`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({ model: MODEL, input: 'Reply with RESPONSES_OK only.', max_output_tokens: 64 }),
    });
    const json = await res.json();
    assert.equal(res.status, 200);
    assert.match(responsesText(json), /RESPONSES_OK/);
    return { status: res.status, usage: json.usage };
  });

  await run('responses stream', async () => {
    const res = await fetch(`${BASE_URL}/v1/responses`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({ model: MODEL, input: 'Reply with RESPONSES_STREAM_OK only.', max_output_tokens: 128, stream: true }),
    });
    assert.equal(res.status, 200);
    assert.match(res.headers.get('content-type'), /text\/event-stream/);
    const { events, done } = await readSse(res);
    const text = events.map((event) => event.delta || '').join('');
    assert.equal(done, true);
    assert.match(text, /RESPONSES_STREAM_OK/);
    return { status: res.status, eventCount: events.length, done };
  });

  await run('messages non-stream', async () => {
    const res = await fetch(`${BASE_URL}/v1/messages`, {
      method: 'POST', headers: { ...authHeaders, 'anthropic-version': '2023-06-01' },
      body: JSON.stringify({ model: MODEL, max_tokens: 256, messages: [{ role: 'user', content: 'Reply with MESSAGES_OK only.' }] }),
    });
    const json = await res.json();
    assert.equal(res.status, 200);
    assert.match(messagesText(json), /MESSAGES_OK/);
    return { status: res.status, usage: json.usage };
  });

  await run('messages stream', async () => {
    const res = await fetch(`${BASE_URL}/v1/messages`, {
      method: 'POST', headers: { ...authHeaders, 'anthropic-version': '2023-06-01' },
      body: JSON.stringify({ model: MODEL, max_tokens: 256, stream: true, messages: [{ role: 'user', content: 'Reply with MESSAGES_STREAM_OK only.' }] }),
    });
    assert.equal(res.status, 200);
    assert.match(res.headers.get('content-type'), /text\/event-stream/);
    const { events, done } = await readSse(res);
    const text = events.map((event) => event.delta?.text || '').join('');
    assert.equal(done, true);
    assert.match(text, /MESSAGES_STREAM_OK/);
    return { status: res.status, eventCount: events.length, done };
  });

  await run('chat tool call', async () => {
    const res = await fetch(`${BASE_URL}/v1/chat/completions`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({
        model: MODEL,
        messages: [{ role: 'user', content: 'Call get_weather for Paris.' }],
        tools: [{ type: 'function', function: { name: 'get_weather', description: 'Get weather', parameters: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] } } }],
        tool_choice: { type: 'function', function: { name: 'get_weather' } },
        max_tokens: 128,
        stream: false,
      }),
    });
    const json = await res.json();
    assert.equal(res.status, 200);
    const call = json.choices?.[0]?.message?.tool_calls?.[0];
    assert.equal(call?.function?.name, 'get_weather');
    assert.match(call.function.arguments, /Paris/);
    return { status: res.status, tool: call.function.name, arguments: call.function.arguments };
  });

  await run('image input', async () => {
    const png = 'iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAAEElEQVR4nGP4z8AARAwQCgAf7gP9i18U1AAAAABJRU5ErkJggg==';
    const res = await fetch(`${BASE_URL}/v1/chat/completions`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({
        model: MODEL,
        messages: [{ role: 'user', content: [{ type: 'text', text: 'What color is this image? Reply with one word.' }, { type: 'image_url', image_url: { url: `data:image/png;base64,${png}` } }] }],
        max_tokens: 64,
        stream: false,
      }),
    });
    const json = await res.json();
    assert.equal(res.status, 200);
    assert.match(chatText(json), /red|红色/i);
    return { status: res.status, content: chatText(json) };
  });

  await run('three concurrent chat requests', async () => {
    const requests = Array.from({ length: 3 }, (_, index) => fetch(`${BASE_URL}/v1/chat/completions`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({ model: MODEL, messages: [{ role: 'user', content: `Reply with OK_${index} only.` }], max_tokens: 64, stream: false }),
    }).then(async (res) => ({ res, json: await res.json() })));
    const responses = await Promise.all(requests);
    for (let i = 0; i < responses.length; i++) {
      assert.equal(responses[i].res.status, 200);
      assert.match(chatText(responses[i].json), new RegExp(`OK_${i}`));
    }
    return { status: 200, count: responses.length };
  });

  await run('client cancellation does not kill proxy', async () => {
    const controller = new AbortController();
    const res = await fetch(`${BASE_URL}/v1/chat/completions`, {
      method: 'POST', headers: authHeaders, signal: controller.signal,
      body: JSON.stringify({ model: MODEL, messages: [{ role: 'user', content: 'Write a long story.' }], max_tokens: 256, stream: true }),
    });
    assert.equal(res.status, 200);
    const reader = res.body.getReader();
    await reader.read();
    controller.abort();
    await reader.cancel().catch(() => {});
    await new Promise((resolve) => setTimeout(resolve, 200));
    const health = await fetch(`${BASE_URL}/health`);
    assert.equal(health.status, 200);
    return { cancelled: true, healthAfter: health.status };
  });

  await run('request body limit enforced', async () => {
    const res = await fetch(`${BASE_URL}/v1/chat/completions`, {
      method: 'POST', headers: authHeaders,
      body: JSON.stringify({ model: MODEL, messages: [{ role: 'user', content: 'x'.repeat(21 * 1024 * 1024) }], max_tokens: 8, stream: false }),
    });
    assert.equal(res.status, 413);
    return { status: res.status };
  });

  await run('secrets absent from proxy log', async () => {
    const logPath = process.env.PROXY_LOG_PATH;
    if (!logPath) return { skipped: true, note: 'PROXY_LOG_PATH not set' };
    const log = fs.readFileSync(logPath, 'utf8');
    const key = fs.readFileSync(KEY_FILE, 'utf8').trim();
    assert.equal(log.includes(key), false);
    assert.equal(log.includes(token), false);
    return { checked: true };
  });

  const summary = {
    timestamp: new Date().toISOString(),
    baseUrl: BASE_URL,
    model: MODEL,
    passed: results.filter((item) => item.ok).length,
    failed: results.filter((item) => !item.ok).length,
    results,
  };
  fs.writeFileSync(RESULT_FILE, JSON.stringify(summary, null, 2));
  console.log(`\n${summary.passed} passed, ${summary.failed} failed. Results: ${RESULT_FILE}`);
  if (summary.failed) process.exitCode = 1;
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
