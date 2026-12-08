import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

// The registry itself pulls in database and provider clients; the definitions file is what the model is offered.
const offered: string[] = JSON.parse(readFileSync(new URL('../tools.json', import.meta.url), 'utf8'))
    .tools.map((tool: { function: { name: string } }) => tool.function.name);

test('the AI is offered no code-running tool', () => {
    assert.deepEqual(offered, ['search', 'AST_PARSER', 'ast_docs', 'chat_summary', 'stream_stats', 'recall_memory', 'create_memory']);
    const text = readFileSync(new URL('../tools.json', import.meta.url), 'utf8');
    assert.doesNotMatch(text, /code_execution|sandbox|JavaScript/i);
});

// Source-level only: the compiled registry itself is exercised by ops/checks/open-routes-api.mjs.
test('every offered tool has an executor and nothing else is registered', () => {
    const registry = readFileSync(new URL('./index.ts', import.meta.url), 'utf8');
    const block = /const toolExecutors[\s\S]*?= \{\n([\s\S]*?)\n\};/.exec(registry)?.[1] ?? '';
    const lines = block.split('\n').map((line) => line.trim()).filter(Boolean);
    for (const line of lines) assert.match(line, /^[A-Za-z_]+: [A-Za-z]+Execute,?$/, `one plain entry per line: ${line}`);
    const registered = lines.map((line) => line.split(':')[0]);
    assert.deepEqual([...registered].sort(), [...offered].sort());
});
