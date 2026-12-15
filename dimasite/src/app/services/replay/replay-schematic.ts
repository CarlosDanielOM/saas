/**
 * Builds the schematic part of a replay frame from the live page: which kinds of controls are on
 * screen and where. Everything here runs in the browser and stays in the browser except the role
 * word and the box geometry: element text, attributes, ids, classes, values and URLs are read only
 * to decide a role and are never returned.
 *
 * Private zones (chat, the Dima assistant, billing dialogs, editors, media, third-party frames and
 * sensitive fields) produce no boxes, and events inside them produce no frames.
 */

import {
  REPLAY_LIMITS,
  isReplayRole,
  normalizeBox,
  type ReplayBox,
  type ReplayRole
} from './replay-contract';

/**
 * Areas that are never recorded. Pages can mark more with `data-replay-private`.
 * `app-upgrade-modal` is billing, `app-assistant-root` is a chat with the Dima assistant.
 */
export const REPLAY_PRIVATE_SELECTOR = [
  '[data-replay-private]',
  'app-assistant-root',
  'app-upgrade-modal',
  'iframe',
  'object',
  'embed',
  'video',
  'audio',
  'canvas',
  'textarea',
  '[contenteditable]:not([contenteditable="false"])',
  '[role="log"]',
  '.cm-editor',
  '.monaco-editor'
].join(',');

const SENSITIVE_TYPES = new Set(['password', 'email', 'tel', 'file', 'hidden', 'url']);
const SENSITIVE_AUTOCOMPLETE = /password|one-time-code|cc-|email|tel|username|address|postal|street|country|bday|name|organization/;
const SENSITIVE_NAME = /pass|token|secret|key|auth|email|mail|phone|card|iban|otp|code/;

/** A field whose very presence or position could matter (credentials, contact details, codes). */
export function isSensitiveField(el: Element): boolean {
  if (el.tagName !== 'INPUT') return false;
  const input = el as HTMLInputElement;
  if (SENSITIVE_TYPES.has(input.type)) return true;
  const autocomplete = (input.getAttribute('autocomplete') ?? '').toLowerCase();
  if (autocomplete && autocomplete !== 'off' && autocomplete !== 'on' && SENSITIVE_AUTOCOMPLETE.test(autocomplete)) return true;
  const name = `${input.name} ${input.id}`.toLowerCase();
  return SENSITIVE_NAME.test(name);
}

function isPrivateElement(el: Element): boolean {
  try {
    return el.matches(REPLAY_PRIVATE_SELECTOR) || isSensitiveField(el);
  } catch {
    return true;
  }
}

/** True when the element is inside (or is) an area that must not be recorded. */
export function isInPrivateZone(el: Element | null): boolean {
  for (let node: Element | null = el; node; node = node.parentElement) {
    if (isPrivateElement(node)) return true;
  }
  return false;
}

const ICON_ROLES: Readonly<Record<string, ReplayRole>> = {
  close: 'cancel',
  back: 'back',
  forward: 'next',
  play: 'play',
  pause: 'play',
  preview: 'play',
  plus: 'add',
  trash: 'delete',
  search: 'search',
  sliders: 'filter',
  sort: 'filter',
  'sort-asc': 'filter',
  'sort-desc': 'filter'
};

function className(el: Element): string {
  const value = (el as HTMLElement).className;
  return typeof value === 'string' ? value : '';
}

function buttonRole(el: Element): ReplayRole {
  const type = (el.getAttribute('type') ?? '').toLowerCase();
  if (type === 'submit' || (!type && el.tagName === 'BUTTON' && el.closest('form'))) return 'save';
  if (el.hasAttribute('aria-haspopup')) return 'menu';
  if (el.hasAttribute('aria-pressed')) return el.classList.contains('lf-chip') ? 'filter' : 'toggle';
  const classes = className(el);
  if (/(^|[\s_-])danger/.test(classes)) return 'delete';
  if (/__close(\s|$)|--close(\s|$)/.test(classes)) return 'cancel';
  const icon = el.querySelector('app-lf-icon[name]')?.getAttribute('name') ?? '';
  return ICON_ROLES[icon] ?? 'button';
}

/** The schematic role of one element, or null when it is not a control or a landmark. */
export function replayRoleOf(el: Element): ReplayRole | null {
  const explicit = el.getAttribute('data-replay-role');
  if (explicit && isReplayRole(explicit)) return explicit;
  const tag = el.tagName;
  const role = el.getAttribute('role');
  if (role === 'dialog' || role === 'alertdialog' || (tag === 'DIALOG' && (el as HTMLDialogElement).open)) return 'dialog';
  if (tag === 'NAV' || role === 'navigation') return 'nav';
  if (tag === 'H1' || tag === 'H2' || tag === 'H3' || role === 'heading') return 'heading';
  if (role === 'search') return 'search';
  if (role === 'tab' || el.classList.contains('lf-tab') || el.classList.contains('lf-segment__btn') || el.classList.contains('lf-range__btn')) {
    return 'tab';
  }
  if (role === 'menu' || role === 'menuitem' || role === 'listbox') return 'menu';
  if (role === 'switch' || role === 'checkbox' || role === 'radio') return 'toggle';
  if (tag === 'INPUT') {
    const type = (el as HTMLInputElement).type;
    if (type === 'checkbox' || type === 'radio') return 'toggle';
    if (type === 'search') return 'search';
    if (type === 'submit') return 'save';
    if (type === 'button' || type === 'reset' || type === 'image') return 'button';
    return 'field';
  }
  if (tag === 'SELECT' || role === 'combobox') return 'select';
  if (tag === 'SUMMARY') return 'toggle';
  if ((tag === 'A' && el.hasAttribute('href')) || role === 'link') return el.classList.contains('lf-back') ? 'back' : 'link';
  if (tag === 'BUTTON' || role === 'button') return buttonRole(el);
  if (tag === 'SECTION' || tag === 'ARTICLE' || tag === 'ASIDE' || tag === 'FORM' || role === 'region' || el.classList.contains('lf-tile')) {
    return 'panel';
  }
  return null;
}

/** Lower is kept first when a screen has more than 32 boxes. */
const ROLE_PRIORITY: Readonly<Record<ReplayRole, number>> = {
  dialog: 0,
  save: 1,
  delete: 2,
  cancel: 3,
  add: 4,
  edit: 5,
  back: 6,
  next: 7,
  search: 8,
  filter: 9,
  tab: 10,
  toggle: 11,
  select: 12,
  field: 13,
  play: 14,
  menu: 15,
  help: 16,
  button: 17,
  link: 18,
  heading: 19,
  nav: 20,
  panel: 21
};

export interface SchematicView {
  width: number;
  height: number;
  /** Top-most element at a viewport point (document.elementFromPoint). */
  hitTest: (x: number, y: number) => Element | null;
}

export function browserSchematicView(win: Window): SchematicView {
  const doc = win.document;
  return {
    width: win.innerWidth,
    height: win.innerHeight,
    hitTest: (x, y) => (typeof doc.elementFromPoint === 'function' ? doc.elementFromPoint(x, y) : null)
  };
}

const GRID_COLUMNS = 10;
const GRID_ROWS = 16;

/**
 * Up to 32 boxes for what is visible right now. The page is sampled on a grid of hit tests, so
 * the work stays bounded on long lists and covered content (behind a modal) is left out.
 * `extra` elements (the control an action hit) are always considered.
 */
export function collectReplayBoxes(view: SchematicView, extra: readonly Element[] = []): ReplayBox[] {
  const { width, height } = view;
  if (!(width > 0) || !(height > 0)) return [];
  const privacy = new Map<Element, boolean>();
  const candidates = new Map<Element, ReplayRole>();

  const visit = (start: Element | null): void => {
    const path: Element[] = [];
    let inherited = false;
    for (let node: Element | null = start; node; node = node.parentElement) {
      const known = privacy.get(node);
      if (known !== undefined) {
        inherited = known;
        break;
      }
      path.push(node);
    }
    for (let i = path.length - 1; i >= 0; i--) {
      const node = path[i];
      inherited = inherited || isPrivateElement(node);
      privacy.set(node, inherited);
      if (inherited) continue;
      const role = replayRoleOf(node);
      if (role) candidates.set(node, role);
    }
  };

  for (const el of extra) visit(el);
  for (let row = 0; row < GRID_ROWS; row++) {
    for (let col = 0; col < GRID_COLUMNS; col++) {
      try {
        visit(view.hitTest(((col + 0.5) * width) / GRID_COLUMNS, ((row + 0.5) * height) / GRID_ROWS));
      } catch {
        /* A failed hit test just leaves that point out. */
      }
    }
  }

  const measured: Array<{ box: ReplayBox; priority: number }> = [];
  for (const [el, role] of candidates) {
    const rect = el.getBoundingClientRect();
    const box = normalizeBox(role, rect, width, height);
    if (!box || rect.width < 4 || rect.height < 4) continue;
    measured.push({ box, priority: ROLE_PRIORITY[role] });
  }
  measured.sort((a, b) => a.priority - b.priority || a.box.y - b.box.y || a.box.x - b.box.x);
  // Largest first, so a player can draw them in order with small controls on top.
  return measured
    .slice(0, REPLAY_LIMITS.boxesPerFrame)
    .map((entry) => entry.box)
    .sort((a, b) => b.w * b.h - a.w * a.h);
}

/** The nearest control for an event target (for keyboard clicks and change events). */
export function replayControlOf(target: Element | null): Element | null {
  for (let node: Element | null = target; node; node = node.parentElement) {
    const role = replayRoleOf(node);
    if (role && role !== 'panel' && role !== 'nav' && role !== 'heading' && role !== 'dialog') return node;
  }
  return null;
}
