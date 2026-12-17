import { FEATURED_VOICES, isStandardGender, resolveKokoroVoice, resolveStandardVoice, type StandardLanguage } from "../../utils/tts/kokoro_voices.util.js";
import { AdminSchema } from "../../schemas/admin.schema.js";
import { hasGlobalChannelOwnerAccess } from "../../middleware/admin.middleware.js";

/**
 * Bits amounts streamers can pick. Each is sold through the Twitch catalog SKU `bits<amount>` (bits5 … bits10000):
 * the SKU names only the amount, so product wording and UI can change without new SKUs. 186 products in total;
 * Twitch allows 250, 1–10,000 Bits each, and products can't be deleted, only added.
 * Keep in sync with ops/dimafx-bits-products.mjs, which creates exactly these products in Twitch.
 */
export const DIMAFX_BITS_TIER_BANDS: ReadonlyArray<{ from: number; to: number; step: number }> = [
  { from: 5, to: 100, step: 5 },
  { from: 125, to: 1000, step: 25 },
  { from: 1050, to: 5000, step: 50 },
  { from: 5100, to: 10000, step: 100 },
];

export function dimafxBitsSku(amount: number): string {
  return `bits${amount}`;
}

function buildDefaultSkuMap(): Record<number, string> {
  const map: Record<number, string> = { 0: "free" };
  for (const band of DIMAFX_BITS_TIER_BANDS) {
    for (let amount = band.from; amount <= band.to; amount += band.step) map[amount] = dimafxBitsSku(amount);
  }
  return map;
}

const DEFAULT_SKU_MAP: Record<number, string> = buildDefaultSkuMap();

export type DimafxPurchaseAction = "use_now" | "save";
export type DimafxQuickPurchasePriority = "credits_first" | "bits_first";

/** Match playback's fixed-vs-viewer-text selection, including legacy configs. */
export function dimafxItemUsesViewerInput(item: { category?: string; tts?: { mode?: string } | null }): boolean {
  return item.category === "tts" && item.tts?.mode !== "fixed";
}

export interface DimafxViewerConfig {
  quickPurchasePriority: DimafxQuickPurchasePriority;
  quickPurchaseAction: DimafxPurchaseAction;
}

export function getDimafxSkuMap(): Record<number, string> {
  const rawMap = process.env.DIMAFX_SKU_MAP;
  if (!rawMap) {
    return DEFAULT_SKU_MAP;
  }

  try {
    const parsed = JSON.parse(rawMap) as Record<string, unknown>;
    const normalized: Record<number, string> = {};
    for (const [price, sku] of Object.entries(parsed)) {
      const numericPrice = Number(price);
      if (
        Number.isFinite(numericPrice) &&
        numericPrice >= 0 &&
        typeof sku === "string" &&
        sku.trim()
      ) {
        normalized[numericPrice] = sku.trim();
      }
    }

    return Object.keys(normalized).length > 0 ? normalized : DEFAULT_SKU_MAP;
  } catch (error) {
    console.error("Invalid DIMAFX_SKU_MAP, using defaults:", {
      error: error instanceof Error ? error.message : String(error),
      timestamp: new Date().toISOString(),
    });
    return DEFAULT_SKU_MAP;
  }
}

export function getDimafxSkuForBitsPrice(bitsPrice: number): string | null {
  return getDimafxSkuMap()[bitsPrice] || null;
}

/** An item's SKU follows its Bits amount; the SKU stored on older items (e.g. "dimafx_bits_5") is only a fallback. */
export function dimafxSkuForItem(item: { bitsPrice: number; sku?: string | null }): string {
  return getDimafxSkuForBitsPrice(Number(item.bitsPrice)) || String(item.sku || "");
}

export function getAllowedDimafxBitPrices(): number[] {
  return Object.keys(getDimafxSkuMap())
    .map(Number)
    .sort((a, b) => a - b);
}

export async function hasDimafxPermission(
  requesterID: string,
  channelID: string,
  requiredPermissions: string[],
): Promise<boolean> {
  if (requesterID === channelID) {
    return true;
  }

  if (await hasGlobalChannelOwnerAccess(requesterID, channelID)) {
    return true;
  }

  const permissionsToCheck = ["*", "dimafx:all", ...requiredPermissions];
  const admin = await AdminSchema.findOne({
    channelID,
    adminID: requesterID,
    actived: true,
    permissions: { $in: permissionsToCheck },
  }).lean();

  return Boolean(admin);
}

export function normalizeDimafxPurchaseAction(
  value: unknown,
): DimafxPurchaseAction {
  return value === "save" ? "save" : "use_now";
}

export function normalizeDimafxViewerConfig(
  incoming: {
    quickPurchasePriority?: unknown;
    quickPurchaseAction?: unknown;
  },
  current: DimafxViewerConfig,
): DimafxViewerConfig {
  return {
    quickPurchasePriority:
      incoming.quickPurchasePriority === "bits_first"
        ? "bits_first"
        : incoming.quickPurchasePriority === "credits_first"
          ? "credits_first"
          : current.quickPurchasePriority,
    quickPurchaseAction:
      incoming.quickPurchaseAction === "save"
        ? "save"
        : incoming.quickPurchaseAction === "use_now"
          ? "use_now"
          : current.quickPurchaseAction,
  };
}

export function selectRedeemCandidate<
  T extends {
    channelExtensionItemID: unknown;
    quantity: number;
    acquiredAt: Date | string;
  },
>(items: T[], itemID: string): T | null {
  const candidates = items
    .filter(
      (item) =>
        String(item.channelExtensionItemID) === itemID &&
        Number(item.quantity || 0) > 0,
    )
    .sort(
      (a, b) =>
        new Date(b.acquiredAt).getTime() - new Date(a.acquiredAt).getTime(),
    );

  return candidates[0] || null;
}

export const DIMAFX_TTS_FIXED_TEXT_MAX = 500;
export const DIMAFX_TTS_VIEWER_TEXT_MAX = 500;
export function dimafxTextLimit(tts?: {maxChars?: number} | null): number {
  const limit = tts?.maxChars;
  return limit && Number.isInteger(limit) && limit >= 1 && limit <= DIMAFX_TTS_VIEWER_TEXT_MAX ? limit : 280;
}

/** Former Piper voices an item may still store; they are read as the Standard voice that replaced them. */
const LEGACY_PIPER_VOICES = new Set(["en_us-ryan-medium", "es_mx-ald-medium"]);

/**
 * An item's voice: '' (the channel's Standard voice), 'female' / 'male' (that featured Standard voice in
 * the item language, so a language change follows), a Standard voice id, a former Piper voice, or a Fish reference.
 * Syntax only. The dashboard checks channel permission and catalog access before accepting a new paid choice.
 */
export function isValidDimafxTtsVoice(value: unknown): value is string {
  if (typeof value !== "string") return false;
  const voice = value.trim().toLowerCase();
  return isStandardGender(voice) || !!resolveKokoroVoice(voice) || LEGACY_PIPER_VOICES.has(voice) || /^fish:[a-f0-9]{32}$/.test(voice);
}

/** The Standard voice an item speaks with, or null for the channel's own voice. */
export function resolveDimafxVoice(value: unknown, language: StandardLanguage): string | null {
  const voice = typeof value === "string" ? value.trim().toLowerCase() : "";
  if (!voice) return null;
  if (isStandardGender(voice)) return FEATURED_VOICES[language][voice];
  return resolveStandardVoice(voice, language);
}

/**
 * Normalizes the broadcaster-authored TTS config for a DimaFX item.
 * Returns null when the incoming value is not an object (callers decide
 * whether TTS config is required). Throws Error with a user-safe message
 * when fields are invalid.
 */
export function normalizeDimafxTtsConfig(
  value: unknown,
  defaultMax = DIMAFX_TTS_VIEWER_TEXT_MAX,
): import("../../schemas/channel_extension_item.schema.js").ChannelExtensionItemTtsConfig | null {
  if (value === undefined || value === null) {
    return null;
  }
  if (typeof value !== "object") {
    throw new Error("Invalid TTS configuration");
  }

  const input = value as Record<string, unknown>;
  const mode = input.mode === "fixed" ? "fixed" : "custom";
  const language = input.language === "es" ? "es" : "en";

  const text = typeof input.text === "string" ? input.text.trim().replace(/\s+/g, " ") : "";
  if (mode === "fixed" && !text) {
    throw new Error("Fixed TTS items require text");
  }
  if (text.length > DIMAFX_TTS_FIXED_TEXT_MAX) {
    throw new Error(`TTS text must be ${DIMAFX_TTS_FIXED_TEXT_MAX} characters or fewer`);
  }

  const voice = typeof input.voice === "string" ? input.voice.trim().toLowerCase() : "";
  if (voice && !isValidDimafxTtsVoice(voice)) {
    throw new Error("Invalid TTS voice");
  }

  const maxChars = input.maxChars === undefined ? defaultMax : input.maxChars;
  if (typeof maxChars !== 'number' || !Number.isInteger(maxChars) || maxChars < 1 || maxChars > DIMAFX_TTS_VIEWER_TEXT_MAX) {
    throw new Error("Message limit must be a whole number from 1 to 500");
  }
  return { mode, text, voice, language, maxChars };
}

/**
 * Sanitizes viewer-supplied TTS text at purchase time: trims, collapses
 * whitespace and strips links. Keep one overflow character so callers reject rather than shorten a message. Returns the cleaned
 * text (possibly empty — callers decide whether empty is acceptable).
 */
export function sanitizeDimafxViewerTtsText(value: unknown): string {
  if (typeof value !== "string") {
    return "";
  }
  // NFKC + removing format characters (zero-width joiners etc.) so moderation judges exactly what TTS will speak.
  return value
    .normalize("NFKC")
    .replace(/\p{Cf}/gu, "")
    .replace(/https?:\/\/\S+|www\.\S+/gi, " ")
    .replace(/\s+/g, " ")
    .trim()
    .slice(0, DIMAFX_TTS_VIEWER_TEXT_MAX + 1);
}
