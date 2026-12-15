import {
  REPEAT_MIN,
  REPEAT_RADIUS,
  REPEAT_WINDOW_MS,
  REPLAY_KINDS,
  REPLAY_PAGES,
  REPLAY_ROLES,
  ReplayBox,
  ReplayFrame,
  ReplayKind,
  ReplayPage,
  ReplayRole,
  ReplaySession,
} from '../../services/replays-api.service';

/**
 * How a recorded session reads to the operator: page and control names, one plain sentence per event, and the
 * moments that may show friction. Everything here comes from recorded frames; nothing is guessed about screen
 * text. Friction signs are hints, never proof, and the page says so.
 */

export const PAGE_LABEL: Record<ReplayPage, string> = {
  dashboard: 'Dashboard',
  commands: 'Commands',
  modules: 'Modules',
  widgets: 'Widgets',
  'chat-sound': 'Chat sound',
  roulette: 'Roulette',
  clips: 'Clips',
  'chat-events': 'Chat events',
  triggers: 'Triggers',
  dimafx: 'DimaFX',
  pet: 'Pet',
  analytics: 'Analytics',
  timeline: 'Timeline',
  follows: 'Follows',
  referrals: 'Referrals',
  redemptions: 'Redemptions',
  tts: 'Text to speech',
  'follow-defense': 'Follow defense',
  moderation: 'Moderation',
  library: 'Library',
};

export const pageLabel = (page: string): string => PAGE_LABEL[page as ReplayPage] ?? 'Another page';

/** Short name on the wireframe, and the phrase used in sentences ("Pressed a Save button"). */
export const ROLE_LABEL: Record<ReplayRole, { short: string; phrase: string }> = {
  nav: { short: 'Navigation', phrase: 'the navigation' },
  heading: { short: 'Heading', phrase: 'a heading' },
  panel: { short: 'Panel', phrase: 'a panel' },
  button: { short: 'Button', phrase: 'a button' },
  link: { short: 'Link', phrase: 'a link' },
  toggle: { short: 'Switch', phrase: 'a switch' },
  tab: { short: 'Tab', phrase: 'a tab' },
  field: { short: 'Field', phrase: 'a text field' },
  select: { short: 'Dropdown', phrase: 'a dropdown' },
  dialog: { short: 'Dialog', phrase: 'a dialog' },
  save: { short: 'Save', phrase: 'a Save button' },
  add: { short: 'Add', phrase: 'an Add button' },
  edit: { short: 'Edit', phrase: 'an Edit button' },
  delete: { short: 'Delete', phrase: 'a Delete button' },
  cancel: { short: 'Cancel', phrase: 'a Cancel button' },
  back: { short: 'Back', phrase: 'a Back button' },
  help: { short: 'Help', phrase: 'a Help button' },
  search: { short: 'Search', phrase: 'the search box' },
  filter: { short: 'Filter', phrase: 'a filter' },
  play: { short: 'Play', phrase: 'a Play or Test button' },
  menu: { short: 'Menu', phrase: 'a menu' },
  next: { short: 'Next', phrase: 'a Next button' },
};

/** Boxes that hold other controls: a press that lands only on one of these missed every recorded control. */
const CONTAINERS: ReadonlySet<ReplayRole> = new Set<ReplayRole>(['nav', 'panel', 'dialog', 'heading']);
export const isContainer = (role: ReplayRole): boolean => CONTAINERS.has(role);

const PAGES = new Set<string>(REPLAY_PAGES);
const KINDS = new Set<string>(REPLAY_KINDS);
const ROLES = new Set<string>(REPLAY_ROLES);
const int = (value: unknown, min: number, max: number): number | null =>
  typeof value === 'number' && Number.isFinite(value) ? Math.min(max, Math.max(min, Math.round(value))) : null;

/**
 * Frames as the player can trust them: known page, kind and roles only, coordinates clamped to the viewport, in
 * recording order with time never going backwards. Anything malformed is left out rather than drawn wrong.
 */
export function cleanFrames(raw: unknown): ReplayFrame[] {
  if (!Array.isArray(raw)) return [];
  const frames: ReplayFrame[] = [];
  for (const item of raw as Array<Partial<ReplayFrame> | null>) {
    if (!item || typeof item !== 'object') continue;
    const seq = int(item.seq, 0, 599);
    const ms = int(item.ms, 0, 1_800_000);
    const width = int(item.width, 1, 10_000);
    const height = int(item.height, 1, 10_000);
    if (seq === null || ms === null || width === null || height === null) continue;
    if (!PAGES.has(item.page as string) || !KINDS.has(item.kind as string)) continue;
    const boxes: ReplayBox[] = [];
    for (const box of Array.isArray(item.boxes) ? item.boxes.slice(0, 32) : []) {
      if (!box || !ROLES.has(box.role)) continue;
      const x = int(box.x, 0, 999), y = int(box.y, 0, 999);
      if (x === null || y === null) continue;
      const w = int(box.w, 1, 1000 - x), h = int(box.h, 1, 1000 - y);
      if (w === null || h === null) continue;
      boxes.push({ role: box.role, x, y, w, h });
    }
    frames.push({
      seq, ms, width, height, boxes,
      page: item.page as ReplayPage,
      kind: item.kind as ReplayKind,
      x: int(item.x, 0, 1000) ?? 0,
      y: int(item.y, 0, 1000) ?? 0,
      scroll: int(item.scroll, 0, 100) ?? 0,
    });
  }
  frames.sort((a, b) => a.seq - b.seq);
  for (let i = 1; i < frames.length; i++) {
    if (frames[i].ms < frames[i - 1].ms) frames[i] = { ...frames[i], ms: frames[i - 1].ms };
  }
  return frames;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const whole = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) && value > 0 ? Math.round(value) : 0);
const PLATFORMS = new Set(['twitch', 'kick']);

/**
 * A session row as the page can trust it: lower-case id, known pages only, counts as whole numbers, linked
 * accounts only when well formed. Rows without an id, a creator or a start time are left out (null).
 */
export function cleanSession<T extends ReplaySession>(raw: T | null | undefined): T | null {
  if (!raw || typeof raw !== 'object' || typeof raw.id !== 'string' || !UUID.test(raw.id)) return null;
  if (!PLATFORMS.has(raw.platform) || typeof raw.channelID !== 'string' || !raw.channelID) return null;
  if (typeof raw.started_at !== 'string' || !Number.isFinite(Date.parse(raw.started_at))) return null;
  const accounts = Array.isArray(raw.accounts)
    ? raw.accounts.filter((account) => account && PLATFORMS.has(account.platform) && typeof account.channelID === 'string' && typeof account.name === 'string')
    : undefined;
  return {
    ...raw,
    id: raw.id.toLowerCase(),
    name: typeof raw.name === 'string' && raw.name.trim() ? raw.name : 'Unnamed creator',
    duration_ms: whole(raw.duration_ms),
    frame_count: whole(raw.frame_count),
    clicks: whole(raw.clicks),
    errors: whole(raw.errors),
    repeats: whole(raw.repeats),
    pages: Array.isArray(raw.pages) ? raw.pages.filter((page) => PAGES.has(page)) : [],
    accounts,
  };
}

/** The pointer was recorded for this frame (0,0 means "none"). */
export const hasPointer = (frame: ReplayFrame): boolean => frame.x > 0 || frame.y > 0;

/** The control under the pointer: the smallest control box, else the smallest container, else null. */
export function boxAt(frame: ReplayFrame): ReplayBox | null {
  if (!hasPointer(frame)) return null;
  let control: ReplayBox | null = null;
  let container: ReplayBox | null = null;
  for (const box of frame.boxes) {
    if (frame.x < box.x || frame.x > box.x + box.w || frame.y < box.y || frame.y > box.y + box.h) continue;
    const slot = isContainer(box.role) ? container : control;
    if (!slot || box.w * box.h <= slot.w * slot.h) {
      if (isContainer(box.role)) container = box;
      else control = box;
    }
  }
  return control ?? container;
}

/** "Phone-sized window, 390 × 844". Sizes say what the window was, not which device it was. */
export function screenLabel(width: number, height: number): string {
  const size = width < 640 ? 'Phone-sized' : width < 1024 ? 'Tablet-sized' : 'Desktop-sized';
  return `${size} window, ${width} × ${height}`;
}

/** "0:42", "12:05". */
export function clock(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
}

/** "42 s", "3 min 5 s" for spoken and written lengths. */
export function span(ms: number): string {
  const total = Math.max(0, Math.round(ms / 1000));
  if (total < 60) return `${total} s`;
  const seconds = total % 60;
  return seconds ? `${Math.floor(total / 60)} min ${seconds} s` : `${Math.floor(total / 60)} min`;
}

export type HotspotType = 'repeat' | 'error' | 'invalid' | 'backtrack';

export interface Hotspot {
  type: HotspotType;
  /** First frame of the moment. */
  index: number;
  ms: number;
  /** Last frame of the moment (repeats span several presses). */
  endIndex: number;
  endMs: number;
  page: ReplayPage;
  title: string;
  detail: string;
  /** Presses in a repeat, drawn as rings on the wireframe. */
  points: Array<{ x: number; y: number }>;
}

export const HOTSPOT_ICON: Record<HotspotType, string> = { repeat: 'bolt', error: 'alert', invalid: 'info', backtrack: 'back' };

/** A quick return to the page just left (A → B → A with less than this on B). */
const BACKTRACK_MS = 20_000;

/** Repeated presses: the same rule the API counts `repeats` with (see replays-api.service.ts). */
function repeats(frames: ReplayFrame[]): Hotspot[] {
  const presses = frames.map((frame, index) => ({ frame, index })).filter(({ frame }) => frame.kind === 'click' && hasPointer(frame));
  const found: Hotspot[] = [];
  let i = 0;
  while (i < presses.length) {
    const first = presses[i];
    let j = i + 1;
    while (
      j < presses.length &&
      presses[j].frame.page === first.frame.page &&
      presses[j].frame.ms - first.frame.ms <= REPEAT_WINDOW_MS &&
      Math.hypot(presses[j].frame.x - first.frame.x, presses[j].frame.y - first.frame.y) <= REPEAT_RADIUS
    ) j++;
    const count = j - i;
    if (count < REPEAT_MIN) {
      i++;
      continue;
    }
    const last = presses[j - 1];
    const target = boxAt(first.frame);
    const on = target && !isContainer(target.role) ? `on ${ROLE_LABEL[target.role].phrase}` : 'where no recorded control was';
    const seconds = (last.frame.ms - first.frame.ms) / 1000;
    found.push({
      type: 'repeat',
      index: first.index,
      ms: first.frame.ms,
      endIndex: last.index,
      endMs: last.frame.ms,
      page: first.frame.page,
      title: `Pressed the same spot ${count} times in ${seconds < 1 ? 'under a second' : `${seconds.toFixed(1)} s`}`,
      detail: `${on} · ${pageLabel(first.frame.page)}`,
      points: presses.slice(i, j).map(({ frame }) => ({ x: frame.x, y: frame.y })),
    });
    i = j;
  }
  return found;
}

/** Possible friction, in time order: repeated presses, errors, refused inputs and quick returns to a page. */
export function findHotspots(frames: ReplayFrame[]): Hotspot[] {
  const found = repeats(frames);
  frames.forEach((frame, index) => {
    if (frame.kind !== 'error' && frame.kind !== 'invalid') return;
    const page = pageLabel(frame.page);
    found.push({
      type: frame.kind,
      index, ms: frame.ms, endIndex: index, endMs: frame.ms, page: frame.page, points: [],
      title: frame.kind === 'error' ? 'The page showed an error' : 'The page refused an input',
      detail: frame.kind === 'error' ? `Something failed on ${page}` : `A form on ${page} asked for a fix`,
    });
  });
  // Page visits in order, then A → B → A with a short stay on B.
  const visits: Array<{ page: ReplayPage; index: number; ms: number }> = [];
  frames.forEach((frame, index) => {
    if (!visits.length || visits[visits.length - 1].page !== frame.page) visits.push({ page: frame.page, index, ms: frame.ms });
  });
  for (let k = 2; k < visits.length; k++) {
    const stay = visits[k].ms - visits[k - 1].ms;
    if (visits[k].page !== visits[k - 2].page || stay > BACKTRACK_MS) continue;
    found.push({
      type: 'backtrack',
      index: visits[k].index, ms: visits[k].ms, endIndex: visits[k].index, endMs: visits[k].ms, page: visits[k].page, points: [],
      title: `Went back to ${pageLabel(visits[k].page)}`,
      detail: `after ${span(stay)} on ${pageLabel(visits[k - 1].page)}`,
    });
  }
  return found.sort((a, b) => a.ms - b.ms || a.index - b.index);
}

export type EventTone = 'plain' | 'accent' | 'warn' | 'danger';

export interface TrailEvent {
  /** First frame of the event (seek target). */
  index: number;
  /** Last frame folded into it (several scroll frames read as one). */
  endIndex: number;
  ms: number;
  kind: ReplayKind;
  page: ReplayPage;
  icon: string;
  tone: EventTone;
  text: string;
  /** Time with nothing recorded before this event, when long enough to mention. */
  idleBefore: number | null;
  /** Part of a possible-friction moment. */
  hot: HotspotType | null;
}

const IDLE_NOTE_MS = 10_000;
/** Scroll frames this close together on one page read as one scroll. */
const SCROLL_MERGE_MS = 1500;

/** What happened in one frame, in one plain sentence. */
export function describe(frame: ReplayFrame, previous: ReplayFrame | null): { icon: string; tone: EventTone; text: string } {
  const target = boxAt(frame);
  const control = target && !isContainer(target.role) ? target : null;
  switch (frame.kind) {
    case 'open': {
      if (!previous) return { icon: 'overview', tone: 'accent', text: `Started on ${pageLabel(frame.page)}` };
      if (previous.page !== frame.page) return { icon: 'overview', tone: 'accent', text: `Opened ${pageLabel(frame.page)}` };
      const dialogs = (f: ReplayFrame) => f.boxes.filter((box) => box.role === 'dialog').length;
      if (dialogs(frame) > dialogs(previous)) return { icon: 'overview', tone: 'plain', text: 'A dialog opened' };
      if (dialogs(frame) < dialogs(previous)) return { icon: 'overview', tone: 'plain', text: 'A dialog closed' };
      return { icon: 'overview', tone: 'plain', text: 'The view changed' };
    }
    case 'click': {
      if (control) return { icon: 'check', tone: 'plain', text: `Pressed ${ROLE_LABEL[control.role].phrase}` };
      if (target) return { icon: 'check', tone: 'plain', text: `Pressed inside ${ROLE_LABEL[target.role].phrase}, not on a recorded control` };
      return { icon: 'check', tone: 'plain', text: hasPointer(frame) ? 'Pressed where no recorded control was' : 'Pressed a control (no pointer position recorded)' };
    }
    case 'change': {
      const what = control?.role === 'toggle' ? 'Switched a switch' : control?.role === 'select' ? 'Picked from a dropdown'
        : control ? `Changed ${ROLE_LABEL[control.role].phrase}` : 'Changed a setting';
      return { icon: 'settings', tone: 'plain', text: `${what} (the value isn't recorded)` };
    }
    case 'submit':
      return { icon: 'send', tone: 'accent', text: 'Sent a form' };
    case 'invalid':
      return { icon: 'info', tone: 'warn', text: 'The page refused an input' };
    case 'error':
      return { icon: 'alert', tone: 'danger', text: 'The page showed an error' };
    case 'scroll': {
      const way = previous && previous.page === frame.page ? (frame.scroll > previous.scroll ? 'down ' : frame.scroll < previous.scroll ? 'up ' : '') : '';
      return { icon: 'down', tone: 'plain', text: `Scrolled ${way}to ${frame.scroll}%` };
    }
    default:
      return { icon: 'arrow', tone: 'plain', text: 'Moved the pointer' };
  }
}

/** The readable list beside the player: every event except pointer moves, scrolls folded together. */
export function buildTrail(frames: ReplayFrame[], hotspots: Hotspot[]): TrailEvent[] {
  const hotAt = new Map<number, HotspotType>();
  for (const spot of hotspots) {
    if (spot.type === 'repeat') {
      for (let i = spot.index; i <= spot.endIndex; i++) if (frames[i].kind === 'click') hotAt.set(i, 'repeat');
    } else if (!hotAt.has(spot.index)) hotAt.set(spot.index, spot.type);
  }
  const trail: TrailEvent[] = [];
  let lastMs = 0;
  frames.forEach((frame, index) => {
    if (frame.kind === 'move') return;
    const previous = index > 0 ? frames[index - 1] : null;
    const tail = trail[trail.length - 1];
    if (frame.kind === 'scroll' && tail?.kind === 'scroll' && tail.page === frame.page && frame.ms - frames[tail.endIndex].ms <= SCROLL_MERGE_MS) {
      const start = frames[tail.index - 1] ?? null;
      tail.endIndex = index;
      tail.text = describe(frame, start && start.page === frame.page ? start : previous).text;
      lastMs = frame.ms;
      return;
    }
    const gap = trail.length ? frame.ms - lastMs : frame.ms;
    const line = describe(frame, previous);
    trail.push({
      index, endIndex: index, ms: frame.ms, kind: frame.kind, page: frame.page, ...line,
      idleBefore: gap >= IDLE_NOTE_MS ? gap : null,
      hot: hotAt.get(index) ?? null,
    });
    lastMs = frame.ms;
  });
  return trail;
}

/** Last frame at or before `ms` (0 when the first frame is later). */
export function frameAt(frames: ReplayFrame[], ms: number): number {
  let low = 0, high = frames.length - 1, found = 0;
  while (low <= high) {
    const mid = (low + high) >> 1;
    if (frames[mid].ms <= ms) {
      found = mid;
      low = mid + 1;
    } else high = mid - 1;
  }
  return found;
}

/** Last trail event that starts at or before frame `index`; -1 before the first. */
export function eventAt(trail: TrailEvent[], index: number): number {
  let low = 0, high = trail.length - 1, found = -1;
  while (low <= high) {
    const mid = (low + high) >> 1;
    if (trail[mid].index <= index) {
      found = mid;
      low = mid + 1;
    } else high = mid - 1;
  }
  return found;
}
