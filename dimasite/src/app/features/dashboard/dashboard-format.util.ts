/**
 * Number and date formatters for the dashboard and its history chart.
 * Intl objects are slow to build, and templates format dozens of values on every
 * render, so each locale's set is built once and reused.
 */
export interface DashboardFormatters {
  number: Intl.NumberFormat;
  compactNumber: Intl.NumberFormat;
  currency: Intl.NumberFormat;
  compactCurrency: Intl.NumberFormat;
  /** "Mar 4, 2026" in UTC, for stream rows. */
  tableDate: Intl.DateTimeFormat;
  /** "Mar 4" in UTC, for chart labels. */
  chartDate: Intl.DateTimeFormat;
}

const formattersByLocale = new Map<string, DashboardFormatters>();

export function dashboardLocale(language: string): string {
  return language === 'es' ? 'es-MX' : 'en-US';
}

export function dashboardFormatters(locale: string): DashboardFormatters {
  let formatters = formattersByLocale.get(locale);
  if (!formatters) {
    formatters = {
      number: new Intl.NumberFormat(locale),
      compactNumber: new Intl.NumberFormat(locale, { notation: 'compact', maximumFractionDigits: 1 }),
      currency: new Intl.NumberFormat(locale, {
        style: 'currency',
        currency: 'USD',
        minimumFractionDigits: 2,
        maximumFractionDigits: 2
      }),
      compactCurrency: new Intl.NumberFormat(locale, {
        style: 'currency',
        currency: 'USD',
        notation: 'compact',
        maximumFractionDigits: 1
      }),
      tableDate: new Intl.DateTimeFormat(locale, { month: 'short', day: 'numeric', year: 'numeric', timeZone: 'UTC' }),
      chartDate: new Intl.DateTimeFormat(locale, { month: 'short', day: 'numeric', timeZone: 'UTC' })
    };
    formattersByLocale.set(locale, formatters);
  }
  return formatters;
}

/** "9h 30m", "45m" or "3h". */
export function formatHours(hours: number): string {
  const safeHours = Math.max(0, hours);
  const wholeHours = Math.floor(safeHours);
  const minutes = Math.round((safeHours - wholeHours) * 60);

  if (wholeHours === 0 && minutes > 0) {
    return `${minutes}m`;
  }

  if (minutes === 0) {
    return `${wholeHours}h`;
  }

  return `${wholeHours}h ${minutes}m`;
}

export function toUtcDayKey(value: string): string {
  const date = new Date(value);
  const year = date.getUTCFullYear();
  const month = String(date.getUTCMonth() + 1).padStart(2, '0');
  const day = String(date.getUTCDate()).padStart(2, '0');
  return `${year}-${month}-${day}`;
}
