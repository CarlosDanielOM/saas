import { withDimafxCoverage } from '../services/dimafx-coverage.service.js';
import express, { type Request, type Response } from 'express';
import { authMiddleware } from '../../middleware/auth.middleware.js';
import { hasGlobalChannelOwnerAccess } from '../../middleware/admin.middleware.js';
import { AdminSchema } from '../../schemas/admin.schema.js';
import UsersSchema, { BILLING_REMINDER_DAYS, DEFAULT_BILLING_REMINDER_DAYS } from '../../schemas/users.schema.js';
import {
  CreditPackRequestError,
  cacheCreditPackBillingContext,
  createBillingCheckout,
  createCreditPackCheckout,
  createCustomerPortalSession,
  getBillingContext,
  getCreditPackCatalog,
  getAiCredits
} from '../../utils/billing.js';
import {
  AiUsageReceiptLimitError,
  AiUsageReceiptValidationError,
  buildAiUsagePacing,
  buildAiUsageSummary,
  resolveAiUsagePeriod,
} from '../../utils/ai_usage_receipts.js';
import { getAiUsageRetentionDays } from '../../utils/ai_usage_ledger.js';

import { getAiUsageDashboard } from '../../utils/ai_usage_dashboard.js';
import { getFreeAiCreditDisplay } from '../../utils/ai_credit_display.js';
import { queryAiUsageTransactions, usageLedgerStatus } from '../../utils/ai_usage_queries.js';
import { createCreditGiftCheckout, CreditGiftRequestError, findGiftRecipient, searchGiftRecipients, getCreditGift } from '../../utils/credit_gifts.js';
import { getGiftPackCatalog } from '../../utils/credit_gift_provider.js';

type TargetPlan = 'premium' | 'pro';
type BillingAction = 'auto' | 'new' | 'upgrade' | 'change' | 'reactivate';

const router = express.Router();

async function getAuthenticatedUser(req: Request) {
    const authReq = req as Request & { user?: { id?: string } };
    const twitchUserId = authReq.user?.id;

    if (!twitchUserId) {
        return null;
    }

    return await UsersSchema.findOne({
        accounts: { $elemMatch: { id: twitchUserId, type: 'twitch' } }
    });
}

async function hasDashboardCreditAccess(requesterID: string, channelID: string): Promise<boolean> {
    if (requesterID === channelID) {
        return true;
    }

    if (await hasGlobalChannelOwnerAccess(requesterID, channelID)) {
        return true;
    }

    const admin = await AdminSchema.findOne({
        channelID,
        adminID: requesterID,
        actived: true,
        permissions: { $in: ['*', 'billing:view'] }
    }).lean();

    return Boolean(admin);
}

function getStringQueryParam(value: unknown): string {
    if (Array.isArray(value)) {
        return String(value[0] || '').trim();
    }

    return typeof value === 'string' ? value.trim() : '';
}

async function getUsageTarget(req: Request, res: Response) {
    const requester = await getAuthenticatedUser(req);
    if (!requester) {
        res.status(404).json({ error: true, message: 'User not found', status: 404 });
        return null;
    }

    const authReq = req as Request & { user?: { id?: string } };
    const requesterID = authReq.user?.id || '';
    if (!requesterID) {
        res.status(401).json({ error: true, message: 'Authentication required', status: 401 });
        return null;
    }

    const channelID = getStringQueryParam(req.query.channelID) || requesterID;
    if (!(await hasDashboardCreditAccess(requesterID, channelID))) {
        res.status(403).json({
            error: true,
            message: 'You do not have permission to view this channel usage',
            status: 403
        });
        return null;
    }

    const user = requesterID === channelID
        ? requester
        : await UsersSchema.findOne({
            'accounts.id': channelID,
            'accounts.type': 'twitch'
        });
    if (!user) {
        res.status(404).json({ error: true, message: 'Target user not found', status: 404 });
        return null;
    }

    return { user, channelID };
}

function usageCapabilities(planTier: 'free' | 'premium' | 'pro') {
    return {
        balance: true,
        pacing: true,
        dailySpend: planTier === 'premium' || planTier === 'pro',
        categoryBreakdown: planTier === 'premium' || planTier === 'pro',
        transactions: planTier === 'pro'
    };
}

function usageRouteError(res: Response, route: string, caught: unknown) {
    const errorMessage = caught instanceof Error ? caught.message : String(caught);
    if (caught instanceof AiUsageReceiptValidationError) {
        return res.status(400).json({ error: true, message: errorMessage, status: 400 });
    }
    if (caught instanceof AiUsageReceiptLimitError) {
        return res.status(422).json({ error: true, message: errorMessage, status: 422 });
    }

    console.error(`Error in ${route}:`, {
        error: errorMessage,
        stack: caught instanceof Error ? caught.stack : undefined,
        timestamp: new Date().toISOString()
    });
    return res.status(502).json({
        error: true,
        message: 'AI usage history is temporarily unavailable',
        status: 502
    });
}

router.get('/context', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const user = await getAuthenticatedUser(req);

        if (!user) {
            return res.status(404).json({
                error: true,
                message: 'User not found',
                status: 404
            });
        }

        const targetPlanRaw = req.query.targetPlan;
        const targetPlan = (Array.isArray(targetPlanRaw) ? targetPlanRaw[0] : targetPlanRaw) as TargetPlan | undefined;

        if (targetPlan && !['premium', 'pro'].includes(targetPlan)) {
            return res.status(400).json({
                error: true,
                message: 'Invalid targetPlan. Use premium or pro.',
                status: 400
            });
        }

        const actionRaw = req.query.action;
        const action = (Array.isArray(actionRaw) ? actionRaw[0] : actionRaw) as BillingAction | undefined;

        if (action && !['auto', 'new', 'upgrade', 'change', 'reactivate'].includes(action)) {
            return res.status(400).json({
                error: true,
                message: 'Invalid action. Use auto, new, upgrade, change, or reactivate.',
                status: 400
            });
        }

        const context = await getBillingContext(user, targetPlan, action || 'auto');

        return res.status(200).json({
            error: false,
            message: 'Billing context fetched successfully',
            status: 200,
            data: context
        });
    } catch (error) {
        console.error('Error in GET /billing/context:', {
            query: req.query,
            error: error instanceof Error ? error.message : String(error),
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

async function giftRoute(req: Request, res: Response, work: (user: NonNullable<Awaited<ReturnType<typeof getAuthenticatedUser>>>) => Promise<unknown>, status = 200) {
    try {
        const user = await getAuthenticatedUser(req);
        if (!user) return res.status(404).json({ error: true, message: 'A bot account is required', status: 404 });
        const data = await work(user);
        return res.status(status).json({ error: false, status, data });
    } catch (error) {
        if (error instanceof CreditGiftRequestError) {
            return res.status(error.statusCode).json({ error: true, message: error.message, status: error.statusCode });
        }
        // Provider bodies can contain emails or checkout secrets; return a bounded generic error.
        console.error('Gift billing request failed', { error: error instanceof Error ? error.message : 'Unknown error' });
        return res.status(502).json({ error: true, message: 'Gifting is temporarily unavailable. Retry the same gift shortly.', status: 502 });
    }
}

router.get('/gift-packs', authMiddleware as any, async (req: Request, res: Response) => {
    return giftRoute(req, res, async () => getGiftPackCatalog());
});

router.get('/gift-packs/recipient', authMiddleware as any, async (req: Request, res: Response) => {
    return giftRoute(req, res, async () => findGiftRecipient(getStringQueryParam(req.query.login)));
});

router.get('/gift-packs/recipients', authMiddleware as any, async (req: Request, res: Response) => {
    return giftRoute(req, res, async user => searchGiftRecipients(getStringQueryParam(req.query.query), user));
});

router.post('/gift-packs/checkout', authMiddleware as any, async (req: Request, res: Response) => {
    return giftRoute(req, res, async user => {
        const body = req.body as Record<string, unknown>;
        for (const field of ['productId', 'recipientId', 'requestId']) {
            if (typeof body?.[field] !== 'string') throw new CreditGiftRequestError(`${field} is required`);
        }
        for (const field of ['successUrl', 'returnUrl']) {
            if (body[field] !== undefined && (typeof body[field] !== 'string' || (body[field] as string).length > 2_048)) {
                throw new CreditGiftRequestError(`Invalid ${field}`);
            }
        }
        return createCreditGiftCheckout({
            user, productId: body.productId as string, recipientId: body.recipientId as string, requestId: body.requestId as string,
            acknowledgeNoRefunds: body.acknowledgeNoRefunds === true, successUrl: body.successUrl as string | undefined, returnUrl: body.returnUrl as string | undefined,
        });
    }, 201);
});

router.get('/gift-packs/:giftId', authMiddleware as any, async (req: Request, res: Response) => {
    return giftRoute(req, res, async user => getCreditGift(String(req.params.giftId), user));
});

router.get('/credit-packs', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const user = await getAuthenticatedUser(req);
        if (!user) {
            return res.status(404).json({ error: true, message: 'User not found', status: 404 });
        }

        const catalog = await getCreditPackCatalog(user);
        return res.status(200).json({
            error: false,
            message: 'Credit pack catalog fetched successfully',
            status: 200,
            data: catalog
        });
    } catch (error) {
        console.error('Error in GET /billing/credit-packs:', {
            error: error instanceof Error ? error.message : String(error),
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });
        return res.status(502).json({
            error: true,
            message: 'Credit packs are temporarily unavailable',
            status: 502
        });
    }
});

router.post('/credit-packs/checkout', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const user = await getAuthenticatedUser(req);
        if (!user) {
            return res.status(404).json({ error: true, message: 'User not found', status: 404 });
        }

        const { productId, successUrl, returnUrl } = req.body as {
            productId?: string;
            successUrl?: string;
            returnUrl?: string;
        };
        if (!productId || typeof productId !== 'string') {
            return res.status(400).json({
                error: true,
                message: 'productId is required',
                status: 400
            });
        }

        const checkout = await createCreditPackCheckout({
            user,
            productId,
            successUrl,
            returnUrl
        });
        return res.status(201).json({
            error: false,
            message: 'Credit pack checkout created successfully',
            status: 201,
            data: checkout
        });
    } catch (error) {
        if (error instanceof CreditPackRequestError) {
            return res.status(error.statusCode).json({
                error: true,
                message: error.message,
                status: error.statusCode
            });
        }

        console.error('Error in POST /billing/credit-packs/checkout:', {
            error: error instanceof Error ? error.message : String(error),
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });
        return res.status(502).json({
            error: true,
            message: 'Unable to start credit pack checkout',
            status: 502
        });
    }
});

router.post('/checkout', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const user = await getAuthenticatedUser(req);

        if (!user) {
            return res.status(404).json({
                error: true,
                message: 'User not found',
                status: 404
            });
        }

        const { targetPlan, action, promoCode, successUrl, returnUrl, referralCode } = req.body as {
            targetPlan?: TargetPlan;
            action?: BillingAction;
            promoCode?: string;
            successUrl?: string;
            returnUrl?: string;
            referralCode?: string;
        };

        if (!targetPlan || !['premium', 'pro'].includes(targetPlan)) {
            return res.status(400).json({
                error: true,
                message: 'targetPlan is required and must be premium or pro',
                status: 400
            });
        }

        if (action && !['auto', 'new', 'upgrade', 'change', 'reactivate'].includes(action)) {
            return res.status(400).json({
                error: true,
                message: 'Invalid action. Use auto, new, upgrade, change, or reactivate.',
                status: 400
            });
        }

        const checkout = await createBillingCheckout({
            user,
            targetPlan,
            action: action || 'auto',
            promoCode,
            successUrl,
            returnUrl,
            referralCode
        });

        return res.status(201).json({
            error: false,
            message: checkout.flow === 'customer_portal'
                ? 'Subscription management session created successfully'
                : 'Checkout created successfully',
            status: 201,
            data: {
                flow: checkout.flow,
                checkoutUrl: checkout.checkoutUrl,
                checkoutId: checkout.checkoutId,
                portalSessionId: checkout.portalSessionId,
                scenario: checkout.scenario,
                appliedDiscount: {
                    id: checkout.selectedDiscountId,
                    code: checkout.selectedDiscountCode,
                    reason: checkout.selectedDiscountReason
                },
                allowDiscountCodes: checkout.allowDiscountCodes
            }
        });
    } catch (error) {
        const errorMessage = error instanceof Error ? error.message : String(error);
        const status = /invalid|required|already subscribed/i.test(errorMessage) ? 400 : 500;

        console.error('Error in POST /billing/checkout:', {
            body: req.body,
            error: errorMessage,
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });

        return res.status(status).json({
            error: true,
            message: status === 400 ? errorMessage : 'Internal server error',
            status
        });
    }
});

router.post('/portal', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const user = await getAuthenticatedUser(req);

        if (!user) {
            return res.status(404).json({
                error: true,
                message: 'User not found',
                status: 404
            });
        }

        const { returnUrl } = req.body as { returnUrl?: string };

        const session = await createCustomerPortalSession({
            user,
            returnUrl
        });

        return res.status(201).json({
            error: false,
            message: 'Customer portal session created successfully',
            status: 201,
            data: {
                sessionId: session.sessionId,
                url: session.url,
                expiresAt: session.expiresAt
            }
        });
    } catch (error) {
        console.error('Error in POST /billing/portal:', {
            body: req.body,
            error: error instanceof Error ? error.message : String(error),
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

/** When the signed-in streamer gets the renewal reminder email. Always their own account, never a channel they help on. */
async function emailPreferences(req: Request, res: Response) {
    try {
        const user = await getAuthenticatedUser(req);
        if (!user) {
            return res.status(404).json({ error: true, message: 'User not found', status: 404 });
        }
        let days = user.billing_reminder_days ?? DEFAULT_BILLING_REMINDER_DAYS;
        if (req.method === 'PUT') {
            days = (req.body as { renewalReminderDays?: number } | undefined)?.renewalReminderDays as number;
            if (!BILLING_REMINDER_DAYS.includes(days)) {
                return res.status(400).json({ error: true, message: 'renewalReminderDays must be 1, 2 or 3', status: 400 });
            }
            await UsersSchema.updateOne({ _id: user._id }, { $set: { billing_reminder_days: days } });
        }
        return res.status(200).json({ error: false, message: 'Billing email preferences', status: 200, data: { renewalReminderDays: days } });
    } catch (error) {
        console.error('Error in /billing/email-preferences:', {
            method: req.method,
            error: error instanceof Error ? error.message : String(error),
            timestamp: new Date().toISOString()
        });
        return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
    }
}

router.get('/email-preferences', authMiddleware as any, emailPreferences);
router.put('/email-preferences', authMiddleware as any, emailPreferences);

router.get('/ai-credits', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const requester = await getAuthenticatedUser(req);

        if (!requester) {
            return res.status(404).json({
                error: true,
                message: 'User not found',
                status: 404
            });
        }

        const authReq = req as Request & { user?: { id?: string } };
        const requesterID = authReq.user?.id || '';
        const requestedChannelID = getStringQueryParam(req.query.channelID) || requesterID;

        if (!requesterID) {
            return res.status(401).json({
                error: true,
                message: 'Authentication required',
                status: 401
            });
        }

        const canViewCredits = await hasDashboardCreditAccess(requesterID, requestedChannelID);
        if (!canViewCredits) {
            return res.status(403).json({
                error: true,
                message: 'You do not have permission to view this channel credits',
                status: 403
            });
        }

        const targetUser = requesterID === requestedChannelID
            ? requester
            : await UsersSchema.findOne({
                'accounts.id': requestedChannelID,
                'accounts.type': 'twitch'
            });

        if (!targetUser) {
            return res.status(404).json({
                error: true,
                message: 'Target user not found',
                status: 404
            });
        }

        const credits = await getAiCredits(targetUser, requestedChannelID);
        const display = await getFreeAiCreditDisplay(targetUser, requestedChannelID, credits);

        return res.status(200).json({
            error: false,
            message: 'AI credits fetched successfully',
            status: 200,
            data: { ...credits, display }
        });
    } catch (error) {
        console.error('Error in GET /billing/ai-credits:', {
            error: error instanceof Error ? error.message : String(error),
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.get('/ai-usage/summary', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const target = await getUsageTarget(req, res);
        if (!target) return;

        const planTier = target.user.plan_tier || 'free';
        const credits = await getAiCredits(target.user, target.channelID);
        const capabilities = usageCapabilities(planTier);

        const period = await resolveAiUsagePeriod({
            customerId: planTier === 'free' ? undefined : target.user.polar_sh_customer_id || undefined,
            freePeriodAnchor: planTier === 'free' ? target.user.created_at : undefined,
            from: getStringQueryParam(req.query.from) || undefined,
            to: getStringQueryParam(req.query.to) || undefined,
            timeZone: getStringQueryParam(req.query.timezone) || 'UTC',
            maxDays: getAiUsageRetentionDays(planTier)
        });
        if (
            target.user.polar_sh_customer_id
            && (planTier === 'premium' || planTier === 'pro')
            && period.billingPeriod.source === 'subscription'
        ) {
            await cacheCreditPackBillingContext({
                customerId: target.user.polar_sh_customer_id,
                planTier,
                expiresAt: period.billingPeriod.endsAt
            });
        }
        const readInput = {
            channelID: target.channelID, customerId: target.user.polar_sh_customer_id,
            planTier, accountCreatedAt: target.user.created_at, window: period.window
        };
        const ledger = readInput.customerId ? await usageLedgerStatus(readInput) : null;
        const dashboard = readInput.customerId ? await getAiUsageDashboard(readInput) : null;
        const summary = dashboard?.summary || buildAiUsageSummary([], period.window);
        // A custom chart range must not replace the actual cycle used for forecasting.
        const cycle = period.billingPeriod.source === 'custom' ? await resolveAiUsagePeriod({
            customerId: planTier === 'free' ? undefined : target.user.polar_sh_customer_id || undefined,
            freePeriodAnchor: planTier === 'free' ? target.user.created_at : undefined,
            timeZone: period.window.timeZone, maxDays: getAiUsageRetentionDays(planTier)
        }) : period;
        const pacing = buildAiUsagePacing({
            credits, billingPeriod: cycle.billingPeriod, history: dashboard?.history,
            historyComplete: ledger?.status !== 'pending'
        });
        const creditDisplay = await getFreeAiCreditDisplay(target.user, target.channelID, credits,
            period.billingPeriod.source === 'free_monthly'
                ? { billingPeriod: cycle.billingPeriod, summary, history: dashboard?.history, ledger }
                : undefined);

        return res.status(200).json({
            error: false,
            message: 'AI usage summary fetched successfully',
            status: 200,
            data: {
                planTier,
                capabilities,
                credits,
                creditDisplay,
                billingPeriod: period.billingPeriod,
                ledger,
                // Every plan sees what the logo banner discount saved in the window (the plan's own detail aside).
                savedCredits: typeof summary.savedCredits === 'number' ? summary.savedCredits : 0,
                summaryUpdatedAt: dashboard?.refreshedAt || null,
                pacingPeriod: cycle.billingPeriod,
                pacing,
                analytics: capabilities.dailySpend ? {
                    ...summary,
                    billingPeriod: period.billingPeriod,
                    pacing
                } : null
            }
        });
    } catch (caught) {
        return usageRouteError(res, 'GET /billing/ai-usage/summary', caught);
    }
});

router.get('/ai-usage/transactions', authMiddleware as any, async (req: Request, res: Response) => {
    try {
        const target = await getUsageTarget(req, res);
        if (!target) return;

        const planTier = target.user.plan_tier || 'free';
        if (planTier !== 'pro') {
            return res.status(403).json({
                error: true,
                message: 'Itemized AI usage requires the Pro plan',
                status: 403,
                type: 'plan_required',
                data: { requiredPlan: 'pro' }
            });
        }

        const period = await resolveAiUsagePeriod({
            customerId: target.user.polar_sh_customer_id || undefined,
            from: getStringQueryParam(req.query.from) || undefined,
            to: getStringQueryParam(req.query.to) || undefined,
            timeZone: getStringQueryParam(req.query.timezone) || 'UTC',
            maxDays: getAiUsageRetentionDays(planTier)
        });
        const readInput = { channelID: target.channelID, customerId: target.user.polar_sh_customer_id,
            window: period.window, planTier };
        const ledger = readInput.customerId ? await usageLedgerStatus(readInput) : null;
        const limitRaw = getStringQueryParam(req.query.limit);
        const page = await queryAiUsageTransactions({
            ...readInput,
            category: getStringQueryParam(req.query.category) || undefined,
            source: getStringQueryParam(req.query.source) || undefined,
            resourceId: getStringQueryParam(req.query.resourceId) || undefined,
            requestId: getStringQueryParam(req.query.requestId) || undefined,
            entryKind: getStringQueryParam(req.query.entryKind) || undefined,
            adjustmentType: getStringQueryParam(req.query.adjustmentType) || undefined,
            cursor: getStringQueryParam(req.query.cursor) || undefined,
            limit: limitRaw ? Number(limitRaw) : 25
        });

        return res.status(200).json({
            error: false,
            message: 'Itemized AI usage fetched successfully',
            status: 200,
            data: {
                planTier,
                capabilities: usageCapabilities(planTier),
                period: {
                    from: period.window.from,
                    to: period.window.to,
                    timeZone: period.window.timeZone,
                    dayCount: period.window.days.length
                },
                billingPeriod: period.billingPeriod,
                ledger,
                category: getStringQueryParam(req.query.category) || null,
                items: await withDimafxCoverage(target.channelID, page.items),
                nextCursor: page.nextCursor
            }
        });
    } catch (caught) {
        return usageRouteError(res, 'GET /billing/ai-usage/transactions', caught);
    }
});

export const billingRoute = router;
