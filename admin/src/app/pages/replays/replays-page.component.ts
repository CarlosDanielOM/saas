import { HttpErrorResponse } from '@angular/common/http';
import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  ElementRef,
  Injector,
  afterNextRender,
  computed,
  inject,
  signal,
  viewChild,
} from '@angular/core';
import { ActivatedRoute, ParamMap, Router, RouterLink } from '@angular/router';
import { Subscription } from 'rxjs';

import { AdminApiService } from '../../services/admin-api.service';
import { apiErrorMessage } from '../../services/api-util';
import {
  REPLAY_PAGES,
  REPLAY_RETENTION_DAYS,
  ReplayAccount,
  ReplayCreatorFilter,
  ReplayDetail,
  ReplayPage,
  ReplaySession,
  ReplaysApiService,
  sessionHasAccount,
} from '../../services/replays-api.service';
import { AvatarComponent } from '../../shared/avatar/avatar.component';
import { ChannelPickerComponent, PickedChannel } from '../../shared/channel-picker/channel-picker.component';
import { clockTime, dateTime, dayLabel, formatDuration, localDayKey, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { ReplayLegendComponent } from './replay-legend.component';
import { ReplayPlayerComponent } from './replay-player.component';
import { cleanFrames, cleanSession, pageLabel } from './replay-model';

type Show = 'all' | 'friction' | 'errors' | 'repeats';
interface Filters {
  creator: ReplayCreatorFilter | null;
  session: string | null;
  show: Show;
  page: ReplayPage | null;
  q: string;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
/** The API's rule for a channel ID (`accountKey` in creator_directory.ts). */
const CHANNEL_ID = /^[1-9]\d{0,19}$/;
const SHOWS: Show[] = ['all', 'friction', 'errors', 'repeats'];
/** Name search appears once the list has more creators than this. */
const SEARCH_FROM = 6;
const PLATFORM_LABEL = { twitch: 'Twitch', kick: 'Kick' } as const;

const hasFriction = (session: ReplaySession): boolean => session.repeats > 0 || session.errors > 0;
const creatorKey = (account: ReplayCreatorFilter): string => `${account.platform}:${account.channelID}`;
/** The primary account first, then the linked ones. */
const accountsOf = (session: ReplaySession): ReplayAccount[] => [{ name: session.name, platform: session.platform, channelID: session.channelID }, ...(session.accounts ?? [])];
/** Every name a session answers to in the search: the primary account's and each linked account's. */
const namesOf = (session: ReplaySession): string[] => accountsOf(session).map((account) => account.name.toLowerCase());
/** The creator's Twitch channel (the console's channel pages are Twitch only), primary or linked. */
const twitchOf = (session: ReplaySession): string | null => accountsOf(session).find((account) => account.platform === 'twitch' && account.channelID)?.channelID ?? null;

/** Why the list isn't shown: `retry` when trying again can help, `all` when dropping the creator filter can. */
interface ListProblem {
  reason: 'invalid' | 'forbidden' | 'unknown' | 'failed';
  title: string;
  message: string;
  retry: boolean;
  all: boolean;
}
const INVALID_LINK: ListProblem = {
  reason: 'invalid',
  title: "This creator link isn't valid.",
  message: 'A creator filter needs both a platform (Twitch or Kick) and a numeric channel ID.',
  retry: false,
  all: true,
};
/** The URL named a creator, but not one the API can accept: not a list of everyone instead. */
const INVALID_KEY = '!invalid';

/**
 * "Where might a creator be getting stuck?": masked recordings of creators who opted in to session replay, newest
 * first, with the sessions that show possible friction one tap away, and a player for one session. Every filter and
 * the open session live in the URL (`platform` + `channelID`, `session`, `show`, `page`, `q`). One creator's view
 * never shows another creator's session: rows and the open recording are checked against the filter.
 */
@Component({
  selector: 'app-replays-page',
  templateUrl: './replays-page.component.html',
  styleUrl: './replays-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [AvatarComponent, ChannelPickerComponent, IconComponent, ReplayLegendComponent, ReplayPlayerComponent, RouterLink, SkeletonComponent],
})
export class ReplaysPageComponent {
  private readonly api = inject(ReplaysApiService);
  private readonly users = inject(AdminApiService);
  private readonly router = inject(Router);
  private readonly route = inject(ActivatedRoute);
  private readonly injector = inject(Injector);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef);
  private readonly playerHeading = viewChild<ElementRef<HTMLElement>>('playerHeading');
  private readonly playerHead = viewChild<ElementRef<HTMLElement>>('playerHead');

  readonly retentionDays = REPLAY_RETENTION_DAYS;
  readonly platformLabel = PLATFORM_LABEL;
  readonly filters = signal<Filters>({ creator: null, session: null, show: 'all', page: null, q: '' });
  /** The name search as typed (the URL follows it; never overwritten while the box has focus). */
  readonly search = signal('');

  readonly sessions = signal<ReplaySession[]>([]);
  readonly truncated = signal(false);
  readonly loading = signal(true);
  readonly error = signal<ListProblem | null>(null);

  readonly detail = signal<ReplayDetail | null>(null);
  readonly detailLoading = signal(false);
  /** 'gone' = no such recording (deleted after 7 days or when the creator switched replays off). */
  readonly detailError = signal<'gone' | 'failed' | null>(null);
  readonly detailMessage = signal('');

  /** Names for creator filters with no rows to name them (picked, or looked up once). */
  private readonly knownNames = signal<Record<string, string>>({});
  private readonly lookedUp = new Set<string>();
  /** A name search that came with the list (a link, or typed) keeps its box, however few creators there are. */
  private readonly searchKept = signal(false);

  private listKey: string | null = null;
  private detailKey: string | null = null;
  private listRequest?: Subscription;
  private detailRequest?: Subscription;
  private readonly subscriptions = new Subscription();
  private firstUrl = true;

  readonly creator = computed(() => this.filters().creator);

  /** The rows this view may show: with a creator filter, only that creator's (any linked account). */
  readonly mine = computed(() => {
    const creator = this.creator();
    const sessions = this.sessions();
    return creator ? sessions.filter((session) => sessionHasAccount(session, creator)) : sessions;
  });

  /**
   * The filtered creator as their rows name them: the account the filter names (a linked one included, with its own
   * platform), else the primary one; and their Twitch channel for the channel link, whichever account the filter names.
   */
  readonly creatorInfo = computed(() => {
    const creator = this.creator();
    if (!creator) return null;
    const row = this.mine()[0];
    const accounts = row ? accountsOf(row) : [];
    const named = accounts.find((account) => account.platform === creator.platform && account.channelID === creator.channelID && account.name.trim()) ?? accounts[0];
    return {
      name: named?.name ?? this.knownNames()[creatorKey(creator)] ?? null,
      platform: named?.platform ?? creator.platform,
      twitch: row ? twitchOf(row) : creator.platform === 'twitch' ? creator.channelID : null,
    };
  });
  readonly creatorName = computed(() => this.creatorInfo()?.name ?? null);

  readonly heading = computed(() => {
    const creator = this.creator();
    if (!creator) {
      return { title: 'Session replays', sub: 'Masked recordings of how opted-in creators used their dashboard.' };
    }
    const name = this.creatorName();
    return {
      title: name ? `${name}'s sessions` : "One creator's sessions",
      sub: 'Recordings from all their linked accounts, newest first.',
    };
  });

  /** Creators in the loaded rows, most recent first, for the name chips. */
  readonly creators = computed(() => {
    const byKey = new Map<string, { key: string; name: string; names: string[]; platform: ReplaySession['platform']; channelID: string; count: number; friction: number }>();
    for (const session of this.mine()) {
      const key = creatorKey(session);
      const entry = byKey.get(key) ?? { key, name: session.name, names: namesOf(session), platform: session.platform, channelID: session.channelID, count: 0, friction: 0 };
      entry.count++;
      if (hasFriction(session)) entry.friction++;
      byKey.set(key, entry);
    }
    return [...byKey.values()];
  });
  /** The name search works across creators; one creator's view has nothing to search. */
  private readonly term = computed(() => (this.creator() ? '' : this.search().trim().toLowerCase()));
  readonly showSearch = computed(() => !this.creator() && (this.creators().length > SEARCH_FROM || this.searchKept()));
  /** Chips match the same names as the rows: linked accounts too. */
  readonly creatorChips = computed(() => {
    const term = this.term();
    return term ? this.creators().filter((entry) => entry.names.some((name) => name.includes(term))) : this.creators();
  });

  readonly counts = computed(() => {
    const rows = this.mine();
    return {
      all: rows.length,
      friction: rows.filter(hasFriction).length,
      errors: rows.filter((row) => row.errors > 0).length,
      repeats: rows.filter((row) => row.repeats > 0).length,
    };
  });
  readonly showChips = computed(() => {
    const counts = this.counts();
    const show = this.filters().show;
    return [
      { key: 'all' as Show, label: 'All', count: counts.all, pressed: show === 'all' },
      { key: 'friction' as Show, label: 'Possible friction', count: counts.friction, pressed: show === 'friction' },
      { key: 'errors' as Show, label: 'Errors or refusals', count: counts.errors, pressed: show === 'errors' },
      { key: 'repeats' as Show, label: 'Repeated presses', count: counts.repeats, pressed: show === 'repeats' },
    ];
  });
  readonly pageOptions = computed(() => {
    const counts = new Map<ReplayPage, number>();
    for (const session of this.mine()) for (const page of new Set(session.pages)) counts.set(page, (counts.get(page) ?? 0) + 1);
    const picked = this.filters().page;
    if (picked && !counts.has(picked)) counts.set(picked, 0);
    return REPLAY_PAGES.filter((page) => counts.has(page)).map((page) => ({ page, label: pageLabel(page), count: counts.get(page)! }));
  });

  readonly visible = computed(() => {
    const { show, page } = this.filters();
    const term = this.term();
    return this.mine().filter((session) => {
      if (show === 'friction' && !hasFriction(session)) return false;
      if (show === 'errors' && !session.errors) return false;
      if (show === 'repeats' && !session.repeats) return false;
      if (page && !session.pages.includes(page)) return false;
      if (term && !namesOf(session).some((name) => name.includes(term))) return false;
      return true;
    });
  });

  readonly groups = computed(() => {
    const now = Date.now();
    const groups: Array<{ key: string; label: string; rows: Array<{ session: ReplaySession; time: string; meta: string; path: string; more: number; friction: boolean }> }> = [];
    for (const session of this.visible()) {
      const key = localDayKey(session.started_at);
      let group = groups[groups.length - 1];
      if (!group || group.key !== key) {
        group = { key, label: dayLabel(session.started_at, now), rows: [] };
        groups.push(group);
      }
      const pages = session.pages.map(pageLabel);
      group.rows.push({
        session,
        time: clockTime(session.started_at),
        meta: `${formatDuration(session.duration_ms)} · ${plural(session.clicks, 'press', 'presses')}`,
        path: pages.slice(0, 4).join(' → '),
        more: Math.max(0, pages.length - 4),
        friction: hasFriction(session),
      });
    }
    return groups;
  });

  readonly answer = computed(() => {
    if (this.loading() || this.error()) return null;
    const rows = this.mine();
    if (!rows.length) return null;
    const counts = this.counts();
    const who = this.creator() ? (this.creatorName() ?? 'this creator') : plural(this.creators().length, 'creator');
    const head = this.truncated()
      ? `The newest ${plural(rows.length, 'session')}, from ${who}.`
      : `${plural(rows.length, 'session')} from ${who} in the last ${REPLAY_RETENTION_DAYS} days.`;
    if (!counts.friction) return { tone: 'ok', icon: 'ok', title: `${head} None show signs of friction.`, friction: 0 };
    const of = counts.friction === rows.length ? (rows.length === 1 ? 'It shows' : 'All show') : `${counts.friction} show`;
    return { tone: 'warn', icon: 'alert', title: `${head} ${of} possible friction.`, friction: counts.friction };
  });

  readonly truncatedText = computed(() =>
    this.creator()
      ? `Only their newest ${plural(this.mine().length, 'session')} are listed. Older ones from the last ${REPLAY_RETENTION_DAYS} days aren't shown.`
      : `Only the newest ${plural(this.sessions().length, 'session')} are listed. Pick a creator to see more of theirs.`,
  );

  /** What the player header shows: the loaded recording, or its list row while it loads. Never another creator's. */
  readonly open = computed(() => {
    const id = this.filters().session;
    if (!id) return null;
    const detail = this.detail();
    const summary: ReplaySession | null = detail?.id === id ? detail : (this.sessions().find((session) => session.id === id) ?? null);
    const creator = this.creator();
    if (summary && creator && !sessionHasAccount(summary, creator)) return null;
    return summary;
  });
  /** The open recording belongs to another creator than the filter: nothing of it is drawn. */
  readonly mismatch = computed(() => {
    const detail = this.detail();
    const creator = this.creator();
    return !!(detail && creator && detail.id === this.filters().session && !sessionHasAccount(detail, creator));
  });
  readonly playable = computed(() => {
    const detail = this.detail();
    if (!detail || detail.id !== this.filters().session || this.mismatch()) return null;
    return detail;
  });
  readonly noFrames = computed(() => {
    const detail = this.playable();
    return !!detail && !cleanFrames(detail.frames).length;
  });
  readonly openMeta = computed(() => {
    const open = this.open();
    return open ? `${dateTime(open.started_at)} · ${formatDuration(open.duration_ms)}` : null;
  });
  readonly openPages = computed(() => (this.open()?.pages ?? []).map(pageLabel).join(' → ') || 'None recorded');
  readonly openFacts = computed(() => {
    const open = this.open();
    if (!open) return '';
    return [plural(open.frame_count, 'frame'), plural(open.clicks, 'press', 'presses'), plural(open.errors, 'error or refused input', 'errors or refused inputs'), plural(open.repeats, 'burst of repeated presses', 'bursts of repeated presses')].join(' · ');
  });
  readonly openTwitch = computed(() => {
    const open = this.open();
    return open ? twitchOf(open) : null;
  });
  readonly openAccounts = computed(() => {
    const accounts = this.open()?.accounts ?? [];
    return accounts.length > 1 ? accounts.map((account) => `${account.name} (${PLATFORM_LABEL[account.platform] ?? account.platform})`).join(', ') : null;
  });

  constructor() {
    const destroyRef = inject(DestroyRef);
    this.subscriptions.add(this.route.queryParamMap.subscribe((params) => this.fromUrl(params)));
    destroyRef.onDestroy(() => {
      this.subscriptions.unsubscribe();
      this.listRequest?.unsubscribe();
      this.detailRequest?.unsubscribe();
    });
  }

  // ---------- URL state ----------

  private fromUrl(params: ParamMap): void {
    const platform = params.get('platform');
    const channelID = params.get('channelID');
    const creator = (platform === 'twitch' || platform === 'kick') && channelID && CHANNEL_ID.test(channelID) ? { platform, channelID } as ReplayCreatorFilter : null;
    // Half a creator filter, or one the API would refuse, is shown as a broken link, never as everyone's list.
    const badCreator = !creator && (params.has('platform') || params.has('channelID'));
    const session = params.get('session');
    const show = params.get('show') as Show;
    const page = params.get('page') as ReplayPage;
    const previous = this.filters().session;
    this.filters.set({
      creator,
      session: session && UUID.test(session) ? session.toLowerCase() : null,
      show: SHOWS.includes(show) ? show : 'all',
      page: (REPLAY_PAGES as readonly string[]).includes(page) ? page : null,
      q: (params.get('q') ?? '').slice(0, 50),
    });

    const listKey = creator ? creatorKey(creator) : badCreator ? INVALID_KEY : '';
    if (listKey !== this.listKey) {
      // Another creator's rows must never stay on screen under this one's name.
      this.sessions.set([]);
      this.truncated.set(false);
      this.listKey = listKey;
      this.searchKept.set(!!this.filters().q.trim());
      if (badCreator) {
        this.listRequest?.unsubscribe();
        this.loading.set(false);
        this.error.set(INVALID_LINK);
      } else this.load();
    }
    const detailKey = this.filters().session;
    if (detailKey !== this.detailKey) {
      this.detailKey = detailKey;
      this.loadDetail();
      // A link straight to a recording scrolls to it too; only a tap moves focus.
      if (detailKey) this.showPlayer(!this.firstUrl);
      if (!detailKey && previous && !this.firstUrl) this.focusRow(previous);
    }
    const typing = typeof document !== 'undefined' && !!document.activeElement?.hasAttribute('data-replays-search');
    if (!typing) this.search.set(this.filters().q);
    this.firstUrl = false;
  }

  /** `replace` keeps typing out of the Back history. */
  go(change: Partial<Filters>, replace = false): void {
    const next = { ...this.filters(), ...change };
    void this.router.navigate([], {
      relativeTo: this.route,
      queryParams: {
        platform: next.creator?.platform ?? null,
        channelID: next.creator?.channelID ?? null,
        session: next.session,
        show: next.show === 'all' ? null : next.show,
        page: next.page,
        q: next.q.trim() ? next.q : null,
      },
      replaceUrl: replace,
    });
  }

  setShow(show: Show): void {
    this.go({ show });
  }
  setPage(value: string): void {
    this.go({ page: (REPLAY_PAGES as readonly string[]).includes(value) ? (value as ReplayPage) : null });
  }
  setSearch(value: string): void {
    this.search.set(value.slice(0, 50));
    this.go({ q: value.slice(0, 50) }, true);
  }
  pickCreator(account: ReplayCreatorFilter, name?: string): void {
    const creator: ReplayCreatorFilter = { platform: account.platform, channelID: account.channelID };
    if (name) this.knownNames.update((names) => ({ ...names, [creatorKey(creator)]: name }));
    this.go({ creator, session: null, q: '' });
  }
  onPicked(picked: PickedChannel): void {
    this.pickCreator({ platform: 'twitch', channelID: picked.channelID }, picked.channel);
  }
  clearCreator(): void {
    this.go({ creator: null });
  }
  /** Keep the open recording, drop the creator filter (from the mismatch notice). */
  showAmongAll(): void {
    this.go({ creator: null });
  }
  clearFilters(): void {
    this.go({ show: 'all', page: null, q: '' });
  }
  close(): void {
    this.go({ session: null });
  }
  /** Narrow the list to the open recording's creator; the recording stays open. */
  sessionsOf(session: ReplaySession): void {
    const account: ReplayCreatorFilter = { platform: session.platform, channelID: session.channelID };
    this.knownNames.update((names) => ({ ...names, [creatorKey(account)]: session.name }));
    this.go({ creator: account, q: '' });
  }

  // ---------- Loading ----------

  load(): void {
    this.listRequest?.unsubscribe();
    this.loading.set(true);
    this.error.set(null);
    const creator = this.creator();
    const key = this.listKey;
    this.listRequest = this.api.list(creator).subscribe({
      next: ({ data }) => {
        if (key !== this.listKey) return;
        const rows = Array.isArray(data?.sessions) ? data.sessions : [];
        this.sessions.set(rows.map((row) => cleanSession(row)).filter((row): row is ReplaySession => !!row));
        this.truncated.set(!!data?.truncated);
        this.loading.set(false);
        this.lookUpName();
      },
      error: (error: unknown) => {
        if (key !== this.listKey) return;
        this.loading.set(false);
        this.error.set(this.listProblem(error, creator));
      },
    });
  }

  loadDetail(): void {
    this.detailRequest?.unsubscribe();
    const id = this.filters().session;
    this.detailError.set(null);
    if (!id) {
      this.detail.set(null);
      this.detailLoading.set(false);
      return;
    }
    if (this.detail()?.id !== id) this.detail.set(null);
    this.detailLoading.set(true);
    this.detailRequest = this.api.get(id).subscribe({
      next: ({ data }) => {
        if (this.filters().session !== id) return;
        this.detailLoading.set(false);
        const detail = cleanSession(data);
        if (!detail || detail.id !== id) {
          this.detailError.set('failed');
          this.detailMessage.set("The server's answer wasn't this recording. Try again.");
          return;
        }
        this.detail.set(detail);
      },
      error: (error: unknown) => {
        if (this.filters().session !== id) return;
        this.detailLoading.set(false);
        const gone = error instanceof HttpErrorResponse && error.status === 404;
        this.detailError.set(gone ? 'gone' : 'failed');
        this.detailMessage.set(apiErrorMessage(error, 'Check your connection and try again.'));
      },
    });
  }

  retry(): void {
    this.load();
  }

  /** Only a failure that may pass offers Retry; a refusal says why instead. */
  private listProblem(error: unknown, creator: ReplayCreatorFilter | null): ListProblem {
    const status = error instanceof HttpErrorResponse ? error.status : 0;
    if (status === 403) {
      return {
        reason: 'forbidden',
        title: 'Session replays are for the owner account only.',
        message: "This account can open the console, but the server won't show it these recordings.",
        retry: false,
        all: false,
      };
    }
    if (creator && status === 400) return INVALID_LINK;
    if (creator && status === 404) {
      return {
        reason: 'unknown',
        title: "This account doesn't lead to one creator.",
        message: 'It may have been removed, or more than one user has it linked, so no recordings can be shown under it.',
        retry: false,
        all: true,
      };
    }
    return {
      reason: 'failed',
      title: "The sessions didn't load.",
      message: apiErrorMessage(error, 'Check your connection and try again. Your filters are kept.'),
      retry: true,
      all: !!creator,
    };
  }

  /** A creator filter from a link, with no rows to name it: ask the directory once (Twitch only). */
  private lookUpName(): void {
    const creator = this.creator();
    if (!creator || creator.platform !== 'twitch' || this.mine().length) return;
    const key = creatorKey(creator);
    if (this.knownNames()[key] || this.lookedUp.has(key)) return;
    this.lookedUp.add(key);
    this.subscriptions.add(
      this.users.getUsers({ search: creator.channelID, limit: 5 }).subscribe({
        next: ({ data }) => {
          const row = data.rows?.find((item) => item.channelID === creator.channelID);
          if (row) this.knownNames.update((names) => ({ ...names, [key]: row.channel }));
        },
        error: () => undefined,
      }),
    );
  }

  // ---------- Focus ----------

  /**
   * After opening a recording, its stage and controls come first: on phones and tablets the page scrolls to the player
   * (the list is hidden there), on desktop only when the player is out of view. Keyboards and screen readers land on
   * its heading.
   */
  private showPlayer(focus: boolean): void {
    afterNextRender(
      () => {
        const head = this.playerHead()?.nativeElement;
        if (head && typeof window !== 'undefined') {
          const narrow = !!window.matchMedia?.('(max-width: 1023.98px)').matches;
          const top = head.getBoundingClientRect().top;
          if (narrow || top < 0 || top > window.innerHeight * 0.6) head.scrollIntoView({ block: 'start' });
        }
        if (focus) this.playerHeading()?.nativeElement.focus({ preventScroll: true });
      },
      { injector: this.injector },
    );
  }

  /** After closing: back to the row that was open. */
  private focusRow(id: string): void {
    afterNextRender(
      () => {
        const row = this.host.nativeElement.querySelector<HTMLElement>(`[data-session="${id}"]`);
        row?.focus();
        row?.scrollIntoView({ block: 'center' });
      },
      { injector: this.injector },
    );
  }
}
