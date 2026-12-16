// Polar-shaped test data for the free credit reset check. Shared by the provider mock
// (providers.mjs, loaded in every candidate process) and the check, which also parses
// these shapes with the candidate's own @polar-sh/sdk schemas so a fixture mistake
// fails loudly instead of looking like a worker bug. All IDs and people are fictional.
import { randomUUID } from 'node:crypto';

export const ORGANIZATION_ID = '0f0e0d0c-0b0a-4909-8807-060504030201';

const iso = (value) => new Date(value).toISOString();

/** One `ai_usage` event as GET /v1/events/ returns it (source `user`). */
export function usageEvent({ customerId, timestamp, credits, channelId,
  category = 'ai_chat', operation = 'message', provider = 'openrouter', usageSource = 'chat',
  model = 'openai/gpt-6-luna', reason = 'ai_chat' }) {
  const entryId = `aiu_${randomUUID()}`;
  // LLM credits follow the real cost: credits = cents * 1000, cost (USD) = credits / 100000.
  const costUsd = credits / 100_000;
  return {
    id: randomUUID(), timestamp: iso(timestamp), organization_id: ORGANIZATION_ID,
    customer_id: customerId, customer: null, external_customer_id: null,
    child_count: 0, parent_id: null, label: 'ai_usage', name: 'ai_usage', source: 'user',
    metadata: {
      credits, cost: costUsd, currency: 'usd', _cost: { amount: String(costUsd * 100), currency: 'usd' },
      reason, schema_version: 1, pricing_version: 'legacy-polar-math-v1',
      entry_id: entryId, request_id: entryId, entry_kind: 'usage', category, operation,
      usage_source: usageSource, provider, model, channel_id: channelId,
    },
  };
}

/** A credit grant (`ai_usage` with negative credits) as grantPolarAiCredits ingests it. */
export function grantEvent({ customerId, timestamp, credits, channelId,
  reason = 'free_monthly_credit_reset', usageSource = 'free_credit_reset_worker', adminLogin = 'free-credit-reset-worker' }) {
  const entryId = `free-credit-reset-fixture-${randomUUID()}`;
  return {
    id: randomUUID(), timestamp: iso(timestamp), organization_id: ORGANIZATION_ID,
    customer_id: customerId, customer: null, external_customer_id: null,
    child_count: 0, parent_id: null, label: 'ai_usage', name: 'ai_usage', source: 'user',
    metadata: {
      credits: -Math.abs(credits), cost: 0, currency: 'usd', reason, source: usageSource, adminLogin,
      schema_version: 1, pricing_version: 'legacy-polar-math-v1', entry_id: entryId, request_id: entryId,
      entry_kind: 'adjustment', category: 'credit_adjustment', operation: 'grant',
      usage_source: usageSource, provider: 'polar', channel_id: channelId,
    },
  };
}

/** A system `meter.credited` event (credit pack). Never an `ai_usage` charge. */
export function creditedEvent({ customerId, timestamp, units, meterId }) {
  return {
    id: randomUUID(), timestamp: iso(timestamp), organization_id: ORGANIZATION_ID,
    customer_id: customerId, customer: null, external_customer_id: null,
    child_count: 0, parent_id: null, label: 'Meter credited', name: 'meter.credited', source: 'system',
    metadata: { meter_id: meterId, units, rollover: true },
  };
}

export function freeSubscription({ productId, meterId, periodStart, periodEnd, startedAt, consumed }) {
  return {
    id: randomUUID(), created_at: iso(startedAt), modified_at: iso(periodStart), custom_field_data: {},
    metadata: {}, status: 'active', amount: 0, currency: 'usd', recurring_interval: 'month',
    current_period_start: iso(periodStart), current_period_end: iso(periodEnd),
    trial_start: null, trial_end: null, cancel_at_period_end: false, canceled_at: null,
    started_at: iso(startedAt), ends_at: null, product_id: productId, discount_id: null,
    meters: [{ created_at: iso(startedAt), modified_at: iso(periodStart), id: randomUUID(),
      consumed_units: consumed, credited_units: 25_000, amount: 0, meter_id: meterId }],
  };
}

/** GET /v1/customers/{id}/state. `meter` = { meterId, consumed, credited }. */
export function customerState({ id, email, createdAt, meter, subscriptions = [] }) {
  return {
    id, created_at: iso(createdAt), modified_at: iso(createdAt), metadata: {}, external_id: null,
    email, email_verified: true, type: 'individual', name: null, billing_address: null, tax_id: null,
    organization_id: ORGANIZATION_ID, deleted_at: null,
    active_subscriptions: subscriptions, granted_benefits: [],
    active_meters: meter ? [{
      id: randomUUID(), created_at: iso(createdAt), modified_at: new Date().toISOString(), meter_id: meter.meterId,
      consumed_units: meter.consumed, credited_units: meter.credited ?? 0,
      balance: (meter.credited ?? 0) - meter.consumed,
    }] : [],
    avatar_url: 'https://www.gravatar.com/avatar/00000000000000000000000000000000?d=404',
  };
}

/**
 * Polar's events list semantics on a fixed data set: filters by customer_id, name,
 * source and [start_timestamp, end_timestamp], sorts by `sorting` (default -timestamp),
 * pages with `limit`/`page`; max_page = ceil(total_count / limit), so 0 when empty.
 */
export function eventsPage(events, params) {
  const customers = params.getAll('customer_id');
  const names = params.getAll('name');
  const sources = params.getAll('source');
  const start = params.get('start_timestamp') ? new Date(params.get('start_timestamp')).getTime() : null;
  const end = params.get('end_timestamp') ? new Date(params.get('end_timestamp')).getTime() : null;
  const limit = Math.max(1, Math.min(100, Number(params.get('limit') || 10)));
  const page = Math.max(1, Number(params.get('page') || 1));
  const sorting = params.getAll('sorting');
  const ascending = sorting.includes('timestamp');
  const matches = events.filter(event => {
    const at = new Date(event.timestamp).getTime();
    return (!customers.length || customers.includes(event.customer_id))
      && (!names.length || names.includes(event.name))
      && (!sources.length || sources.includes(event.source))
      && (start === null || at >= start) && (end === null || at <= end);
  }).sort((a, b) => (new Date(a.timestamp) - new Date(b.timestamp)) * (ascending ? 1 : -1));
  return {
    items: matches.slice((page - 1) * limit, page * limit),
    pagination: { total_count: matches.length, max_page: Math.ceil(matches.length / limit) },
  };
}
