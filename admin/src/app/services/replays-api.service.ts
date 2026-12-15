import { HttpClient } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import { LinksService } from './links.service';
import { Envelope, httpParams } from './api-util';

/**
 * Session replays: masked, first-party recordings of how a creator used their own dashboard. A creator turns
 * them on in their Profile (off by default, needs product analytics on too); turning either setting off deletes
 * them, and every recording is deleted after 7 days. A recording is a list of frames, each a schematic of the
 * safe controls on screen (role + position, never text, URLs, field values, media or chat) plus the pointer.
 * The API names the creator from the signed-in account at upload time; the browser never sends who it is.
 *
 * Backend: `GET /admin-site/replays` and `GET /admin-site/replays/:id` (owner only; mirror of these types).
 */

/** Dashboard pages a recording can come from. */
export const REPLAY_PAGES = [
  'dashboard', 'commands', 'modules', 'widgets', 'chat-sound', 'roulette', 'clips', 'chat-events', 'triggers', 'dimafx',
  'pet', 'analytics', 'timeline', 'follows', 'referrals', 'redemptions', 'tts', 'follow-defense', 'moderation', 'library',
] as const;
export type ReplayPage = (typeof REPLAY_PAGES)[number];

/**
 * - open: a page or view opened (first frame, navigation, a transition).
 * - click: the pointer pressed (mouse click or tap).
 * - move: the pointer moved.
 * - scroll: the page scrolled; `scroll` is the new position.
 * - change: a control's value changed (the value itself is never recorded).
 * - submit: a form was sent.
 * - invalid: the page refused an input (a validation message showed).
 * - error: the app itself showed a failure (a safe module request failed). No payload.
 */
export const REPLAY_KINDS = ['open', 'click', 'move', 'scroll', 'change', 'submit', 'invalid', 'error'] as const;
export type ReplayKind = (typeof REPLAY_KINDS)[number];

/** What a recorded box is. Only safe controls and layout are recorded, never their text. */
export const REPLAY_ROLES = [
  'nav', 'heading', 'panel', 'button', 'link', 'toggle', 'tab', 'field', 'select', 'dialog', 'save', 'add', 'edit',
  'delete', 'cancel', 'back', 'help', 'search', 'filter', 'play', 'menu', 'next',
] as const;
export type ReplayRole = (typeof REPLAY_ROLES)[number];

/** One box on screen. Integers 0–1000 relative to the viewport; `w` and `h` positive; clipped to the viewport. */
export interface ReplayBox {
  role: ReplayRole;
  x: number;
  y: number;
  w: number;
  h: number;
}

/** One moment of a session: everything visible at that time, and what happened. */
export interface ReplayFrame {
  /** 0–599, in recording order. */
  seq: number;
  /** Milliseconds since the session started, never decreasing (0–1,800,000). */
  ms: number;
  page: ReplayPage;
  kind: ReplayKind;
  /** Viewport in CSS pixels. */
  width: number;
  height: number;
  /** Pointer position, 0–1000 relative to the viewport; both 0 when there is none. */
  x: number;
  y: number;
  /** Page scroll position, 0–100 %. */
  scroll: number;
  /** The full visible schematic, at most 32 boxes. */
  boxes: ReplayBox[];
}

export type ReplayPlatform = 'twitch' | 'kick';

/** One account linked to the creator. */
export interface ReplayAccount {
  name: string;
  platform: ReplayPlatform;
  channelID: string;
}

export interface ReplaySession {
  /** UUID. */
  id: string;
  /** The creator's primary account, resolved by the API (the same one in the list and the detail). */
  name: string;
  platform: ReplayPlatform;
  channelID: string;
  /** Every account linked to the creator, the primary one included. Older API builds leave it out. */
  accounts?: ReplayAccount[];
  /** ISO time. */
  started_at: string;
  duration_ms: number;
  frame_count: number;
  clicks: number;
  /** Error and invalid frames together. */
  errors: number;
  /** Clusters of 3 or more presses within 2 s, close together, on the same page. */
  repeats: number;
  /** Pages visited, in order of first visit. */
  pages: ReplayPage[];
}

export interface ReplayList {
  /** Newest first, at most 100. */
  sessions: ReplaySession[];
  /** More sessions exist than were returned. */
  truncated: boolean;
}

export interface ReplayDetail extends ReplaySession {
  frames: ReplayFrame[];
}

/** One creator account: both are needed together. */
export interface ReplayCreatorFilter {
  platform: ReplayPlatform;
  channelID: string;
}

/** The session belongs to this account: its primary account or any linked one. */
export function sessionHasAccount(session: Pick<ReplaySession, 'platform' | 'channelID' | 'accounts'>, account: ReplayCreatorFilter): boolean {
  if (session.platform === account.platform && session.channelID === account.channelID) return true;
  return (session.accounts ?? []).some((linked) => linked.platform === account.platform && linked.channelID === account.channelID);
}

/**
 * Repeated presses, the same rule the API counts `repeats` with: at least REPEAT_MIN presses on the same page,
 * all within REPEAT_WINDOW_MS of the first one and within REPEAT_RADIUS (0–1000 units) of it.
 */
export const REPEAT_MIN = 3;
export const REPEAT_WINDOW_MS = 2000;
export const REPEAT_RADIUS = 60;
/** Recordings are deleted after this many days. */
export const REPLAY_RETENTION_DAYS = 7;

@Injectable({ providedIn: 'root' })
export class ReplaysApiService {
  private readonly http = inject(HttpClient);
  private readonly links = inject(LinksService);
  private readonly base = () => `${this.links.getApiUrl()}/admin-site/replays`;

  /** The latest 100 sessions, or one creator's. */
  list(creator: ReplayCreatorFilter | null = null): Observable<Envelope<ReplayList>> {
    return this.http.get<Envelope<ReplayList>>(this.base(), {
      params: httpParams(creator ? { platform: creator.platform, channelID: creator.channelID } : {}),
    });
  }

  /** One session with its frames. */
  get(id: string): Observable<Envelope<ReplayDetail>> {
    return this.http.get<Envelope<ReplayDetail>>(`${this.base()}/${encodeURIComponent(id)}`);
  }
}
