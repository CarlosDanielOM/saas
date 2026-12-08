/**
 * Landing FAQ: the visible section and the FAQPage structured data are built from
 * this one list, so search engines always see exactly what the page shows.
 * Answers state facts from the docs (dimadocs/src/content/docs): check them there
 * before changing plans, prices, credits or limits here.
 */
export interface LandingFaqItem {
  readonly id: string;
  readonly questionKey: string;
  readonly answerKey: string;
  /** Docs page for the full answer (path under docs.domdimabot.com, without the /es prefix). */
  readonly docsPath: string;
}

const item = (id: string, docsPath: string): LandingFaqItem => ({
  id,
  questionKey: `landing.faq.${id}.q`,
  answerKey: `landing.faq.${id}.a`,
  docsPath
});

export const LANDING_FAQ: readonly LandingFaqItem[] = [
  item('what', '/'),
  item('free', '/plans/'),
  item('setup', '/getting-started/'),
  item('tts', '/tts/'),
  item('spanish', '/getting-started/'),
  item('obs', '/overlay-studio/'),
  item('moderation', '/moderation/'),
  item('credits', '/plans/')
];
