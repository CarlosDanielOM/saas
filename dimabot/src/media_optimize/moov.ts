import { open } from 'node:fs/promises';

/** An unknown index order is distinct from a confirmed front index. */
export async function moovAtEnd(path: string): Promise<boolean | undefined> {
    const file = await open(path, 'r');
    try {
        const { size } = await file.stat();
        const header = Buffer.alloc(16);
        let seenMoov = false;
        let seenMdat = false;
        let offset = 0;
        for (let count = 0; count < 64 && offset + 8 <= size; count++) {
            if ((await file.read(header, 0, 8, offset)).bytesRead !== 8) break;
            const type = header.toString('ascii', 4, 8);
            let boxSize = header.readUInt32BE();
            const headerSize = boxSize === 1 ? 16 : 8;
            if (boxSize === 0) boxSize = size - offset;
            if (boxSize === 1) {
                if ((await file.read(header, 8, 8, offset + 8)).bytesRead !== 8) break;
                boxSize = Number(header.readBigUInt64BE(8));
            }
            if (!Number.isSafeInteger(boxSize) || boxSize < headerSize || boxSize > size - offset) break;
            if (type === 'moov') {
                if (seenMdat) return true;
                seenMoov = true;
            } else if (type === 'mdat') {
                if (seenMoov) return false;
                seenMdat = true;
            }
            offset += boxSize;
        }
        return undefined;
    } finally {
        await file.close();
    }
}
