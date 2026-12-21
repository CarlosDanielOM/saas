/**
 * Overlay Studio live delivery (OBS sources). Public entry point; each file owns one job:
 * - connections.live.ts   OBS source sockets, reconnect leases, published overlay reloads, the 1 s loop, producer bridge
 * - delivery.live.ts      the pending event queue, durable copies, media files, event details, queue controls
 * - alerts.live.ts        Twitch alerts from the domain event log, Bits rules
 * - tts.live.ts           TTS speech ownership, playback reports, skip/clear/refresh, status
 * - widget_feeds.live.ts  state widgets (polls, predictions) and custom widget feeds
 * - brand_banner.live.ts  the logo banner check (Valkey discount key, sessions, Studio status)
 */
import type { OverlayScene } from '../model.js';
import { bannerPeers } from './connections.live.js';
import { brandBanners } from './brand_banner.live.js';
export { registerStudio, studioHasSource, studioConnections, connectedClientVersions } from './connections.live.js';
export { publishStudioMedia, publishStudioTrigger, publishTest, eventFor, fileFor, queueStatus, controlStudio, outdatedFor, OUTDATED_SOURCE } from './delivery.live.js';
export type { ClipMetadata, LiveMedia, LiveEvent } from './delivery.live.js';
export { bitsRuleFor, publishStudioAlert } from './alerts.live.js';
export { publishStudioReadTts, endStudioReadTts, studioTtsStatus, controlStudioTts } from './tts.live.js';
export { ensureWidgetModeration, feedSignal, feedTestAlert, feedTestEvent, interactionKinds, publicWidgetStateFor, interactionsFor, onWidgetChat, subscribeChatFeed } from './widget_feeds.live.js';
export { alertSetup } from './growth.live.js';
export { BANNER_REASONS, bannerKey, BrandBannerSessions, type BannerReason, type StudioBannerStatus } from './brand_banner.live.js';
/** The Studio's logo banner card: this channel's status now and the first thing to fix for overlay `sceneId`. */
export const brandBannerStatus = (channel: string, scenes: readonly OverlayScene[], sceneId?: string) =>
  brandBanners.status(channel, scenes, bannerPeers(channel).get(channel) ?? [], sceneId);
/** Every channel whose logo banner earns the discount now, for the owner's admin list. */
export const brandBannersNow = () => brandBanners.showing();
