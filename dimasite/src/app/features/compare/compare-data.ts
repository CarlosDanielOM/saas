/**
 * "DomDimaBot vs …" comparison pages (/vs, /vs/<slug>, and /es/… in Spanish).
 *
 * Every claim about another product must come from that product's own pages and be
 * listed in its `sources`, with the date it was checked (`COMPARE_CHECKED`). Copy
 * lives in en.json / es.json under `compare`; DomDimaBot's column (`compare.us.*`)
 * repeats facts from dimadocs — update both when plans, prices or features change.
 * Re-check every competitor fact before changing `COMPARE_CHECKED`.
 */
export const COMPARE_CHECKED = '2026-12-08';
/** Last change to these pages' content (copy or facts), shown as "Last updated" and as dateModified. */
export const COMPARE_UPDATED = '2026-12-08';

export type CompetitorSlug = 'nightbot' | 'streamelements' | 'fossabot' | 'streamer-bot';

export interface CompareSource {
  readonly label: string;
  readonly url: string;
}

export interface Competitor {
  readonly slug: CompetitorSlug;
  readonly name: string;
  readonly sources: readonly CompareSource[];
}

/**
 * Table rows, in order: what sets DomDimaBot apart first. Labels: `compare.rows.<row>`; values:
 * `compare.us.<row>`, `compare.<slug>.rows.<row>`.
 */
export const COMPARE_ROWS = [
  'tts', 'moderation', 'ai', 'overlays', 'spanish', 'price', 'setup', 'commands', 'rewards', 'extras', 'platforms'
] as const;

/** Items per list: `compare.<slug>.pickThem.<n>`, `compare.<slug>.pickUs.<n>`, `compare.<slug>.faq.<n>.{q,a}`. */
export const PICK_ITEMS = 3;
export const FAQ_ITEMS = 3;

/** A table cell whose fact the competitor's own pages did not confirm: shown as `compare.notConfirmed`. */
export const NOT_CONFIRMED = '?';

const src = (label: string, url: string): CompareSource => ({ label, url });

export const COMPETITORS: readonly Competitor[] = [
  {
    slug: 'nightbot',
    name: 'Nightbot',
    sources: [
      src('nightbot.tv', 'https://nightbot.tv/'),
      src('Nightbot docs: setup', 'https://docs.nightbot.tv/setup'),
      src('Nightbot docs: commands', 'https://docs.nightbot.tv/control-panel/commands'),
      src('Nightbot docs: default commands (!winner)', 'https://docs.nightbot.tv/commands'),
      src('Nightbot docs: variables ($(urlfetch))', 'https://docs.nightbot.tv/variables'),
      src('Nightbot docs: timers', 'https://docs.nightbot.tv/control-panel/timers'),
      src('Nightbot docs: $(eval)', 'https://docs.nightbot.tv/variables/eval'),
      src('Nightbot docs: song requests', 'https://docs.nightbot.tv/commands/songs'),
      src('Nightbot docs: giveaways', 'https://docs.nightbot.tv/control-panel/giveaways'),
      src('Nightbot docs: FAQ', 'https://docs.nightbot.tv/faq')
    ]
  },
  {
    slug: 'streamelements',
    name: 'StreamElements',
    sources: [
      src('StreamElements: overlays, alerts and widgets', 'https://streamelements.com/features/overlays'),
      src('StreamElements docs: getting started', 'https://docs.streamelements.com/getting-started'),
      src('StreamElements docs: AlertBox text to speech', 'https://docs.streamelements.com/overlays/alertbox-variations'),
      src('StreamElements docs: chatbot filters', 'https://docs.streamelements.com/chatbot/filters'),
      src('StreamElements docs: tipping', 'https://docs.streamelements.com/revenue/tipping'),
      src('StreamElements docs: Stream Store', 'https://docs.streamelements.com/loyalty/stream-store'),
      src('StreamElements docs: song requests', 'https://docs.streamelements.com/chatbot/modules/songrequest'),
      src('StreamElements docs: chatbot changelog', 'https://docs.streamelements.com/changelog/product/chatbot'),
      src('StreamElements help: loyalty system', 'https://support.streamelements.com/hc/en-us/articles/10474478470290-Loyalty-System-The-Complete-Guide-Setup-Leaderboard-Points'),
      src('StreamElements help: quick start', 'https://support.streamelements.com/hc/en-us/articles/10474662182162-Quick-Start-Guide'),
      src('StreamElements help: activity feed', 'https://support.streamelements.com/hc/en-us/articles/10474542090770-Activity-Feed-Overview')
    ]
  },
  {
    slug: 'fossabot',
    name: 'Fossabot',
    sources: [
      src('fossabot.com', 'https://fossabot.com/'),
      src('fossabot.com in Spanish', 'https://fossabot.com/?lang=es'),
      src('Fossabot docs: song command', 'https://docs.fossabot.com/commands/default/song/'),
      src('Fossabot docs: backup playlist', 'https://docs.fossabot.com/mediarequest/backup-playlist/')
    ]
  },
  {
    slug: 'streamer-bot',
    name: 'Streamer.bot',
    sources: [
      src('streamer.bot', 'https://streamer.bot/'),
      src('Streamer.bot features', 'https://streamer.bot/features'),
      src('Streamer.bot downloads', 'https://streamer.bot/downloads'),
      src('Streamer.bot docs: introduction', 'https://docs.streamer.bot/get-started/introduction'),
      src('Streamer.bot docs: Linux', 'https://docs.streamer.bot/get-started/installation/linux'),
      src('Streamer.bot docs: macOS', 'https://docs.streamer.bot/get-started/installation/macos'),
      src('Streamer.bot docs: chat', 'https://docs.streamer.bot/guide/extra-features/chat/'),
      src('Streamer.bot docs: Speaker.bot', 'https://docs.streamer.bot/guide/integrations/speakerbot/'),
      src('Speaker.bot v0.1.2 (voice engines)', 'https://docs.streamer.bot/changelogs/speaker.bot/v0.1.2'),
      src('Streamer.bot v1.0.0 (supporter perks)', 'https://streamer.bot/changelogs/v1.0.0')
    ]
  }
];

export function competitorBySlug(slug: string | undefined): Competitor | undefined {
  return COMPETITORS.find((competitor) => competitor.slug === slug);
}

/** FAQ entries of one comparison page, for the visible section and FAQPage data. */
export function compareFaq(slug: CompetitorSlug): { questionKey: string; answerKey: string }[] {
  return Array.from({ length: FAQ_ITEMS }, (_, i) => ({
    questionKey: `compare.${slug}.faq.${i + 1}.q`,
    answerKey: `compare.${slug}.faq.${i + 1}.a`
  }));
}
