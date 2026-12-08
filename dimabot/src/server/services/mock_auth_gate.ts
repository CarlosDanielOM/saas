import { timingSafeEqual } from 'node:crypto';
import { isIP } from 'node:net';

/**
 * Gate for the mock auth routes (`POST /auth/mock-login`, `GET /auth/mock-register`).
 *
 * They act as an account without going through Twitch, so they answer only when all of this holds:
 *  1. `MOCK_LOGIN_TOKEN` is set;
 *  2. the TCP connection comes from the API's own machine (loopback): a release check inside the
 *     container, or a developer's local API. Anything that arrives through the proxy or from another
 *     container is refused, whatever headers it sends (the socket address is used, never a header);
 *  3. the caller presents the token.
 *
 * 1 or 2 failing answers "not found", so the routes look absent from the internet.
 */
export type MockAuthGateResult = 'ok' | 'not-found' | 'unauthorized';

export interface MockAuthGateRequest {
    socket?: { remoteAddress?: string | null } | null;
}

/**
 * True for 127.0.0.0/8 (plain or IPv4-mapped, as Node reports it on a dual-stack socket) and `::1`.
 * Node always reports the IPv6 loopback in that short form; any other spelling is refused.
 */
export function isLoopbackAddress(address: string | null | undefined): boolean {
    if (typeof address !== 'string' || !address) {
        return false;
    }

    if (address === '::1') {
        return true;
    }

    const mapped = /^::ffff:(\d{1,3}(?:\.\d{1,3}){3})$/i.exec(address);
    const plain = mapped ? mapped[1] : address;

    return isIP(plain) === 4 && plain.split('.')[0] === '127';
}

export function mockLoginTokensMatch(provided: string, expected: string): boolean {
    const providedBuffer = Buffer.from(provided);
    const expectedBuffer = Buffer.from(expected);
    if (providedBuffer.length !== expectedBuffer.length) {
        timingSafeEqual(expectedBuffer, expectedBuffer);
        return false;
    }

    return timingSafeEqual(providedBuffer, expectedBuffer);
}

export function mockAuthGate(
    req: MockAuthGateRequest,
    providedToken: unknown,
    env: Record<string, string | undefined> = process.env
): MockAuthGateResult {
    const expectedToken = env.MOCK_LOGIN_TOKEN?.trim() || '';
    if (!expectedToken || !isLoopbackAddress(req.socket?.remoteAddress)) {
        return 'not-found';
    }

    if (typeof providedToken !== 'string' || !providedToken || !mockLoginTokensMatch(providedToken, expectedToken)) {
        return 'unauthorized';
    }

    return 'ok';
}
