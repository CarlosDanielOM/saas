import type { DomainEventProducer, JournalDomainEventInput } from './domain_event.types.js';
import { resolveDomainEventOwner } from './domain_event_identity.js';
import { DomainEventContractError, serializeDomainEventProviderData, validateDomainEventContract } from './domain_event_contracts.js';
export { getPolarBillingPayload } from './domain_event_contracts.js';

/** Transport must verify the signature and supply the signed webhook-id header. */
export interface NormalizePolarWebhookInput {
    webhookId: string;
    event: { type: string; timestamp: Date; data: unknown };
}

export interface PolarBillingPayload extends Record<string, unknown> {
    customerId: string;
    orderId?: string;
    subscriptionId?: string;
    productId?: string;
    paid?: boolean;
    totalAmount?: number;
    currency?: string;
    amount?: number;
    cancelAtPeriodEnd?: boolean;
    endedAt?: string;
    trialStart?: string;
    trialEnd?: string;
    status?: string;
    cadence?: 'monthly' | 'yearly';
    periodEnd?: string | null;
    activeSubscriptions?: Array<{
        id: string; productId: string; status: string;
        currentPeriodEnd?: string | null; endsAt?: string | null; trialStart?: string | null; trialEnd?: string | null;
    }>;
    grantedBenefits?: Array<{ id: string; benefitId: string }>;
    meters?: Array<{
        meter_id: string;
        consumed_units?: number;
        credited_units?: number;
        balance?: number;
    }>;
}

function isRecord(value: unknown): value is Record<string, unknown> {
    return value !== null && typeof value === 'object' && !Array.isArray(value) && !(value instanceof Date);
}

function requiredString(value: unknown, field: string): string {
    if (typeof value !== 'string' || !value.trim()) {
        throw new DomainEventContractError(`Polar webhook requires ${field}`);
    }
    return value;
}

function optionalString(value: unknown, field: string): string | undefined {
    return value == null ? undefined : requiredString(value, field);
}

function serializeDate(value: unknown, field: string): string | null | undefined {
    if (value === undefined || value === null) return value;
    if (!(value instanceof Date) || !Number.isFinite(value.getTime())) {
        throw new DomainEventContractError(`Polar webhook requires a finite Date for ${field}`);
    }
    return value.toISOString();
}

function cadence(interval: unknown): 'monthly' | 'yearly' {
    if (interval === 'month') return 'monthly';
    if (interval === 'year') return 'yearly';
    throw new DomainEventContractError('Polar webhook requires a supported subscription recurringInterval');
}

export function normalizePolarDomainEvent(input: NormalizePolarWebhookInput): JournalDomainEventInput {
    const sourceEventId = requiredString(input?.webhookId, 'webhookId');
    const originalEventType = requiredString(input.event?.type, 'event.type');
    const timestamp = input.event.timestamp;
    if (!(timestamp instanceof Date) || !Number.isFinite(timestamp.getTime())) {
        throw new DomainEventContractError('Polar webhook requires a finite event.timestamp');
    }
    const data = input.event.data;
    if (!isRecord(data)) throw new DomainEventContractError('Polar webhook requires record event.data');
    const resourceId = requiredString(data.id, 'data.id');
    const customerEvent = originalEventType.startsWith('customer.');
    const customer = isRecord(data.customer) ? data.customer : undefined;
    if (data.customerId != null && customer?.id != null && data.customerId !== customer.id) {
        throw new DomainEventContractError('Polar customerId/customer.id mismatch');
    }
    let customerId = customerEvent ? resourceId : optionalString(data.customerId ?? customer?.id, 'customerId');
    const externalCustomerId = optionalString(customerEvent ? data.externalId : customer?.externalId, 'externalCustomerId');
    const customerMetadata = isRecord(customer?.metadata) ? customer.metadata : undefined;
    const eventMetadata = isRecord(data.metadata) ? data.metadata : undefined;
    const legacyTwitchChannelId = optionalString(customerMetadata?.twitch_user_id ?? eventMetadata?.twitch_user_id, 'legacyTwitchChannelId');
    const metadata: Record<string, unknown> = {
        originalEventType,
        ...(externalCustomerId === undefined ? {} : { externalCustomerId }),
        ...(legacyTwitchChannelId === undefined ? {} : { legacyTwitchChannelId })
    };
    let type: string;
    let payload: Record<string, unknown>;

    if (originalEventType === 'order.paid' || originalEventType === 'subscription.updated') {
        customerId = requiredString(data.customerId, 'customerId');
        const billing: PolarBillingPayload = {
            customerId,
            status: requiredString(data.status, 'status')
        };
        // Keep only validated measurement fields. Missing pricing never blocks
        // entitlement handling or silently becomes a USD amount.
        if (typeof data.currency === 'string' && /^[a-z]{3}$/i.test(data.currency)) {
            billing.currency = data.currency.toLowerCase();
        }
        if (originalEventType === 'order.paid') {
            if (data.paid !== true) throw new DomainEventContractError('Polar order.paid requires paid=true');
            type = 'billing.order.paid';
            billing.orderId = resourceId;
            billing.paid = true;
            if (data.totalAmount !== undefined) {
                if (!Number.isSafeInteger(data.totalAmount) || (data.totalAmount as number) < 0) {
                    throw new DomainEventContractError('Polar order.paid requires a nonnegative totalAmount in cents');
                }
                billing.totalAmount = data.totalAmount as number;
            }
            const productId = optionalString(data.productId, 'productId');
            const subscriptionId = optionalString(data.subscriptionId, 'subscriptionId');
            if (productId !== undefined) billing.productId = productId;
            if (subscriptionId !== undefined) billing.subscriptionId = subscriptionId;
            if (data.subscription != null) {
                if (!isRecord(data.subscription)) throw new DomainEventContractError('Polar webhook requires record subscription');
                if (subscriptionId !== undefined && data.subscription.id != null && data.subscription.id !== subscriptionId) {
                    throw new DomainEventContractError('Polar subscriptionId/subscription.id mismatch');
                }
                billing.cadence = cadence(data.subscription.recurringInterval);
                const periodEnd = serializeDate(data.subscription.currentPeriodEnd, 'subscription.currentPeriodEnd');
                if (periodEnd !== undefined) billing.periodEnd = periodEnd;
            } else if (subscriptionId !== undefined) {
                throw new DomainEventContractError('Polar paid subscription order requires subscription recurringInterval');
            }
        } else {
            type = 'billing.subscription.updated';
            if (typeof data.amount === 'number' && Number.isSafeInteger(data.amount) && data.amount >= 0) billing.amount = data.amount;
            if (typeof data.cancelAtPeriodEnd === 'boolean') billing.cancelAtPeriodEnd = data.cancelAtPeriodEnd;
            for (const field of ['endedAt', 'trialStart', 'trialEnd'] as const) {
                const value = data[field];
                if (value instanceof Date && Number.isFinite(value.getTime())) billing[field] = value.toISOString();
            }
            billing.subscriptionId = resourceId;
            billing.productId = requiredString(data.productId, 'productId');
            billing.cadence = cadence(data.recurringInterval);
            const periodEnd = serializeDate(
                data.status === 'canceled' ? data.endsAt ?? data.endedAt ?? data.currentPeriodEnd
                    : data.currentPeriodEnd ?? (data.cancelAtPeriodEnd === true ? data.endsAt : data.currentPeriodEnd),
                'subscription periodEnd'
            );
            if (periodEnd !== undefined) billing.periodEnd = periodEnd;
        }
        payload = billing;
    } else if (originalEventType === 'customer.state_changed') {
        type = 'billing.customer.state.changed';
        if (!Array.isArray(data.activeMeters)) throw new DomainEventContractError('Polar webhook requires activeMeters');
        const billing: PolarBillingPayload = {
            customerId: resourceId,
            meters: data.activeMeters.map((meter: unknown) => {
                if (!isRecord(meter)) throw new DomainEventContractError('Polar webhook requires record activeMeters entry');
                const normalized: NonNullable<PolarBillingPayload['meters']>[number] = {
                    meter_id: requiredString(meter.meterId, 'meterId')
                };
                for (const [sdkField, field] of [
                    ['consumedUnits', 'consumed_units'],
                    ['creditedUnits', 'credited_units'],
                    ['balance', 'balance']
                ] as const) {
                    const value = meter[sdkField];
                    if (value === undefined) continue;
                    if (typeof value !== 'number' || !Number.isFinite(value)) {
                        throw new DomainEventContractError(`Polar webhook requires finite ${sdkField}`);
                    }
                    normalized[field] = value;
                }
                return normalized;
            })
        };
        // Optional for retained v1 rows/older producers; new SDK snapshots preserve
        // both lists. The consumer still fetches authority instead of replaying them.
        if (data.activeSubscriptions !== undefined || data.grantedBenefits !== undefined) {
            if (!Array.isArray(data.activeSubscriptions) || !Array.isArray(data.grantedBenefits)) {
                throw new DomainEventContractError('Polar customer state requires both entitlement arrays');
            }
            billing.activeSubscriptions = data.activeSubscriptions.map(value => {
                if (!isRecord(value)) throw new DomainEventContractError('Polar customer state requires record subscription');
                const subscription: NonNullable<PolarBillingPayload['activeSubscriptions']>[number] = {
                    id: requiredString(value.id, 'subscription.id'), productId: requiredString(value.productId, 'subscription.productId'),
                    status: requiredString(value.status, 'subscription.status')
                };
                for (const field of ['currentPeriodEnd', 'endsAt', 'trialStart', 'trialEnd'] as const) {
                    const date = serializeDate(value[field], `subscription.${field}`);
                    if (date !== undefined) subscription[field] = date;
                }
                return subscription;
            });
            billing.grantedBenefits = data.grantedBenefits.map(value => {
                if (!isRecord(value)) throw new DomainEventContractError('Polar customer state requires record grant');
                return { id: requiredString(value.id, 'grant.id'), benefitId: requiredString(value.benefitId, 'grant.benefitId') };
            });
        }
        payload = billing;
    } else {
        type = `provider.polar.${originalEventType}`;
        metadata.unmapped = true;
        // Keep validated SDK data JSON-safe without promoting it to a billing mutation.
        payload = { providerData: serializeDomainEventProviderData(data) };
    }

    const normalized: JournalDomainEventInput = {
        source: 'polar-webhook',
        sourceEventId,
        type,
        topic: 'domain',
        schemaVersion: 1,
        subject: { provider: 'polar', kind: customerId ? 'customer' : 'resource', id: customerId ?? resourceId },
        occurredAt: timestamp,
        payload,
        metadata
    };
    validateDomainEventContract(normalized, 'ingest');
    return normalized;
}

export const polarWebhookProducer: DomainEventProducer<NormalizePolarWebhookInput> = {
    provider: 'polar',
    normalize: normalizePolarDomainEvent,
    resolveOwner: (event) => event.subject?.kind === 'customer'
        ? resolveDomainEventOwner(event.subject, typeof event.metadata?.externalCustomerId === 'string'
            ? event.metadata.externalCustomerId : undefined,
        typeof event.metadata?.legacyTwitchChannelId === 'string' ? event.metadata.legacyTwitchChannelId : undefined)
        : Promise.resolve(undefined)
};
