'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const http = require('node:http');
const net = require('node:net');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { once } = require('node:events');

async function listen(server) {
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return `http://127.0.0.1:${server.address().port}`;
}

async function close(server) {
  await new Promise((resolve) => server.close(resolve));
}

async function freePort() {
  const server = net.createServer();
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const port = server.address().port;
  await new Promise((resolve) => server.close(resolve));
  return port;
}

async function waitForHealth(baseUrl, child) {
  for (let i = 0; i < 100; i++) {
    if (child.exitCode !== null) throw new Error(`Go proxy exited early with code ${child.exitCode}`);
    try {
      const res = await fetch(baseUrl + '/health');
      if (res.status === 200) return;
    } catch {}
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error('Go proxy did not become healthy');
}

test('Go executable proxies models, chat SSE, responses and messages', async () => {
  const upstream = http.createServer(async (req, res) => {
    if (req.url === '/v1/models') {
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ data: [{ id: 'step-5' }, { id: 'other-model' }] }));
      return;
    }

    let body = '';
    for await (const chunk of req) body += chunk;
    const json = JSON.parse(body || '{}');

    if (req.url === '/v1/chat/completions') {
      assert.equal(req.headers.authorization, 'Bearer upstream-key');
      assert.equal(json.model, 'step-5');
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.write('data: {"choices":[{"delta":{"content":"hello"}}]}\n\n');
      res.end('data: [DONE]\n\n');
      return;
    }

    if (req.url === '/v1/responses') {
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ id: 'resp_1', output: [] }));
      return;
    }

    if (req.url === '/v1/messages') {
      assert.equal(req.headers['x-api-key'], 'upstream-key');
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ id: 'msg_1', content: [] }));
      return;
    }

    res.writeHead(404);
    res.end();
  });

  const upstreamUrl = await listen(upstream);
  const port = await freePort();
  const proxyUrl = `http://127.0.0.1:${port}`;
  const exe = path.join(__dirname, '..', 'stepfun-proxy.exe');
  const child = spawn(exe, [], {
    cwd: path.join(__dirname, '..'),
    env: {
      ...process.env,
      STEPFUN_API_KEY: 'upstream-key',
      STEPFUN_PROXY_TOKEN: 'local-token',
      STEPFUN_BASE_URL: upstreamUrl + '/v1',
      STEPFUN_PROXY_HOST: '127.0.0.1',
      STEPFUN_PROXY_PORT: String(port),
      STEPFUN_CACHE_TTL: '0s',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  child.stderr.on('data', (chunk) => { stderr += chunk; });

  try {
    await waitForHealth(proxyUrl, child);

    const unauthorized = await fetch(proxyUrl + '/v1/models');
    assert.equal(unauthorized.status, 401);

    const headers = { authorization: 'Bearer local-token', 'content-type': 'application/json' };
    const models = await fetch(proxyUrl + '/v1/models', { headers });
    assert.equal(models.status, 200);
    const modelList = (await models.json()).data;
    assert.equal(modelList.length, 1);
    assert.equal(modelList[0].id, 'step-5');

    const chat = await fetch(proxyUrl + '/v1/chat/completions', {
      method: 'POST', headers,
      body: JSON.stringify({ model: 'step-5', messages: [], stream: true }),
    });
    assert.equal(chat.status, 200);
    assert.match(chat.headers.get('content-type'), /text\/event-stream/);
    assert.match(await chat.text(), /hello/);

    const responses = await fetch(proxyUrl + '/v1/responses', {
      method: 'POST', headers,
      body: JSON.stringify({ model: 'step-5', input: 'hi' }),
    });
    assert.equal(responses.status, 200);
    assert.equal((await responses.json()).id, 'resp_1');

    const messages = await fetch(proxyUrl + '/v1/messages', {
      method: 'POST', headers,
      body: JSON.stringify({ model: 'step-5', max_tokens: 10, messages: [] }),
    });
    assert.equal(messages.status, 200);
    assert.equal((await messages.json()).id, 'msg_1');

    const disallowed = await fetch(proxyUrl + '/v1/chat/completions', {
      method: 'POST', headers,
      body: JSON.stringify({ model: 'other-model', messages: [], stream: false }),
    });
    assert.equal(disallowed.status, 400);
  } finally {
    child.kill();
    await close(upstream);
    if (stderr) console.error(stderr.trim());
  }
});
