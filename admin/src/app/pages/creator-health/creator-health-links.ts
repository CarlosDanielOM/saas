import type { EngagementDays, EngagementPlatform } from '../../services/growth-api.service';

/*
 * Links into Creator health and one creator's timeline. Other pages import only this file, so a link is a plain
 * address and never loads the health list or sends a request on the page that shows it.
 */

export const HEALTH_PATH = '/creator-health';

/** `/creator-timeline/twitch/123` as router commands. */
export const timelineLink = (platform: EngagementPlatform, channelID: string): string[] => ['/creator-timeline', platform, channelID];

/** `?days=` only when it isn't the 30-day default, so addresses stay short. */
export const daysParams = (days: EngagementDays | number | null | undefined): Record<string, string> =>
  days && days !== 30 && [7, 90, 365].includes(days) ? { days: String(days) } : {};
