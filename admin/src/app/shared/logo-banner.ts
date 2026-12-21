/** The logo banners' names, as the Overlay Studio shows them. */
const DESIGNS: Record<string, string> = {
  '01': 'Neon sign', '02': 'Holo foil card', '03': 'Signal pill', '04': 'Lower third ticker',
  '05': 'Arcade CRT', '06': 'Orbit sticker', '08': 'Mascot on duty', '10': 'Circuit flow',
};
export const bannerName = (id: string | null): string => (id && DESIGNS[id]) || 'Logo banner';

/** How long a banner showed: "<1 min", "40 min", "2 h 5 min". */
export function showingTime(from: number, to: number): string {
  const minutes = Math.max(0, Math.round((to - from) / 60_000));
  if (minutes < 1) return '<1 min';
  return minutes < 60 ? `${minutes} min` : `${Math.floor(minutes / 60)} h ${minutes % 60} min`;
}
