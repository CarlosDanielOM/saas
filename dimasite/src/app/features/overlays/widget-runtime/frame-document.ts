import type { JsonObject, JsonValue } from '../custom-widget-format.generated';
import { TRUSTED_WIDGET_HOSTS, type WidgetEngine, type WidgetNetwork } from '../custom-widget-format.generated';

/** A widget revision as the runtime needs it (owner bundle in the editor, public bundle in OBS). */
export interface WidgetBundle {
  widgetId: string; revision: number; engine: WidgetEngine;
  uses: string[];
  html: string; css: string; js: string;
  /** Remote URL → our URL for files copied into the channel's storage (already resolved for this page). */
  media: Record<string, string>;
  /** The owner's "Block outside connections" choice ("restricted"). */
  network?: WidgetNetwork;
}
/** `sdk` is the Dima SDK function source (called with boot data); `shim` and `jquery` are complete scripts. */
export interface FrameScripts { sdk: string; shim: string; jquery: string }
/** Per-run boot data: `exec` tags every message of this run; `origin` becomes the base URL (never the overlay's link). */
export interface FrameBoot { exec: string; origin: string; apiOrigin?: string; mode?: 'live' | 'editor' }

const origin = (url: string | undefined) => { try { return url ? new URL(url).origin : ''; } catch { return ''; } };
/**
 * "Block outside connections": only the widget's own code runs (no scripts or styles from other sites, so it can't
 * change after import; Google Fonts styles are the one exception). Images, fonts, sounds and video load only from our
 * API (copied files), our site and the trusted hosts (StreamElements' file servers, Google Fonts, Twitch emotes and
 * badges). No fetches, sockets, inner frames, workers or forms. Also set on the iframe (`csp`) so a page the frame
 * opens runs under it too; the host stops a frame that does that (overlay-custom-widget.component.ts).
 */
export function restrictedPolicy(boot: Pick<FrameBoot, 'origin' | 'apiOrigin'>): string {
  const trusted = TRUSTED_WIDGET_HOSTS.map(host => 'https://' + host).join(' ');
  const ours = [origin(boot.apiOrigin), origin(boot.origin)].filter(Boolean).join(' ');
  return ["default-src 'none'", "script-src 'unsafe-inline' 'unsafe-eval'", "style-src 'unsafe-inline' https://fonts.googleapis.com",
    `font-src data: ${ours} ${trusted}`, `img-src data: blob: ${ours} ${trusted}`, `media-src data: blob: ${ours} ${trusted}`,
    "connect-src 'none'", "frame-src 'none'", "child-src 'none'", "worker-src 'none'", "manifest-src 'none'",
    "form-action 'none'", "object-src 'none'", `base-uri ${origin(boot.origin) || "'none'"}`].join('; ');
}
/** Runs before anything else in a restricted frame: peer connections (WebRTC) aren't covered by the policy. */
export const RESTRICT = "(function(w){['RTCPeerConnection','webkitRTCPeerConnection','RTCDataChannel','RTCSessionDescription','RTCIceCandidate']"
  + ".forEach(function(k){try{delete w[k]}catch(e){}try{Object.defineProperty(w,k,{value:undefined,configurable:false,writable:false})}catch(e){}})})(window);"


const PLACEHOLDER = /\{\{\s*([A-Za-z0-9_-]{1,64})\s*\}\}|\{([A-Za-z0-9_-]{1,64})\}/g;
const asText = (value: JsonValue | undefined): string =>
  value === null || value === undefined ? '' : Array.isArray(value) ? value.map(item => asText(item)).join(',') : typeof value === 'object' ? JSON.stringify(value) : String(value);

/** `{key}` / `{{key}}` → the setting's value, only for keys that exist (StreamElements behaviour). */
export function substitute(text: string, values: Readonly<JsonObject>): string {
  return text.replace(PLACEHOLDER, (match, double: string | undefined, single: string | undefined) => {
    const key = (double ?? single)!;
    return Object.hasOwn(values, key) ? asText(values[key]) : match;
  });
}
/** One pattern per media map (bundles keep theirs for as long as they're loaded): every copied URL, longest first. */
const mediaPatterns = new WeakMap<Readonly<Record<string, string>>, RegExp | null>();
function mediaPattern(media: Readonly<Record<string, string>>): RegExp | null {
  let pattern = mediaPatterns.get(media);
  if (pattern === undefined) {
    const urls = Object.keys(media).filter(Boolean).sort((a, b) => b.length - a.length);
    pattern = urls.length ? new RegExp(urls.map(url => url.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'), 'g') : null;
    mediaPatterns.set(media, pattern);
  }
  return pattern;
}
/** Replaces copied remote files with our URLs in text and setting values (longest URLs first, in one pass). */
export function rewriteMedia(text: string, media: Readonly<Record<string, string>>): string {
  const pattern = text ? mediaPattern(media) : null;
  return pattern ? text.replace(pattern, url => media[url]) : text;
}
/** Setting values with copied files pointing at our storage. Parts without such a file are returned as they are. */
export function rewriteValues(values: JsonObject, media: Readonly<Record<string, string>>): JsonObject {
  if (!mediaPattern(media)) return values;
  const walk = (value: JsonValue): JsonValue => {
    if (typeof value === 'string') {
      // A file picker stores the URL alone. Other strings can contain several embedded URLs.
      return Object.hasOwn(media, value) ? media[value] : rewriteMedia(value, media);
    }
    if (!value || typeof value !== 'object') return value;
    if (Array.isArray(value)) {
      let list: JsonValue[] | null = null;
      for (let i = 0; i < value.length; i++) {
        const next = walk(value[i]);
        if (next !== value[i]) (list ??= value.slice())[i] = next;
      }
      return list ?? value;
    }
    // A spread copy keeps every key as its own property, "__proto__" included.
    let object: JsonObject | null = null;
    for (const key of Object.keys(value)) {
      const next = walk(value[key]);
      if (next !== value[key]) (object ??= { ...value })[key] = next;
    }
    return object ?? value;
  };
  return walk(values) as JsonObject;
}
// Text placed inside <script>/<style> must not close them early.
export const safeScript = (text: string) => text.replace(/<\/(script)/gi, '<\\/$1').replace(/<!--/g, '<\\!--');
export const safeStyle = (text: string) => text.replace(/<\/(style)/gi, '<\\/$1');
/** Our own frame scripts (SDK, StreamElements layer, jQuery) are the same few strings for every frame: made safe once. */
const safeScripts = new Map<string, string>();
function safeFrameScript(text: string): string {
  let safe = safeScripts.get(text);
  if (safe === undefined) { safe = safeScript(text); if (safeScripts.size < 8) safeScripts.set(text, safe); }
  return safe;
}

/**
 * Inline `onerror="fn(this)"` handlers in the widget's HTML can fire (e.g. `<img src="">`) before the widget's script at
 * the end of <body> has defined `fn`. Hold those error events until the script has run, then replay them, so the
 * handler finds its function (StreamElements widgets rely on this).
 */
const HOLD_ERRORS = "(function(){var held=[],hold=function(e){var t=e.target;if(t&&t.nodeType===1&&t.hasAttribute('onerror')){e.stopImmediatePropagation();"
  + "for(var i=0;i<held.length;i++)if(held[i][0]===t)return;held.push([t,t.getAttribute('src')]);}};"
  + "addEventListener('error',hold,true);Object.defineProperty(window,'__dimaReleaseErrors',{configurable:true,value:function(){removeEventListener('error',hold,true);"
  + "delete window.__dimaReleaseErrors;held.splice(0).forEach(function(h){var t=h[0];"
  // Replayed once, only while the element is still in the page with the same source and an onerror handler.
  + "if(t.isConnected&&t.getAttribute('src')===h[1]&&typeof t.onerror==='function')t.dispatchEvent(new Event('error'));});}});})();";
const RELEASE_ERRORS = 'window.__dimaReleaseErrors&&window.__dimaReleaseErrors();';

// Settings edits reuse the media map. Keep only the most recent rewritten source for that map,
// before any field values or per-run data are inserted. A code edit replaces it.
type Parts = Pick<WidgetBundle, 'html' | 'css' | 'js'>;
const prepared = new WeakMap<WidgetBundle['media'], { source: Parts; output: Parts }>();
function frameParts({ html, css, js, media }: WidgetBundle): Parts {
  const last = prepared.get(media);
  if (last && last.source.html === html && last.source.css === css && last.source.js === js) return last.output;
  const output = { html: rewriteMedia(html, media), css: rewriteMedia(css, media), js: rewriteMedia(js, media) };
  prepared.set(media, { source: { html, css, js }, output });
  return output;
}

/**
 * The sandboxed frame's document: base style, Dima SDK, then (StreamElements engine) jQuery and the SE layer,
 * then the widget's CSS, HTML and a classic, non-strict script at the end of <body>.
 */
export function buildFrameDocument(bundle: WidgetBundle, values: JsonObject, scripts: FrameScripts, boot: FrameBoot): string {
  const se = bundle.engine === 'streamelements';
  const fields = rewriteValues(values, bundle.media);
  const parts = frameParts(bundle);
  const css = substitute(parts.css, fields), html = substitute(parts.html, fields), js = se ? substitute(parts.js, fields) : parts.js;
  const bootJson = JSON.stringify({ exec: boot.exec, fields, mode: boot.mode }).replace(/</g, '\\u003c');
  const restricted = bundle.network === 'restricted';
  const policy = (restricted ? restrictedPolicy(boot) : "object-src 'none'; form-action 'none'").replace(/"/g, '');
  return '<!doctype html><html><head><meta charset="utf-8"><meta name="referrer" content="no-referrer">'
    + `<meta http-equiv="Content-Security-Policy" content="${policy}">`
    // DNS hints can leak data through host names (explicit dns-prefetch/preconnect links may still resolve).
    + (restricted ? '<meta http-equiv="x-dns-prefetch-control" content="off">' : '')
    + `<base href="${boot.origin.replace(/"/g, '')}/">`
    + (restricted ? `<script>${RESTRICT}</script>` : '')
    + '<style>html,body{margin:0;padding:0;background:transparent;overflow:hidden;width:100%;height:100%}</style>'
    + `<script>(${safeFrameScript(scripts.sdk)})(window, ${bootJson});</script><script>${HOLD_ERRORS}</script>`
    + (se ? `<script>${safeFrameScript(scripts.jquery)}</script><script>${safeFrameScript(scripts.shim)}</script>` : '')
    + `<style>${safeStyle(css)}</style></head><body>${html}`
    + `<script>${safeScript(js)}\n</script><script>${RELEASE_ERRORS}</script></body></html>`;
}
