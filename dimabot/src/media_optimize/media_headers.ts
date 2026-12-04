import { open, type FileHandle } from 'node:fs/promises';

interface HeaderFacts {
    playlist?: boolean;
    imageFormat?: 'gif' | 'png' | 'webp';
    width?: number;
    height?: number;
    alpha?: boolean;
    animated?: boolean;
    frames?: number;
    frameDurationsMs?: number[];
    /** Byte offsets of WebP ANMF durations, for preserving the input timeline after encoding. */
    webpDurationOffsets?: number[];
    isoBrand?: string;
    ebmlType?: 'webm' | 'matroska';
}

const MAX_FRAME_HEADERS = 1001;

class HeaderReader {
    private readonly buffer = Buffer.alloc(64 * 1024);
    private start = -1;
    private end = -1;

    constructor(private readonly file: FileHandle, readonly size: number, private readonly signal?: AbortSignal) {}

    async bytes(offset: number, count: number): Promise<Buffer> {
        this.signal?.throwIfAborted();
        if (offset < 0 || count > this.buffer.length || offset + count > this.size) throw new RangeError('Truncated media header');
        if (offset < this.start || offset + count > this.end) {
            const { bytesRead } = await this.file.read(this.buffer, 0, this.buffer.length, offset);
            if (bytesRead < count) throw new RangeError('Truncated media header');
            this.start = offset;
            this.end = offset + bytesRead;
        }
        return this.buffer.subarray(offset - this.start, offset - this.start + count);
    }
}

async function gifHeaders(reader: HeaderReader): Promise<HeaderFacts> {
    const header = await reader.bytes(0, 13);
    const width = header.readUInt16LE(6);
    const height = header.readUInt16LE(8);
    const colorTableBytes = (flags: number) => flags & 0x80 ? 3 * (2 << (flags & 7)) : 0;
    let offset = 13 + colorTableBytes(header[10]);
    let delay = 0;
    let alpha = false;
    const frameDurationsMs: number[] = [];
    while (offset < reader.size && frameDurationsMs.length < MAX_FRAME_HEADERS) {
        const tag = (await reader.bytes(offset++, 1))[0];
        if (tag === 0x3b) break;
        if (tag === 0x21) {
            const label = (await reader.bytes(offset++, 1))[0];
            if (label === 0xf9) {
                const control = await reader.bytes(offset, 5);
                if (control[0] !== 4) throw new RangeError('Invalid GIF frame control');
                delay = control.readUInt16LE(2) * 10;
                alpha ||= Boolean(control[1] & 1);
            }
        } else if (tag === 0x2c) {
            const descriptor = await reader.bytes(offset, 9);
            offset += 10 + colorTableBytes(descriptor[8]); // The byte after the table is the LZW code size.
            frameDurationsMs.push(delay);
            delay = 0;
        } else {
            throw new RangeError('Invalid GIF block');
        }
        for (let length = (await reader.bytes(offset++, 1))[0]; length; length = (await reader.bytes(offset++, 1))[0]) {
            offset += length;
        }
    }
    return { imageFormat: 'gif', width, height, alpha, frames: frameDurationsMs.length,
        animated: frameDurationsMs.length > 1, frameDurationsMs };
}

async function pngHeaders(reader: HeaderReader): Promise<HeaderFacts> {
    const header = await reader.bytes(0, 33);
    if (header.toString('ascii', 12, 16) !== 'IHDR') throw new RangeError('Missing PNG IHDR');
    const width = header.readUInt32BE(16);
    const height = header.readUInt32BE(20);
    let alpha = header[25] === 4 || header[25] === 6;
    let frames = 1;
    const frameDurationsMs: number[] = [];
    for (let offset = 33; offset + 12 <= reader.size;) {
        const header = await reader.bytes(offset, 8);
        const size = header.readUInt32BE();
        const type = header.toString('ascii', 4, 8);
        if (size > reader.size - offset - 12) throw new RangeError('Truncated PNG chunk');
        if (type === 'IEND' || (type === 'IDAT' && frames === 1)) break;
        if (type === 'acTL' && size === 8) {
            frames = (await reader.bytes(offset + 8, 4)).readUInt32BE();
            if (frames > MAX_FRAME_HEADERS) break;
        } else if (type === 'fcTL' && size === 26) {
            const control = await reader.bytes(offset + 8, 26);
            frameDurationsMs.push(control.readUInt16BE(20) * 1000 / (control.readUInt16BE(22) || 100));
            if (frameDurationsMs.length >= MAX_FRAME_HEADERS) {
                frames = Math.max(frames, frameDurationsMs.length);
                break;
            }
        } else if (type === 'tRNS') {
            alpha = true;
        }
        offset += size + 12;
    }
    return { imageFormat: 'png', width, height, alpha, frames, animated: frames > 1, frameDurationsMs };
}

async function webpHeaders(reader: HeaderReader, riffSize: number): Promise<HeaderFacts> {
    const facts: HeaderFacts = { imageFormat: 'webp', frames: 1, frameDurationsMs: [], webpDurationOffsets: [] };
    if (riffSize > reader.size) throw new RangeError('Truncated WebP RIFF');
    for (let offset = 12; offset + 8 <= riffSize;) {
        const header = await reader.bytes(offset, 8);
        const type = header.toString('ascii', 0, 4);
        const size = header.readUInt32LE(4);
        const data = offset + 8;
        if (size > riffSize - data) throw new RangeError('Truncated WebP chunk');
        if (type === 'VP8X' && size === 10) {
            const extended = await reader.bytes(data, size);
            facts.alpha = Boolean(extended[0] & 0x10);
            facts.animated = Boolean(extended[0] & 0x02);
            facts.width = extended.readUIntLE(4, 3) + 1;
            facts.height = extended.readUIntLE(7, 3) + 1;
        } else if (type === 'ANIM') {
            facts.animated = true;
        } else if (type === 'ANMF' && size >= 16) {
            facts.frameDurationsMs!.push((await reader.bytes(data, 16)).readUIntLE(12, 3));
            facts.webpDurationOffsets!.push(data + 12);
            if (facts.frameDurationsMs!.length >= MAX_FRAME_HEADERS) break;
        }
        offset = data + size + (size % 2);
    }
    if (facts.animated) facts.frames = facts.frameDurationsMs!.length;
    return facts;
}

export async function readMediaHeaders(path: string, signal?: AbortSignal): Promise<HeaderFacts> {
    const file = await open(path, 'r');
    try {
        const { size } = await file.stat();
        if (size < 12) return {};
        const reader = new HeaderReader(file, size, signal);
        const prefix = await reader.bytes(0, 12);
        const text = prefix.toString('utf8').replace(/^\uFEFF/, '');
        if (text.startsWith('#EXTM3U') || text.startsWith('ffconcat')) return { playlist: true };
        const signature = prefix.toString('ascii', 0, 6);
        if (signature === 'GIF87a' || signature === 'GIF89a') return await gifHeaders(reader);
        if (prefix.subarray(0, 8).equals(Buffer.from('89504e470d0a1a0a', 'hex'))) return await pngHeaders(reader);
        if (prefix.toString('ascii', 0, 4) === 'RIFF' && prefix.toString('ascii', 8, 12) === 'WEBP') {
            return await webpHeaders(reader, prefix.readUInt32LE(4) + 8);
        }
        if (prefix.toString('ascii', 4, 8) === 'ftyp') return { isoBrand: prefix.toString('ascii', 8, 12) };
        if (prefix.readUInt32BE(0) === 0x1a45dfa3) {
            const header = await reader.bytes(0, Math.min(4096, size));
            for (const type of ['webm', 'matroska'] as const) {
                // The EBML DocType ID is 0x4282. Both permitted values fit in a one-byte EBML size.
                if (header.includes(Buffer.from([0x42, 0x82, 0x80 | type.length, ...Buffer.from(type)]))) return { ebmlType: type };
            }
        }
        return {};
    } finally {
        await file.close();
    }
}
