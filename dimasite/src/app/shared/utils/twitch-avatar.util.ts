// Twitch returns profile pictures at 300×300 (often 40–130 KB), and its CDN serves the
// same picture at smaller sizes by changing the size in the file name.
const TWITCH_PROFILE_SIZES = [70, 150, 300, 600] as const;
const TWITCH_PROFILE_IMAGE =
  /^(https:\/\/static-cdn\.jtvnw\.net\/[^?#]+-profile_image-)(\d+)x\2(\.(?:png|jpe?g|webp))$/i;

/**
 * The smallest Twitch size that stays sharp at `cssPx` on a 2× screen. Other URLs
 * (fallbacks, non-Twitch images) come back unchanged.
 */
export function twitchAvatarUrl(url: string, cssPx: number): string;
export function twitchAvatarUrl(url: string | null | undefined, cssPx: number): string | null | undefined;
export function twitchAvatarUrl(url: string | null | undefined, cssPx: number): string | null | undefined {
  const match = url ? TWITCH_PROFILE_IMAGE.exec(url) : null;
  if (!match) {
    return url;
  }
  const wanted = cssPx * 2;
  const size = TWITCH_PROFILE_SIZES.find((candidate) => candidate >= wanted) ?? 600;
  return size >= Number(match[2]) ? url : `${match[1]}${size}x${size}${match[3]}`;
}
