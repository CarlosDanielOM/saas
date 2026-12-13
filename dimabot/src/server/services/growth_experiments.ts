import { createGrowthIds } from '../../utils/growth/events.js';

type Variant = 'control' | 'treatment';
type Experiment = 'onboarding_checklist_v1';
export type Assignment = {
    variant: Variant;
    // Call only after the assigned experience has actually been shown.
    recordExposure(): Promise<boolean>;
};

// Internal opt-in integration point. No endpoint accepts a creator ID or variant
// from the browser. The caller must pass the authenticated account's owner ID.
// Missing configuration, disabled flags and outages all preserve existing UX.
export async function assignExperiment(
    ownerId: string,
    name: Experiment,
    env: NodeJS.ProcessEnv = process.env,
    request: typeof fetch = fetch,
): Promise<Assignment | null> {
    const { GROWTH_URL: url, GROWTH_PRODUCT_KEY: product, GROWTH_HMAC_KEY: hmac } = env;
    if (name !== 'onboarding_checklist_v1' || url !== 'http://dima-growth:3212' || !hmac ||
        !product || !/^[\x21-\x7e]{32,512}$/.test(product) || product === hmac) return null;
    let ref: string;
    try {
        ref = createGrowthIds(hmac).creatorRef(ownerId);
    } catch {
        return null;
    }
    const call = async (action: 'assign' | 'expose') => {
        try {
            const response = await request(url + '/v1/experiments/' + action, {
                method: 'POST', redirect: 'error', signal: AbortSignal.timeout(1500),
                headers: { authorization: 'Bearer ' + product, 'content-type': 'application/json', 'x-creator-ref': ref },
                body: JSON.stringify({ name }),
            });
            if (response.status !== 200) {
                await response.body?.cancel();
                return null;
            }
            const result = await response.json() as { variant?: unknown; exposed?: unknown };
            if ((result.variant === 'control' || result.variant === 'treatment') && typeof result.exposed === 'boolean') {
                return { variant: result.variant as Variant, exposed: result.exposed };
            }
        } catch { /* No user-facing failure or logging of request details. */ }
        return null;
    };
    const assigned = await call('assign');
    if (!assigned) return null;
    return {
        variant: assigned.variant,
        async recordExposure() {
            const ack = await call('expose');
            return ack?.variant === assigned.variant && ack.exposed;
        },
    };
}
