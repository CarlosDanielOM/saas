// Provider boundary for the free credit reset check (loaded with --import in every
// candidate process). Polar is served from a scenario file the check rewrites between
// runs; every Polar read is journaled so the check can assert what the worker asked.
// Nothing leaves the container: any other outside request throws.
import fs from 'node:fs';

import './cron-isolation.mjs';
import { customerState, eventsPage } from './polar-data.mjs';

const fixtureDir = '/tmp/saas-fixtures';
const callsPath = `${fixtureDir}/polar-calls.jsonl`;
const readsPath = `${fixtureDir}/polar-reads.jsonl`;
const scenarioPath = `${fixtureDir}/polar-scenario.json`;
const realFetch = globalThis.fetch;

function json(value, status = 200) {
  return new Response(JSON.stringify(value), {
    status,
    headers: { 'content-type': 'application/json' },
  });
}

function scenario() {
  try {
    return JSON.parse(fs.readFileSync(scenarioPath, 'utf8'));
  } catch {
    return { phase: 'none', customers: {} };
  }
}

function journal(entry) {
  fs.appendFileSync(readsPath, `${JSON.stringify({ ...entry, at: new Date().toISOString(), pid: process.pid })}\n`);
}

globalThis.fetch = async (input, init = {}) => {
  const request = input instanceof Request ? input : null;
  const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
  const method = String(init.method || request?.method || 'GET').toUpperCase();
  const pathname = url.pathname.replace(/\/$/, '');

  if (url.hostname === 'api.polar.sh' && pathname === '/v1/events/ingest' && method === 'POST') {
    const rawBody = init.body ?? (request ? await request.clone().text() : '{}');
    const body = JSON.parse(String(rawBody || '{}'));
    fs.appendFileSync(callsPath, `${JSON.stringify(body)}\n`);
    return json({ inserted: Array.isArray(body.events) ? body.events.length : 0, duplicates: 0 });
  }

  if (url.hostname === 'api.polar.sh' && method === 'GET') {
    const state = scenario();
    const stateMatch = pathname.match(/^\/v1\/customers\/([^/]+)\/state$/);
    if (stateMatch) {
      const id = decodeURIComponent(stateMatch[1]);
      const customer = state.customers[id];
      const failure = customer?.stateStatus ?? null;
      journal({ kind: 'state', phase: state.phase, customerId: id, status: failure ?? (customer ? 200 : 404) });
      if (!customer) return json({ error: 'ResourceNotFound', detail: 'Not found' }, 404);
      if (failure) return json({ error: 'ServiceUnavailable', detail: 'Fixture outage' }, failure);
      return json(customerState({ ...customer.state, id: customer.stateIdOverride || id }));
    }
    if (pathname === '/v1/events') {
      const params = url.searchParams;
      const page = Math.max(1, Number(params.get('page') || 1));
      const ids = params.getAll('customer_id');
      const failing = ids.map(id => state.customers[id]).find(customer => customer?.eventsFailPage === page);
      journal({ kind: 'events', phase: state.phase, query: Object.fromEntries([...new Set(params.keys())]
        .map(key => [key, params.getAll(key).length > 1 ? params.getAll(key) : params.get(key)])),
      status: failing ? 500 : 200 });
      if (failing) return json({ error: 'InternalServerError', detail: 'Fixture outage' }, 500);
      const all = Object.values(state.customers).flatMap(customer => customer.events || []);
      return json(eventsPage(all, params));
    }
  }

  if (url.hostname === 'qdrant.test') return json({ result: { collections: [] }, status: 'ok', time: 0 });
  if (url.hostname === '127.0.0.1') return realFetch(input, init);

  throw new Error(`External request blocked in free credit reset test: ${method} ${url.origin}${url.pathname}`);
};
