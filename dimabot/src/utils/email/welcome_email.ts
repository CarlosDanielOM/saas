/**
 * Hands the welcome email to the Go cron worker `billing-emails`, which renders and sends it within a minute
 * (`cron-go-trio/internal/email/welcome_template.go`). The row's unique key makes sure each account gets it once.
 */

import { randomUUID } from 'node:crypto';
import UsersSchema from '../../schemas/users.schema.js';

const DAY_MS = 86_400_000;

async function addRow(key: string, days: number, extra: Record<string, unknown>): Promise<void> {
    const now = new Date();
    await UsersSchema.db.collection('billing_emails').updateOne({ key }, {
        $setOnInsert: {
            kind: 'welcome', status: 'pending', attempts: 0, occurredAt: now, nextAttemptAt: now, createdAt: now,
            expiresAt: new Date(now.getTime() + days * DAY_MS), ...extra
        }
    }, { upsert: true });
}

/** Never throws: a missing welcome must not break the activation. */
export async function queueWelcomeEmail(userId: string): Promise<void> {
    try {
        await addRow(`welcome:${userId}`, 400, { userId });
    } catch (error) {
        console.error('[EMAIL] Failed to queue the welcome email', {
            error: error instanceof Error ? error.message : String(error),
            userId,
            timestamp: new Date().toISOString()
        });
    }
}

/** The owner's test copy from the admin site. The worker removes the address once it is sent. */
export async function queueTestWelcomeEmail(test: { to: string; language: 'en' | 'es'; theme: string }): Promise<void> {
    await addRow(`welcome-test:${randomUUID()}`, 1, { test });
}
