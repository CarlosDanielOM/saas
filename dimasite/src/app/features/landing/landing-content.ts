import type { PlanKey, VoiceKey } from './landing-view';

/**
 * What the landing page lists, as translation keys (landing.* in the dictionaries). Every
 * claim comes from the docs or the code: check dimadocs/src/content/docs (plans, tts,
 * follow-defense, commands/overview) before changing one.
 */

/** Follows a minute in the Follow Defense sample chart, in percent of its height. */
export const SPIKE = [3, 2, 4, 3, 2, 5, 3, 4, 46, 82, 100, 76, 40, 12, 4, 3] as const;

export const VOICES: readonly VoiceKey[] = ['standard', 'quality', 'ai'];

/** Shorter features: `landing.more.<key>.title` and `.text`. */
export const MORE_FEATURES = [
  'rewards', 'summaries', 'clipIdeas', 'roulette', 'personality', 'ledger', 'clips', 'app'
] as const;

export const SETUP_STEPS = ['signIn', 'turnOn', 'command'] as const;

export interface PlanCard {
  readonly key: PlanKey;
  readonly price: number;
  /** `landing.plans.<plan>.<point>` */
  readonly points: readonly string[];
}

export const PLANS: readonly PlanCard[] = [
  { key: 'free', price: 0, points: ['modules', 'checks', 'limits', 'personality'] },
  { key: 'premium', price: 6, points: ['before', 'checks', 'analytics', 'limits'] },
  { key: 'pro', price: 15, points: ['before', 'checks', 'personality', 'limits'] }
];

/** A cell is a translation key under `landing.compare.` or, when it starts with a digit, plain text. */
export interface CompareRow {
  /** `landing.compare.rows.<key>` */
  readonly key: string;
  readonly cells: readonly [string, string, string];
}

export const COMPARE_ROWS: readonly CompareRow[] = [
  { key: 'commands', cells: ['unlimited', 'unlimited', 'unlimited'] },
  { key: 'cooldown', cells: ['5 s', '3 s', '1 s'] },
  { key: 'timers', cells: ['5', '15', '50'] },
  { key: 'firstChecks', cells: ['1', '2', '3'] },
  { key: 'laterChecks', cells: ['no', 'usesCredits', 'usesCredits'] },
  { key: 'variables', cells: ['variablesFree', 'unlimited', 'unlimited'] },
  { key: 'voices', cells: ['all', 'all', 'all'] },
  { key: 'personalities', cells: ['1', '2', '3'] },
  { key: 'memories', cells: ['3', '5', '8'] },
  { key: 'clipDesigns', cells: ['2', '8', '8'] },
  { key: 'temporaryRoles', cells: ['no', 'yes', 'yes'] },
  { key: 'analytics', cells: ['basic', 'advanced', 'advancedPro'] },
  { key: 'upload', cells: ['5 MB', '25 MB', '100 MB'] },
  { key: 'storage', cells: ['none', '250 MB', '1 GB'] },
  { key: 'support', cells: ['normal', 'priority', 'priorityPlus'] }
];

/** Footer links to the docs: `landing.footer.<label>` and the docs path. */
export const LEARN_LINKS = [
  { label: 'docs', path: '/' },
  { label: 'gettingStarted', path: '/getting-started/' },
  { label: 'commands', path: '/commands/' },
  { label: 'advancedCommands', path: '/commands/advanced/' },
  { label: 'tts', path: '/tts/' }
] as const;

/** Comparison pages, under comparePath(). */
export const COMPARED_BOTS = [
  { name: 'Nightbot', path: 'nightbot' },
  { name: 'StreamElements', path: 'streamelements' },
  { name: 'Fossabot', path: 'fossabot' },
  { name: 'Streamer.bot', path: 'streamer-bot' }
] as const;
