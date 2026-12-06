import fs from 'node:fs/promises';

const base = process.env.PROXY_URL || 'http://127.0.0.1:8787';
const token = (await fs.readFile(new URL('../data/access-token.txt', import.meta.url), 'utf8')).trim();
const results = [];

async function request(name, path, body, { stream = false, anthropic = false } = {}) {
  const started = Date.now();
  try {
    const response = await fetch(base + path, {
      method: 'POST',
      headers: {
        authorization: `Bearer ${token}`,
        'content-type': 'application/json',
        ...(anthropic ? { 'x-api-key': token, 'anthropic-version': '2023-06-01' } : {}),
      },
      body: JSON.stringify({ ...body, ...(stream ? { stream: true } : {}) }),
      signal: AbortSignal.timeout(120000),
    });
    const contentType = response.headers.get('content-type') || '';
    const raw = await response.text();
    if (!response.ok) throw new Error(`HTTP ${response.status}: ${raw.slice(0, 500)}`);
    let value = raw;
    const events = [];
    if (stream) {
      if (!contentType.includes('text/event-stream')) throw new Error(`Expected SSE, got ${contentType}`);
      for (const frame of raw.split(/\r?\n\r?\n/)) {
        const data = frame.split(/\r?\n/).filter(line => line.startsWith('data:')).map(line => line.slice(5).trimStart()).join('\n');
        if (data && data !== '[DONE]') events.push(JSON.parse(data));
      }
      value = events;
    } else {
      value = JSON.parse(raw);
    }
    const assert = (condition, message) => { if (!condition) throw new Error(message); };
    if (name === 'chat.nonstream') {
      assert(value.object === 'chat.completion' && Array.isArray(value.choices) && value.choices.length > 0, 'Invalid chat response shape');
      assert(typeof value.choices[0].message?.content === 'string', 'Missing chat message content');
      assert([value.choices[0].message?.reasoning, value.choices[0].message?.reasoning_content].some(text => typeof text === 'string' && text.length > 0), 'Missing chat reasoning');
      assert(value.usage?.completion_tokens_details?.reasoning_tokens > 0, 'Missing reasoning token usage');
    } else if (name === 'chat.stream') {
      assert(events.length > 0 && events.every(event => event.object === 'chat.completion.chunk'), 'Invalid chat chunk objects');
      assert(events.some(event => event.choices?.some(choice => choice.delta?.content)), 'Missing chat content delta');
      assert(events.some(event => event.choices?.some(choice => choice.delta?.reasoning_content || choice.delta?.reasoning)), 'Missing chat reasoning delta');
      assert(raw.trimEnd().endsWith('data: [DONE]'), 'Missing terminal [DONE]');
    } else if (name === 'chat.tools') {
      const calls = value.choices?.[0]?.message?.tool_calls;
      assert(Array.isArray(calls) && calls.some(call => call.function?.name === 'get_weather'), 'Missing function tool call');
      assert(calls.every(call => typeof call.function?.arguments === 'string'), 'Invalid tool arguments');
    } else if (name === 'responses.nonstream') {
      assert(value.object === 'response' && Array.isArray(value.output), 'Invalid Responses shape');
      assert(value.output.some(item => item.type === 'reasoning' && item.content?.some(part => part.type === 'reasoning_text' && part.text)), 'Missing Responses reasoning item');
      assert(value.usage?.output_tokens_details?.reasoning_tokens > 0, 'Missing Responses reasoning usage');
    } else if (name === 'responses.stream') {
      assert(events[0]?.type === 'response.created' && events.at(-1)?.type === 'response.completed', 'Invalid Responses event sequence');
      assert(events.some(event => event.type === 'response.output_text.delta'), 'Missing Responses text delta');
      assert(events.some(event => event.type === 'response.reasoning_text.delta'), 'Missing Responses reasoning delta');
    } else if (name === 'messages.nonstream') {
      assert(value.type === 'message' && Array.isArray(value.content), 'Invalid Messages shape');
      assert(value.content.some(block => block.type === 'thinking' && block.thinking && block.signature), 'Missing Messages thinking block');
    } else if (name === 'messages.stream') {
      assert(events[0]?.type === 'message_start' && events.at(-1)?.type === 'message_stop', 'Invalid Messages event sequence');
      assert(events.some(event => event.type === 'content_block_delta' && event.delta?.type === 'text_delta'), 'Missing Messages text delta');
      assert(events.some(event => event.delta?.type === 'thinking_delta' && event.delta?.thinking), 'Missing Messages thinking delta');
    } else if (name === 'messages.tools') {
      assert(value.content?.some(block => block.type === 'tool_use' && block.name === 'get_weather' && typeof block.input === 'object'), 'Missing Anthropic tool_use block');
    }
    results.push({ name, ok: true, ms: Date.now() - started, events: events.map(event => event.type), bytes: raw.length });
    return value;
  } catch (error) {
    results.push({ name, ok: false, ms: Date.now() - started, error: error.message });
    return null;
  }
}

function chatText(value) {
  return value?.choices?.[0]?.message?.content || '';
}
function responsesText(value) {
  return (value?.output || []).flatMap(item => item.content || []).map(part => part.text || '').join('');
}
function messagesText(value) {
  return (value?.content || []).map(block => block.text || '').join('');
}

const chatBody = { model: 'step-5', messages: [{ role: 'user', content: 'Reply with exactly: PROTOCOL_OK' }], max_tokens: 128 };
await request('chat.nonstream', '/v1/chat/completions', chatBody);
await request('chat.stream', '/v1/chat/completions', chatBody, { stream: true });

const tools = [{ type: 'function', function: { name: 'get_weather', description: 'Get weather', parameters: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] } } }];
const chatToolResult = await request('chat.tools', '/v1/chat/completions', { ...chatBody, messages: [{ role: 'user', content: 'Call get_weather for Beijing. Do not answer with text.' }], tools, tool_choice: 'required', max_tokens: 256 });

await request('responses.nonstream', '/v1/responses', { model: 'step-5', input: 'Reply with exactly: RESPONSES_OK', max_output_tokens: 128 });
await request('responses.stream', '/v1/responses', { model: 'step-5', input: 'Reply with exactly: RESPONSES_OK', max_output_tokens: 128 }, { stream: true });

await request('messages.nonstream', '/v1/messages', { model: 'step-5', messages: [{ role: 'user', content: 'Reply with exactly: MESSAGES_OK' }], max_tokens: 128 }, { anthropic: true });
await request('messages.stream', '/v1/messages', { model: 'step-5', messages: [{ role: 'user', content: 'Reply with exactly: MESSAGES_OK' }], max_tokens: 128 }, { anthropic: true, stream: true });
const messagesToolResult = await request('messages.tools', '/v1/messages', { model: 'step-5', messages: [{ role: 'user', content: 'Call get_weather for Beijing.' }], tools: [{ name: 'get_weather', description: 'Get weather', input_schema: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] } }], tool_choice: { type: 'tool', name: 'get_weather' }, max_tokens: 256 }, { anthropic: true });

const chatMulti = await request('chat.multiturn', '/v1/chat/completions', { model: 'step-5', messages: [
  { role: 'user', content: 'Remember the secret number 7319.' },
  { role: 'assistant', content: 'I will remember 7319.' },
  { role: 'user', content: 'What is the secret number? Reply with only the number.' },
], max_tokens: 128 });
if (!chatText(chatMulti).includes('7319')) results.push({ name: 'chat.multiturn.context', ok: false, error: 'Secret number not preserved' });

const responsesMulti = await request('responses.multiturn', '/v1/responses', { model: 'step-5', input: [
  { role: 'user', content: 'Remember the secret number 8426.' },
  { role: 'assistant', content: 'I will remember 8426.' },
  { role: 'user', content: 'What is the secret number? Reply with only the number.' },
], max_output_tokens: 512 });
if (!responsesText(responsesMulti).includes('8426')) results.push({ name: 'responses.multiturn.context', ok: false, error: 'Secret number not preserved' });

if (responsesMulti?.id) {
  const chained = await request('responses.previous-response-id', '/v1/responses', { model: 'step-5', previous_response_id: responsesMulti.id, input: 'What was the secret number? Reply with only the number.', max_output_tokens: 512 });
  if (!responsesText(chained).includes('8426')) results.push({ name: 'responses.previous-response-id.context', ok: false, error: 'Previous response context not preserved' });
}

const messagesMulti = await request('messages.multiturn', '/v1/messages', { model: 'step-5', messages: [
  { role: 'user', content: 'Remember the secret number 9537.' },
  { role: 'assistant', content: 'I will remember 9537.' },
  { role: 'user', content: 'What is the secret number? Reply with only the number.' },
], max_tokens: 128 }, { anthropic: true });
if (!messagesText(messagesMulti).includes('9537')) results.push({ name: 'messages.multiturn.context', ok: false, error: 'Secret number not preserved' });

const responsesTool = await request('responses.tools', '/v1/responses', { model: 'step-5', input: 'Call get_weather for Beijing.', tools: [{ type: 'function', name: 'get_weather', description: 'Get weather', parameters: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] } }], tool_choice: 'required', max_output_tokens: 256 });
const responsesFunctionCall = (responsesTool?.output || []).find(item => item.type === 'function_call' && item.name === 'get_weather');
if (responsesFunctionCall) {
  const followup = await request('responses.tool-roundtrip', '/v1/responses', { model: 'step-5', input: [
    { type: 'function_call_output', call_id: responsesFunctionCall.call_id, output: '{"temperature":22,"condition":"sunny"}' },
    { role: 'user', content: 'Use the tool result to state the temperature.' },
  ], max_output_tokens: 128 });
  if (!responsesText(followup).includes('22')) results.push({ name: 'responses.tool-roundtrip.context', ok: false, error: 'Tool result not used' });
} else {
  results.push({ name: 'responses.tools.function-call', ok: false, error: 'Missing Responses function_call output' });
}

const chatCall = chatToolResult?.choices?.[0]?.message?.tool_calls?.find(call => call.function?.name === 'get_weather');
if (chatCall) {
  const followup = await request('chat.tool-roundtrip', '/v1/chat/completions', { model: 'step-5', messages: [
    { role: 'user', content: 'Call get_weather for Beijing.' },
    { role: 'assistant', content: chatToolResult.choices[0].message.content || null, tool_calls: [chatCall] },
    { role: 'tool', tool_call_id: chatCall.id, content: '{"temperature":22,"condition":"sunny"}' },
    { role: 'user', content: 'Use the tool result to state the temperature.' },
  ], tools, max_tokens: 128 });
  if (!chatText(followup).includes('22')) results.push({ name: 'chat.tool-roundtrip.context', ok: false, error: 'Tool result not used' });
}

const messageTool = messagesToolResult?.content?.find(block => block.type === 'tool_use' && block.name === 'get_weather');
if (messageTool) {
  const followup = await request('messages.tool-roundtrip', '/v1/messages', { model: 'step-5', messages: [
    { role: 'user', content: 'Call get_weather for Beijing.' },
    { role: 'assistant', content: messagesToolResult.content },
    { role: 'user', content: [{ type: 'tool_result', tool_use_id: messageTool.id, content: '{"temperature":22,"condition":"sunny"}' }] },
  ], tools: [{ name: 'get_weather', description: 'Get weather', input_schema: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] } }], max_tokens: 128 }, { anthropic: true });
  if (!messagesText(followup).includes('22')) results.push({ name: 'messages.tool-roundtrip.context', ok: false, error: 'Tool result not used' });
}

const chatToolStream = await request('chat.tools.stream', '/v1/chat/completions', { model: 'step-5', messages: [{ role: 'user', content: 'Call get_weather for Beijing.' }], tools, tool_choice: 'required', max_tokens: 256 }, { stream: true });
if (Array.isArray(chatToolStream)) {
  const calls = new Map();
  for (const event of chatToolStream) for (const delta of event.choices?.[0]?.delta?.tool_calls || []) {
    const call = calls.get(delta.index) || { name: '', arguments: '' };
    call.name += delta.function?.name || '';
    call.arguments += delta.function?.arguments || '';
    calls.set(delta.index, call);
  }
  if (![...calls.values()].some(call => call.name === 'get_weather' && JSON.parse(call.arguments).city)) results.push({ name: 'chat.tools.stream.content', ok: false, error: 'Missing streamed function call' });
}

const responsesToolStream = await request('responses.tools.stream', '/v1/responses', { model: 'step-5', input: 'Call get_weather for Beijing.', tools: [{ type: 'function', name: 'get_weather', description: 'Get weather', parameters: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] } }], tool_choice: 'required', max_output_tokens: 256 }, { stream: true });
if (Array.isArray(responsesToolStream)) {
  const added = responsesToolStream.find(event => event.item?.type === 'function_call' && event.item?.name === 'get_weather');
  const done = responsesToolStream.find(event => event.item?.type === 'function_call' && event.item?.arguments);
  if (!added || !done || !JSON.parse(done.item.arguments).city) results.push({ name: 'responses.tools.stream.content', ok: false, error: 'Missing streamed function call' });
}

const messagesToolStream = await request('messages.tools.stream', '/v1/messages', { model: 'step-5', messages: [{ role: 'user', content: 'Call get_weather for Beijing.' }], tools: [{ name: 'get_weather', description: 'Get weather', input_schema: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] } }], tool_choice: { type: 'tool', name: 'get_weather' }, max_tokens: 256 }, { anthropic: true, stream: true });
if (Array.isArray(messagesToolStream)) {
  const start = messagesToolStream.find(event => event.content_block?.type === 'tool_use' && event.content_block?.name === 'get_weather');
  const json = messagesToolStream.filter(event => event.delta?.type === 'input_json_delta').map(event => event.delta.partial_json).join('');
  if (!start || !json || !JSON.parse(json).city) results.push({ name: 'messages.tools.stream.content', ok: false, error: 'Missing streamed tool_use block' });
}

const pixel = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=';
await request('chat.image', '/v1/chat/completions', { model: 'step-5', messages: [{ role: 'user', content: [{ type: 'text', text: 'What color is this image? Answer one word.' }, { type: 'image_url', image_url: { url: `data:image/png;base64,${pixel}` } }] }], max_tokens: 128 });
await request('responses.image', '/v1/responses', { model: 'step-5', input: [{ role: 'user', content: [{ type: 'input_text', text: 'What color is this image? Answer one word.' }, { type: 'input_image', image_url: `data:image/png;base64,${pixel}` }] }], max_output_tokens: 128 });
await request('messages.image', '/v1/messages', { model: 'step-5', messages: [{ role: 'user', content: [{ type: 'image', source: { type: 'base64', media_type: 'image/png', data: pixel } }, { type: 'text', text: 'What color is this image? Answer one word.' }] }], max_tokens: 128 }, { anthropic: true });

const report = JSON.stringify({ checkedAt: new Date().toISOString(), base, results }, null, 2);
await fs.writeFile(new URL('../data/protocol-report.json', import.meta.url), report + '\n');
console.log(report);
if (results.some(result => !result.ok)) process.exitCode = 1;
