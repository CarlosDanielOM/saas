// Spool encryption. One 32-byte master key (read from a private key file, never stored with the data)
// is split with HKDF into independent keys: one for AES-256-GCM, one to derive file names from provider
// IDs (so names reveal nothing), one for the state checksum MAC.
import crypto from 'node:crypto';

export const MAGIC = Buffer.from('DMS1');
export const HEADER_BYTES = 4 + 1 + 8 + 12; // magic, version, seq (u64 BE), nonce
const TAG_BYTES = 16;

export function parseMasterKey(text) {
    const trimmed = String(text || '').trim();
    let key;
    if (/^[0-9a-f]{64}$/i.test(trimmed)) key = Buffer.from(trimmed, 'hex');
    else key = Buffer.from(trimmed, 'base64');
    if (key.length !== 32) throw new Error('Spool key must be 32 bytes (64 hex characters or base64)');
    return key;
}

export function deriveKeys(masterKey) {
    const derive = (info) => Buffer.from(crypto.hkdfSync('sha256', masterKey, Buffer.alloc(0), Buffer.from(`dima-mongo-maintenance/${info}`), 32));
    return { enc: derive('enc/v1'), name: derive('name/v1'), mac: derive('mac/v1') };
}

export function entryName(keys, source, providerId) {
    return crypto.createHmac('sha256', keys.name).update(`${source}\0${providerId}`).digest('hex').slice(0, 48);
}

export function seal(keys, name, seq, plaintext) {
    const nonce = crypto.randomBytes(12);
    const header = Buffer.alloc(HEADER_BYTES);
    MAGIC.copy(header, 0);
    header.writeUInt8(1, 4);
    header.writeBigUInt64BE(BigInt(seq), 5);
    nonce.copy(header, 13);
    const cipher = crypto.createCipheriv('aes-256-gcm', keys.enc, nonce);
    cipher.setAAD(Buffer.concat([header, Buffer.from(name)]));
    const body = Buffer.concat([cipher.update(plaintext), cipher.final()]);
    return Buffer.concat([header, body, cipher.getAuthTag()]);
}

export function readHeader(buffer) {
    if (buffer.length < HEADER_BYTES || !buffer.subarray(0, 4).equals(MAGIC) || buffer.readUInt8(4) !== 1) {
        throw new Error('Spool entry has an unknown format');
    }
    return { seq: Number(buffer.readBigUInt64BE(5)) };
}

/** Throws when the entry was changed, renamed, or sealed with another key. */
export function open(keys, name, buffer) {
    const { seq } = readHeader(buffer);
    if (buffer.length < HEADER_BYTES + TAG_BYTES) throw new Error('Spool entry is truncated');
    const header = buffer.subarray(0, HEADER_BYTES);
    const decipher = crypto.createDecipheriv('aes-256-gcm', keys.enc, buffer.subarray(13, HEADER_BYTES));
    decipher.setAAD(Buffer.concat([header, Buffer.from(name)]));
    decipher.setAuthTag(buffer.subarray(buffer.length - TAG_BYTES));
    const plaintext = Buffer.concat([decipher.update(buffer.subarray(HEADER_BYTES, buffer.length - TAG_BYTES)), decipher.final()]);
    return { seq, plaintext };
}
