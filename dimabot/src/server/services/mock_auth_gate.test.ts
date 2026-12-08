import assert from 'node:assert/strict';
import { test } from 'node:test';
import { isLoopbackAddress, mockAuthGate } from './mock_auth_gate.js';

const TOKEN = 'unit-secret-533538623';
const from = (remoteAddress: string | null | undefined) => ({ socket: { remoteAddress } });
const env = { MOCK_LOGIN_TOKEN: TOKEN };

test('loopback is 127.0.0.0/8 and ::1 only', () => {
    for (const address of ['127.0.0.1', '127.8.9.10', '::1', '::ffff:127.0.0.1', '::FFFF:127.0.0.1']) {
        assert.equal(isLoopbackAddress(address), true, address);
    }

    // The proxy, other containers, the Docker gateway, public addresses and junk are all "not this machine".
    for (const address of ['172.18.0.5', '::ffff:172.18.0.5', '10.10.0.10', '192.168.1.2', '8.8.8.8', '1127.0.0.1',
        '127.0.0.1.evil', '::ffff:1127.0.0.1', '0.0.0.0', '::', '::2', 'fe80::1', 'localhost', '', null, undefined]) {
        assert.equal(isLoopbackAddress(address), false, String(address));
    }
});

test('the routes look absent unless a token is configured and the caller is on this machine', () => {
    assert.equal(mockAuthGate(from('127.0.0.1'), TOKEN, {}), 'not-found');
    assert.equal(mockAuthGate(from('127.0.0.1'), TOKEN, { MOCK_LOGIN_TOKEN: '   ' }), 'not-found');
    // The right token through the proxy or from another container is still refused.
    assert.equal(mockAuthGate(from('172.18.0.5'), TOKEN, env), 'not-found');
    assert.equal(mockAuthGate(from('::ffff:172.18.0.5'), TOKEN, env), 'not-found');
    assert.equal(mockAuthGate(from(undefined), TOKEN, env), 'not-found');
    assert.equal(mockAuthGate({}, TOKEN, env), 'not-found');
});

test('a same-machine caller still needs the exact token', () => {
    assert.equal(mockAuthGate(from('127.0.0.1'), TOKEN, env), 'ok');
    assert.equal(mockAuthGate(from('::1'), TOKEN, env), 'ok');
    assert.equal(mockAuthGate(from('::ffff:127.0.0.1'), TOKEN, { MOCK_LOGIN_TOKEN: ` ${TOKEN} ` }), 'ok');

    // Same length, one character off (first, middle, last): a length-only comparison would let these in.
    const sameLength = [0, 5, TOKEN.length - 1].map((at) => TOKEN.slice(0, at) + (TOKEN[at] === 'x' ? 'y' : 'x') + TOKEN.slice(at + 1));
    for (const provided of ['', undefined, null, 'wrong', TOKEN + 'x', TOKEN.slice(1), ...sameLength, ['a'], { $ne: '' }, 0]) {
        assert.equal(mockAuthGate(from('127.0.0.1'), provided, env), 'unauthorized', JSON.stringify(provided));
    }
});

test('a forwarding header cannot make a remote caller look local', () => {
    const request = { socket: { remoteAddress: '172.18.0.5' }, headers: { 'x-forwarded-for': '127.0.0.1' }, ip: '127.0.0.1' };
    assert.equal(mockAuthGate(request, TOKEN, env), 'not-found');
});
