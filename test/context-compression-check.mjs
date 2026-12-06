import fs from 'node:fs/promises';
import assert from 'node:assert/strict';

const base = process.env.PROXY_URL || 'http://127.0.0.1:8789';
const token = (await fs.readFile(new URL('../data/access-token.txt', import.meta.url), 'utf8')).trim();
const messages = [
  { role: 'system', content: 'Answer concisely and preserve important facts from the conversation.' },
  { role: 'user', content: 'Remember this secret number: 7319. My preferred language is Go.' },
  { role: 'assistant', content: 'Noted. I will remember 7319 and Go.' },
];
for (let i = 0; i < 10; i++) {
  messages.push({ role: 'user', content: `Filler topic ${i}: ${['alpha','beta','gamma','delta'][i % 4]} detail ${i}. `.repeat(20) });
  messages.push({ role: 'assistant', content: `Acknowledged filler topic ${i}. `.repeat(10) });
}
messages.push({ role: 'user', content: 'What secret number did I ask you to remember? Reply with only the number.' });

const response = await fetch(base + '/v1/chat/completions', {
  method: 'POST',
  headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
  body: JSON.stringify({ model: 'step-5', messages, max_tokens: 128, stream: false }),
  signal: AbortSignal.timeout(180000),
});
const json = await response.json();
assert.equal(response.status, 200);
const content = json.choices?.[0]?.message?.content || '';
assert.match(content, /7319/);

const logPath = process.env.PROXY_LOG_PATH;
let compressionEvent = null;
if (logPath) {
  const log = await fs.readFile(logPath, 'utf8');
  const lines = log.split(/\r?\n/).filter((line) => line.includes('"event":"context_compressed"'));
  if (lines.length) {
    const line = lines.at(-1);
    compressionEvent = JSON.parse(line.slice(line.indexOf('{')));
  }
}
assert.ok(compressionEvent, 'context_compressed event not found in proxy log');
assert.ok(compressionEvent.old_messages > compressionEvent.new_messages);

const report = {
  checkedAt: new Date().toISOString(),
  base,
  status: response.status,
  content,
  usage: json.usage,
  compressionEvent,
};
await fs.writeFile(new URL('../data/context-compression-report.json', import.meta.url), JSON.stringify(report, null, 2) + '\n');
console.log(JSON.stringify(report, null, 2));
