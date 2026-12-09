// Isolated provider responses. No production credentials or outbound actions.
import fs from 'node:fs';
const realFetch = globalThis.fetch;
const json = value => new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
const record = value => fs.appendFileSync('/tmp/saas-fixtures/calls.jsonl', `${JSON.stringify(value)}\n`);

const ACCOUNT_CHECK_USERS = {
    'acct-check-new': { id: '910000001', login: 'acct_new', display_name: 'Acct_New', email: 'acct-new@example.invalid' },
    'acct-check-noemail': { id: '910000003', login: 'acct_noemail', display_name: 'Acct_NoEmail' },
    'acct-check-back': { id: '910000002', login: 'acct_back', display_name: 'Acct_Back', email: 'acct-back@example.invalid' },
    'acct-new': { id: '910000001', login: 'acct_new', display_name: 'Acct_New', email: 'acct-new@example.invalid' },
    'acct-back': { id: '910000002', login: 'acct_back', display_name: 'Acct_Back', email: 'acct-back@example.invalid' },
    'acct-ghost': { id: '910000009', login: 'acct_ghost', display_name: 'Acct_Ghost', email: 'ghost@example.invalid' },
};

globalThis.fetch = async (input, init = {}) => {
    const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
    if (url.hostname === '127.0.0.1') return realFetch(input, init);
    const raw = init.body ?? (input instanceof Request ? await input.clone().text() : '{}');
    // Form bodies (Twitch's OAuth token exchange) are read as fields, everything else as JSON.
    let body;
    try { body = JSON.parse(String(raw || '{}')); } catch { body = Object.fromEntries(new URLSearchParams(String(raw))); }
    if (url.hostname === 'openrouter.ai') {
        record({ provider: 'openrouter', body });
        const last = body.messages.at(-1);
        let message = { role: 'assistant', content: '@Alice Fixture response.' };
        if (last.role === 'user' && last.content.includes('REQUEST_TITLE_ACTION')) {
            message = { role: 'assistant', content: null, tool_calls: [{
                id: 'test-title-action', type: 'function',
                function: { name: 'AST_PARSER', arguments: JSON.stringify({ command: 'set.title Fixture title', userlevel: 7 }) }
            }] };
        }
        return json({ choices: [{ message, finish_reason: message.tool_calls ? 'tool_calls' : 'stop' }] });
    }
    if (url.hostname === 'embeddings.test') {
        const inputs = Array.isArray(body.input) ? body.input : [body.input];
        return json({ data: inputs.map((_, index) => ({ embedding: Array(1024).fill(0.01), index, object: 'embedding' })), model: 'fixture' });
    }
    if (url.hostname === 'qdrant.test') {
        if (url.pathname === '/') return json({ version: '1.20.2' });
        // Not recorded: the check counts provider calls. Combined search sends one batch: one empty result per search.
        const result = url.pathname.endsWith('/exists') ? { exists: true }
            : url.pathname.endsWith('/query/batch') ? (body.searches || []).map(() => ({ points: [] }))
            : url.pathname.endsWith('/query') ? { points: [] }
            : url.pathname.endsWith('/scroll') ? { points: [], next_page_offset: null }
            : url.pathname.endsWith('/count') ? { count: 1000 }
            : url.pathname.endsWith('/facet') ? { hits: [] }
            : url.pathname.endsWith('/points') || url.pathname.endsWith('/delete') ? { operation_id: 1, status: 'completed' }
            : { collections: [] };
        return json({ status: 'ok', time: 0, result });
    }
    const method = init.method || (input instanceof Request ? input.method : 'GET');
    // Login check (ops/checks/login-identity-api.mjs): Twitch knows one new viewer by this token,
    // and Polar accepts the customer made for a new account.
    if (url.hostname === 'api.twitch.tv' && url.pathname === '/helix/users') {
        const sent = new Headers(init.headers || (input instanceof Request ? input.headers : {})).get('authorization');
        if (sent === 'Bearer login-check-new-viewer') {
            return json({ data: [{ id: '900000777', login: 'newviewer', display_name: 'NewViewer', email: 'real-from-twitch@example.invalid' }] });
        }
        // A Twitch account that shares no email.
        if (sent === 'Bearer login-check-no-email') return json({ data: [{ id: '900000888', login: 'noemail', display_name: 'NoEmail' }] });
        // Twitch is having a bad moment for this one.
        if (sent === 'Bearer login-check-nobody') return new Response('{"error":"Service Unavailable","status":503}', { status: 503, headers: { 'content-type': 'application/json' } });
        // Account activity check (ops/checks/account-activity-api.mjs): who each token belongs to.
        const accountUser = ACCOUNT_CHECK_USERS[String(sent || '').replace(/^Bearer /, '')];
        if (accountUser) return json({ data: [accountUser] });
    }
    // Account activity check: a Twitch approval code becomes a user token; `account-check-bad` is refused.
    if (url.hostname === 'id.twitch.tv' && url.pathname === '/oauth2/token' && typeof body.code === 'string' && body.code.startsWith('account-check-')) {
        if (body.code === 'account-check-bad') return json({ status: 400, message: 'Invalid authorization code', error: 'invalid_grant' });
        return json({ access_token: `acct-${body.code.slice('account-check-'.length)}`, refresh_token: 'fixture-refresh', expires_in: 14400, scope: [], token_type: 'bearer' });
    }
    if (/^(sandbox-)?api\.polar\.sh$/.test(url.hostname) && /^\/v1\/customers\/?$/.test(url.pathname) && method === 'POST') {
        record({ provider: 'polar', path: url.pathname, body });
        const now = new Date().toISOString();
        return new Response(JSON.stringify({ id: '00000000-0000-4000-8000-000000000777', created_at: now, modified_at: null, metadata: body.metadata || {},
            external_id: body.external_id ?? null, email: body.email, email_verified: false, type: 'individual', name: body.name ?? null,
            billing_address: null, tax_id: null, locale: null, organization_id: '00000000-0000-4000-8000-000000000001', deleted_at: null,
            avatar_url: 'https://avatar.invalid/a.png' }), { status: 201, headers: { 'content-type': 'application/json' } });
    }
    if (url.hostname === 'api.twitch.tv') {
        record({ provider: 'twitch', path: url.pathname, method: init.method || 'GET', body });
        if (init.method === 'PATCH') return new Response(null, { status: 204 });
        return json({ data: [] });
    }
    if (url.hostname === 'id.twitch.tv') return json({ access_token: 'dummy-token', expires_in: 36000, token_type: 'bearer' });
    if (url.hostname === 'us.i.posthog.com') return json({ status: 1 });
    throw new Error(`External request blocked in AI chat test: ${url.origin}${url.pathname}`);
};
