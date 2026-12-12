import type { PostHog, PostHogConfig } from 'posthog-js';

import type { environment } from '../../environments/environment';
import type { StoredSession } from './session-auth.service';

export type AnalyticsPrimitive = string | number | boolean | null | undefined;
export type AnalyticsProperties = Record<string, AnalyticsPrimitive>;

export function isDevelopmentHost(): boolean {
  return ['localhost', '127.0.0.1', 'dima.local'].includes(window.location.hostname);
}

function privateSourcePath(path: string): boolean {
  try { path = decodeURIComponent(path.split(/[?#]/)[0]); } catch { /* Match a malformed path conservatively below. */ }
  // `;` too: Angular routes `/overlays;key=value/…` (matrix parameters) to the same pages.
  return /^\/(?:pet|overlays)(?:[\/;]|$)/.test(path);
}
/** Pages that send no analytics at all: private browser sources, and the demo-video player the recorder drives. */
export function untrackedPath(path: string): boolean {
  if (privateSourcePath(path)) return true;
  try { path = decodeURIComponent(path.split(/[?#]/)[0]); } catch { /* Match the raw path below. */ }
  return /^\/mocks\/dev\/demo(?:[\/;]|$)/.test(path);
}

const privateSourceUrl = /(^|[\s"'(<=>\[])(?:https?:\/\/[^\s/"'<>]+)?\/(?:pet|overlays)(?=[\/;?#]|$)[^\s"'<>]*/g;
const secretParameter = /([?&#](?:code|state|(?:(?:access|refresh|id|auth)_?)?token|code_verifier|(?:client_)?secret|password|api_key|email)=)[^&#\s"'<>]*/gi;

function scrubUrl(value: string): string {
  return value.replace(privateSourceUrl, '$1/private-source').replace(secretParameter, '$1[redacted]');
}

// The SDK adds previous-page/referrer/session-entry URLs to both properties and
// the top-level $set_once. Scrub the entire event, including encoded URLs.
function redactAnalyticsUrls(value: unknown, depth = 0): unknown {
  if (typeof value === 'string') {
    const redacted = scrubUrl(value);
    if (!redacted.includes('%')) return redacted;
    try {
      const decoded = decodeURIComponent(redacted), safe = scrubUrl(decoded);
      return safe !== decoded ? safe : redacted;
    } catch { return redacted; }
  }
  if (depth > 16) return null;
  if (Array.isArray(value)) return value.map(item => redactAnalyticsUrls(item, depth + 1));
  if (value && typeof value === 'object' && (Object.getPrototypeOf(value) === Object.prototype || Object.getPrototypeOf(value) === null)) {
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, redactAnalyticsUrls(item, depth + 1)]));
  }
  return value;
}

export function analyticsOptions(config: typeof environment, shouldDrop: () => boolean): Partial<PostHogConfig> {
  return {
    api_host: config.POSTHOG_HOST,
    defaults: config.POSTHOG_DEFAULTS,
    capture_pageview: false,
    capture_pageleave: true,
    // Source capabilities must never enter analytics, including pageleave and
    // SDK-generated previous/referrer properties on a later public route.
    autocapture: { url_ignorelist: [/\/(?:pet|overlays)(?:[\/;]|$)/, /\/mocks\/dev\/demo(?:[\/;]|$)/] },
    before_send: event => !event || shouldDrop() ? null :
      redactAnalyticsUrls(event) as typeof event,
  };
}

export function buildIdentifyProperties(session: StoredSession): AnalyticsProperties {
  return {
    email: session.twitchUser.email || session.appUser.email,
    name: session.twitchUser.display_name || session.appUser.name || session.twitchUser.login,
    username: session.twitchUser.login,
    display_name: session.twitchUser.display_name,
    twitch_user_id: session.appUser.twitch_user_id || session.twitchUser.id,
    plan_tier: session.appUser.plan_tier,
    actived: session.appUser.actived,
    chat_enabled: session.appUser.chat_enabled,
    has_permissions: session.appUser.has_permissions,
    up_to_date_permissions: session.appUser.up_to_date_permissions,
    administrating_count: session.appUser.administrating?.length ?? 0,
    preferred_language: session.appUser.language ?? undefined,
  };
}

export function sessionProperties(session: StoredSession | null): AnalyticsProperties {
  return {
    authenticated: Boolean(session),
    plan_tier: session?.appUser.plan_tier ?? 'anonymous',
    viewer_channel_id: session?.appUser.twitch_user_id ?? session?.twitchUser.id ?? undefined,
  };
}

/**
 * Replayed events keep the time they happened and go out at once with sendBeacon
 * (they may be followed by a redirect). Live events use PostHog's normal batching:
 * passing any capture options would bypass it.
 */
export function sendAnalytics(posthog: PostHog, queued: boolean, eventName: string, payload: AnalyticsProperties, timestamp: Date): void {
  if (queued) {
    posthog.capture(eventName, payload, { timestamp, transport: 'sendBeacon' });
  } else {
    posthog.capture(eventName, payload);
  }
}
