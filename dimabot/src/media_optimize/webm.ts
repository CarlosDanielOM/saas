import { open } from 'node:fs/promises';

/** The muxer must place Cues inside the Segment before the first Cluster. */
export async function webmCuesAtFront(path: string): Promise<boolean> {
    const file = await open(path, 'r');
    try {
        const { size } = await file.stat();
        const buffer = Buffer.alloc(12);
        let offset = 0;
        let inSegment = false;
        let segmentEnd = size;
        let seenCues = false;
        for (let count = 0; count < 64 && offset + 2 <= segmentEnd; count++) {
            const { bytesRead } = await file.read(buffer, 0, Math.min(buffer.length, segmentEnd - offset), offset);
            let idLength = 1;
            while (idLength <= 4 && !(buffer[0] & (0x80 >> (idLength - 1)))) idLength++;
            if (idLength > 4 || idLength >= bytesRead) break;
            const id = buffer.readUIntBE(0, idLength);
            let length = 1;
            while (length <= 8 && !(buffer[idLength] & (0x80 >> (length - 1)))) length++;
            if (length > 8 || idLength + length > bytesRead) break;
            let dataSize = BigInt(buffer[idLength] & (0xff >> length));
            for (let byte = 1; byte < length; byte++) dataSize = (dataSize << 8n) | BigInt(buffer[idLength + byte]);
            const unknownSize = dataSize === (1n << BigInt(7 * length)) - 1n;
            const data = offset + idLength + length;
            if (!unknownSize && dataSize > BigInt(segmentEnd - data)) break;
            if (id === 0x18538067 && !inSegment) {
                inSegment = true;
                if (!unknownSize) segmentEnd = data + Number(dataSize);
                offset = data;
                continue;
            }
            if (inSegment && id === 0x1f43b675) return seenCues;
            if (inSegment && id === 0x1c53bb6b) seenCues = true;
            if (unknownSize) break;
            offset = data + Number(dataSize);
        }
        return false;
    } finally {
        await file.close();
    }
}
