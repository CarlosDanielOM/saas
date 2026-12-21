/**
 * Days for this check, relative to today: a fixed date falls out of the 90 days of history the API answers for.
 * START is a monthly billing period that is running now (20 to 23 days in); DAY1 and DAY2 are its 12th and 13th days.
 */
const DAY = 86_400_000, day = value => new Date(value).toISOString().slice(0, 10);
const start = new Date(Date.now() - 20 * DAY);
if (start.getUTCDate() > 28) start.setUTCDate(28);
export const START = day(start), DAY1 = day(Date.parse(START) + 11 * DAY), DAY2 = day(Date.parse(START) + 12 * DAY);
const end = new Date(START); end.setUTCMonth(end.getUTCMonth() + 1);
export const END = day(end);
