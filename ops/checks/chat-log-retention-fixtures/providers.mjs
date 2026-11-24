// Isolated providers for ops/checks/chat-log-retention.mjs. No production credentials or outbound requests.
// Qdrant keeps chat points in a JSON file (QDRANT_FIXTURE_STATE) so the check and the worker it starts
// see the same data; Polar subscriptions per customer come from /tmp/chat-log-retention/polar-subscriptions.json.
// Runtime files live in /tmp/chat-log-retention: the copied fixture folder keeps the host owner and is not writable.
import fs from 'node:fs';
const realFetch = globalThis.fetch;
const json = (value, status = 200) => new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
const statePath = () => process.env.QDRANT_FIXTURE_STATE || '/tmp/chat-log-retention/qdrant-state.json';
const load = () => { try { return JSON.parse(fs.readFileSync(statePath(), 'utf8')); } catch { return { points: [], requests: [] }; } };
const save = state => { fs.mkdirSync('/tmp/chat-log-retention', { recursive: true }); fs.writeFileSync(statePath(), JSON.stringify(state)); };

function matches(point, filter) {
    for (const condition of filter?.must || []) {
        const value = point.payload?.[condition.key];
        if (condition.match && value !== condition.match.value) return false;
        const range = condition.range;
        if (range && !((range.lt === undefined || value < range.lt) && (range.lte === undefined || value <= range.lte)
            && (range.gt === undefined || value > range.gt) && (range.gte === undefined || value >= range.gte))) return false;
    }
    return true;
}

globalThis.fetch = async (input, init = {}) => {
    const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
    if (url.hostname === '127.0.0.1') return realFetch(input, init);
    const body = JSON.parse(String(init.body || '{}'));
    if (url.hostname === 'qdrant.test') {
        if (url.pathname === '/') return json({ title: 'qdrant fixture', version: '1.20.2' });
        const state = load();
        state.requests.push({ path: url.pathname, body });
        let result;
        if (url.pathname === '/collections') result = { collections: [{ name: 'twitch_chat_logs' }] };
        else if (url.pathname.endsWith('/facet')) {
            const except = new Set(body.filter?.must?.find(condition => condition.match?.except)?.match.except || []);
            const counts = new Map();
            for (const point of state.points) {
                if (except.has(point.payload.channel_id)) continue;
                counts.set(point.payload.channel_id, (counts.get(point.payload.channel_id) || 0) + 1);
            }
            result = { hits: [...counts].sort((a, b) => b[1] - a[1]).map(([value, count]) => ({ value, count })).slice(0, body.limit) };
        } else if (url.pathname.endsWith('/points/count')) result = { count: state.points.filter(point => matches(point, body.filter)).length };
        else if (url.pathname.endsWith('/points/delete')) {
            state.points = state.points.filter(point => !matches(point, body.filter));
            result = { operation_id: state.requests.length, status: 'completed' };
        } else result = { collections: [] };
        save(state);
        return json({ status: 'ok', time: 0, result });
    }
    if (url.hostname === 'polar.test' && url.pathname === '/v1/subscriptions/') {
        // Keyed by `customer_id` or by `external_customer_id` (the Mongo user ID); one subscription per page.
        const customer = url.searchParams.get('customer_id') ?? `external:${url.searchParams.get('external_customer_id')}`;
        if (customer === 'customer-down') return json({ detail: 'fixture outage' }, 503);
        let subscriptions = {};
        try { subscriptions = JSON.parse(fs.readFileSync('/tmp/chat-log-retention/polar-subscriptions.json', 'utf8')); } catch { /* none */ }
        const list = subscriptions[customer] || [];
        const page = Number(url.searchParams.get('page') || 1);
        fs.mkdirSync('/tmp/chat-log-retention', { recursive: true });
        fs.appendFileSync('/tmp/chat-log-retention/polar-requests.jsonl', `${JSON.stringify({ customer, page })}\n`);
        return json({ items: list.slice(page - 1, page), pagination: { total_count: list.length, max_page: Math.max(1, list.length) } });
    }
    if (url.hostname === 'us.i.posthog.com') return json({ status: 1 });
    throw new Error(`External request blocked in chat log retention check: ${url.origin}${url.pathname}`);
};
