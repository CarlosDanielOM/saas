import { recordActivity } from './activity_log.js';

/**
 * Account rows for the owner's activity feed (kind `account`): who signed up, signed in, approved the
 * bot on Twitch (first time, back after turning it off, new permissions, reconnect), and turned the bot or
 * its chat presence on or off. Before these rows the owner saw the active count go up without knowing who.
 *
 * Names (see ADMIN_CONSOLE.md → Activity log):
 * - `signup`: a new account. Blocked `email_denied` when Twitch shared no email, failed `billing_error`.
 * - `signin`: an existing account signed in on the site.
 * - `access`: the streamer approved the bot on Twitch. `data.change` reads the account's flags before the
 *   approval is stored, so it says what was on file, not the full history: `first` (bot off, no approval on
 *   file: new, or cleared by a permission reset; `accountDays` tells them apart), `returned` (bot off, an
 *   approval on file), `repaired` (bot on, but its Twitch approval had stopped working), `updated` (bot on,
 *   newer permission list approved), `renewed` (bot on, approved again). Failures, only once Twitch has said
 *   who it is: `no_account`, `mod_failed`, `error`. A cancel or a bad code is not written: the only name there
 *   is the OAuth `state`, which anyone can make up.
 * - `bot`: the bot turned on or off from the dashboard (`data.on`).
 * - `chat`: the bot joined or left chat (`data.on`); `chat_permission_missing` / `chat_join_failed` when Twitch said no.
 *
 * Never put an email or a token here. Rows are a debugging aid (30 days), never the record of truth, and
 * `recordAccountActivity` never throws into the sign-in path.
 */
export type AccountActivityName = 'signup' | 'signin' | 'access' | 'bot' | 'chat';
export type AccessChange = 'first' | 'returned' | 'repaired' | 'updated' | 'renewed';

export interface AccountActivityInput {
    name: AccountActivityName;
    /** The streamer's Twitch channel id; '' when no account was found. */
    channelID?: string | null;
    outcome?: 'ok' | 'skipped' | 'blocked' | 'failed';
    reason?: string | null;
    /** Who did it: the streamer, or an owner/admin acting for the channel. */
    actor?: { id?: string | null; login?: string | null; name?: string | null } | null;
    data?: Record<string, unknown> | null;
    /** Same key, one row. */
    dedupeKey?: string | null;
}

const DAY_MS = 86_400_000;

/** `signedUp` (YYYY-MM-DD) and whole days since, from the account's `created_at` (or its ObjectId time). */
export function accountAge(createdAt: unknown, objectId?: { getTimestamp?: () => Date } | null, now = Date.now()): { signedUp: string | null; accountDays: number | null } {
    let at = createdAt instanceof Date ? createdAt.getTime() : typeof createdAt === 'string' ? Date.parse(createdAt) : NaN;
    if (!Number.isFinite(at)) {
        try { at = objectId?.getTimestamp?.().getTime() ?? NaN; } catch { at = NaN; }
    }
    if (!Number.isFinite(at) || at > now + 60_000) return { signedUp: null, accountDays: null };
    return { signedUp: new Date(at).toISOString().slice(0, 10), accountDays: Math.max(0, Math.floor((now - at) / DAY_MS)) };
}

/** What a Twitch approval meant, from the account's flags before it was stored. */
export function accessChange(before: { actived?: boolean | null; has_permissions?: boolean | null; up_to_date_permissions?: boolean | null }): AccessChange {
    if (before.actived) {
        // A lost token clears has_permissions (utils/tokens.ts) while the bot stays on.
        if (before.has_permissions === false) return 'repaired';
        return before.up_to_date_permissions === false ? 'updated' : 'renewed';
    }
    return before.has_permissions ? 'returned' : 'first';
}

export function recordAccountActivity(input: AccountActivityInput): void {
    try {
        recordActivity({
            kind: 'account',
            name: input.name,
            channelID: input.channelID || '',
            outcome: input.outcome ?? 'ok',
            reason: input.reason ?? null,
            actor: input.actor ?? null,
            data: input.data ?? null,
            dedupeKey: input.dedupeKey ?? null
        });
    } catch {
        // A debug row must never break signing in.
    }
}
