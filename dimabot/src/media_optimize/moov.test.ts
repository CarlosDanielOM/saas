import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { moovAtEnd } from './moov.js';

function box(type: string, size: number, headerSize = 8): Buffer {
    const bytes = Buffer.alloc(headerSize);
    bytes.writeUInt32BE(size);
    bytes.write(type, 4, 'ascii');
    if (headerSize === 16) bytes.writeBigUInt64BE(16n, 8);
    return bytes;
}

test('bounded ISO BMFF reader handles ordinary, 64-bit, EOF, invalid, and over-budget boxes', async () => {
    const temp = await mkdtemp(join(process.env.MEDIA_OPTIMIZE_TEST_TMP ?? tmpdir(), 'moov-'));
    try {
        const path = join(temp, 'probe.mp4');
        const index = box('moov', 8);
        const media = box('mdat', 8);
        const cases: Array<[Buffer[], boolean | undefined]> = [
            [[box('ftyp', 1, 16), media, index], true],
            [[index, box('mdat', 0)], false],
            [[index, box('mdat', 12345)], undefined],
            [[box('free', 4), media, index], undefined],
            [[box('free', 0), media, index], undefined],
            [[...Array.from({ length: 64 }, () => box('free', 8)), media, index], undefined],
        ];
        for (const [boxes, expected] of cases) {
            await writeFile(path, Buffer.concat(boxes));
            assert.equal(await moovAtEnd(path), expected);
        }
    } finally { await rm(temp, { recursive: true }); }
});
