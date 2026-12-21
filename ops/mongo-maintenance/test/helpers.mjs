import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { startReceiver } from '../src/receiver.mjs';
import { twitchSignature } from '../src/twitch.mjs';
import { polarSignature } from '../src/polar.mjs';

export const TWITCH_SECRET = 'synthetic-twitch-secret-0123456789';
export const POLAR_SECRET = 'synthetic-polar-secret-abcdef';
export const DIMAFX_TOKEN = 'synthetic-dimafx-service-token-xyz';

export async function tempDir(t) {
    const dir = await fs.mkdtemp(path.join(os.tmpdir(), 'mongo-maint-test-'));
    await fs.chmod(dir, 0o700);
    t.after(() => fs.rm(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 50 }));
    return dir;
}

export async function writePrivate(file, content) {
    await fs.writeFile(file, content, { mode: 0o600 });
    await fs.chmod(file, 0o600);
}

export async function receiverFixture(t, { key = crypto.randomBytes(32).toString('hex'), limits = {}, root, spoolName = 'spool' } = {}) {
    root = root || await tempDir(t);
    const secrets = path.join(root, 'secrets');
    await fs.mkdir(secrets, { recursive: true, mode: 0o700 });
    const files = {
        key: path.join(secrets, `spool-${crypto.randomBytes(4).toString('hex')}.key`),
        twitch: path.join(secrets, 'twitch'), polar: path.join(secrets, 'polar'), dimafx: path.join(secrets, 'dimafx')
    };
    await writePrivate(files.key, key + '\n');
    await writePrivate(files.twitch, TWITCH_SECRET);
    await writePrivate(files.polar, POLAR_SECRET);
    await writePrivate(files.dimafx, DIMAFX_TOKEN);
    const spoolDir = path.join(root, spoolName);
    await fs.mkdir(spoolDir, { recursive: true, mode: 0o700 });
    const config = {
        host: '127.0.0.1', port: 0, spoolDir, spoolKeyFile: files.key, twitchSecretFile: files.twitch,
        polarSecretFile: files.polar, dimafxTokenFile: files.dimafx, retryAfterSeconds: 120,
        mcpHosts: ['mcp.example.test'], corsOrigins: ['https://site.example.test'], allowRamSpool: true, limits
    };
    return { root, spoolDir, key, config, start: () => startReceiver(config) };
}

export function request(port, { method = 'GET', path: target = '/', headers = {}, body } = {}) {
    return new Promise((resolve, reject) => {
        const req = http.request({ host: '127.0.0.1', port, method, path: target, headers, agent: false }, (res) => {
            const chunks = [];
            res.on('data', (c) => chunks.push(c));
            res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString('utf8') }));
        });
        req.on('error', reject);
        if (body !== undefined) req.write(body);
        req.end();
    });
}

export function twitchRequest({ messageId = crypto.randomUUID(), messageType = 'notification', type = 'channel.chat.message', event = { broadcaster_user_id: '1', message: { text: 'hi' } }, payload, timestamp = new Date().toISOString(), retry, secret = TWITCH_SECRET, signature, contentType = 'application/json' } = {}) {
    const body = Buffer.from(JSON.stringify(payload ?? (messageType === 'webhook_callback_verification'
        ? { challenge: 'pogchamp-kappa-360noscope-vohiyo', subscription: { type, id: 'sub-1' } }
        : { subscription: { type, id: 'sub-1', version: '1' }, event })));
    const headers = {
        'content-type': contentType,
        'twitch-eventsub-message-id': messageId,
        'twitch-eventsub-message-timestamp': timestamp,
        'twitch-eventsub-message-type': messageType,
        'twitch-eventsub-message-signature': signature ?? twitchSignature(secret, messageId, timestamp, body),
        ...(retry !== undefined ? { 'twitch-eventsub-message-retry': String(retry) } : {})
    };
    return { method: 'POST', path: '/eventsub', headers, body, messageId };
}

export function polarRequest({ id = `msg_${crypto.randomBytes(8).toString('hex')}`, seconds = Math.floor(Date.now() / 1000), event = { type: 'order.paid', data: { id: 'ord_1' } }, secret = POLAR_SECRET, signature } = {}) {
    const body = Buffer.from(JSON.stringify(event));
    return {
        method: 'POST', path: '/polar/webhook', body, id,
        headers: { 'content-type': 'application/json', 'webhook-id': id, 'webhook-timestamp': String(seconds), 'webhook-signature': signature ?? polarSignature(secret, id, seconds, body) }
    };
}

export function bitsBody({ channelID = '533538623', transactionID = crypto.randomUUID(), userID = '42', sku = 'bits100', amount = 100, inDevelopment = false } = {}) {
    return JSON.stringify({ userID, opaqueUserID: `U${userID}`, sku, identityShared: true, action: 'play',
        bitsTransaction: { transactionID, userID, sku, amount, time: new Date().toISOString(), inDevelopment, verifiedChannelID: channelID } });
}

export const dimafxHeaders = (token = DIMAFX_TOKEN) => ({ 'content-type': 'application/json', 'x-dimafx-service-token': token });
