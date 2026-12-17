// DimaFX viewer storefront runtime, shared by panel.html (Twitch panel) and mobile.html.
let products = [];
let inventory = null;
let identityShared = false;
let authToken = null;
let authorizationVersion = 0;
let channelID = null;
let channelName = "";
let currentFilter = "all";
let searchQuery = "";
let selectedItem = null;
let selectedAction = "use_now";
let pendingBitsPurchase = null;
let actionInFlight = false;
let isPlaying = false;
let previewPlayer = null;
let playInterval = null;
let overlayConnected = false;
let overlayChecked = false;
let overlayStatusTimer = null;
let overlayStatusRequest = null;
let loadFailed = false;
let confirmingCreditsFor = null;
let confirmTimer = null;
let drawerReturnFocus = null;
let drawerReturnTarget = null;
let thumbObserver = null;
let bitsEnabled = false;
// SKU -> Bits amount from Twitch's catalog, when Twitch returns one (it doesn't in the legacy rig or very old apps).
let bitsCatalog = null;
// Where Twitch's catalog stands when getProducts exists: "loading" (no answer yet), "ready" (bitsCatalog holds it) or
// "failed" (rejected, empty or no answer in time; retried). Without getProducts there is no catalog to wait for.
let bitsCatalogState = "loading";
let catalogSeq = 0;
let catalogApplied = 0;
let catalogWaiting = 0;
let catalogAttempt = 0;
let catalogRetryTimer = null;
// A Bits checkout Twitch hasn't answered yet stops holding the panel after a while (see armCheckoutWatchdog).
let checkoutWatchdog = null;
// A Bits checkout whose checks finished after the tap's user activation ran out: the next tap opens Twitch's window.
let bitsContinuation = null;
let drawerVersion = 0;
// Checkouts the panel stopped waiting for; a late answer from Twitch may still be for one of them.
let releasedCheckouts = [];
let viewerLoggedIn = true;
let viewerOpaqueID = "";
let panelVisible = true;
let pendingRetryTimer = null;
// Pending paid completions: memory copy (storage can be blocked), the next retry, the running resume, keys being sent.
let pendingMemory = [];
let pendingStorageOk = true;
let pendingRetryAt = 0;
let pendingResume = null;
let pendingResumeAgain = false;
const pendingInFlight = new Set();
// Ties receipts completed while logged out to this page, so only the account that logs in here adopts them.
const PAGE_SESSION = Math.random().toString(36).slice(2);
// The current authorization's /me + items load; paid completions wait for it instead of failing mid-refresh.
let identityReady = Promise.resolve();
// A custom-voice draft hidden while identity is re-checked comes back when the same sheet can show it again, for the
// same channel and viewer only.
let draftStash = null;
// Each custom voice item sets its own longest message (tts.maxChars, a whole number 1–500); items saved before that
// field existed keep the old fixed 280. The panel never shortens a typed message itself: an over-long one (the limit
// went down while it was typed or stashed) stays as it is, says how much to cut and can't be used until it fits.
const TTS_MAX_CHARS_LEGACY = 280;
const TTS_MAX_CHARS_CAP = 500;
// A lower limit the server answered with (400 TTS_TOO_LONG + maxChars) for an item whose list entry is older:
// itemID -> limit, until a new list changes that item's limit.
const serverTtsLimits = new Map();
// The limit the open sheet last drew, so a change while it is open is announced once.
let drawnTtsLimit = null;
// What the last limit change announced, so a new amount announced with it keeps both in one message.
let ttsLimitNotice = "";
// "channel|viewer" whose store load finished; a new authorization for the same pair refreshes in place (reloadStore).
let storeLoadedFor = null;
// Same-viewer re-authorization: identity is cleared (fail closed: Twitch keeps the opaque ID when a viewer revokes the
// ID share) while the page keeps drawing what it drew before (identityShown) until this token's /me answers.
// identityRedrawn: something was drawn from the cleared state meanwhile, so the answer must be drawn too.
let identityPending = false;
let identityShown = null;
let identityRedrawn = false;
let walletTicks = 0;
let lastAudibleVolume = 60;
// The exact text the moderation check refused, so the sheet can say why until the viewer edits it.
let blockedTtsText = null;
const PREVIEW_VOLUME_KEY = "dimafx-preview-volume";
// Server pauses (meta.cooldowns): "scope|channel|viewer" (item pauses: "item|channel|viewer|itemID") -> { start, end,
// arrived } on the monotonic clock (performance.now()); arrived: the answer order number it was written at (0: restored).
const cooldowns = new Map();
let cooldownTicker = null;
// A redraw waiting for several answers in a row: { timer, before, ctx } (ctx: the channel and viewer it was for).
let cooldownRender = null;
// What was announced as started, for one channel and viewer (ctx); items: the item IDs whose own pause was announced.
const cooldownAnnounced = { ctx: "", play: false, tts: false, free: false, items: new Set() };
// Answer order: each request takes a number when sent, each written pause one when its answer is applied.
// cooldownAuthority: pause key -> number of the complete status request that last decided it (kept, shortened or
// removed), so an answer sent before that request can't bring back what it removed or shortened.
let cooldownClock = 0;
const cooldownInflight = new Set();
const cooldownAuthority = new Map();
// The custom voice message that last passed the server check, for this channel and viewer.
let lastPreflight = null;
// Item list revision: the one shown, and the newest the overlay check reported.
let itemsRev = null;
let itemsRevSeen = null;
let itemsRefreshing = null;
let itemsRefreshForced = false;
// The sheet (drawerVersion) whose item's amount changed while it was open.
let amountNotice = -1;
// How the last Bits checkout ended without a play (cancelled, Twitch error, no answer), for that item's sheet only.
let checkoutNotice = null;
const COOLDOWN_KEY = "dimafx-cooldowns";
// "free" is the viewer pause the server marks freeOnly: it stops only free items and saved copies that cost nothing.
const COOLDOWN_SCOPES = ["viewer", "channel", "tts", "item", "free"];
// Pauses that stop plays: "item" only for its own item.
const PLAY_SCOPES = ["channel", "viewer", "item"];
// Pauses a complete status answer (meta.cooldownsComplete) lists in full; the message check's "tts" pause is not one.
const SNAPSHOT_SCOPES = ["channel", "viewer", "free", "item"];
const COOLDOWN_MAX_MS = 6 * 3600000;

// Twitch serves hosted extension files from <client-id>.ext-twitch.tv, which has no API, so every view calls the
// extension backend (dimafx-server, routes under /v1) by its public address. Only a loopback copy (local test,
// checks) uses its own same-origin /api proxy. ops/dimafx-hosted-zip.py refuses a bundle without this exact address.
const EBS_API = "https://dimafx.domdimabot.com/v1";
function apiBaseFor(location) {
  return /^(localhost|127(\.\d{1,3}){3}|\[::1\])$/.test(location.hostname) ? `${location.origin}/api/v1` : EBS_API;
}
const API_BASE = apiBaseFor(window.location);
const PENDING_BITS_KEY = "dimafx-pending-bits";
// Unanswered paid completions kept on this device (the server accepts a signed receipt for 30 days).
const PENDING_MAX = 50;
const PENDING_MAX_AGE_MS = 30 * 86400000;
// A completion this panel didn't start (another open copy of DimaFX did) waits so that copy can send it with its item.
const ORPHAN_DELAY_MS = 60000;
const NEW_ITEM_MS = 14 * 24 * 60 * 60 * 1000;
const SEARCH_MIN_ITEMS = 8;
const DEFAULT_CONFIG = { quickPurchasePriority: "credits_first", quickPurchaseAction: "use_now" };
// getProducts can stay pending (or answer an empty list) when asked too early; after this it is asked again.
const CATALOG_TIMEOUT_MS = 8000;
const CATALOG_RETRY_MS = [3000, 10000, 30000];
// Twitch answers useBits with onTransactionComplete or onTransactionCancelled. When neither comes, the panel stops
// waiting after this long; a late answer still plays that checkout's own item, never another one.
const CHECKOUT_QUIET_MS = 15000;
// How long a finished preflight lets the next tap go straight to Twitch's Bits window.
const CONTINUATION_MS = 30000;
// How long a checkout the panel stopped waiting for can still be the one a Twitch answer belongs to.
const RELEASED_MATCH_MS = 10 * 60000;

// ---------- i18n (Twitch passes ?language=xx to extension views) ----------

const STRINGS = {
  en: {
    "status.checkingShort": "Checking…",
    "status.checking": "Checking the stream overlay…",
    "status.readyShort": "On stream",
    "status.offlineShort": "Paused",
    "status.ready": "Plays on stream for everyone, instantly.",
    "status.offline": "Paused: {channel}'s overlay is offline. No Bits will be used.",
    "status.noBits": "Bits aren't turned on for this channel, so only free items and credits work.",
    "status.loggedOut": "Log in to Twitch to play items on stream.",
    "store.title": "Play something on {channel}'s stream",
    "store.titleGeneric": "Play something on stream",
    "store.searchLabel": "Search items",
    "store.search": "Search",
    "store.filters": "Filter by type",
    "store.emptyTitle": "Nothing here yet",
    "store.emptyDesc": "The streamer hasn't added any items.",
    "store.noMatchTitle": "No matches",
    "store.noMatchDesc": "Try another word or type.",
    "store.loadFailedTitle": "Couldn't load the items",
    "store.loadFailedDesc": "Check your connection and try again.",
    "store.retry": "Try again",
    "filter.all": "All",
    "type.video": "Video",
    "type.gif": "GIF",
    "type.audio": "Sound",
    "type.tts": "Voice",
    "filter.video": "Videos",
    "filter.gif": "GIFs",
    "filter.audio": "Sounds",
    "filter.tts": "Voice",
    "tile.new": "New",
    "tile.owned": "{count} saved",
    "tile.open": "Preview {name}",
    "tile.offline": "Paused",
    "tile.free": "Play free",
    "tile.saveFree": "Save free",
    "tile.credits": "{price} credits",
    "tile.confirmCredits": "Use {price}?",
    "tile.yourText": "Type your own message",
    "tile.bitsOff": "Bits off",
    "tile.login": "Log in",
    "custom.needsIdentity": "Share your Twitch ID to send custom text or other content. You can still play items chosen by the streamer.",
    "price.bits": "{price} Bits",
    "price.free": "Free",
    "nav.label": "DimaFX sections",
    "nav.store": "Effects",
    "nav.saved": "Saved",
    "nav.settings": "Settings",
    "saved.title": "Your saved items",
    "saved.sub": "Already yours. Play them on stream whenever you want.",
    "saved.play": "Play",
    "saved.playAria": "Play {name} on stream",
    "saved.count": "{count} saved",
    "saved.emptyTitle": "Nothing saved yet",
    "saved.emptyDesc": "Pick \"Save for later\" on an item to keep it here.",
    "saved.browse": "See all effects",
    "share.title": "Share your Twitch ID to unlock more",
    "share.desc": "Save items for later, use credits, and get credits back if something can't play.",
    "share.button": "Share Twitch ID",
    "settings.title": "Settings",
    "settings.volume": "Preview volume",
    "settings.volumeNote": "Only for previews in this panel, and off until you turn it up. The stream uses the streamer's volume.",
    "settings.quickTitle": "Quick button on each item",
    "settings.quickPay": "It uses",
    "settings.creditsFirst": "Credits first",
    "settings.bitsFirst": "Bits first",
    "settings.quickDo": "When you tap it",
    "settings.playNow": "Play now",
    "settings.save": "Save for later",
    "settings.quickNeedsId": "Share your Twitch ID to change these.",
    "settings.creditsTitle": "What are credits?",
    "settings.creditsNote": "If something you used Bits on can't play, you get credits for this channel to play another item here.",
    "sheet.preview": "Preview",
    "sheet.close": "Close",
    "sheet.ttsLabel": "Your message",
    "sheet.ttsPlaceholder": "Type what the voice will say on stream…",
    "sheet.fixedTts": "Says:",
    "sheet.actionLabel": "What happens",
    "sheet.playNow": "Play now",
    "sheet.save": "Save for later",
    "sheet.buyBits": "Play now · {price} Bits",
    "sheet.saveBits": "Save · {price} Bits",
    "sheet.buyCredits": "Use {price} of your {balance} credits",
    "sheet.playFree": "Play it now · free",
    "sheet.saveFree": "Save it · free",
    "sheet.willPlay": "Plays on {channel}'s stream for everyone as soon as Twitch confirms.",
    "sheet.willSave": "Goes to your Saved tab. Play it on stream any time.",
    "sheet.needText": "Type a message above first.",
    "sheet.shortenText": "Shorten your message above to play it.",
    "tts.countOne": "{count} of 1 character",
    "tts.tooLongOne": "Your message is 1 character too long. This item takes up to {max}.",
    "tts.limitChangedOne": "This item now takes up to 1 character.",
    "error.ttsTooLongMaxOne": "This item now takes up to 1 character. Shorten your message and try again.",
    "tts.count": "{count} of {max} characters",
    "tts.tooLong": "Your message is {over} characters too long. This item takes up to {max}.",
    "tts.limitChanged": "This item now takes messages up to {max} characters.",
    "toast.messageTooLong": "Message too long",
    "error.ttsTooLong": "Your message is longer than this item takes now. Shorten it and try again.",
    "error.ttsTooLongMax": "This item now takes messages up to {max} characters. Shorten yours and try again.",
    "sheet.trust": "If it can't play, you get it back as credits.",
    "sheet.shareForMore": "to save items, use credits and get credits back if something fails.",
    "sheet.shareLink": "Share your Twitch ID",
    "sheet.offline": "Paused while {channel}'s overlay is offline. No Bits will be used.",
    "sheet.bitsOff": "Bits aren't available for this item on this channel right now.",
    "sheet.loginNeeded": "Log in to Twitch to use this.",
    "toast.preview": "Preview mode",
    "toast.previewDesc": "Open inside Twitch to load the items.",
    "toast.unavailable": "DimaFX unavailable",
    "toast.loadFailed": "Unable to load the items.",
    "toast.triggered": "On its way!",
    "toast.triggeredDesc": "{name} is queued on stream.",
    "toast.saved": "Saved",
    "toast.savedDesc": "{name} is in your Saved tab.",
    "toast.purchaseIssue": "Something went wrong",
    "toast.pendingTitle": "Still confirming",
    "toast.pendingDesc": "{name}: your Bits went through. DimaFX keeps retrying while this panel is open, and again the next time you open it here.",
    "toast.bitsUnavailable": "Bits unavailable",
    "toast.bitsOnlyTwitch": "Bits only work inside Twitch.",
    "bits.checking": "Checking Bits with Twitch…",
    "bits.ready": "Bits are ready for this item.",
    "bits.noWindow": "Twitch couldn't open the Bits window. Try again in a moment.",
    "bits.tapAgain": "All set. Tap the Bits button again to open Twitch's Bits window.",
    "toast.checkoutQuiet": "No answer from Twitch yet",
    "toast.checkoutQuietDesc": "If Twitch's Bits window is open, finish there. If Twitch confirms later, your item still goes through.",
    "toast.checkoutQuietMobile": "If Twitch's Bits window is open, finish there. If Twitch confirms later, your item still goes through. If this keeps happening, check for a Twitch app update.",
    "checkout.waiting": "Waiting for Twitch…",
    "checkout.cancelled": "Twitch cancelled the request. If no window appeared, try the panel on desktop.",
    "checkout.cancelledTitle": "Bits request cancelled",
    "checkout.error": "Twitch reported a problem with the Bits window. If Twitch confirms later, your item still goes through.",
    "checkout.errorTitle": "Twitch problem",
    "error.receipt": "DimaFX couldn't verify Twitch's confirmation. If your Bits balance changed, contact Twitch Support.",
    "toast.messageRequired": "Message required",
    "toast.messageRequiredDesc": "Type the message to speak on stream first.",
    "toast.creditsFailed": "Couldn't use credits",
    "toast.redeemFailed": "Couldn't play it",
    "toast.previewUnavailable": "No preview",
    "toast.previewTts": "Voice items are spoken on stream, so there's no preview.",
    "toast.previewNone": "This item has no preview.",
    "toast.previewBlocked": "Preview blocked",
    "toast.previewBlockedDesc": "Tap again or allow audio for this page.",
    "toast.credits": "Your credits",
    "toast.creditsDesc": "{balance} credits to use on this channel.",
    "toast.prefsSaved": "Saved",
    "toast.prefsSavedDesc": "Your quick button was updated.",
    "toast.saveFailed": "Couldn't save",
    "toast.identity": "Twitch ID needed",
    "toast.identityDesc": "Share your Twitch ID to change this.",
    "error.offline": "Paused while the overlay is offline.",
    "error.identity": "Share your Twitch ID to do this.",
    "error.retry": "Couldn't reach DimaFX. Try again in a moment.",
    "error.unavailable": "This item isn't available right now.",
    "tile.ownedOne": "1 saved",
    "saved.countOne": "1 saved",
    "settings.volumeOff": "Off",
    "sheet.soundOn": "Turn preview sound on",
    "sheet.soundOff": "Turn preview sound off",
    "toast.muted": "Sound is off",
    "toast.mutedDesc": "Tap the speaker to hear previews.",
    "toast.madeGood": "Couldn't play it",
    "toast.madeGoodCredits": "{name} couldn't play, so you got {credits} credits back for this channel.",
    "toast.madeGoodSaved": "{name} couldn't play, so it's in your Saved tab to play later.",
    "toast.creditsBack": "{name} couldn't play, so your {credits} credits are back.",
    "toast.restoredDesc": "{name} couldn't play, so it's back in your Saved tab.",
    "toast.confirmed": "Confirmed",
    "toast.confirmedDesc": "{name} went through.",
    "toast.unconfirmed": "Not confirmed yet",
    "toast.creditsUnconfirmed": "{name}: if it doesn't play, your credits come back on their own.",
    "toast.savedUnconfirmed": "{name}: if it doesn't play, it goes back to your Saved tab on its own.",
    "error.noCredits": "You don't have enough credits for this.",
    "pending.unknownName": "Your Bits item",
    "tts.blocked": "This message can't be played on stream. Try saying it another way.",
    "tts.unavailable": "Voice messages are paused for a moment. Try again soon.",
    "tts.note": "Messages are checked automatically before they play, and your Twitch name is shown on stream with it.",
    "error.slowDown": "Too many tries. Wait a moment and try again.",
    "toast.blockedTitle": "Message not played",
    "toast.blockedCredits": "{name}: your message couldn't be played on stream, so you got {credits} credits back.",
    "cooldown.wait": "Wait {seconds}s",
    "cooldown.secs": "{seconds}s",
    "cooldown.waitLong": "Wait {time}",
    "time.second": "1 second",
    "time.seconds": "{count} seconds",
    "cooldown.channel": "Short pause between plays on {channel}'s stream.",
    "cooldown.viewer": "Short pause before your next play.",
    "cooldown.tts": "Short pause before you can send another voice message.",
    "cooldown.item": "Short pause before {name} can play again.",
    "cooldown.free": "Short pause between free plays.",
    "cooldown.startPlay": "Wait {time} before playing anything else.",
    "cooldown.startTts": "Wait {time} before sending another voice message.",
    "cooldown.startItem": "Wait {time} before playing {name} again.",
    "cooldown.startFree": "Wait {time} before playing another free item.",
    "cooldown.endPlay": "You can play items again.",
    "cooldown.endPlayOthers": "You can play other items again.",
    "cooldown.endItem": "You can play {name} again.",
    "cooldown.endFree": "You can play free items again.",
    "cooldown.endTts": "You can send a voice message again.",
    "error.cooldown": "Wait until the button fills up, then try again.",
    "error.priceChanged": "The amount changed. Check it again.",
    "error.queueFull": "The stream's queue is full right now. Try again in a moment.",
    "error.savedLimit": "You've saved as many free items as you can. Play one from your Saved tab first.",
    "sheet.amountChanged": "The amount for this item changed. It's now {amount}. Check it before you play.",
    "sheet.amountChangedShort": "The amount changed. Check it before you play.",
    "toast.amountChanged": "Amount changed",
    "toast.goneTitle": "Not available",
    "store.itemGone": "{name} isn't available anymore.",
  },
  es: {
    "status.checkingShort": "Revisando…",
    "status.checking": "Revisando el overlay del stream…",
    "status.readyShort": "En el stream",
    "status.offlineShort": "En pausa",
    "status.ready": "Se reproduce en el stream para todos, al instante.",
    "status.offline": "En pausa: el overlay de {channel} está desconectado. No se usarán tus Bits.",
    "status.noBits": "Este canal no tiene los Bits activados, así que solo funcionan los artículos gratis y los créditos.",
    "status.loggedOut": "Inicia sesión en Twitch para reproducir artículos en el stream.",
    "store.title": "Haz que pase algo en el stream de {channel}",
    "store.titleGeneric": "Haz que pase algo en el stream",
    "store.searchLabel": "Buscar artículos",
    "store.search": "Buscar",
    "store.filters": "Filtrar por tipo",
    "store.emptyTitle": "Todavía no hay nada aquí",
    "store.emptyDesc": "El streamer todavía no ha agregado artículos.",
    "store.noMatchTitle": "Sin resultados",
    "store.noMatchDesc": "Prueba otra palabra u otro tipo.",
    "store.loadFailedTitle": "No se pudieron cargar los artículos",
    "store.loadFailedDesc": "Revisa tu conexión e inténtalo de nuevo.",
    "store.retry": "Intentar de nuevo",
    "filter.all": "Todo",
    "type.video": "Video",
    "type.gif": "GIF",
    "type.audio": "Sonido",
    "type.tts": "Voz",
    "filter.video": "Videos",
    "filter.gif": "GIFs",
    "filter.audio": "Sonidos",
    "filter.tts": "Voz",
    "tile.new": "Nuevo",
    "tile.owned": "{count} guardados",
    "tile.open": "Ver {name}",
    "tile.offline": "En pausa",
    "tile.free": "Gratis",
    "tile.saveFree": "Guardar gratis",
    "tile.credits": "{price} créditos",
    "tile.confirmCredits": "¿Usar {price}?",
    "tile.yourText": "Escribe tu propio mensaje",
    "tile.bitsOff": "Sin Bits",
    "tile.login": "Inicia sesión",
    "custom.needsIdentity": "Comparte tu ID de Twitch para enviar texto u otro contenido propio. Puedes seguir usando los artículos elegidos por el streamer.",
    "price.bits": "{price} Bits",
    "price.free": "Gratis",
    "nav.label": "Secciones de DimaFX",
    "nav.store": "Efectos",
    "nav.saved": "Guardados",
    "nav.settings": "Configuración",
    "saved.title": "Tus artículos guardados",
    "saved.sub": "Ya son tuyos. Úsalos en el stream cuando quieras.",
    "saved.play": "Usar",
    "saved.playAria": "Usar {name} en el stream",
    "saved.count": "{count} guardados",
    "saved.emptyTitle": "Todavía no tienes nada guardado",
    "saved.emptyDesc": "Elige \"Guardar para después\" en un artículo para tenerlo aquí.",
    "saved.browse": "Ver todos los efectos",
    "share.title": "Comparte tu ID de Twitch para desbloquear más",
    "share.desc": "Guarda artículos, usa créditos y recupera créditos si algo no se puede reproducir.",
    "share.button": "Compartir ID de Twitch",
    "settings.title": "Configuración",
    "settings.volume": "Volumen de vista previa",
    "settings.volumeNote": "Solo para las vistas previas de este panel, y apagado hasta que lo subas. El stream usa el volumen del streamer.",
    "settings.quickTitle": "Botón rápido de cada artículo",
    "settings.quickPay": "Usa",
    "settings.creditsFirst": "Créditos primero",
    "settings.bitsFirst": "Bits primero",
    "settings.quickDo": "Al tocarlo",
    "settings.playNow": "Usar ahora",
    "settings.save": "Guardar para después",
    "settings.quickNeedsId": "Comparte tu ID de Twitch para cambiar esto.",
    "settings.creditsTitle": "¿Qué son los créditos?",
    "settings.creditsNote": "Si algo en lo que usaste Bits no se puede reproducir, recibes créditos de este canal para usar otro artículo aquí.",
    "sheet.preview": "Vista previa",
    "sheet.close": "Cerrar",
    "sheet.ttsLabel": "Tu mensaje",
    "sheet.ttsPlaceholder": "Escribe lo que dirá la voz en el stream…",
    "sheet.fixedTts": "Dice:",
    "sheet.actionLabel": "Qué pasa",
    "sheet.playNow": "Usar ahora",
    "sheet.save": "Guardar para después",
    "sheet.buyBits": "Usar ahora · {price} Bits",
    "sheet.saveBits": "Guardar · {price} Bits",
    "sheet.buyCredits": "Usar {price} de tus {balance} créditos",
    "sheet.playFree": "Usar ahora · gratis",
    "sheet.saveFree": "Guardar · gratis",
    "sheet.willPlay": "Se reproduce en el stream de {channel} para todos en cuanto Twitch lo confirme.",
    "sheet.willSave": "Va a tu pestaña Guardados. Úsalo en el stream cuando quieras.",
    "sheet.needText": "Primero escribe un mensaje arriba.",
    "sheet.shortenText": "Acorta tu mensaje de arriba para reproducirlo.",
    "tts.countOne": "{count} de 1 carácter",
    "tts.tooLongOne": "A tu mensaje le sobra 1 carácter. Este artículo acepta hasta {max}.",
    "tts.limitChangedOne": "Este artículo ahora acepta hasta 1 carácter.",
    "error.ttsTooLongMaxOne": "Este artículo ahora acepta hasta 1 carácter. Acorta tu mensaje e intenta de nuevo.",
    "tts.count": "{count} de {max} caracteres",
    "tts.tooLong": "A tu mensaje le sobran {over} caracteres. Este artículo acepta hasta {max}.",
    "tts.limitChanged": "Este artículo ahora acepta mensajes de hasta {max} caracteres.",
    "toast.messageTooLong": "Mensaje demasiado largo",
    "error.ttsTooLong": "Tu mensaje es más largo de lo que este artículo acepta ahora. Acórtalo e intenta de nuevo.",
    "error.ttsTooLongMax": "Este artículo ahora acepta mensajes de hasta {max} caracteres. Acorta el tuyo e intenta de nuevo.",
    "sheet.trust": "Si no se puede reproducir, lo recuperas como créditos.",
    "sheet.shareForMore": "para guardar artículos, usar créditos y recuperar créditos si algo falla.",
    "sheet.shareLink": "Comparte tu ID de Twitch",
    "sheet.offline": "En pausa mientras el overlay de {channel} está desconectado. No se usarán tus Bits.",
    "sheet.bitsOff": "Los Bits no están disponibles para este artículo en este canal por ahora.",
    "sheet.loginNeeded": "Inicia sesión en Twitch para usar esto.",
    "toast.preview": "Modo vista previa",
    "toast.previewDesc": "Ábrelo dentro de Twitch para cargar los artículos.",
    "toast.unavailable": "DimaFX no disponible",
    "toast.loadFailed": "No se pudieron cargar los artículos.",
    "toast.triggered": "¡En camino!",
    "toast.triggeredDesc": "{name} está en cola en el stream.",
    "toast.saved": "Guardado",
    "toast.savedDesc": "{name} está en tu pestaña Guardados.",
    "toast.purchaseIssue": "Algo salió mal",
    "toast.pendingTitle": "Confirmando…",
    "toast.pendingDesc": "{name}: tus Bits sí se usaron. DimaFX lo sigue intentando mientras este panel esté abierto, y otra vez la próxima vez que lo abras aquí.",
    "toast.bitsUnavailable": "Bits no disponibles",
    "toast.bitsOnlyTwitch": "Los Bits solo funcionan dentro de Twitch.",
    "bits.checking": "Revisando los Bits con Twitch…",
    "bits.ready": "Los Bits ya están listos para este artículo.",
    "bits.noWindow": "Twitch no pudo abrir la ventana de Bits. Inténtalo de nuevo en un momento.",
    "bits.tapAgain": "Listo. Toca otra vez el botón de Bits para abrir la ventana de Bits de Twitch.",
    "toast.checkoutQuiet": "Twitch todavía no responde",
    "toast.checkoutQuietDesc": "Si la ventana de Bits de Twitch está abierta, termina ahí. Si Twitch lo confirma después, tu artículo se manda igual.",
    "toast.checkoutQuietMobile": "Si la ventana de Bits de Twitch está abierta, termina ahí. Si Twitch lo confirma después, tu artículo se manda igual. Si sigue pasando, revisa si hay una actualización de Twitch.",
    "checkout.waiting": "Esperando a Twitch…",
    "checkout.cancelled": "Twitch canceló la solicitud. Si no se abrió la ventana, prueba el panel en tu computadora.",
    "checkout.cancelledTitle": "Solicitud de Bits cancelada",
    "checkout.error": "Twitch reportó un problema con la ventana de Bits. Si Twitch lo confirma después, tu artículo se manda igual.",
    "checkout.errorTitle": "Problema con Twitch",
    "error.receipt": "DimaFX no pudo verificar la confirmación de Twitch. Si cambió tu saldo de Bits, contacta a Soporte de Twitch.",
    "toast.messageRequired": "Falta el mensaje",
    "toast.messageRequiredDesc": "Escribe primero el mensaje que se dirá en el stream.",
    "toast.creditsFailed": "No se pudieron usar los créditos",
    "toast.redeemFailed": "No se pudo reproducir",
    "toast.previewUnavailable": "Sin vista previa",
    "toast.previewTts": "Los artículos de voz se dicen en el stream, así que no hay vista previa.",
    "toast.previewNone": "Este artículo no tiene vista previa.",
    "toast.previewBlocked": "Vista previa bloqueada",
    "toast.previewBlockedDesc": "Toca de nuevo o permite el audio en esta página.",
    "toast.credits": "Tus créditos",
    "toast.creditsDesc": "{balance} créditos para usar en este canal.",
    "toast.prefsSaved": "Guardado",
    "toast.prefsSavedDesc": "Se actualizó tu botón rápido.",
    "toast.saveFailed": "No se pudo guardar",
    "toast.identity": "Se necesita tu ID de Twitch",
    "toast.identityDesc": "Comparte tu ID de Twitch para cambiar esto.",
    "error.offline": "En pausa mientras el overlay está desconectado.",
    "error.identity": "Comparte tu ID de Twitch para hacer esto.",
    "error.retry": "No se pudo conectar con DimaFX. Inténtalo de nuevo en un momento.",
    "error.unavailable": "Este artículo no está disponible por ahora.",
    "tile.ownedOne": "1 guardado",
    "saved.countOne": "1 guardado",
    "settings.volumeOff": "Apagado",
    "sheet.soundOn": "Activar el sonido de la vista previa",
    "sheet.soundOff": "Desactivar el sonido de la vista previa",
    "toast.muted": "Sonido desactivado",
    "toast.mutedDesc": "Toca la bocina para escuchar las vistas previas.",
    "toast.madeGood": "No se pudo reproducir",
    "toast.madeGoodCredits": "{name} no se pudo reproducir, así que recuperaste {credits} créditos para este canal.",
    "toast.madeGoodSaved": "{name} no se pudo reproducir, así que está en tu pestaña Guardados para usarlo después.",
    "toast.creditsBack": "{name} no se pudo reproducir, así que tus {credits} créditos regresaron.",
    "toast.restoredDesc": "{name} no se pudo reproducir, así que regresó a tu pestaña Guardados.",
    "toast.confirmed": "Confirmado",
    "toast.confirmedDesc": "{name} quedó confirmado.",
    "toast.unconfirmed": "Todavía sin confirmar",
    "toast.creditsUnconfirmed": "{name}: si no se reproduce, tus créditos regresan solos.",
    "toast.savedUnconfirmed": "{name}: si no se reproduce, regresa solo a tu pestaña Guardados.",
    "error.noCredits": "No tienes suficientes créditos para esto.",
    "pending.unknownName": "Tu artículo con Bits",
    "tts.blocked": "Este mensaje no se puede reproducir en el stream. Intenta decirlo de otra forma.",
    "tts.unavailable": "Los mensajes de voz están en pausa un momento. Intenta de nuevo pronto.",
    "tts.note": "Los mensajes se revisan automáticamente antes de reproducirse, y tu nombre de Twitch aparece en el stream junto con el mensaje.",
    "error.slowDown": "Demasiados intentos. Espera un momento e inténtalo de nuevo.",
    "toast.blockedTitle": "Mensaje no reproducido",
    "toast.blockedCredits": "{name}: tu mensaje no se pudo reproducir en el stream, así que recuperaste {credits} créditos.",
    "cooldown.wait": "Espera {seconds} s",
    "cooldown.secs": "{seconds} s",
    "cooldown.waitLong": "Espera {time}",
    "time.second": "1 segundo",
    "time.seconds": "{count} segundos",
    "cooldown.channel": "Pausa corta entre reproducciones en el stream de {channel}.",
    "cooldown.viewer": "Pausa corta antes de tu siguiente reproducción.",
    "cooldown.tts": "Pausa corta antes de que puedas enviar otro mensaje de voz.",
    "cooldown.item": "Pausa corta antes de que {name} se pueda reproducir otra vez.",
    "cooldown.free": "Pausa corta entre reproducciones gratis.",
    "cooldown.startPlay": "Espera {time} antes de reproducir otra cosa.",
    "cooldown.startTts": "Espera {time} antes de enviar otro mensaje de voz.",
    "cooldown.startItem": "Espera {time} antes de reproducir {name} otra vez.",
    "cooldown.startFree": "Espera {time} antes de reproducir otro artículo gratis.",
    "cooldown.endPlay": "Ya puedes reproducir artículos otra vez.",
    "cooldown.endPlayOthers": "Ya puedes reproducir otros artículos.",
    "cooldown.endItem": "Ya puedes reproducir {name} otra vez.",
    "cooldown.endFree": "Ya puedes reproducir artículos gratis otra vez.",
    "cooldown.endTts": "Ya puedes enviar otro mensaje de voz.",
    "error.cooldown": "Espera a que se llene el botón y vuelve a intentarlo.",
    "error.priceChanged": "La cantidad cambió. Revísala otra vez.",
    "error.queueFull": "La fila del stream está llena ahorita. Inténtalo de nuevo en un momento.",
    "error.savedLimit": "Ya guardaste todos los artículos gratis que puedes. Reproduce uno de tu pestaña Guardados primero.",
    "sheet.amountChanged": "La cantidad de este artículo cambió. Ahora es {amount}. Revísala antes de reproducirlo.",
    "sheet.amountChangedShort": "La cantidad cambió. Revísala antes de reproducirlo.",
    "toast.amountChanged": "La cantidad cambió",
    "toast.goneTitle": "No disponible",
    "store.itemGone": "{name} ya no está disponible.",
  },
};

const LANG = (() => {
  const params = new URLSearchParams(window.location.search);
  const raw = (params.get("language") || params.get("locale") || navigator.language || "en").toLowerCase();
  return raw.startsWith("es") ? "es" : "en";
})();
const LOCALE = LANG === "es" ? "es-MX" : "en-US";

function t(key, vars = {}) {
  const template = STRINGS[LANG][key] ?? STRINGS.en[key] ?? key;
  return template.replace(/\{(\w+)\}/g, (_, name) => String(vars[name] ?? ""));
}

function channelLabel() {
  return channelName || (LANG === "es" ? "el streamer" : "the streamer");
}

function applyStaticStrings() {
  document.documentElement.lang = LANG === "es" ? "es-MX" : "en";
  document.querySelectorAll("[data-i18n]").forEach((el) => { el.textContent = t(el.dataset.i18n); });
  document.querySelectorAll("[data-i18n-placeholder]").forEach((el) => { el.placeholder = t(el.dataset.i18nPlaceholder); });
  document.querySelectorAll("[data-i18n-aria]").forEach((el) => { el.setAttribute("aria-label", t(el.dataset.i18nAria)); });
}

// ---------- Helpers ----------

function getEl(...ids) {
  for (const id of ids) {
    const el = document.getElementById(id);
    if (el) return el;
  }
  return null;
}

function escapeHtml(value) {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function formatNumber(value) {
  return Number(value || 0).toLocaleString(LOCALE);
}

function formatDuration(ms) {
  if (!ms) return "";
  const seconds = Math.max(1, Math.round(ms / 1000));
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
}

const GEM_SVG = '<svg class="fx-gem" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2 4 9l8 13 8-13-8-7Z"></path></svg>';
const PLAY_SVG = '<svg class="fx-gem" viewBox="0 0 24 24" aria-hidden="true"><path d="M8 5.5v13l11-6.5-11-6.5Z"></path></svg>';
const CLOCK_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="8.5"></circle><path d="M12 7.5V12l3 2"></path></svg>';
const SHIELD_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3 5 6v6c0 4.5 3 7.5 7 9 4-1.5 7-4.5 7-9V6l-7-3Z"></path><path d="m9 12 2 2 4-4"></path></svg>';
const TYPE_ICONS = {
  video: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="6" width="13" height="12" rx="2"></rect><path d="m16 10 5-3v10l-5-3"></path></svg>',
  gif: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="2"></rect><circle cx="9" cy="10" r="1.5"></circle><path d="m21 16-5-5-8 8"></path></svg>',
  audio: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M11 5 6 9H3v6h3l5 4V5Z"></path><path d="M15.5 8.5a5 5 0 0 1 0 7"></path></svg>',
  tts: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12Z"></path></svg>',
};

function getInventoryQuantity(itemId) {
  return (inventory?.items || [])
    .filter((item) => String(item.channelExtensionItemID) === String(itemId) && Number(item.quantity || 0) > 0)
    .reduce((total, item) => total + Number(item.quantity || 0), 0);
}

function ownedLabel(count) {
  return t(count === 1 ? "tile.ownedOne" : "tile.owned", { count });
}

function getBalance() {
  return Number(inventory?.balance || 0);
}

function getConfig() {
  return inventory?.config || DEFAULT_CONFIG;
}

function categoryLabel(category) {
  return ["video", "gif", "audio", "tts"].includes(category) ? t(`type.${category}`) : String(category || "Media");
}

function isFreeItem(item) {
  return Number(item?.priceValue || 0) === 0;
}

function isCustomTtsItem(item) {
  return item?.category === "tts" && item?.tts?.mode !== "fixed";
}

function canUseViewerInput(item) {
  return identityShared || !isCustomTtsItem(item);
}

function requireViewerInputIdentity(item) {
  if (!canUseViewerInput(item)) throw new Error(t("custom.needsIdentity"));
}

// While a re-authorization's /me is pending, the tap goes on: requireViewerInputIdentity decides after waitForIdentity.
function checkViewerInputIdentity(item) {
  if (identityPending || canUseViewerInput(item)) return true;
  showToast(t("toast.identity"), t("custom.needsIdentity"), "info");
  return false;
}

// Only https media (or same-origin paths on a self-hosted copy) reaches the DOM.
function safeMediaUrl(value) {
  if (typeof value !== "string" || !value) return "";
  try {
    const url = new URL(value, window.location.href);
    return url.protocol === "https:" || url.origin === window.location.origin ? url.href : "";
  } catch {
    return "";
  }
}

// Only images and GIFs can stand in as their own thumbnail; an audio URL would render as a broken image.
function mapItem(item) {
  const mediaType = String(item.mediaType || item.asset?.mediaType || "").toLowerCase();
  const visualMedia = mediaType === "image" || mediaType === "gif" || mediaType.startsWith("image/");
  return {
    id: item.id || item._id,
    name: item.name,
    category: item.category || "audio",
    categoryLabel: categoryLabel(item.category),
    duration: formatDuration(item.durationMs),
    priceValue: Number(item.bitsPrice || 0),
    sku: item.sku,
    image: safeMediaUrl(item.thumbnailUrl) || (visualMedia ? safeMediaUrl(item.mediaUrl || item.asset?.playbackUrl) : ""),
    description: item.description || "",
    mediaUrl: safeMediaUrl(item.mediaUrl || item.asset?.playbackUrl),
    mediaType: item.mediaType,
    durationMs: item.durationMs,
    createdAt: item.createdAt ? Date.parse(item.createdAt) : 0,
    channelName: item.channelName || "",
    tts: item.tts
      ? {
          mode: item.tts.mode === "fixed" ? "fixed" : "custom",
          text: item.tts.text || "",
          voice: item.tts.voice || "",
          language: item.tts.language || "en",
          maxChars: ttsMaxChars(item.tts.maxChars),
        }
      : null,
  };
}

// A whole number 1–500 from the server; absent (items saved before the field) or anything else: the old 280.
function ttsMaxChars(value) {
  return Number.isInteger(value) && value >= 1 && value <= TTS_MAX_CHARS_CAP ? value : TTS_MAX_CHARS_LEGACY;
}

// The longest message an item takes now: its entry in the current list (a sheet or checkout may hold an older copy),
// or a lower limit the server already answered with for it.
function ttsLimit(item) {
  if (!item) return TTS_MAX_CHARS_LEGACY;
  const live = products.find((candidate) => String(candidate.id) === String(item.id)) || item;
  const listed = live.tts?.maxChars || TTS_MAX_CHARS_LEGACY;
  const answered = serverTtsLimits.get(String(item.id))?.max;
  return answered && answered < listed ? answered : listed;
}

// Measured like the textarea's maxlength (UTF-16 units of what is in the box); the server only ever makes it shorter.
function ttsInputLength() {
  return (getEl("tts-text-input")?.value || "").length;
}

function ttsTooLong(item) {
  return isCustomTtsItem(item) && ttsInputLength() > ttsLimit(item);
}

function ttsTooLongText(item) {
  const max = ttsLimit(item);
  return t(ttsInputLength() - max === 1 ? "tts.tooLongOne" : "tts.tooLong", { over: formatNumber(ttsInputLength() - max), max: formatNumber(max) });
}

// Checked before any check, Bits window, credits or free play: an over-long message never leaves the panel.
function ttsFitsOrSay(item) {
  if (!ttsTooLong(item)) return true;
  showToast(t("toast.messageTooLong"), ttsTooLongText(item), "info");
  renderDrawerActions();
  return false;
}

// Every answer, success or error (429 included), may carry top-level meta.cooldowns. Those pauses belong to the channel
// and viewer the request was made for, even if Twitch switches them before the answer arrives. Only the overlay check
// asks with snapshot: true, and only its answer with meta.cooldownsComplete === true lists every running play pause.
async function apiRequest(path, options = {}) {
  const { snapshot = false, ...fetchOptions } = options;
  const context = { channelID, viewer: viewerOpaqueID, version: authorizationVersion, sent: ++cooldownClock };
  cooldownInflight.add(context.sent);
  try {
    const response = await fetch(`${API_BASE}${path}`, {
      ...fetchOptions,
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${authToken}`,
        ...(fetchOptions.headers || {}),
      },
    });
    let payload = await response.json().catch(() => null);
    if (!payload || typeof payload !== "object") payload = { error: true, message: "Invalid API response" };
    const meta = payload.meta && typeof payload.meta === "object" ? payload.meta : {};
    const paused = noteCooldowns(meta.cooldowns, context, snapshot && meta.cooldownsComplete === true);
    if (!response.ok || payload.error) {
      const error = new Error(payload.message || "DimaFX request failed");
      error.status = response.status;
      error.fromApi = true;
      error.cooldown = paused;
      if (typeof payload.code === "string") error.code = payload.code;
      // The item changed on the server since this panel drew it: read the list again.
      if (error.code === "PRICE_CHANGED") requestItemsRefresh();
      // The item takes shorter messages than this panel's list says: read the list again and, when the answer names
      // the new limit, use it right away. The typed message stays as it is for the viewer to shorten.
      if (error.code === "TTS_TOO_LONG") error.maxChars = noteTtsTooLong(path, payload, context);
      throw error;
    }
    // Finish acknowledged receipts, but never let a late response replace a newer session's wallet.
    if (context.version !== authorizationVersion && payload.data?.inventory) delete payload.data.inventory;
    return { data: payload.data, meta };
  } finally {
    cooldownInflight.delete(context.sent);
    pruneCooldownAuthority();
  }
}

async function apiFetch(path, options = {}) {
  return (await apiRequest(path, options)).data;
}

// A 400 TTS_TOO_LONG for /items/<id>/…: maxChars, when the answer gives one (top level or in details), is kept for that item.
function noteTtsTooLong(path, payload, context) {
  const match = /\/items\/([^/?]+)\//.exec(path);
  const raw = payload?.maxChars ?? payload?.details?.maxChars ?? payload?.data?.maxChars;
  const max = Number.isInteger(raw) && raw >= 1 && raw <= TTS_MAX_CHARS_CAP ? raw : null;
  if (!match || context.channelID !== channelID || context.version !== authorizationVersion) return max;
  let itemID = match[1];
  if (max) {
    try { itemID = decodeURIComponent(itemID); } catch { /* keep as sent */ }
    serverTtsLimits.set(itemID, { max, revision: itemsRev });
  }
  requestItemsRefresh();
  if (drawerShows({ id: itemID })) {
    blockedTtsText = null;
    bitsContinuation = null;
    syncTtsLimit();
    renderDrawerActions();
  }
  return max;
}

// Server messages are English and technical, so viewers get a localized reason instead.
function friendlyError(error) {
  const network = error instanceof TypeError;
  if (!error?.fromApi && !network) return error?.message || t("error.retry");
  // Limits the server names: no countdown is made up for them.
  if (error.code === "PRICE_CHANGED") return t("error.priceChanged");
  if (error.code === "QUEUE_FULL") return t("error.queueFull");
  if (error.code === "FREE_SAVED_LIMIT") return t("error.savedLimit");
  if (error.code === "TTS_TOO_LONG") {
    const max = error.maxChars;
    return max ? t(max === 1 ? "error.ttsTooLongMaxOne" : "error.ttsTooLongMax", { max: formatNumber(max) }) : t("error.ttsTooLong");
  }
  if (network || !error.status || error.status >= 500 || error.status === 401) return t("error.retry");
  // The extension server couldn't verify Twitch's signed receipt (code INVALID_BITS_RECEIPT; older servers only say so
  // in the message): the item itself is fine, so it isn't called unavailable.
  if (error.code === "INVALID_BITS_RECEIPT" || (error.status === 400 && /bits receipt/i.test(error.message))) return t("error.receipt");
  // A timed 429 shows its countdown on the buttons; an untimed one only says to slow down.
  if (error.status === 429) return t(error.cooldown ? "error.cooldown" : "error.slowDown");
  if (error.status === 402) return t("error.noCredits");
  if (error.status === 403) return t("error.identity");
  if (error.status === 409 && /disconnected|offline/i.test(error.message)) return t("error.offline");
  return t("error.unavailable");
}

// A 4xx answer is the server's final decision; anything else (network, 5xx such as a 503 while Twitch's API is
// briefly down, an expired token, rate limits) may succeed on a retry, so a paid receipt is kept for it.
function isFinalApiError(error) {
  return Boolean(error?.fromApi && error.status && error.status < 500 && ![401, 408, 425, 429].includes(error.status));
}

// For credits and saved copies: any 4xx means the server turned the request down before using anything.
function isRejection(error) {
  return Boolean(error?.fromApi && error.status && error.status < 500);
}

// Unverified read of a JWT's payload (Twitch's token or a Bits receipt): only to tell which account it belongs to.
// The extension server verifies both signatures; nothing here is trusted for anything else.
function jwtPayload(token) {
  try {
    const part = String(token || "").split(".")[1];
    if (!part) return null;
    const binary = atob(part.replace(/-/g, "+").replace(/_/g, "/").padEnd(Math.ceil(part.length / 4) * 4, "="));
    const payload = JSON.parse(new TextDecoder().decode(Uint8Array.from(binary, (char) => char.charCodeAt(0))));
    return payload && typeof payload === "object" ? payload : null;
  } catch {
    return null;
  }
}

// The Twitch user ID this token shares (only when the viewer shared their ID), else "".
function tokenUserID() {
  const id = jwtPayload(authToken)?.user_id;
  return typeof id === "string" ? id : "";
}

// ---------- Cooldowns ----------
// The server names its pauses in meta.cooldowns: { scope, durationMs, remainingMs }. "channel" (everyone on the channel)
// and "viewer" (this account) pause every play button in the panel; "item" (with itemID: this account, that item only)
// pauses only that item's buttons, so a play can start a short pause for everything and a longer one for the item
// that played, each shown with its own seconds; a "viewer" entry with freeOnly: true (kept as "free") is the pace
// between free plays and pauses only free items and saved copies that cost nothing (the server sends it beside the
// plain "viewer" entry when both run); "tts" pauses only the check of a new custom voice message, never the message that
// last passed it. Answers only make a pause longer, never end one early; an absent or empty list says nothing. The one
// exception is the overlay check's answer marked meta.cooldownsComplete: it lists every running play pause of that
// channel and account ([] when none), so pauses it leaves out end and shorter ones it names are shortened (a streamer
// who shortens a timer on the dashboard), unless an answer that arrived after it was sent wrote them, a newer complete
// answer already decided them, or Twitch re-authorized meanwhile. 500 ms either way is the same pause told later.
// Deadlines run on the monotonic clock; sessionStorage keeps them through a reload of the tab, under the channel,
// viewer (and item) they belong to. Paused buttons are aria-disabled so they keep keyboard focus. Paid receipts Twitch
// already completed are never held back by a pause.

const ITEM_ID_MAX = 128;
const COOLDOWN_JITTER_MS = 500;

function cooldownKey(scope, channel, viewer, itemID) {
  const key = `${scope}|${channel || ""}|${scope === "channel" ? "" : viewer || ""}`;
  return scope === "item" ? `${key}|${encodeURIComponent(String(itemID ?? ""))}` : key;
}

function cooldownItemID(raw) {
  const id = typeof raw === "number" && Number.isFinite(raw) ? String(raw) : raw;
  return typeof id === "string" && id && id.length <= ITEM_ID_MAX ? id : null;
}

// The channel and viewer the page shows now; announcements and redraws belong to it.
function cooldownContextKey() {
  return `${channelID || ""}|${viewerOpaqueID || ""}`;
}

// One server entry as a pause of this answer's channel and viewer, or null when it is malformed or already over.
function parseCooldown(raw, context, now) {
  let scope = raw?.scope;
  const remaining = Number(raw?.remainingMs);
  if (scope === "free" || !COOLDOWN_SCOPES.includes(scope) || !Number.isFinite(remaining) || remaining <= 0) return null;
  if (scope === "viewer" && raw.freeOnly === true) scope = "free";
  if (scope !== "channel" && !context.viewer) return null;
  const itemID = scope === "item" ? cooldownItemID(raw.itemID) : null;
  if (scope === "item" && !itemID) return null;
  const left = Math.min(remaining, COOLDOWN_MAX_MS);
  const duration = Number(raw.durationMs);
  const span = Math.min(Math.max(Number.isFinite(duration) ? duration : 0, left), COOLDOWN_MAX_MS);
  const end = now + left;
  return { scope, key: cooldownKey(scope, context.channelID, context.viewer, itemID), start: end - span, end };
}

// The keys a complete answer for this channel and viewer speaks for.
function snapshotCovers(context) {
  const exact = new Set([cooldownKey("channel", context.channelID)]);
  if (!context.viewer) return (key) => exact.has(key);
  exact.add(cooldownKey("viewer", context.channelID, context.viewer));
  exact.add(cooldownKey("free", context.channelID, context.viewer));
  const items = cooldownKey("item", context.channelID, context.viewer, "");
  return (key) => exact.has(key) || key.startsWith(items);
}

// Decisions older than every request still waiting can't stop anything any more.
function pruneCooldownAuthority() {
  const oldest = cooldownInflight.size ? Math.min(...cooldownInflight) : Infinity;
  for (const [key, sent] of cooldownAuthority) if (sent < oldest) cooldownAuthority.delete(key);
}

// Returns whether the answer named any pause still running. complete: the overlay check's full list (see above).
function noteCooldowns(list, context, complete = false) {
  if (!Array.isArray(list) || !context.channelID) return false;
  // A complete answer for an older authorization only adds, like any other answer.
  const authoritative = complete && context.version === authorizationVersion;
  if (!list.length && !authoritative) return false;
  const now = performance.now();
  const before = cooldownSnapshot();
  const arrived = ++cooldownClock;
  const shown = (scope) => context.channelID === channelID && (scope === "channel" || context.viewer === viewerOpaqueID);
  const decidedAfter = (key) => (cooldownAuthority.get(key) || 0) > context.sent;
  const seen = new Set();
  let named = false;
  let changed = false;
  for (const raw of list) {
    const entry = parseCooldown(raw, context, now);
    if (!entry) continue;
    named = true;
    const { key, scope, start, end } = entry;
    seen.add(key);
    // A complete answer sent after this one already decided the pause.
    if (decidedAfter(key)) continue;
    const current = cooldowns.get(key);
    // A complete answer may shorten a pause it knew about: one no later answer (a play, another check) wrote since.
    const decides = authoritative && SNAPSHOT_SCOPES.includes(scope) && !(current && current.arrived > context.sent);
    if (decides) cooldownAuthority.set(key, context.sent);
    if (current && current.end >= end) {
      if (!decides || current.end - end < COOLDOWN_JITTER_MS) continue;
      cooldowns.set(key, { start, end, arrived });
      if (shown(scope)) changed = true;
      continue;
    }
    // The same pause told again a little later (network delay, the next status check) moves the deadline without
    // redrawing.
    if (!(current && current.end > now && end - current.end < COOLDOWN_JITTER_MS) && shown(scope)) changed = true;
    cooldowns.set(key, { start, end, arrived });
  }
  if (authoritative) {
    const covers = snapshotCovers(context);
    for (const [key, current] of [...cooldowns]) {
      if (seen.has(key) || !covers(key) || current.arrived > context.sent || decidedAfter(key)) continue;
      cooldownAuthority.set(key, context.sent);
      cooldowns.delete(key);
      // One that was about to end anyway goes with the next tick's redraw.
      if (current.end - now >= COOLDOWN_JITTER_MS && shown(key.split("|")[0])) changed = true;
    }
  }
  saveCooldowns();
  if (changed) {
    const confirming = confirmingCreditsFor && products.find((item) => String(item.id) === confirmingCreditsFor);
    if (confirming && playCooldownFor(confirming)) { confirmingCreditsFor = null; clearTimeout(confirmTimer); }
    scheduleCooldownRender(before);
  }
  ensureCooldownTicker();
  return named;
}

// Drawn after the caller's own code: a message that just passed the check is known before its button is drawn.
// Several answers in a row draw once, announced against the state before the first of them; a redraw planned for
// another channel or viewer (Twitch switched meanwhile) only draws, never announces.
function scheduleCooldownRender(before) {
  const ctx = cooldownContextKey();
  if (cooldownRender?.ctx === ctx) return;
  if (cooldownRender) clearTimeout(cooldownRender.timer);
  const pending = { ctx, before, timer: 0 };
  pending.timer = setTimeout(() => {
    if (cooldownRender === pending) cooldownRender = null;
    renderPlayButtons();
    if (pending.ctx === cooldownContextKey()) announceCooldownStart(pending.before);
  });
  cooldownRender = pending;
}

function cooldownSnapshot() {
  return {
    play: playCooldown(),
    tts: activeCooldown("tts"),
    free: activeCooldown("free"),
    items: new Map(itemCooldowns().map((entry) => [entry.itemID, entry.end])),
  };
}

function activeCooldown(scope, itemID) {
  if (!channelID) return null;
  const id = scope === "item" ? cooldownItemID(itemID == null ? itemID : String(itemID)) : null;
  if (scope === "item" && !id) return null;
  const entry = cooldowns.get(cooldownKey(scope, channelID, viewerOpaqueID, id));
  return entry && entry.end > performance.now() ? { start: entry.start, end: entry.end, scope, ...(id ? { itemID: id } : {}) } : null;
}

function latestCooldown(scopes, itemID) {
  return scopes.map((scope) => activeCooldown(scope, itemID)).filter(Boolean).sort((a, b) => b.end - a.end)[0] || null;
}

// This account's running item pauses on this channel.
function itemCooldowns() {
  if (!channelID || !viewerOpaqueID) return [];
  const prefix = `${cooldownKey("item", channelID, viewerOpaqueID, "")}`;
  const now = performance.now();
  const list = [];
  for (const [key, entry] of cooldowns) {
    if (!key.startsWith(prefix) || entry.end <= now) continue;
    let itemID;
    try { itemID = decodeURIComponent(key.slice(prefix.length)); } catch { continue; }
    if (itemID) list.push({ start: entry.start, end: entry.end, scope: "item", itemID });
  }
  return list;
}

function anyCooldown() {
  return Boolean(latestCooldown(["viewer", "channel", "tts", "free"]) || itemCooldowns().length);
}

function playCooldown() {
  return latestCooldown(["channel", "viewer"]);
}

// The copy a saved play uses is the newest one, like the server picks it. One that cost nothing waits for the pace
// between free plays; without a recorded amount (older answers) the item's own amount decides.
function savedPlayIsFree(item) {
  const newest = (inventory?.items || [])
    .filter((row) => String(row.channelExtensionItemID) === String(item.id) && Number(row.quantity || 0) > 0)
    .sort((a, b) => (Date.parse(b.acquiredAt) || 0) - (Date.parse(a.acquiredAt) || 0))[0];
  const amount = Number(newest?.purchasePriceBits);
  return newest && newest.purchasePriceBits != null && Number.isFinite(amount) ? amount === 0 : isFreeItem(item);
}

// Pauses that stop this item from playing: free items (and saved copies that cost nothing) also wait for the free pace.
function playScopes(item, { saved = false } = {}) {
  if (!item) return ["channel", "viewer"];
  return (saved ? savedPlayIsFree(item) : isFreeItem(item)) ? [...PLAY_SCOPES, "free"] : [...PLAY_SCOPES];
}

// Whether the free pace matters to anything on screen (a free item, or a saved copy that cost nothing).
function freePaceMatters() {
  return products.some((item) => isFreeItem(item) || (identityShared && getInventoryQuantity(item.id) > 0 && savedPlayIsFree(item)));
}

// Tiles only open the sheet for custom voice items, so the message check's pause applies in the sheet.
function cooldownScopesFor(item, { tile = false } = {}) {
  const scopes = playScopes(item);
  if (!tile && item && isCustomTtsItem(item) && !preflightCovers(item, getTtsInputText())) scopes.push("tts");
  return scopes;
}

function cooldownFor(item, options) {
  return latestCooldown(cooldownScopesFor(item, options), item?.id);
}

// What stops this item (or its saved copy, saved: true) from playing right now, the message check aside.
function playCooldownFor(item, options) {
  return item ? latestCooldown(playScopes(item, options), item.id) : playCooldown();
}

function preflightCovers(item, text) {
  const last = lastPreflight;
  return Boolean(last && last.version === authorizationVersion && performance.now() - last.at < 60_000
    && item && text && last.itemID === String(item.id) && last.text === text && last.channelID === channelID
    && last.viewer === viewerOpaqueID && blockedTtsText !== text);
}

function cooldownSeconds(entry, now = performance.now()) {
  return Math.max(1, Math.ceil((entry.end - now) / 1000));
}

function cooldownProgress(entry, now = performance.now()) {
  const span = entry.end - entry.start;
  return span > 0 ? Math.min(1, Math.max(0, (now - entry.start) / span)) : 1;
}

function secondsText(count) {
  return t(count === 1 ? "time.second" : "time.seconds", { count: formatNumber(count) });
}

// Tiles and saved rows replace their label ("wait"); sheet buttons keep it and add the seconds ("secs").
function cooldownName(label, format, seconds) {
  const wait = t("cooldown.waitLong", { time: secondsText(seconds) });
  return format === "wait" ? `${wait}. ${label}` : `${label}. ${wait}.`;
}

function cooldownText(entry, format) {
  return t(format === "wait" ? "cooldown.wait" : "cooldown.secs", { seconds: cooldownSeconds(entry) });
}

// --cd-from starts the fill animation where the pause stands now; --cd-p is the stepped fill for reduced motion.
// data-cd-item names the item whose own pause the button also waits for.
function cooldownAttrs(entry, scopes, label, format, itemID) {
  const now = performance.now();
  const seconds = cooldownSeconds(entry, now);
  const progress = cooldownProgress(entry, now).toFixed(4);
  const item = scopes.includes("item") && itemID != null ? ` data-cd-item="${escapeHtml(String(itemID))}"` : "";
  return ` aria-disabled="true" aria-label="${escapeHtml(cooldownName(label, format, seconds))}" data-cd="${scopes.join(" ")}"${item}`
    + ` data-cd-scope="${entry.scope}" data-cd-label="${escapeHtml(label)}" data-cd-format="${format}" data-cd-shown="${seconds}"`
    + ` style="--cd-from:${progress};--cd-p:${progress};--cd-ms:${Math.max(0, Math.round(entry.end - now))}ms"`;
}

function renderPlayButtons() {
  renderLibrary();
  renderInventory();
  renderDrawerActions();
  ensureCooldownTicker();
}

function ensureCooldownTicker() {
  if (cooldownTicker || !anyCooldown()) return;
  cooldownTicker = setInterval(tickCooldowns, 250);
}

// Updates the seconds and fill in place (no redraw, so focus and thumbnails stay); redraws only when the pause a
// button shows ends or another one takes over (a short pause for everything ending while the item's own runs on).
function tickCooldowns() {
  const now = performance.now();
  let redraw = false;
  for (const el of document.querySelectorAll("[data-cd]")) {
    const entry = latestCooldown(el.dataset.cd.split(" "), el.dataset.cdItem);
    if (!entry || entry.scope !== el.dataset.cdScope) {
      redraw = true;
      continue;
    }
    el.style.setProperty("--cd-p", cooldownProgress(entry, now).toFixed(4));
    const seconds = String(cooldownSeconds(entry, now));
    if (el.dataset.cdShown !== seconds) {
      el.dataset.cdShown = seconds;
      const label = el.querySelector(".fx-cd__n");
      if (label) label.textContent = cooldownText(entry, el.dataset.cdFormat);
    }
    // A focused button keeps its name so screen readers don't repeat it every second; it catches up once focus leaves.
    const name = cooldownName(el.dataset.cdLabel, el.dataset.cdFormat, Number(seconds));
    if (el !== document.activeElement && el.getAttribute("aria-label") !== name) el.setAttribute("aria-label", name);
  }
  if (redraw) renderPlayButtons();
  announceCooldownEnds();
  if (!anyCooldown()) {
    clearInterval(cooldownTicker);
    cooldownTicker = null;
    saveCooldowns();
  }
}

function drawerShows(item) {
  return Boolean(item && selectedItem && getEl("preview-drawer")?.classList.contains("open") && String(selectedItem.id) === String(item.id));
}

function itemName(itemID) {
  return products.find((candidate) => String(candidate.id) === String(itemID))?.name || "";
}

// Announcements belong to the channel and viewer they were made for: after a switch nothing earlier is announced as over.
function syncCooldownAnnounced() {
  const ctx = cooldownContextKey();
  if (cooldownAnnounced.ctx === ctx) return;
  cooldownAnnounced.ctx = ctx;
  cooldownAnnounced.play = false;
  cooldownAnnounced.tts = false;
  cooldownAnnounced.free = false;
  cooldownAnnounced.items.clear();
}

// One message for what just started: the pause for everything, the free pace when it outlasts that, and an item's own
// longer pause (the item in the open sheet, or the only one that started; several at once from a status check are not
// read out one by one).
function announceCooldownStart(before) {
  syncCooldownAnnounced();
  const parts = [];
  const play = playCooldown();
  if (play && (!before.play || play.end - before.play.end > 1000)) {
    cooldownAnnounced.play = true;
    parts.push(t("cooldown.startPlay", { time: secondsText(cooldownSeconds(play)) }));
  }
  const free = freePaceMatters() ? activeCooldown("free") : null;
  if (free && (!before.free || free.end - before.free.end > 1000) && (!play || free.end - play.end > 1000)) {
    cooldownAnnounced.free = true;
    parts.push(t("cooldown.startFree", { time: secondsText(cooldownSeconds(free)) }));
  }
  const started = itemCooldowns().filter((entry) => {
    const was = before.items.get(entry.itemID);
    return (!was || entry.end - was > 1000) && (!play || entry.end - play.end > 1000) && itemName(entry.itemID);
  });
  const shown = drawerShows(selectedItem) ? started.find((entry) => entry.itemID === String(selectedItem.id)) : null;
  const item = shown || (started.length === 1 ? started[0] : null);
  if (item) {
    cooldownAnnounced.items.add(item.itemID);
    parts.push(t("cooldown.startItem", { time: secondsText(cooldownSeconds(item)), name: itemName(item.itemID) }));
  }
  if (parts.length) {
    announcePause(parts.join(" "));
    return;
  }
  const tts = activeCooldown("tts");
  if (tts && (!before.tts || tts.end - before.tts.end > 1000) && drawerShows(selectedItem) && cooldownFor(selectedItem)?.scope === "tts") {
    cooldownAnnounced.tts = true;
    announcePause(t("cooldown.startTts", { time: secondsText(cooldownSeconds(tts)) }));
  }
}

// Something announced as paused is announced as open only once nothing else stops it: an item whose own pause ended
// while the pause for everything (or, for a free item, the free pace) runs on waits for that one too. "You can play
// items again" already covers every item and the free pace, so they are not named again with it.
function announceCooldownEnds() {
  syncCooldownAnnounced();
  const parts = [];
  const playRunning = Boolean(playCooldown());
  const freeRunning = Boolean(activeCooldown("free")) && freePaceMatters();
  let covered = false;
  let coveredFree = false;
  if (cooldownAnnounced.play && !playRunning) {
    cooldownAnnounced.play = false;
    const others = itemCooldowns().length > 0 || freeRunning;
    parts.push(t(others ? "cooldown.endPlayOthers" : "cooldown.endPlay"));
    covered = true; // Both general messages already cover every item that just became available.
  }
  if (cooldownAnnounced.free && !playRunning && !freeRunning) {
    cooldownAnnounced.free = false;
    if (!covered) parts.push(t("cooldown.endFree"));
    coveredFree = true;
  }
  for (const itemID of [...cooldownAnnounced.items]) {
    const item = products.find((candidate) => String(candidate.id) === itemID);
    if (item && playCooldownFor(item)) continue;
    cooldownAnnounced.items.delete(itemID);
    if (item && !covered && !(coveredFree && isFreeItem(item))) parts.push(t("cooldown.endItem", { name: item.name }));
  }
  if (cooldownAnnounced.tts && !activeCooldown("tts")) {
    cooldownAnnounced.tts = false;
    if (!cooldownAnnounced.play && !parts.length) parts.push(t("cooldown.endTts"));
  }
  if (parts.length) announcePause(parts.join(" "));
}

// Cooldowns survive the sheet closing after a successful play. Announce them
// in the region that is visible at delivery time, independently of checkout hints.
let pauseTimer;
function announcePause(text) {
  clearTimeout(pauseTimer);
  const channel = channelID, viewer = viewerOpaqueID;
  pauseTimer = setTimeout(() => {
    if (channel !== channelID || viewer !== viewerOpaqueID) return;
    const region = getEl(getEl("preview-drawer")?.classList.contains("open") ? "fx-bits-live" : "fx-page-live");
    if (region) region.textContent = text;
  }, 150);
}

// Polite screen-reader message: in the sheet while it is open (the page behind is inert), else on the page.
let announcementTimer;
function announce(text) {
  clearTimeout(announcementTimer);
  const region = getEl(getEl("preview-drawer")?.classList.contains("open") ? "fx-bits-live" : "fx-page-live");
  if (!region) return;
  region.textContent = "";
  announcementTimer = setTimeout(() => { region.textContent = text; }, 150);
}

function saveCooldowns() {
  const now = performance.now();
  const wall = Date.now();
  const list = [];
  for (const [key, entry] of cooldowns) {
    if (entry.end <= now) cooldowns.delete(key);
    else list.push({ key, end: Math.round(wall + entry.end - now), span: Math.round(entry.end - entry.start) });
  }
  try {
    if (list.length) sessionStorage.setItem(COOLDOWN_KEY, JSON.stringify(list));
    else sessionStorage.removeItem(COOLDOWN_KEY);
  } catch { /* storage blocked: pauses last while the page is open */ }
}

function restoreCooldowns() {
  let list;
  try { list = JSON.parse(sessionStorage.getItem(COOLDOWN_KEY) || "[]"); } catch { return; }
  if (!Array.isArray(list)) return;
  const now = performance.now();
  const wall = Date.now();
  for (const saved of list) {
    const span = Number(saved?.span);
    const left = Number(saved?.end) - wall;
    const parts = typeof saved?.key === "string" ? saved.key.split("|") : [];
    const scope = parts[0];
    if (!COOLDOWN_SCOPES.includes(scope) || parts.length !== (scope === "item" ? 4 : 3) || (scope === "item" && !parts[3])) continue;
    if (!Number.isFinite(span) || !(span > 0) || !Number.isFinite(left) || !(left > 0)) continue;
    // A wall clock moved back can't make a pause longer than the server said.
    const width = Math.min(span, COOLDOWN_MAX_MS);
    const end = now + Math.min(left, width);
    cooldowns.set(saved.key, { start: end - width, end, arrived: 0 });
  }
}

// ---------- Item refresh ----------
// The 5-second overlay check reports the item list's revision (itemsRev); the list is read again only when it changes.
// /items answers with the revision its read started from, so a change during the read is read once more.

function noteItemsRev(rev) {
  if (typeof rev !== "string" || !rev) return null;
  itemsRevSeen = rev;
  return rev !== itemsRev ? refreshItems() : null;
}

function requestItemsRefresh() {
  itemsRefreshForced = true;
  void refreshItems();
}

function refreshItems() {
  if (itemsRefreshing) return itemsRefreshing;
  itemsRefreshing = (async () => {
    await waitForIdentity();
    for (let pass = 0; pass < 2 && authToken && channelID && (itemsRefreshForced || (itemsRevSeen !== null && itemsRevSeen !== itemsRev)); pass++) {
      itemsRefreshForced = false;
      const version = authorizationVersion;
      const wanted = itemsRevSeen;
      let result;
      try {
        result = await apiRequest(`/channels/${encodeURIComponent(channelID)}/items`, { cache: "no-store" });
      } catch {
        return; // The list on screen stays; the next overlay check asks again.
      }
      // An answer for an older Twitch authorization is dropped: that authorization's own load replaced the list.
      if (version !== authorizationVersion || !Array.isArray(result.data)) return;
      itemsRev = typeof result.meta.itemsRev === "string" ? result.meta.itemsRev : wanted;
      if (applyItems(result.data).removed) void refreshMe().catch(() => undefined);
    }
  })().finally(() => { itemsRefreshing = null; });
  return itemsRefreshing;
}

function amountLabel(item) {
  return isFreeItem(item) ? t("price.free") : t("price.bits", { price: formatNumber(item.priceValue) });
}

// A new list keeps what the viewer is doing: filters, search, scroll, focus, the typed message and any Bits checkout.
// An item whose amount changed loses a waiting credits confirmation and its tap-again offer, and its open sheet shows
// and announces the new amount; a removed item's sheet closes.
function applyItems(raw) {
  const next = raw.map(mapItem);
  // A new revision also resolves a limit that changed and changed back between polls.
  let clearedLimit = false;
  for (const [id, limit] of serverTtsLimits) {
    if (itemsRev && limit.revision !== itemsRev) {
      serverTtsLimits.delete(id);
      clearedLimit = true;
    }
  }
  if (!clearedLimit && JSON.stringify(next) === JSON.stringify(products)) return { removed: false };
  const previous = new Map(products.map((item) => [String(item.id), item]));
  products = next;
  channelName = products.find((item) => item.channelName)?.channelName || channelName;
  loadFailed = false;
  const byId = new Map(products.map((item) => [String(item.id), item]));
  const amountChanged = (before) => {
    const now = byId.get(String(before.id));
    return !now || now.priceValue !== before.priceValue || now.sku !== before.sku;
  };
  if (confirmingCreditsFor && previous.has(confirmingCreditsFor) && amountChanged(previous.get(confirmingCreditsFor))) {
    confirmingCreditsFor = null;
    clearTimeout(confirmTimer);
  }
  const removed = [...previous.keys()].some((id) => !byId.has(id));
  // A limit the server answered with gives way once the list itself shows a new limit for that item.
  for (const [id] of serverTtsLimits) {
    const before = previous.get(id), now = byId.get(id);
    if (!now || (before && before.tts?.maxChars !== now.tts?.maxChars)) serverTtsLimits.delete(id);
  }
  let amountText = "";
  if (drawerShows(selectedItem)) {
    const fresh = byId.get(String(selectedItem.id));
    if (!fresh) {
      const name = selectedItem.name;
      closeDrawer();
      showToast(t("toast.goneTitle"), t("store.itemGone", { name }), "info");
    } else {
      const changed = amountChanged(selectedItem);
      selectedItem = fresh;
      renderDrawerHeader(fresh);
      if (changed) {
        bitsContinuation = null;
        amountNotice = drawerVersion;
        amountText = t("sheet.amountChanged", { amount: amountLabel(fresh) });
      }
    }
  }
  renderStatus();
  renderFilters();
  renderLibrary();
  renderInventory();
  ttsLimitNotice = "";
  // A changed message limit redraws the box's maxlength, counter and over-long warning in place (syncTtsLimit).
  syncTtsInput(false);
  if (amountText) announce(ttsLimitNotice ? `${amountText} ${ttsLimitNotice}` : amountText);
  renderDrawerActions();
  return { removed };
}

// The item as the store lists it now: a removed or changed item can't act on what the viewer saw before.
function liveOffer(item) {
  const live = item ? products.find((candidate) => String(candidate.id) === String(item.id)) : null;
  if (!live) {
    showToast(t("toast.goneTitle"), t("error.unavailable"), "info");
    return null;
  }
  if (live.priceValue !== item.priceValue || live.sku !== item.sku) {
    showToast(t("toast.amountChanged"), t("error.priceChanged"), "info");
    renderPlayButtons();
    return null;
  }
  return live;
}

function sameOffer(item) {
  return products.some((candidate) => String(candidate.id) === String(item.id) && candidate.sku === item.sku && candidate.priceValue === item.priceValue);
}

// After the checks, right before the request: a pause, new amount or removal that arrived meanwhile stops it.
function requireSameOffer(item) {
  if (itemsRevSeen && itemsRevSeen !== itemsRev) throw new Error(t("error.retry"));
  if (playCooldownFor(item)) throw new Error(t("error.cooldown"));
  if (!sameOffer(item)) throw new Error(t(products.some((candidate) => String(candidate.id) === String(item.id)) ? "error.priceChanged" : "error.unavailable"));
  // A shorter limit that arrived during the checks stops it too; the message stays for the viewer to shorten.
  if (ttsTooLong(item)) {
    renderDrawerActions();
    throw new Error(ttsTooLongText(item));
  }
}

// After the checks' awaits, right before the request: another Twitch authorization, a lost ID share for a custom message,
// or a message edited meanwhile stops the play quietly (the viewer taps again for what is on screen now).
function sameRequest(item, version, ttsText) {
  return version === authorizationVersion && (!isCustomTtsItem(item) || (canUseViewerInput(item) && ttsText === getTtsInputText()));
}

// Re-rendered lists keep keyboard focus on the same control, or the nearest one left, never the page body.
function focusFirst(...candidates) {
  for (const el of candidates) {
    if (!el) continue;
    el.focus({ preventScroll: true });
    if (document.activeElement === el) return true;
  }
  return false;
}

function captureListFocus(container, rowSelector) {
  const el = document.activeElement;
  if (!el || el === container || !container.contains(el)) return null;
  return { action: el.dataset.action, id: el.dataset.id, index: [...container.querySelectorAll(rowSelector)].indexOf(el.closest(rowSelector)) };
}

function restoreListFocus(container, key, rowSelector, fallbackSelector) {
  if (!key || container.contains(document.activeElement)) return;
  const byId = (selector) => (key.id != null ? container.querySelector(`${selector}[data-id="${CSS.escape(String(key.id))}"]`) : null);
  const fallbacks = container.querySelectorAll(`${rowSelector} ${fallbackSelector}`);
  focusFirst(key.action ? byId(`[data-action="${CSS.escape(key.action)}"]`) : null, byId(fallbackSelector),
    fallbacks[Math.min(Math.max(key.index, 0), fallbacks.length - 1)], container.querySelector("button:not([disabled])"),
    document.querySelector(".nav-tab.active"));
}

// ---------- Bits availability ----------

// Twitch sends feature flags after the first onAuthorized, so the flag is read again there, on context updates and on
// features.onChanged.
function syncBitsFeature() {
  // Twitch requires monetized extensions to check this flag: false when the channel can't take Bits here.
  bitsEnabled = window.Twitch?.ext?.features?.isBitsEnabled === true;
}

function catalogSupported() {
  return typeof window.Twitch?.ext?.bits?.getProducts === "function";
}

// Asks Twitch for its catalog while Bits are on. An answer that is empty, rejected or doesn't come in time is asked
// again a few times (and on every new authorization); a catalog already known is kept until a newer one arrives.
// `fresh` starts the retries over (new authorization, Bits turned on, panel shown again).
function loadBitsCatalog({ fresh = false } = {}) {
  if (!authToken || !catalogSupported() || !bitsEnabled) return;
  if (fresh) catalogAttempt = 0;
  if (catalogWaiting && !fresh) return;
  clearTimeout(catalogRetryTimer);
  catalogRetryTimer = null;
  const seq = ++catalogSeq;
  catalogWaiting = seq;
  let settled = false;
  const fail = () => {
    if (settled) return;
    settled = true;
    if (catalogWaiting === seq) catalogWaiting = 0;
    // Keep a catalog Twitch already gave; otherwise Bits checkout stays hidden rather than offer an unverified SKU.
    if (bitsCatalogState === "ready" || catalogWaiting) return;
    const changed = bitsCatalogState !== "failed";
    bitsCatalogState = "failed";
    bitsCatalog = new Map();
    renderAll();
    if (changed) announceBitsState();
    if (catalogAttempt < CATALOG_RETRY_MS.length) {
      catalogRetryTimer = setTimeout(() => { catalogRetryTimer = null; loadBitsCatalog(); }, CATALOG_RETRY_MS[catalogAttempt++]);
    }
  };
  const timer = setTimeout(fail, CATALOG_TIMEOUT_MS);
  Promise.resolve()
    .then(() => window.Twitch.ext.bits.getProducts())
    .then((list) => {
      const entries = (Array.isArray(list) ? list : []).filter((product) => typeof product?.sku === "string" && product.sku)
        .map((product) => [product.sku, catalogEntry(product)]);
      clearTimeout(timer);
      if (!entries.length) return fail();
      settled = true;
      if (catalogWaiting === seq) catalogWaiting = 0;
      // A late answer still counts unless a newer one was already used.
      if (seq < catalogApplied) return;
      catalogApplied = seq;
      const changed = bitsCatalogState !== "ready";
      // The same catalog again (every new authorization asks) changes nothing on screen.
      const same = !changed && JSON.stringify([...bitsCatalog]) === JSON.stringify(entries);
      bitsCatalog = new Map(entries);
      bitsCatalogState = "ready";
      clearTimeout(catalogRetryTimer);
      catalogRetryTimer = null;
      if (same) return;
      renderAll();
      if (changed) announceBitsState();
    }, () => {
      // Twitch rejects in contexts without Bits in Extensions (legacy rig, mobile apps before 6.4).
      clearTimeout(timer);
      fail();
    });
}

// Screen readers hear when the open sheet's Bits checkout appears or goes away after Twitch's catalog answers.
function announceBitsState() {
  const live = getEl("fx-bits-live");
  if (!live) return;
  const item = selectedItem;
  const open = getEl("preview-drawer")?.classList.contains("open");
  live.textContent = open && item && !isFreeItem(item) && bitsEnabled ? t(bitsReady(item) ? "bits.ready" : "sheet.bitsOff") : "";
}

// The Bits flag may have changed: draw it, and fetch the catalog when Bits just turned on.
function refreshBitsAvailability({ onlyIfChanged = false } = {}) {
  const was = bitsEnabled;
  syncBitsFeature();
  if (onlyIfChanged && was === bitsEnabled) return;
  loadBitsCatalog({ fresh: bitsEnabled && !was });
  renderAll();
}

// Twitch's getProducts documents cost.amount ("100") and inDevelopment ("true") as strings; some clients send a
// number and a boolean. Accept both, only for Bits costs; anything else never matches an item (NaN).
function catalogEntry(product) {
  const raw = product.cost?.amount;
  const amount = typeof raw === "number" || (typeof raw === "string" && /^\s*\d+\s*$/.test(raw)) ? Number(raw) : NaN;
  const type = product.cost?.type;
  const bits = type === undefined || String(type).toLowerCase() === "bits";
  return {
    amount: bits && Number.isSafeInteger(amount) && amount >= 0 ? amount : NaN,
    inDevelopment: product.inDevelopment === true || String(product.inDevelopment).toLowerCase() === "true",
  };
}

// Bits work for an item only when the channel takes Bits and Twitch's catalog charges exactly the price shown.
// Without getProducts (legacy rig, very old apps) Twitch's own confirmation shows the amount.
function bitsReady(item) {
  if (!bitsEnabled || isFreeItem(item)) return false;
  if (!catalogSupported()) return true;
  if (bitsCatalogState !== "ready") return false;
  const product = bitsCatalog.get(String(item.sku));
  // Twitch test (in-development) products may report 0 Bits; the SKU still names the tier.
  return Boolean(product) && (product.amount === item.priceValue || (product.inDevelopment && product.amount === 0));
}

// Twitch hasn't answered with its catalog yet: the item waits instead of looking switched off.
function bitsChecking(item) {
  return bitsEnabled && !isFreeItem(item) && catalogSupported() && bitsCatalogState === "loading";
}

// Products set to broadcast also reach other viewers' panels (initiator "other"); only this viewer's completions count.
function initiatedByViewer(transaction) {
  return String(transaction?.initiator || "current_user").toLowerCase() === "current_user";
}

function matchesCheckout(transaction, item) {
  return !transaction?.product?.sku || String(transaction.product.sku) === String(item.sku);
}

// ---------- Overlay status ----------

async function refreshOverlayStatus() {
  if (!authToken || !channelID) return false;
  if (overlayStatusRequest) return overlayStatusRequest;
  overlayStatusRequest = (async () => {
    const version = authorizationVersion;
    let connected = false;
    let rev = null;
    try {
      // The overlay check's answer may list every running play pause (meta.cooldownsComplete).
      const status = (await apiRequest(`/channels/${encodeURIComponent(channelID)}/overlay-status`, { cache: "no-store", snapshot: true })).data;
      connected = status?.connected === true;
      rev = status?.itemsRev;
    } catch { /* Fail closed when connection status cannot be verified. */ }
    if (version !== authorizationVersion) return false;
    void noteItemsRev(rev);
    const changed = overlayConnected !== connected || !overlayChecked;
    overlayConnected = connected;
    if (!connected) bitsContinuation = null;
    overlayChecked = true;
    if (changed) {
      renderStatus();
      renderLibrary();
      renderInventory();
      renderDrawerActions();
    }
    return connected;
  })();
  try { return await overlayStatusRequest; } finally { overlayStatusRequest = null; }
}

async function requireOverlayConnected() {
  const version = authorizationVersion;
  // A re-authorization keeps the page as it was until /me answers; actions wait for that server-verified identity.
  const [connected] = await Promise.all([refreshOverlayStatus(), waitForIdentity()]);
  if (!connected) throw new Error(t("error.offline"));
  // A changed revision discovered by this very tap must settle before the old
  // amount can reach Twitch. If the read failed, keep browsing but stop checkout.
  if (itemsRefreshing) await itemsRefreshing;
  if (version !== authorizationVersion || (itemsRevSeen && itemsRevSeen !== itemsRev)) throw new Error(t("error.retry"));
  if (!overlayConnected) throw new Error(t("error.offline"));
}

function renderStatus() {
  const chip = getEl("fx-live-chip");
  const chipLabel = getEl("fx-live-label");
  const statusEl = getEl("dimafx-connection-status");
  const state = !overlayChecked ? "checking" : overlayConnected ? "ready" : "offline";
  if (chip) {
    chip.dataset.state = state;
    chip.className = `fx-chip ${state === "ready" ? "fx-chip--ok" : state === "offline" ? "fx-chip--warn" : "fx-chip--muted"}`;
  }
  if (chipLabel) chipLabel.textContent = t(state === "ready" ? "status.readyShort" : state === "offline" ? "status.offlineShort" : "status.checkingShort");
  if (statusEl) {
    const readyNote = !viewerLoggedIn
      ? t("status.loggedOut")
      : !bitsEnabled && products.some((item) => !isFreeItem(item)) ? t("status.noBits") : t("status.ready");
    statusEl.textContent = state === "ready" ? readyNote : state === "offline" ? t("status.offline", { channel: channelLabel() }) : t("status.checking");
    statusEl.classList.toggle("fx-status--warn", state === "offline");
  }
  document.body.classList.toggle("fx--live", state === "ready");
  const title = getEl("fx-store-title");
  if (title) {
    if (channelName) {
      const [before, after] = t("store.title", { channel: "\u0000" }).split("\u0000");
      title.innerHTML = `${escapeHtml(before)}<span>${escapeHtml(channelName)}</span>${escapeHtml(after)}`;
    } else {
      title.textContent = t("store.titleGeneric");
    }
  }
}

// ---------- Boot ----------

async function initializeDimaFx(auth) {
  authorizationVersion++;
  const previousViewer = viewerOpaqueID;
  const previousChannel = channelID;
  const nextViewer = String(auth.userId || "");
  // Twitch re-authorizes every few minutes and around a Bits checkout, usually for the same channel and viewer (Twitch's
  // opaque ID from onAuthorized; the token's payload is never trusted for this). Once that viewer's store has loaded,
  // the page stays as it is, with no shimmer: items, filter, scroll, focus, typed message and a running checkout.
  // Identity is cleared all the same (a viewer who revokes the ID share keeps the opaque ID) and only redrawn if this
  // token's /me answer differs from what the page shows. Anything else (first load, another account, logging in or
  // out, another channel, a load that never finished) starts over from a cleared, fail-closed state, drawn at once.
  const sameViewer = Boolean(nextViewer) && previousChannel === auth.channelId && previousViewer === nextViewer
    && storeLoadedFor === `${auth.channelId}|${nextViewer}`;
  if (previousViewer !== nextViewer || previousChannel !== auth.channelId) {
    confirmingCreditsFor = null;
    clearTimeout(confirmTimer);
    // A message typed for another account or channel is dropped, never carried over.
    draftStash = null;
    serverTtsLimits.clear();
    const input = getEl("tts-text-input");
    if (input) input.value = "";
  }
  authToken = auth.token;
  channelID = auth.channelId;
  // Twitch's opaque ID starts with "A" for logged-out viewers and "U" for logged-in ones.
  viewerOpaqueID = nextViewer;
  viewerLoggedIn = !viewerOpaqueID.startsWith("A");
  if (previousViewer.startsWith("A") && viewerLoggedIn && viewerOpaqueID && previousChannel === channelID) adoptAnonymousReceipts(previousViewer);
  bitsContinuation = null;
  const bitsWere = bitsEnabled;
  // Twitch sends feature flags after the first authorization, and a catalog asked for too early can be empty or stale.
  syncBitsFeature();
  loadBitsCatalog({ fresh: true });
  const shown = { shared: identityShared, inventory };
  // Authorization can change while a sheet or Twitch checkout is open.
  // Fail closed until this token's server-verified identity response arrives.
  identityShared = false;
  inventory = null;
  if (!sameViewer) {
    storeLoadedFor = null;
    identityPending = false;
    identityShown = null;
    // This authorization's own load sets the revision of the list it reads.
    itemsRev = null;
    itemsRevSeen = null;
    renderAll();
  } else {
    // A second re-authorization before /me answers keeps the identity the page still shows.
    if (!identityPending) {
      identityShown = shown;
      identityRedrawn = false;
    }
    identityPending = true;
    if (bitsWere !== bitsEnabled) renderAll();
  }
  if (overlayStatusTimer) clearInterval(overlayStatusTimer);
  overlayStatusTimer = setInterval(() => {
    if (!panelVisible || document.hidden) return;
    void refreshOverlayStatus();
    // Make-goods and refunds land asynchronously, so the wallet is re-read about once a minute.
    if (identityShared && ++walletTicks % 12 === 0) void refreshMe().catch(() => undefined);
  }, 5000);
  void refreshOverlayStatus();
  identityReady = sameViewer ? reloadStore() : loadStore();
  await identityReady;
  void resumePendingBitsPurchases();
}

async function loadStore() {
  const requestedVersion = authorizationVersion;
  toggleShimmer(true);
  getEl("empty-state").hidden = true;
  try {
    const [me, items] = await Promise.all([
      apiFetch("/me"),
      apiRequest(`/channels/${encodeURIComponent(channelID)}/items`),
    ]);
    if (requestedVersion !== authorizationVersion) return;
    setIdentity(me);
    itemsRev = typeof items.meta.itemsRev === "string" ? items.meta.itemsRev : null;
    applyItems(Array.isArray(items.data) ? items.data : []);
    loadFailed = false;
    storeLoadedFor = `${channelID}|${viewerOpaqueID}`;
  } catch (error) {
    if (requestedVersion !== authorizationVersion) return;
    loadFailed = products.length === 0;
    showToast(t("toast.unavailable"), friendlyError(error), "error");
  } finally {
    if (requestedVersion === authorizationVersion) {
      toggleShimmer(false);
      renderAll();
    }
  }
}

// The same viewer's new token: /me and the list are read again with no shimmer. The identity drawn before the
// re-authorization is redrawn only if the verified answer differs (or the cleared state was drawn meanwhile); a failed
// /me keeps identity cleared (fail closed). A failed list read keeps the list on screen, like the overlay check's refresh.
async function reloadStore() {
  const requestedVersion = authorizationVersion;
  const [me, items] = await Promise.allSettled([
    apiFetch("/me"),
    apiRequest(`/channels/${encodeURIComponent(channelID)}/items`, { cache: "no-store" }),
  ]);
  if (requestedVersion !== authorizationVersion) return;
  const shown = identityShown;
  const redrawn = identityRedrawn;
  identityPending = false;
  identityShown = null;
  setIdentity(me.status === "fulfilled" ? me.value : null);
  if (me.status === "rejected") showToast(t("toast.unavailable"), friendlyError(me.reason), "error");
  const drawn = !redrawn && shown && shown.shared === identityShared && JSON.stringify(shown.inventory) === JSON.stringify(inventory);
  if (!drawn) renderIdentity();
  if (items.status === "fulfilled" && Array.isArray(items.value.data)) {
    itemsRev = typeof items.value.meta.itemsRev === "string" ? items.value.meta.itemsRev : null;
    applyItems(items.value.data);
  }
}

function noteIdentityDrawn() {
  if (identityPending) identityRedrawn = true;
}

function renderAll() {
  updateBalanceBadge();
  renderStatus();
  renderFilters();
  renderLibrary();
  renderInventory();
  renderUserConfigControls();
  syncTtsInput(false);
  renderDrawerActions();
  ensureCooldownTicker();
}

function applyTheme(theme) {
  document.documentElement.classList.toggle("dark", theme !== "light");
}

applyStaticStrings();
applyTheme(new URLSearchParams(window.location.search).get("theme") || "dark");
restorePreviewVolume();
restoreCooldowns();

function syncKeyboardInset() {
  const viewport = window.visualViewport;
  if (!viewport) return;
  const inset = Math.max(0, Math.round(window.innerHeight - viewport.height - viewport.offsetTop));
  document.documentElement.style.setProperty("--kb", `${inset}px`);
  document.body.classList.toggle("fx--kb", inset > 120);
}
window.visualViewport?.addEventListener("resize", syncKeyboardInset);
window.visualViewport?.addEventListener("scroll", syncKeyboardInset);

if (window.Twitch) {
  // Identity sharing is only requested from a viewer's tap, when a feature needs it.
  Twitch.ext.onAuthorized((auth) => initializeDimaFx(auth));
  Twitch.ext.onContext?.((context, changed) => {
    if (!changed || changed.includes("theme")) applyTheme(context?.theme);
    // Some clients set the feature flags without calling features.onChanged.
    refreshBitsAvailability({ onlyIfChanged: true });
  });
  Twitch.ext.onVisibilityChanged?.((isVisible) => {
    panelVisible = isVisible !== false;
    if (!panelVisible) return;
    void refreshOverlayStatus();
    if (bitsCatalogState === "failed") loadBitsCatalog({ fresh: true });
  });
  syncBitsFeature();
  Twitch.ext.features?.onChanged?.((changed) => {
    if (!Array.isArray(changed) || changed.includes("isBitsEnabled")) refreshBitsAvailability();
  });
  if (Twitch.ext.bits?.onTransactionComplete) {
    Twitch.ext.bits.onTransactionComplete((transaction) => {
      if (!initiatedByViewer(transaction)) return;
      const sku = String(transaction?.product?.sku || "");
      const sameTier = (checkout) => !sku || sku === String(checkout.item.sku);
      const released = releasedCheckouts.filter((checkout) => Date.now() - checkout.releasedAt < RELEASED_MATCH_MS && sameTier(checkout));
      // Each callback resolves at most one checkout. Retain the remaining ambiguity
      // when two same-tier checkouts can both still have a completion in flight.
      releasedCheckouts = releasedCheckouts.filter((checkout) => Date.now() - checkout.releasedAt < RELEASED_MATCH_MS);
      if (!pendingBitsPurchase || !matchesCheckout(transaction, pendingBitsPurchase.item)) {
        // Bits this viewer used elsewhere (another open copy of DimaFX): kept, never lost.
        keepUnmatchedReceipt(transaction);
        return;
      }
      const pending = pendingBitsPurchase;
      pendingBitsPurchase = null;
      clearTimeout(checkoutWatchdog);
      if (checkoutNotice?.itemID === String(pending.item.id)) checkoutNotice = null;
      if (drawerShows(pending.item)) {
        clearTimeout(announcementTimer);
        getEl("fx-bits-live").textContent = "";
        renderDrawerActions();
      }
      // After the panel stopped waiting for one checkout, a newer one for another item (or message) at the same Bits amount
      // can't tell whose answer this is: it never plays the other one; the receipt, still tied to its signed buyer,
      // goes out without an item (credits).
      if (released.some((checkout) => String(checkout.item.id) !== String(pending.item.id) || checkout.action !== pending.action
        || checkout.ttsText !== pending.ttsText)) {
        keepUnmatchedReceipt(transaction, { sendNow: true });
        if (!pending.released) endAction();
        void resumePendingBitsPurchases();
        return;
      }
      releasedCheckouts = releasedCheckouts.filter(entry => entry !== pending);
      // A checkout the panel already stopped waiting for no longer holds it, and leaves whatever sheet is open alone.
      completeBitsPurchase(pending.item, pending.action, transaction, pending.ttsText, { ownsAction: !pending.released });
    });
  }
  if (Twitch.ext.bits?.onTransactionCancelled) {
    Twitch.ext.bits.onTransactionCancelled(() => {
      const pending = pendingBitsPurchase;
      // Cancel has no identifier. An old dialog may have been dismissed while
      // another opened. Retain the current match and let its timeout release it.
      if (pending && !pending.released && releasedCheckouts.some(entry => Date.now() - entry.releasedAt < RELEASED_MATCH_MS)) return;
      releasedCheckouts = releasedCheckouts.filter(entry => entry !== pending);
      pendingBitsPurchase = null;
      clearTimeout(checkoutWatchdog);
      // Only the checkout still holding the panel releases it; a late cancel must not end another action.
      if (pending && !pending.released) endAction();
      // Some Twitch apps cancel at once without showing their window: said under that item's button.
      if (pending) tellCheckout(pending, "cancelled");
    });
  }
  // A Twitch helper error while a checkout waits ends the wait (the checkout stays matched for a late answer). The
  // error itself is never shown: it is technical and may not even be about Bits.
  Twitch.ext.onError?.(() => {
    const pending = pendingBitsPurchase;
    if (pending && !pending.released) releaseCheckout(pending, "error");
  });
} else {
  window.addEventListener("DOMContentLoaded", () => {
    showToast(t("toast.preview"), t("toast.previewDesc"), "info");
    toggleShimmer(false);
    renderAll();
  });
}

// Unanswered paid completions go out as soon as the connection is back.
window.addEventListener("online", () => { void resumePendingBitsPurchases(); });

document.addEventListener("keydown", (event) => {
  if (event.key === "Escape" && getEl("preview-drawer")?.classList.contains("open")) closeDrawer();
});

function switchTab(screenId, tabButton) {
  document.querySelectorAll(".app-screen").forEach((scr) => scr.classList.remove("active"));
  document.querySelectorAll(".nav-tab").forEach((tb) => {
    tb.classList.remove("active");
    tb.removeAttribute("aria-current");
  });
  getEl("screen-" + screenId)?.classList.add("active");
  const button = tabButton || document.querySelector(`.nav-tab[data-tab="${screenId}"]`);
  button?.classList.add("active");
  button?.setAttribute("aria-current", "page");
  document.querySelector(".fx-view")?.scrollTo(0, 0);
  closeDrawer();
}

// ---------- Store ----------

function renderFilters() {
  const container = getEl("fx-filters");
  if (!container) return;
  const counts = products.reduce((acc, item) => ({ ...acc, [item.category]: (acc[item.category] || 0) + 1 }), {});
  const kinds = ["video", "gif", "audio", "tts"].filter((kind) => counts[kind]);
  if (!kinds.includes(currentFilter)) currentFilter = "all";
  // A single type needs no filter row.
  const focusedKind = container.contains(document.activeElement) ? document.activeElement.dataset.kind : null;
  if (kinds.length < 2) {
    container.innerHTML = "";
  } else {
    const chip = (kind, label, count) =>
      `<button type="button" class="fx-filter" aria-pressed="${currentFilter === kind}" data-action="filter" data-kind="${kind}">${escapeHtml(label)} <small>${count}</small></button>`;
    container.innerHTML = chip("all", t("filter.all"), products.length) + kinds.map((kind) => chip(kind, t(`filter.${kind}`), counts[kind])).join("");
  }
  if (focusedKind) focusFirst(container.querySelector(`[data-kind="${CSS.escape(focusedKind)}"]`), container.querySelector(".fx-filter"), getEl("search-bar"), document.querySelector(".nav-tab.active"));
  const search = getEl("fx-search");
  if (search) search.hidden = products.length <= SEARCH_MIN_ITEMS;
}

function thumbHtml(item, { compact = false } = {}) {
  const kind = getPreviewKind(item);
  if (kind === "tts") {
    const text = item.tts?.mode === "fixed" && item.tts.text ? item.tts.text : t("tile.yourText");
    return `<div class="fx-thumb fx-thumb--tts">${compact ? TYPE_ICONS.tts : `<span class="fx-quote">${escapeHtml(text)}</span>`}</div>`;
  }
  if (kind === "video" && item.mediaUrl) {
    // Poster when the server made one; otherwise the first frame loads once the tile nears the viewport.
    const poster = item.image ? ` poster="${escapeHtml(item.image)}"` : "";
    return `<div class="fx-thumb"><video muted playsinline loop preload="none"${poster} data-src="${escapeHtml(item.mediaUrl)}" aria-hidden="true"></video></div>`;
  }
  if (item.image) {
    return `<div class="fx-thumb"><img src="${escapeHtml(item.image)}" alt="" loading="lazy" decoding="async" /></div>`;
  }
  return `<div class="fx-thumb fx-thumb--audio">${compact ? TYPE_ICONS.audio : '<span class="fx-wave" aria-hidden="true"><span></span><span></span><span></span><span></span><span></span><span></span><span></span></span>'}</div>`;
}

function quickPlan(item) {
  const config = getConfig();
  const action = config.quickPurchaseAction === "save" && identityShared && !isCustomTtsItem(item) ? "save" : "use_now";
  // Logged-out viewers can still start Bits checkout (Twitch asks them to log in); everything else needs an account.
  if (!viewerLoggedIn && (isFreeItem(item) || isCustomTtsItem(item))) return { pay: "login", action };
  if (isFreeItem(item)) return { pay: "free", action };
  const creditsCover = identityShared && getBalance() >= item.priceValue;
  const checking = bitsChecking(item);
  if (creditsCover && (config.quickPurchasePriority === "credits_first" || (!bitsReady(item) && !checking))) return { pay: "credits", action };
  if (checking) return { pay: "checking", action };
  if (!bitsReady(item)) return { pay: "off", action };
  return { pay: "bits", action };
}

function quickActionEnabled(item) {
  return overlayConnected && !["login", "off", "checking"].includes(quickPlan(item).pay);
}

function quickActionLabel(item) {
  const plan = quickPlan(item);
  if (plan.pay === "login") return escapeHtml(t("tile.login"));
  if (!canUseViewerInput(item)) return escapeHtml(t("share.button"));
  if (!overlayConnected) return escapeHtml(t("tile.offline"));
  if (plan.pay === "off") return escapeHtml(t("tile.bitsOff"));
  if (plan.pay === "checking") return escapeHtml(t("status.checkingShort"));
  const price = formatNumber(item.priceValue);
  if (confirmingCreditsFor === String(item.id)) return escapeHtml(t("tile.confirmCredits", { price }));
  if (plan.pay === "free") return `${PLAY_SVG}${escapeHtml(t(plan.action === "save" ? "tile.saveFree" : "tile.free"))}`;
  if (plan.pay === "credits") return `${PLAY_SVG}${escapeHtml(t("tile.credits", { price }))}`;
  return `${GEM_SVG}${escapeHtml(t("price.bits", { price }))}`;
}

function quickActionClass(item) {
  if (confirmingCreditsFor === String(item.id)) return "confirm";
  return quickPlan(item).pay;
}

function quickActionAria(item) {
  const plan = quickPlan(item);
  if (plan.pay === "login") return `${item.name}: ${t("status.loggedOut")}`;
  if (!canUseViewerInput(item)) return `${t("share.button")}: ${item.name}`;
  if (plan.pay === "off") return `${item.name}: ${t("sheet.bitsOff")}`;
  if (plan.pay === "checking") return `${item.name}: ${t("bits.checking")}`;
  const price = plan.pay === "free" ? t("price.free") : plan.pay === "credits" ? t("tile.credits", { price: formatNumber(item.priceValue) }) : t("price.bits", { price: formatNumber(item.priceValue) });
  const verb = plan.action === "save" ? t("sheet.save") : t("sheet.playNow");
  return `${verb}: ${item.name} · ${price}`;
}

function renderLibrary() {
  noteIdentityDrawn();
  const grid = getEl("media-grid");
  const emptyState = getEl("empty-state");
  if (!grid) return;
  const query = searchQuery.trim().toLowerCase();
  const filtered = products.filter((item) => {
    const matchesCategory = currentFilter === "all" || item.category === currentFilter;
    const matchesSearch = !query || item.name.toLowerCase().includes(query) || item.description.toLowerCase().includes(query);
    return matchesCategory && matchesSearch;
  });

  if (emptyState) {
    emptyState.hidden = filtered.length > 0 || getEl("skeleton-loader")?.classList.contains("active");
    const failed = loadFailed && products.length === 0;
    getEl("fx-empty-title").textContent = t(failed ? "store.loadFailedTitle" : products.length ? "store.noMatchTitle" : "store.emptyTitle");
    getEl("fx-empty-desc").textContent = t(failed ? "store.loadFailedDesc" : products.length ? "store.noMatchDesc" : "store.emptyDesc");
    emptyState.querySelector(".fx-btn")?.remove();
    if (failed && authToken) {
      emptyState.insertAdjacentHTML("beforeend", `<button type="button" class="fx-btn fx-btn--primary fx-btn--sm" data-action="retry">${escapeHtml(t("store.retry"))}</button>`);
    }
  }

  const now = Date.now();
  const focus = captureListFocus(grid, ".fx-tile");
  const view = grid.closest(".fx-view");
  const scrollTop = view?.scrollTop;
  grid.innerHTML = filtered.map((item) => {
    const owned = identityShared ? getInventoryQuantity(item.id) : 0;
    const isNew = item.createdAt && now - item.createdAt < NEW_ITEM_MS;
    const id = escapeHtml(item.id);
    const tags = [
      `<span class="fx-tag fx-tag--type">${TYPE_ICONS[getPreviewKind(item)] || ""}${escapeHtml(item.categoryLabel)}</span>`,
      isNew ? `<span class="fx-tag fx-tag--new">${escapeHtml(t("tile.new"))}</span>` : "",
      owned ? `<span class="fx-tag fx-tag--owned">${escapeHtml(ownedLabel(owned))}</span>` : !isFreeItem(item) && item.duration ? `<span class="fx-tag fx-tag--time">${escapeHtml(item.duration)}</span>` : "",
    ].join("");
    return `
      <article class="fx-tile media-card" data-id="${id}">
        <button type="button" class="fx-tile__open" data-action="open" data-id="${id}" aria-label="${escapeHtml(t("tile.open", { name: item.name }))}">
          ${thumbHtml(item).replace("</div>", `${tags}</div>`)}
          <span class="fx-tile__name card-title">${escapeHtml(item.name)}</span>
        </button>
        <div class="fx-tile__buy">${quickButtonHtml(item, id)}</div>
      </article>`;
  }).join("");
  observeThumbs(grid);
  if (view && view.scrollTop !== scrollTop) view.scrollTop = scrollTop;
  restoreListFocus(grid, focus, ".fx-tile", ".fx-tile__open");
}

// A paused tile turns gray with the seconds left; only a button that would work right now waits (an offline, logged-out
// or Bits-off tile keeps saying why), and the share button isn't a play.
function quickButtonHtml(item, id) {
  const cooldown = quickActionEnabled(item) && canUseViewerInput(item) ? cooldownFor(item, { tile: true }) : null;
  if (cooldown) {
    return `<button type="button" class="fx-price price-btn is-cooling"${cooldownAttrs(cooldown, cooldownScopesFor(item, { tile: true }), quickActionAria(item), "wait", item.id)} data-action="quick" data-id="${id}">${CLOCK_SVG}<span class="fx-cd__n">${escapeHtml(cooldownText(cooldown, "wait"))}</span></button>`;
  }
  return `<button type="button" class="fx-price price-btn ${quickActionClass(item)}" ${quickActionEnabled(item) ? "" : "disabled"} aria-label="${escapeHtml(quickActionAria(item))}" data-action="quick" data-id="${id}">${quickActionLabel(item)}</button>`;
}

function loadVideoFrame(video) {
  if (video.getAttribute("src")) return;
  video.src = video.poster ? video.dataset.src : `${video.dataset.src}#t=0.1`;
  video.preload = "metadata";
}

function observeThumbs(root) {
  const videos = root.querySelectorAll("video[data-src]");
  if (!videos.length) return;
  thumbObserver?.disconnect();
  if (!("IntersectionObserver" in window)) {
    videos.forEach(loadVideoFrame);
  } else {
    thumbObserver = new IntersectionObserver((entries) => {
      entries.forEach((entry) => {
        if (!entry.isIntersecting) return;
        loadVideoFrame(entry.target);
        thumbObserver.unobserve(entry.target);
      });
    }, { rootMargin: "120px" });
    videos.forEach((video) => thumbObserver.observe(video));
  }
  // Muted motion preview on mouse hover; touch users get the full preview in the sheet.
  videos.forEach((video) => {
    const tile = video.closest(".fx-tile");
    tile?.addEventListener("pointerenter", (event) => {
      if (event.pointerType !== "mouse" || window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
      loadVideoFrame(video);
      video.play().catch(() => undefined);
    });
    tile?.addEventListener("pointerleave", () => {
      video.pause();
      try { video.currentTime = video.poster ? 0 : 0.1; } catch { /* not loaded yet */ }
    });
  });
}

function filterCategory(category, buttonElement) {
  currentFilter = category;
  document.querySelectorAll(".fx-filter").forEach((btn) => btn.setAttribute("aria-pressed", String(btn === buttonElement)));
  renderLibrary();
}

function handleSearch(query) {
  searchQuery = query;
  renderLibrary();
}

function toggleShimmer(forceState = null) {
  const loader = getEl("skeleton-loader");
  if (!loader) return;
  const activate = forceState !== null ? forceState : !loader.classList.contains("active");
  loader.classList.toggle("active", activate);
}

// ---------- Saved items ----------

function requestIdShare() {
  window.Twitch?.ext?.actions?.requestIdShare?.();
}

function renderInventory() {
  noteIdentityDrawn();
  const list = getEl("inventory-list");
  const badge = getEl("fx-saved-count");
  if (!list) return;

  const focus = captureListFocus(list, ".inventory-card");
  const savedItems = identityShared ? products.filter((item) => getInventoryQuantity(item.id) > 0) : [];
  const savedTotal = savedItems.reduce((total, item) => total + getInventoryQuantity(item.id), 0);
  if (badge) {
    badge.hidden = savedTotal === 0;
    badge.textContent = savedTotal > 99 ? "99+" : String(savedTotal);
  }

  if (!identityShared) {
    list.innerHTML = viewerLoggedIn ? `
      <div class="fx-card fx-card--cta">
        <div class="fx-label">${escapeHtml(t("share.title"))}</div>
        <p class="fx-note" style="margin:0">${escapeHtml(t("share.desc"))}</p>
        <button type="button" class="fx-btn fx-btn--primary fx-btn--sm" data-action="share">${escapeHtml(t("share.button"))}</button>
      </div>` : `
      <div class="fx-card fx-card--cta">
        <div class="fx-label">${escapeHtml(t("status.loggedOut"))}</div>
        <p class="fx-note" style="margin:0">${escapeHtml(t("share.desc"))}</p>
      </div>`;
    restoreListFocus(list, focus, ".inventory-card", ".btn-use-item");
    return;
  }
  if (savedItems.length === 0) {
    list.innerHTML = `
      <div class="fx-empty">
        <div class="fx-empty__title">${escapeHtml(t("saved.emptyTitle"))}</div>
        <div class="fx-empty__desc">${escapeHtml(t("saved.emptyDesc"))}</div>
        <button type="button" class="fx-btn fx-btn--sm" data-action="tab" data-target="store">${escapeHtml(t("saved.browse"))}</button>
      </div>`;
    restoreListFocus(list, focus, ".inventory-card", ".btn-use-item");
    return;
  }

  const playButton = (item) => {
    const label = t("saved.playAria", { name: item.name });
    const id = escapeHtml(item.id);
    const cooldown = overlayConnected ? playCooldownFor(item, { saved: true }) : null;
    return cooldown
      ? `<button type="button" class="fx-btn fx-btn--primary fx-btn--sm btn-use-item is-cooling"${cooldownAttrs(cooldown, playScopes(item, { saved: true }), label, "wait", item.id)} data-action="redeem" data-id="${id}">${CLOCK_SVG}<span class="fx-cd__n">${escapeHtml(cooldownText(cooldown, "wait"))}</span></button>`
      : `<button type="button" class="fx-btn fx-btn--primary fx-btn--sm btn-use-item" ${overlayConnected ? "" : "disabled"} aria-label="${escapeHtml(label)}" data-action="redeem" data-id="${id}">${PLAY_SVG}${escapeHtml(t("saved.play"))}</button>`;
  };
  list.innerHTML = savedItems.map((item) => `
    <div class="fx-row inventory-card">
      ${thumbHtml(item, { compact: true })}
      <div style="min-width:0">
        <div class="fx-row__name">${escapeHtml(item.name)}</div>
        <div class="fx-row__meta">${escapeHtml(item.categoryLabel)} · ${escapeHtml(t(getInventoryQuantity(item.id) === 1 ? "saved.countOne" : "saved.count", { count: getInventoryQuantity(item.id) }))}</div>
      </div>
      ${playButton(item)}
    </div>`).join("");
  list.querySelectorAll("video[data-src]").forEach(loadVideoFrame);
  restoreListFocus(list, focus, ".inventory-card", ".btn-use-item");
}

// ---------- Detail sheet ----------

function getTtsInputText() {
  return (getEl("tts-text-input")?.value || "").trim();
}

function onTtsTextInput() {
  syncTtsLimit();
  renderDrawerActions();
}

// The box follows the open item's limit. A lower maxlength never cuts what is already typed (browsers keep a longer
// value set before; it only stops more typing), so an over-long draft stays whole, is marked invalid and says how many
// characters to remove. A limit change while the sheet is open is announced once.
function syncTtsLimit() {
  const input = getEl("tts-text-input");
  if (!input) return;
  const item = selectedItem;
  const shown = getEl("tts-input-wrap")?.hidden === false && isCustomTtsItem(item) && !input.disabled;
  const max = ttsLimit(item);
  if (input.maxLength !== max) input.maxLength = max;
  const count = input.value.length;
  const over = shown && count > max;
  if (over) input.setAttribute("aria-invalid", "true");
  else input.removeAttribute("aria-invalid");
  const counter = getEl("tts-char-count");
  if (counter) {
    counter.innerHTML = `<span aria-hidden="true">${formatNumber(count)} / ${formatNumber(max)}</span>`
      + `<span class="fx-sr">${escapeHtml(t(max === 1 ? "tts.countOne" : "tts.count", { count: formatNumber(count), max: formatNumber(max) }))}</span>`;
    counter.classList.toggle("fx-hint--warn", over);
  }
  const hint = getEl("tts-limit-hint");
  if (hint) {
    hint.hidden = !over;
    hint.textContent = over ? ttsTooLongText(item) : "";
  }
  if (!shown) {
    drawnTtsLimit = null;
    return;
  }
  const key = `${drawerVersion}|${item.id}`;
  if (drawnTtsLimit && drawnTtsLimit.key === key && drawnTtsLimit.max !== max) {
    ttsLimitNotice = over ? `${t(max === 1 ? "tts.limitChangedOne" : "tts.limitChanged", { max: formatNumber(max) })} ${ttsTooLongText(item)}` : t(max === 1 ? "tts.limitChangedOne" : "tts.limitChanged", { max: formatNumber(max) });
    announce(ttsLimitNotice);
  }
  drawnTtsLimit = { key, max };
}

function syncTtsInput(reset = true) {
  if (!reset && !drawerShows(selectedItem)) return;
  noteIdentityDrawn();
  const wrap = getEl("tts-input-wrap");
  if (!wrap) return;
  const show = identityShared && isCustomTtsItem(selectedItem);
  wrap.hidden = !show;
  const input = getEl("tts-text-input");
  if (input) {
    const itemID = String(selectedItem?.id || "");
    if (!show && !reset && input.value) draftStash = { itemID, channelID, viewer: viewerOpaqueID, text: input.value };
    if (reset) draftStash = null;
    // Another account or channel never gets this viewer's typed message.
    if (draftStash && (draftStash.channelID !== channelID || draftStash.viewer !== viewerOpaqueID)) draftStash = null;
    input.disabled = !show;
    if (!show || reset) input.value = "";
    if (show && !input.value && draftStash?.itemID === itemID) {
      input.value = draftStash.text;
      draftStash = null;
    }
  }
  if (show) onTtsTextInput();
  else syncTtsLimit();
}

function openDrawerById(itemId, trigger) {
  const item = products.find((candidate) => String(candidate.id) === String(itemId));
  if (item) openDrawer(item, trigger);
}

function openDrawer(item, trigger = document.activeElement) {
  drawerVersion++;
  clearTimeout(announcementTimer);
  getEl("fx-bits-live").textContent = "";
  if (bitsContinuation && String(bitsContinuation.item.id) !== String(item.id)) bitsContinuation = null;
  selectedItem = item;
  blockedTtsText = null;
  drawerReturnFocus = trigger instanceof HTMLElement ? trigger : null;
  drawerReturnTarget = drawerReturnFocus?.dataset.action ? { action: drawerReturnFocus.dataset.action, id: drawerReturnFocus.dataset.id } : null;
  // Custom-text TTS items cannot be saved: the text only exists at purchase time.
  const wantsSave = getConfig().quickPurchaseAction === "save" && identityShared;
  selectedAction = wantsSave && !isCustomTtsItem(item) ? "save" : "use_now";
  checkoutNotice = null;
  resetPlayer();
  syncDrawerPreview();
  renderDrawerHeader(item);
  syncTtsInput();
  renderDrawerActions();
  const drawer = getEl("preview-drawer");
  drawer.hidden = false;
  // Force layout so the slide-in transition runs after un-hiding.
  void drawer.offsetHeight;
  drawer.classList.add("open");
  getEl("drawer-backdrop")?.classList.add("open");
  // A modal sheet: keyboard and screen-reader focus can't wander behind it.
  document.querySelector(".fx-app")?.setAttribute("inert", "");
  drawer.querySelector(".fx-sheet__close")?.focus({ preventScroll: true });
}

// Title, amount and description; redrawn in place when the item list changes while the sheet is open.
function renderDrawerHeader(item) {
  getEl("drawer-title").textContent = item.name;
  const meta = [
    `<span class="fx-chip fx-chip--accent">${TYPE_ICONS[getPreviewKind(item)] || ""}${escapeHtml(item.categoryLabel)}</span>`,
    isFreeItem(item)
      ? `<span class="fx-chip fx-chip--ok">${escapeHtml(t("price.free"))}</span>`
      : `<span class="fx-chip fx-chip--gold">${GEM_SVG}${escapeHtml(t("price.bits", { price: formatNumber(item.priceValue) }))}</span>`,
  ];
  const owned = identityShared ? getInventoryQuantity(item.id) : 0;
  if (owned) meta.push(`<span class="fx-chip fx-chip--muted">${escapeHtml(ownedLabel(owned))}</span>`);
  getEl("drawer-subtitle").innerHTML = meta.join("");
  const descEl = getEl("drawer-desc");
  if (descEl) {
    const fixed = item.category === "tts" && item.tts?.mode === "fixed" && item.tts.text;
    descEl.innerHTML = `${escapeHtml(item.description)}${fixed ? `<q>${escapeHtml(t("sheet.fixedTts"))} “${escapeHtml(item.tts.text)}”</q>` : ""}`;
    descEl.hidden = !item.description && !fixed;
  }
}

// Re-rendering the sheet's buttons keeps keyboard focus on the same control (or the close button if it's gone),
// so it never drops to the page body.
function setDrawerActionsHtml(container, html) {
  const focused = container.contains(document.activeElement) ? document.activeElement : null;
  const key = focused && (focused.dataset.action ? `[data-action="${CSS.escape(focused.dataset.action)}"]`
    : focused.name ? `input[name="${CSS.escape(focused.name)}"][value="${CSS.escape(focused.value)}"]` : null);
  container.innerHTML = html;
  if (!focused) return;
  const target = key && container.querySelector(key);
  (target && !target.disabled ? target : getEl("preview-drawer")?.querySelector(".fx-sheet__close"))?.focus({ preventScroll: true });
}

function renderDrawerActions() {
  noteIdentityDrawn();
  const actionContainer = document.querySelector(".drawer-actions");
  if (!actionContainer || !selectedItem) return;
  const item = selectedItem;
  const isFree = isFreeItem(item);
  const customTts = isCustomTtsItem(item);
  if (!viewerLoggedIn && (isFree || isCustomTtsItem(item))) {
    setDrawerActionsHtml(actionContainer, `<p class="fx-hint">${escapeHtml(t("sheet.loginNeeded"))}</p>`);
    return;
  }
  if (!canUseViewerInput(item)) {
    setDrawerActionsHtml(actionContainer, `<p class="fx-hint">${escapeHtml(t("custom.needsIdentity"))}</p><button type="button" class="fx-btn fx-btn--primary" data-action="share">${escapeHtml(t("share.button"))}</button>`);
    return;
  }
  const ttsMissing = customTts && !getTtsInputText();
  const ttsOver = customTts && ttsTooLong(item);
  const ttsRefused = customTts && blockedTtsText !== null && blockedTtsText === getTtsInputText();
  // Custom-text TTS items must be used immediately — the viewer's text only exists in this purchase request.
  const saveDisabled = !identityShared || customTts;
  const price = formatNumber(item.priceValue);
  const balance = getBalance();
  const saving = selectedAction === "save";
  const html = [];

  if (!customTts) {
    html.push(`
      <div class="fx-seg" role="radiogroup" aria-label="${escapeHtml(t("sheet.actionLabel"))}">
        <label><input type="radio" name="fx-action" value="use_now" ${saving ? "" : "checked"} /><span>${escapeHtml(t("sheet.playNow"))}</span></label>
        <label><input type="radio" name="fx-action" value="save" ${saving ? "checked" : ""} ${saveDisabled ? "disabled" : ""} /><span>${escapeHtml(t("sheet.save"))}</span></label>
      </div>`);
  }

  // A pause from the server turns each button that would work right now gray with the seconds left; buttons that are
  // off for another reason stay as they are.
  const cooldown = cooldownFor(item);
  const scopes = cooldownScopesFor(item);
  const waiting = pendingBitsPurchase && !pendingBitsPurchase.released && String(pendingBitsPurchase.item.id) === String(item.id);
  const notice = checkoutNotice?.itemID === String(item.id) ? checkoutNotice : null;
  const showContinue = overlayConnected && !cooldown && !ttsMissing && !ttsOver && !ttsRefused && !waiting && !notice
    && amountNotice !== drawerVersion && bitsReady(item) && continuationFor(item, selectedAction);
  const buyButton = (kind, action, disabled, icon, label, extra = "") => cooldown && !disabled
    ? `<button type="button" class="drawer-buy-btn ${kind} sheet-btn-buy is-cooling"${cooldownAttrs(cooldown, scopes, label, "secs", item.id)} data-action="${action}">${icon}<span>${escapeHtml(label)}</span><span class="fx-cd__n">${escapeHtml(cooldownText(cooldown, "secs"))}</span></button>`
    : `<button type="button" class="drawer-buy-btn ${kind} sheet-btn-buy" ${disabled ? "disabled" : ""}${extra} data-action="${action}">${icon}<span>${escapeHtml(label)}</span></button>`;
  if (isFree) {
    const disabled = (saving && saveDisabled) || ttsMissing || ttsOver || !overlayConnected;
    html.push(buyButton("free", "buy-free", disabled, PLAY_SVG, t(saving ? "sheet.saveFree" : "sheet.playFree")));
  } else {
    const bitsDisabled = (saving && saveDisabled) || ttsMissing || ttsOver || !overlayConnected;
    if (bitsReady(item)) {
      const described = showContinue ? ' aria-describedby="fx-bits-continue"' : "";
      html.push(buyButton("bits", "buy-bits", bitsDisabled, GEM_SVG, t(saving ? "sheet.saveBits" : "sheet.buyBits", { price }), described));
    }
    if (identityShared && balance >= item.priceValue) {
      const creditsOk = overlayConnected && !ttsMissing && !ttsOver;
      html.push(buyButton("credits", "buy-credits", !creditsOk, "", t("sheet.buyCredits", { price, balance: formatNumber(balance) })));
    }
  }

  if (!overlayConnected && overlayChecked) {
    html.push(`<p class="fx-hint fx-hint--warn">${escapeHtml(t("sheet.offline", { channel: channelLabel() }))}</p>`);
  } else if (waiting) {
    html.push(`<p class="fx-hint fx-hint--wait">${escapeHtml(t("checkout.waiting"))}</p>`);
  } else if (notice) {
    html.push(`<p class="fx-hint${notice.kind === "cancelled" ? "" : " fx-hint--warn"}">${escapeHtml(notice.text)}</p>`);
  } else if (!isFree && bitsChecking(item) && !(identityShared && balance >= item.priceValue)) {
    html.push(`<p class="fx-hint">${escapeHtml(t("bits.checking"))}</p>`);
  } else if (!isFree && !bitsReady(item) && !(identityShared && balance >= item.priceValue)) {
    html.push(`<p class="fx-hint fx-hint--warn">${escapeHtml(t("sheet.bitsOff"))}</p>`);
  } else if (ttsRefused) {
    html.push(`<p class="fx-hint fx-hint--warn" role="alert">${escapeHtml(t("tts.blocked"))}</p>`);
  } else if (amountNotice === drawerVersion) {
    html.push(`<p class="fx-hint fx-hint--warn">${escapeHtml(t("sheet.amountChangedShort"))}</p>`);
  } else if (ttsMissing) {
    html.push(`<p class="fx-hint">${escapeHtml(t("sheet.needText"))}</p>`);
  } else if (ttsOver) {
    html.push(`<p class="fx-hint fx-hint--warn">${escapeHtml(t("sheet.shortenText"))}</p>`);
  } else if (cooldown) {
    html.push(`<p class="fx-hint">${escapeHtml(t(`cooldown.${cooldown.scope}`, { channel: channelLabel(), name: item.name }))}</p>`);
  } else if (showContinue) {
    html.push(`<p class="fx-hint" id="fx-bits-continue">${escapeHtml(t("bits.tapAgain"))}</p>`);
  } else {
    html.push(`<p class="fx-hint">${escapeHtml(saving ? t("sheet.willSave") : t("sheet.willPlay", { channel: channelLabel() }))}</p>`);
  }

  if (customTts && identityShared) html.push(`<p class="fx-hint">${escapeHtml(t("tts.note"))}</p>`);
  if (identityShared) {
    if (!isFree) html.push(`<p class="fx-trust">${SHIELD_SVG}<span>${escapeHtml(t("sheet.trust"))}</span></p>`);
  } else if (!viewerLoggedIn) {
    html.push(`<p class="fx-hint">${escapeHtml(t("status.loggedOut"))}</p>`);
  } else {
    html.push(`<p class="fx-trust">${SHIELD_SVG}<span><button type="button" class="fx-link" data-action="share">${escapeHtml(t("sheet.shareLink"))}</button> ${escapeHtml(t("sheet.shareForMore"))}</span></p>`);
  }

  setDrawerActionsHtml(actionContainer, html.join(""));
}

function setDrawerAction(action) {
  selectedAction = action === "save" && identityShared && !isCustomTtsItem(selectedItem) ? "save" : "use_now";
  renderDrawerActions();
}

function closeDrawer() {
  drawerVersion++;
  clearTimeout(announcementTimer);
  getEl("fx-bits-live").textContent = "";
  bitsContinuation = null;
  checkoutNotice = null;
  const drawer = getEl("preview-drawer");
  const wasOpen = drawer?.classList.contains("open");
  drawer?.classList.remove("open");
  getEl("drawer-backdrop")?.classList.remove("open");
  document.querySelector(".fx-app")?.removeAttribute("inert");
  drawnTtsLimit = null;
  const ttsWrap = getEl("tts-input-wrap");
  if (ttsWrap) ttsWrap.hidden = true;
  resetPlayer();
  if (wasOpen) {
    setTimeout(() => { if (!drawer.classList.contains("open")) drawer.hidden = true; }, 260);
    // The grid may have re-rendered while the sheet was open: return to the same control on the same tile.
    const id = CSS.escape(String(drawerReturnTarget?.id ?? ""));
    const target = drawerReturnFocus?.isConnected ? drawerReturnFocus
      : drawerReturnTarget && document.querySelector(`.fx-app [data-action="${CSS.escape(drawerReturnTarget.action)}"][data-id="${id}"]`);
    // The item may be gone (removed while the sheet was open) or its button off: the tile, then any tile, then the tab.
    focusFirst(target, drawerReturnTarget && document.querySelector(`.fx-app .fx-tile__open[data-id="${id}"]`),
      document.querySelector(".fx-app .app-screen.active .fx-tile__open"), document.querySelector(".nav-tab.active"));
  }
  drawerReturnFocus = null;
  drawerReturnTarget = null;
}

// ---------- Preview player ----------

function formatTime(seconds) {
  if (isNaN(seconds) || seconds === Infinity || !seconds) return "0:00";
  const floored = Math.max(0, Math.floor(seconds));
  return `${Math.floor(floored / 60)}:${String(floored % 60).padStart(2, "0")}`;
}

function updatePlayerTime() {
  const timeEl = getEl("player-time");
  if (!timeEl) return;
  let duration = 0;
  if (previewPlayer && Number.isFinite(previewPlayer.duration) && previewPlayer.duration > 0) {
    duration = previewPlayer.duration;
  } else if (selectedItem?.durationMs) {
    duration = selectedItem.durationMs / 1000;
  }
  timeEl.hidden = !duration;
  timeEl.textContent = isPlaying && previewPlayer
    ? `${formatTime(previewPlayer.currentTime)} / ${formatTime(duration)}`
    : formatTime(duration);
}

function getPreviewVolume() {
  const raw = Number(getEl("preview-volume")?.value);
  if (!Number.isFinite(raw)) return 0;
  return Math.min(1, Math.max(0, raw / 100));
}

function setPreviewVolume(value, { remember = true } = {}) {
  const slider = getEl("preview-volume");
  if (!slider) return;
  const next = Math.min(100, Math.max(0, Math.round(Number(value) || 0)));
  slider.value = String(next);
  onPreviewVolumeInput(slider, { remember });
}

function onPreviewVolumeInput(slider, { remember = true } = {}) {
  const value = Number(slider.value);
  const label = getEl("val-volume");
  if (label) label.textContent = value > 0 ? `${value}%` : t("settings.volumeOff");
  slider.style.setProperty("--pct", String(value / 100));
  if (previewPlayer) {
    previewPlayer.volume = getPreviewVolume();
    previewPlayer.muted = value === 0;
  }
  if (remember) {
    try { localStorage.setItem(PREVIEW_VOLUME_KEY, String(value)); } catch { /* not remembered in this browser */ }
  }
  syncSoundButton();
}

function syncSoundButton() {
  const button = getEl("player-sound");
  if (!button) return;
  const on = getPreviewVolume() > 0;
  button.setAttribute("aria-pressed", String(on));
  button.setAttribute("aria-label", t(on ? "sheet.soundOff" : "sheet.soundOn"));
  button.classList.toggle("is-on", on);
}

function togglePreviewSound() {
  const current = Number(getEl("preview-volume")?.value || 0);
  if (current > 0) {
    lastAudibleVolume = current;
    setPreviewVolume(0);
  } else {
    setPreviewVolume(lastAudibleVolume || 60);
  }
}

function restorePreviewVolume() {
  let saved = 0;
  try { saved = Number(localStorage.getItem(PREVIEW_VOLUME_KEY) || 0); } catch { saved = 0; }
  if (saved > 0) lastAudibleVolume = saved;
  setPreviewVolume(saved, { remember: false });
}

function setActionInFlight(next) {
  actionInFlight = next;
  document.body.classList.toggle("dimafx-busy", next);
  for (const el of document.querySelectorAll(".drawer-actions, #media-grid")) el.setAttribute("aria-busy", String(next));
}

function beginAction() {
  if (actionInFlight) return false;
  amountNotice = -1;
  checkoutNotice = null;
  setActionInFlight(true);
  return true;
}

function endAction() {
  setActionInFlight(false);
}

function getPreviewKind(item) {
  const category = String(item?.category || "").toLowerCase();
  const mediaType = String(item?.mediaType || "").toLowerCase();
  if (category === "tts") return "tts";
  if (category === "video" || mediaType.startsWith("video")) return "video";
  if (category === "gif" || mediaType === "gif" || mediaType.startsWith("image")) return "gif";
  return "audio";
}

function getPreviewWidget() {
  return getEl("player-widget");
}

function syncDrawerPreview() {
  const widget = getPreviewWidget();
  if (!widget || !selectedItem) return;
  const kind = getPreviewKind(selectedItem);
  widget.dataset.previewKind = kind;
  const visual = widget.querySelector(".preview-visual");
  visual.innerHTML = "";
  visual.hidden = kind === "audio" || kind === "tts";
  if (kind === "video" && selectedItem.mediaUrl) {
    const video = document.createElement("video");
    video.className = "preview-video";
    video.src = selectedItem.image ? selectedItem.mediaUrl : `${selectedItem.mediaUrl}#t=0.1`;
    if (selectedItem.image) video.poster = selectedItem.image;
    video.playsInline = true;
    video.preload = "metadata";
    video.setAttribute("playsinline", "");
    visual.appendChild(video);
  } else if (kind === "gif") {
    const src = selectedItem.mediaUrl || selectedItem.image;
    if (src) {
      const img = document.createElement("img");
      img.className = "preview-gif";
      img.src = src;
      img.alt = "";
      visual.appendChild(img);
    }
  }
  const quote = getEl("fx-stage-quote");
  if (quote) quote.textContent = kind === "tts" ? (selectedItem.tts?.mode === "fixed" && selectedItem.tts.text ? selectedItem.tts.text : t("tile.yourText")) : "";
  const play = getEl("player-play");
  if (play) play.hidden = kind === "tts" || kind === "gif" || !selectedItem.mediaUrl;
  const sound = getEl("player-sound");
  if (sound) sound.hidden = !play || play.hidden;
  syncSoundButton();
  updatePlayerTime();
}

function startPreviewTicker() {
  clearInterval(playInterval);
  playInterval = setInterval(() => {
    document.querySelectorAll(".wave-bar").forEach((bar) => {
      bar.style.height = Math.floor(Math.random() * 80 + 20) + "%";
    });
    updatePlayerTime();
  }, 140);
}

function togglePlayPreview() {
  if (!selectedItem) return;
  const kind = getPreviewKind(selectedItem);
  if (kind === "gif") return;
  if (isPlaying) return resetPlayer();
  if (kind === "video") {
    const video = getPreviewWidget()?.querySelector(".preview-video");
    if (!video?.src) return;
    previewPlayer = video;
  } else {
    if (!selectedItem.mediaUrl) {
      showToast(t("toast.previewUnavailable"), kind === "tts" ? t("toast.previewTts") : t("toast.previewNone"), "info");
      return;
    }
    previewPlayer = new Audio(selectedItem.mediaUrl);
  }
  previewPlayer.volume = getPreviewVolume();
  previewPlayer.muted = getPreviewVolume() === 0;
  if (previewPlayer.muted) showToast(t("toast.muted"), t("toast.mutedDesc"), "info");
  previewPlayer.onloadedmetadata = updatePlayerTime;
  previewPlayer.ontimeupdate = updatePlayerTime;
  previewPlayer.onended = resetPlayer;
  previewPlayer.play().catch(() => showToast(t("toast.previewBlocked"), t("toast.previewBlockedDesc"), "error"));
  isPlaying = true;
  getPreviewWidget()?.classList.add("playing");
  if (kind === "audio") startPreviewTicker();
  else playInterval = setInterval(updatePlayerTime, 250);
}

function resetPlayer() {
  if (previewPlayer) {
    previewPlayer.pause();
    try {
      previewPlayer.currentTime = 0;
    } catch {
      // Replaced media nodes can throw here.
    }
    if (!(previewPlayer instanceof HTMLVideoElement)) {
      previewPlayer = null;
    }
  }
  clearInterval(playInterval);
  isPlaying = false;
  getPreviewWidget()?.classList.remove("playing");
  document.querySelectorAll(".wave-bar").forEach((bar) => (bar.style.height = "20%"));
  updatePlayerTime();
}

// ---------- Purchases ----------

let waitingForTile = false;
async function quickPurchase(itemId) {
  // Only resume a single tap if the same offer is still displayed to the same viewer.
  // A changed wallet, action or amount replaces the tile and needs a fresh tap.
  if (waitingForTile || actionInFlight) return;
  if (identityPending) {
    const version = authorizationVersion;
    const tile = document.querySelector(`.fx-tile[data-id="${CSS.escape(String(itemId))}"] .price-btn`);
    waitingForTile = true;
    try { await waitForIdentity(); } finally { waitingForTile = false; }
    if (version !== authorizationVersion || !tile?.isConnected || tile.disabled || actionInFlight) return;
  }
  const item = products.find((candidate) => String(candidate.id) === String(itemId));
  if (!item) return;
  if (cooldownFor(item, { tile: true })) return renderPlayButtons();
  // Custom-text TTS needs the sheet's message input — quick-buy can't collect it.
  if (isCustomTtsItem(item)) {
    openDrawer(item);
    return;
  }
  const plan = quickPlan(item);
  if (plan.pay === "free") {
    // Free items trigger immediately without the Bits/credits flow.
    triggerFreeItem(item, plan.action);
    return;
  }
  if (plan.pay === "credits") {
    // Twitch confirms Bits itself; credits need a second tap so one tap never spends them.
    if (confirmingCreditsFor !== String(item.id)) {
      confirmingCreditsFor = String(item.id);
      clearTimeout(confirmTimer);
      confirmTimer = setTimeout(() => { confirmingCreditsFor = null; renderLibrary(); }, 4000);
      renderLibrary();
      document.querySelector(`.fx-tile[data-id="${CSS.escape(String(item.id))}"] .price-btn`)?.focus();
      return;
    }
    confirmingCreditsFor = null;
    clearTimeout(confirmTimer);
    renderLibrary();
    buyWithCredits(item, plan.action);
    return;
  }
  buyWithBits(item, plan.action);
}

// What the server did with a play, in the viewer's language. A paid play it couldn't deliver is made good (credits or
// the saved copy back) instead of failing, so only a queued or saved answer is told as a success. `via` is how it was
// used: "bits", "credits", "saved" or "free". Resumed receipts leave whatever sheet is open alone (closeSheet: false).
function applyOutcome(item, action, data, { via = "bits", ttsText, closeSheet = true } = {}) {
  const name = item.name;
  const credits = Number(data?.madeGood?.credits) || 0;
  const restored = data?.restored === true || data?.madeGood?.saved === true;
  if (data?.blocked && !credits && !restored) {
    // Refused before anything was used: the sheet stays open so the viewer can edit the message.
    const unavailable = data.reason === "unavailable";
    if (!unavailable && ttsText) { bitsContinuation = null; blockedTtsText = ttsText; }
    renderDrawerActions();
    return showToast(t("toast.blockedTitle"), t(unavailable ? "tts.unavailable" : "tts.blocked"), "error");
  }
  if (closeSheet) closeDrawer();
  const title = t(data?.blocked ? "toast.blockedTitle" : "toast.madeGood");
  if (credits > 0) {
    const key = via === "credits" ? "toast.creditsBack" : data.blocked ? "toast.blockedCredits" : "toast.madeGoodCredits";
    return showToast(title, t(key, { name, credits: formatNumber(credits) }), "info");
  }
  if (restored) return showToast(title, t(via === "saved" ? "toast.restoredDesc" : "toast.madeGoodSaved", { name }), "info");
  if (data?.madeGood) return showToast(title, t("error.unavailable"), "info");
  // A receipt the server had already handled: it went through, but it may have played already.
  if (data?.duplicate && !data.queued && action !== "save") return showToast(t("toast.confirmed"), t("toast.confirmedDesc", { name }), "success");
  return showSuccess(item, action);
}

function showSuccess(item, action) {
  showToast(
    t(action === "save" ? "toast.saved" : "toast.triggered"),
    t(action === "save" ? "toast.savedDesc" : "toast.triggeredDesc", { name: item.name }),
    "success"
  );
}

// Viewer-typed voice messages are checked before any Bits or credits are used, so a refused message costs nothing.
async function checkViewerText(item, text) {
  if (!isCustomTtsItem(item)) return;
  const checked = { itemID: String(item.id), text, channelID, viewer: viewerOpaqueID, version: authorizationVersion, at: performance.now() };
  const result = await apiFetch(`/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(item.id)}/tts-check`, {
    method: "POST",
    body: JSON.stringify({ ttsText: text }),
  });
  if (result?.allowed === true) {
    lastPreflight = checked;
    return;
  }
  const blocked = result?.reason === "blocked" || result?.reason === "invalid";
  if (blocked) {
    bitsContinuation = null;
    blockedTtsText = text;
    if (lastPreflight?.text === text) lastPreflight = null;
    renderDrawerActions();
  }
  throw new Error(t(blocked ? "tts.blocked" : "tts.unavailable"));
}

// While the server pauses message checks ("tts" cooldown), the message that last passed is used without a new check
// (the server checked it moments ago); any other message waits for the pause to end.
async function preflightViewerText(item, text) {
  if (!isCustomTtsItem(item)) return;
  if (activeCooldown("tts")) {
    if (preflightCovers(item, text)) return;
    throw new Error(t("error.cooldown"));
  }
  await checkViewerText(item, text);
}

// The checks before a checkout are network calls. Twitch's Bits window may need the tap's user activation, which can run
// out while they finish; then the sheet asks for one more tap, and that tap opens the window with no wait in between.
function continuationFor(item, action) {
  const next = bitsContinuation;
  if (itemsRefreshing || (itemsRevSeen && itemsRevSeen !== itemsRev)) return false;
  if (!next || !item || String(next.item.id) !== String(item.id) || next.action !== action) return false;
  if (Date.now() - next.at > CONTINUATION_MS || !overlayConnected || next.channelID !== channelID || next.version !== authorizationVersion) return false;
  // The store can reload in between: the item must still name the same SKU and amount.
  const current = products.find((candidate) => String(candidate.id) === String(item.id));
  if (!current || current.sku !== next.item.sku || current.priceValue !== next.item.priceValue || item.sku !== next.item.sku) {
    bitsContinuation = null;
    return false;
  }
  // A custom message must be the exact text that was checked.
  return !isCustomTtsItem(item) || (next.ttsText !== blockedTtsText && next.ttsText === getTtsInputText() && !ttsTooLong(item));
}

function activationLost() {
  return navigator.userActivation ? !navigator.userActivation.isActive : false;
}

async function buyWithBits(item, action) {
  if (!checkViewerInputIdentity(item)) return;
  item = liveOffer(item);
  if (!item) return;
  if (cooldownFor(item)) return renderPlayButtons();
  if (!window.Twitch?.ext?.bits?.useBits) {
    showToast(t("toast.bitsUnavailable"), t("toast.bitsOnlyTwitch"), "info");
    return;
  }
  if (!bitsReady(item)) {
    showToast(t("toast.bitsUnavailable"), t(bitsChecking(item) ? "bits.checking" : "sheet.bitsOff"), "info");
    return;
  }
  const ttsText = isCustomTtsItem(item) ? getTtsInputText() : undefined;
  if (isCustomTtsItem(item) && !ttsText) {
    showToast(t("toast.messageRequired"), t("toast.messageRequiredDesc"), "info");
    return;
  }
  if (!ttsFitsOrSay(item)) return;
  if (!beginAction()) return;
  checkoutNotice = null;
  const version = authorizationVersion;
  const drawer = drawerVersion;
  const trigger = document.activeElement;
  if (continuationFor(item, action)) {
    // Checked moments ago: straight to Twitch while this tap still counts.
    bitsContinuation = null;
    try {
      startCheckout(item, action, ttsText);
    } catch (error) {
      endAction();
      showToast(t("toast.bitsUnavailable"), friendlyError(error), "error");
    }
    return;
  }
  bitsContinuation = null;
  try {
    await requireOverlayConnected();
    requireViewerInputIdentity(item);
    requireSameOffer(item);
    await preflightViewerText(item, ttsText);
    if (itemsRefreshing) await itemsRefreshing;
    requireSameOffer(item);
    // A pause, a new amount or a removed item that arrived during the checks stops here, before Twitch's window.
    if (version !== authorizationVersion || drawer !== drawerVersion || !bitsReady(item) || !overlayConnected ||
        (isCustomTtsItem(item) && (!canUseViewerInput(item) || ttsText !== getTtsInputText()))) {
      endAction();
      return;
    }
    // Ask for another tap only if transient activation expired during the network checks.
    if (activationLost()) {
      const offer = { item, action, ttsText, channelID, version, at: Date.now() };
      bitsContinuation = offer;
      endAction();
      if (String(selectedItem?.id) !== String(item.id) || !getEl("preview-drawer")?.classList.contains("open")) openDrawer(item, trigger);
      setDrawerAction(action);
      setTimeout(() => {
        if (bitsContinuation === offer) { bitsContinuation = null; renderDrawerActions(); }
      }, CONTINUATION_MS);
      document.querySelector('.drawer-actions [data-action="buy-bits"]')?.focus({ preventScroll: true });
      return;
    }
    startCheckout(item, action, ttsText);
  } catch (error) {
    endAction();
    showToast(t("toast.bitsUnavailable"), friendlyError(error), "error");
  }
}

// Opens Twitch's Bits window. Only the viewer's own tap gets here: nothing calls useBits again on its own.
function startCheckout(item, action, ttsText) {
  if (action === "save" && !identityShared) throw new Error(t("error.identity"));
  const checkout = { item, action, ttsText, released: false, fromSheet: drawerShows(item) };
  checkoutNotice = null;
  pendingBitsPurchase = checkout;
  try {
    Twitch.ext.bits.useBits(item.sku);
  } catch {
    pendingBitsPurchase = null;
    throw new Error(t("bits.noWindow"));
  }
  // Twitch may already have cancelled inside useBits.
  if (pendingBitsPurchase !== checkout || checkout.released) return;
  armCheckoutWatchdog(checkout);
  renderDrawerActions();
  if (checkout.fromSheet) announce(t("checkout.waiting"));
}

// Some Twitch clients never open the Bits window and never answer. The panel then stops waiting and says so under
// that item's button (and in a toast when the tap came from a tile), once per checkout, even while Twitch reports the
// panel hidden. It never calls useBits again. The checkout stays matched, so a late answer still plays this item.
function armCheckoutWatchdog(checkout) {
  clearTimeout(checkoutWatchdog);
  checkoutWatchdog = setTimeout(() => {
    checkoutWatchdog = null;
    if (pendingBitsPurchase === checkout && !checkout.released) releaseCheckout(checkout, "quiet");
  }, CHECKOUT_QUIET_MS);
}

function releaseCheckout(checkout, kind) {
  clearTimeout(checkoutWatchdog);
  checkoutWatchdog = null;
  checkout.released = true;
  checkout.releasedAt = Date.now();
  releasedCheckouts = [...releasedCheckouts.filter((other) => Date.now() - other.releasedAt < RELEASED_MATCH_MS), checkout];
  endAction();
  tellCheckout(checkout, kind);
}

function mobileView() {
  return document.body.classList.contains("fx--mobile") || new URLSearchParams(window.location.search).get("platform") === "mobile";
}

// How a checkout ended without a play, for that item only: under its sheet button while that sheet shows it, otherwise
// (a tile tap, or the sheet was closed) in a toast.
function tellCheckout(checkout, kind) {
  const quietKey = mobileView() ? "toast.checkoutQuietMobile" : "toast.checkoutQuietDesc";
  const title = t(kind === "cancelled" ? "checkout.cancelledTitle" : kind === "error" ? "checkout.errorTitle" : "toast.checkoutQuiet");
  const desc = t(kind === "cancelled" ? "checkout.cancelled" : kind === "error" ? "checkout.error" : quietKey);
  const text = kind === "quiet" ? `${title}. ${desc}` : desc;
  checkoutNotice = { itemID: String(checkout.item.id), kind, text };
  if (drawerShows(checkout.item)) {
    renderDrawerActions();
    announce(text);
  } else {
    showToast(title, desc, "info");
  }
}

async function triggerFreeItem(item, action = "use_now") {
  if (!viewerLoggedIn) {
    showToast(t("toast.identity"), t("status.loggedOut"), "info");
    return;
  }
  if (!checkViewerInputIdentity(item)) return;
  item = liveOffer(item);
  if (!item) return;
  if (cooldownFor(item)) return renderPlayButtons();
  // Free items are fulfilled server-side without ever touching the Twitch Bits API,
  // because Twitch rejects 0-cost SKUs in Twitch.ext.bits.useBits.
  const ttsText = isCustomTtsItem(item) ? getTtsInputText() : undefined;
  if (isCustomTtsItem(item) && !ttsText) {
    showToast(t("toast.messageRequired"), t("toast.messageRequiredDesc"), "info");
    return;
  }
  if (!ttsFitsOrSay(item)) return;
  if (!beginAction()) return;
  const safeAction = action === "save" && !isCustomTtsItem(item) ? "save" : "use_now";
  const transactionID = `free_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`;
  const version = authorizationVersion;
  try {
    await requireOverlayConnected();
    requireViewerInputIdentity(item);
    if (safeAction === "save" && !identityShared) throw new Error(t("error.identity"));
    // A pause the overlay check just reported stops it before the message check is used.
    requireSameOffer(item);
    await preflightViewerText(item, ttsText);
    if (itemsRefreshing) await itemsRefreshing;
    requireSameOffer(item);
    if (!sameRequest(item, version, ttsText)) return;
    if (safeAction === "save" && !identityShared) throw new Error(t("error.identity"));
    const data = await apiFetch(`/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(item.id)}/purchase`, {
      method: "POST",
      body: JSON.stringify({ sku: item.sku, transactionID, action: safeAction, ttsText }),
    });
    if (data?.inventory) inventory = data.inventory;
    await refreshMe().catch(() => undefined);
    applyOutcome(item, safeAction, data, { via: "free", ttsText });
  } catch (error) {
    showToast(t("toast.purchaseIssue"), friendlyError(error), "error");
    await refreshMe().catch(() => undefined);
  } finally {
    endAction();
  }
}

// Paid completions survive a closed panel or a dropped connection: they are kept on this device (in memory when storage
// is blocked) until the server answers, retried while the panel is open, and resumed the next time it opens; the
// server dedupes by transaction. Each one belongs to the account whose receipt it holds and is only sent while that
// account is signed in here, so one Twitch account's receipt is never replayed under another account's token.
function readPendingBits() {
  let list = null;
  if (pendingStorageOk) {
    try {
      const parsed = JSON.parse(localStorage.getItem(PENDING_BITS_KEY) || "[]");
      list = Array.isArray(parsed) ? parsed : [];
    } catch {
      list = null;
    }
  }
  return (list ?? pendingMemory).filter((entry) => pendingKey(entry) && Date.now() - Number(entry.at || 0) < PENDING_MAX_AGE_MS);
}

function writePendingBits(list) {
  pendingMemory = list.slice(-PENDING_MAX);
  try {
    localStorage.setItem(PENDING_BITS_KEY, JSON.stringify(pendingMemory));
    pendingStorageOk = true;
  } catch {
    // Storage blocked or full: retries still run from memory while the panel stays open.
    pendingStorageOk = false;
  }
}

function pendingKey(entry) {
  return String(entry?.body?.transactionID || entry?.body?.transactionReceipt || "");
}

function forgetPendingBits(key) {
  writePendingBits(readPendingBits().filter((entry) => pendingKey(entry) !== key));
}

// Twitch's signed receipt names the account that used the Bits (data.userId).
// Read the way the extension server reads it: data as an object or a JSON string, userId or userID, numeric IDs as text.
function receiptBuyer(receipt) {
  let data = jwtPayload(receipt)?.data;
  if (typeof data === "string") {
    try { data = JSON.parse(data); } catch { return ""; }
  }
  if (!data || typeof data !== "object") return "";
  const id = data.userId ?? data.userID;
  if (typeof id === "number") return Number.isSafeInteger(id) && id > 0 ? String(id) : "";
  return typeof id === "string" && id.trim() ? id : "";
}

// Whether this panel's current Twitch session may send the entry. With a shared ID it must be the buyer's (the server
// refuses another account's receipt); otherwise the same Twitch session (opaque ID) that completed it sends it.
function pendingBelongsHere(entry) {
  if (!authToken || !channelID || entry.channelID !== channelID) return false;
  const shared = tokenUserID();
  if (shared && entry.buyer) return entry.buyer === shared;
  return Boolean(entry.viewer) && entry.viewer === viewerOpaqueID;
}

// A logged-out viewer is asked to log in by Twitch's checkout. Receipts this page completed while logged out move to
// the account that then logs in here: Twitch only takes Bits from a logged-in account, so it is the one that paid.
function adoptAnonymousReceipts(previousViewer) {
  const list = readPendingBits();
  let changed = false;
  for (const entry of list) {
    if (entry.viewer === previousViewer && entry.session === PAGE_SESSION && entry.channelID === channelID) {
      entry.viewer = viewerOpaqueID;
      changed = true;
    }
  }
  if (changed) writePendingBits(list);
}

function retryLater() {
  return Object.assign(new Error(t("error.retry")), { retryLater: true });
}

async function postBitsCompletion(entry) {
  let lastError;
  for (const delay of [0, 1500, 4000]) {
    if (delay) await new Promise((resolve) => setTimeout(resolve, delay));
    // The Twitch session can change between attempts; another account's receipt waits for its own account.
    if (!pendingBelongsHere(entry)) throw retryLater();
    try {
      return await apiFetch(`/channels/${encodeURIComponent(entry.channelID)}/items/${encodeURIComponent(entry.itemID)}/purchase`, {
        method: "POST",
        body: JSON.stringify(entry.body),
      });
    } catch (error) {
      lastError = error;
      if (isFinalApiError(error)) break;
    }
  }
  throw lastError;
}

function schedulePendingRetry(delay = 20000) {
  const at = Date.now() + delay;
  if (pendingRetryTimer && pendingRetryAt <= at) return;
  clearTimeout(pendingRetryTimer);
  pendingRetryAt = at;
  pendingRetryTimer = setTimeout(() => {
    pendingRetryTimer = null;
    void resumePendingBitsPurchases();
  }, delay);
}

// One pass at a time; a call during a pass (new authorization, connection back) runs one more pass after it.
function resumePendingBitsPurchases() {
  if (pendingResume) {
    pendingResumeAgain = true;
    return pendingResume;
  }
  pendingResume = (async () => {
    do {
      pendingResumeAgain = false;
      await sendDuePendingBits();
    } while (pendingResumeAgain);
  })().finally(() => { pendingResume = null; });
  return pendingResume;
}

async function sendDuePendingBits() {
  if (!authToken || !channelID) return;
  const now = Date.now();
  const mine = readPendingBits().filter((entry) => pendingBelongsHere(entry) && !pendingInFlight.has(pendingKey(entry)));
  const due = mine.filter((entry) => Number(entry.notBefore || 0) <= now);
  const waiting = mine.filter((entry) => Number(entry.notBefore || 0) > now).map((entry) => Number(entry.notBefore));
  if (waiting.length) schedulePendingRetry(Math.min(...waiting) - now + 500);
  for (const entry of due) {
    const key = pendingKey(entry);
    if (pendingInFlight.has(key)) continue;
    pendingInFlight.add(key);
    try {
      const data = await postBitsCompletion(entry);
      forgetPendingBits(key);
      if (data?.inventory) inventory = data.inventory;
      applyOutcome({ name: entry.name }, entry.action, data, { via: "bits", closeSheet: false });
    } catch (error) {
      if (!isFinalApiError(error)) {
        schedulePendingRetry();
        break;
      }
      // A final answer is shown, never dropped silently.
      forgetPendingBits(key);
      showToast(t("toast.purchaseIssue"), `${entry.name}: ${friendlyError(error)}`, "error");
    } finally {
      pendingInFlight.delete(key);
    }
  }
  if (due.length) await refreshMe().catch(() => undefined);
}

// A completion for this viewer that this panel didn't start: another open copy of DimaFX did. That copy sends it with
// its item; if none has after a minute, it is sent without one and the server turns the Bits into credits.
function keepUnmatchedReceipt(transaction, { sendNow = false } = {}) {
  const transactionReceipt = typeof transaction?.transactionReceipt === "string" ? transaction.transactionReceipt : undefined;
  const transactionID = String(transaction?.transactionID || transaction?.transactionId || "");
  const entry = {
    channelID, viewer: viewerOpaqueID, buyer: receiptBuyer(transactionReceipt), session: PAGE_SESSION,
    itemID: "unmatched", name: String(transaction?.product?.displayName || t("pending.unknownName")), action: "use_now",
    at: Date.now(), notBefore: sendNow ? 0 : Date.now() + ORPHAN_DELAY_MS,
    body: { sku: String(transaction?.product?.sku || ""), transactionID, transactionReceipt, action: "use_now" },
  };
  const key = pendingKey(entry);
  const list = readPendingBits();
  if (!key || list.some((other) => pendingKey(other) === key)) return;
  writePendingBits([...list, entry]);
  if (!sendNow) schedulePendingRetry(ORPHAN_DELAY_MS + 500);
}

async function waitForIdentity() {
  let ready;
  do {
    ready = identityReady;
    await ready.catch(() => undefined);
  } while (ready !== identityReady);
}

async function completeBitsPurchase(item, action, transaction, pendingTtsText, { ownsAction = true } = {}) {
  // Twitch can refresh the token mid-checkout; wait for that check rather than dropping a paid message.
  await waitForIdentity();
  // Bits are already used at this point, so the receipt is always stored and sent. Without a shared ID the
  // viewer's text stays on this device; the server then makes the Bits good instead of playing it.
  const ttsText = isCustomTtsItem(item) && canUseViewerInput(item) ? pendingTtsText ?? getTtsInputText() : undefined;
  // Twitch names the field transactionID; the signed receipt is what proves the Bits were used.
  const transactionID = String(transaction?.transactionID || transaction?.transactionId || "");
  const transactionReceipt = typeof transaction?.transactionReceipt === "string" ? transaction.transactionReceipt : undefined;
  const entry = {
    channelID, viewer: viewerOpaqueID, buyer: receiptBuyer(transactionReceipt), session: PAGE_SESSION,
    itemID: String(item.id), name: item.name, action, at: Date.now(),
    body: { sku: item.sku, transactionID, transactionReceipt, action, ttsText },
  };
  const key = pendingKey(entry);
  if (!key) {
    if (ownsAction) endAction();
    showToast(t("toast.purchaseIssue"), t("error.retry"), "error");
    return;
  }
  writePendingBits([...readPendingBits().filter((other) => pendingKey(other) !== key), entry]);
  pendingInFlight.add(key);
  try {
    const data = await postBitsCompletion(entry);
    forgetPendingBits(key);
    if (data?.inventory) inventory = data.inventory;
    await refreshMe().catch(() => undefined);
    applyOutcome(item, action, data, { via: "bits", ttsText, closeSheet: ownsAction });
  } catch (error) {
    if (!isFinalApiError(error)) {
      showToast(t("toast.pendingTitle"), t("toast.pendingDesc", { name: item.name }), "info");
      schedulePendingRetry();
    } else {
      forgetPendingBits(key);
      showToast(t("toast.purchaseIssue"), friendlyError(error), "error");
    }
    await refreshMe().catch(() => undefined);
  } finally {
    pendingInFlight.delete(key);
    if (ownsAction) endAction();
  }
}

async function buyWithCredits(item, action) {
  if (!checkViewerInputIdentity(item)) return;
  item = liveOffer(item);
  if (!item) return;
  if (cooldownFor(item)) return renderPlayButtons();
  const ttsText = isCustomTtsItem(item) ? getTtsInputText() : undefined;
  if (isCustomTtsItem(item) && !ttsText) {
    showToast(t("toast.messageRequired"), t("toast.messageRequiredDesc"), "info");
    return;
  }
  if (!ttsFitsOrSay(item)) return;
  if (!beginAction()) return;
  const safeAction = action === "save" && !isCustomTtsItem(item) ? "save" : "use_now";
  const version = authorizationVersion;
  let sent = false;
  try {
    await requireOverlayConnected();
    requireViewerInputIdentity(item);
    if (safeAction === "save" && !identityShared) throw new Error(t("error.identity"));
    // A pause the overlay check just reported stops it before the message check is used.
    requireSameOffer(item);
    await preflightViewerText(item, ttsText);
    if (itemsRefreshing) await itemsRefreshing;
    requireSameOffer(item);
    if (!sameRequest(item, version, ttsText)) return;
    if (safeAction === "save" && !identityShared) throw new Error(t("error.identity"));
    sent = true;
    // The amount the viewer saw: the server refuses (409 PRICE_CHANGED) instead of using a different one.
    const data = await apiFetch(`/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(item.id)}/use-credit`, {
      method: "POST",
      body: JSON.stringify({ action: safeAction, ttsText, expectedPrice: item.priceValue }),
    });
    if (data?.inventory) inventory = data.inventory;
    await refreshMe().catch(() => undefined);
    applyOutcome(item, safeAction, data, { via: "credits", ttsText });
  } catch (error) {
    // Once sent, an unclear answer may still play: the server finishes it or gives the credits back on its own,
    // so the viewer is told that instead of being invited to try (and use credits) again.
    if (sent && !isRejection(error)) showToast(t("toast.unconfirmed"), t("toast.creditsUnconfirmed", { name: item.name }), "info");
    else showToast(t("toast.creditsFailed"), friendlyError(error), "error");
    await refreshMe().catch(() => undefined);
  } finally {
    endAction();
  }
}

async function redeemSaved(itemId) {
  const item = products.find((candidate) => String(candidate.id) === String(itemId));
  if (!item || !checkViewerInputIdentity(item)) return;
  if (playCooldownFor(item, { saved: true })) return renderPlayButtons();
  if (!beginAction()) return;
  let sent = false;
  try {
    await requireOverlayConnected();
    requireViewerInputIdentity(item);
    // A pause for everything, for this item or (a copy that cost nothing) the free pace that the overlay check just
    // reported stops it here.
    if (playCooldownFor(item, { saved: true })) throw new Error(t("error.cooldown"));
    sent = true;
    const data = await apiFetch(`/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(item.id)}/redeem`, { method: "POST", body: "{}" });
    if (data?.inventory) inventory = data.inventory;
    await refreshMe().catch(() => undefined);
    applyOutcome(item, "use_now", data, { via: "saved" });
  } catch (error) {
    if (sent && !isRejection(error)) showToast(t("toast.unconfirmed"), t("toast.savedUnconfirmed", { name: item.name }), "info");
    else showToast(t("toast.redeemFailed"), friendlyError(error), "error");
    await refreshMe().catch(() => undefined);
  } finally {
    endAction();
  }
}

async function refreshMe() {
  const requestedVersion = authorizationVersion;
  const me = await apiFetch("/me");
  if (requestedVersion !== authorizationVersion) return;
  applyIdentity(me);
}

// Server-verified identity from /me (null: none verified). Inventory, balance and preferences are kept only while the
// viewer shares their ID. Returns whether anything changed.
function setIdentity(me) {
  const nextShared = Boolean(me?.identityShared);
  const nextInventory = nextShared ? me.inventory || null : null;
  if (nextShared === identityShared && JSON.stringify(nextInventory) === JSON.stringify(inventory)) return false;
  if (nextShared !== identityShared) bitsContinuation = null;
  identityShared = nextShared;
  inventory = nextInventory;
  return true;
}

// The same, redrawing only when something changed, so focus, scroll and the typed message stay.
function applyIdentity(me) {
  if (setIdentity(me)) renderIdentity();
}

function renderIdentity() {
  updateBalanceBadge();
  renderLibrary();
  renderInventory();
  renderUserConfigControls();
  syncTtsInput(false);
  renderDrawerActions();
}

function updateBalanceBadge() {
  noteIdentityDrawn();
  const balance = getEl("header-balance");
  const chip = getEl("fx-balance");
  if (balance) balance.textContent = formatNumber(getBalance());
  if (chip) {
    chip.hidden = !identityShared || getBalance() <= 0;
    chip.setAttribute("aria-label", t("toast.creditsDesc", { balance: formatNumber(getBalance()) }));
  }
}

// ---------- Preferences ----------

function renderUserConfigControls() {
  noteIdentityDrawn();
  const card = getEl("fx-quick-settings");
  if (!card) return;
  const config = getConfig();
  const disabled = identityShared ? "" : "disabled";
  const seg = (name, key, value, label) =>
    `<label><input type="radio" name="${name}" value="${value}" ${config[key] === value ? "checked" : ""} ${disabled} /><span>${escapeHtml(label)}</span></label>`;
  card.innerHTML = `
    <div class="fx-label">${escapeHtml(t("settings.quickTitle"))}</div>
    <div class="fx-seg-group">
      <div class="fx-note">${escapeHtml(t("settings.quickPay"))}</div>
      <div class="fx-seg" role="radiogroup" aria-label="${escapeHtml(t("settings.quickPay"))}">
        ${seg("quick-priority", "quickPurchasePriority", "credits_first", t("settings.creditsFirst"))}
        ${seg("quick-priority", "quickPurchasePriority", "bits_first", t("settings.bitsFirst"))}
      </div>
    </div>
    <div class="fx-seg-group">
      <div class="fx-note">${escapeHtml(t("settings.quickDo"))}</div>
      <div class="fx-seg" role="radiogroup" aria-label="${escapeHtml(t("settings.quickDo"))}">
        ${seg("quick-action", "quickPurchaseAction", "use_now", t("settings.playNow"))}
        ${seg("quick-action", "quickPurchaseAction", "save", t("settings.save"))}
      </div>
    </div>
    ${identityShared ? "" : viewerLoggedIn
      ? `<p class="fx-note">${escapeHtml(t("settings.quickNeedsId"))} <button type="button" class="fx-link" data-action="share">${escapeHtml(t("share.button"))}</button></p>`
      : `<p class="fx-note">${escapeHtml(t("status.loggedOut"))}</p>`}`;
}

function readSegment(name) {
  return document.querySelector(`input[name="${name}"]:checked`)?.value;
}

async function saveUserConfig() {
  const version = authorizationVersion;
  if (identityPending) await waitForIdentity();
  if (version !== authorizationVersion) return;
  if (!identityShared) return showToast(t("toast.identity"), t("toast.identityDesc"), "info");
  try {
    const updated = await apiFetch(`/channels/${encodeURIComponent(channelID)}/me/config`, {
      method: "PATCH",
      body: JSON.stringify({ quickPurchasePriority: readSegment("quick-priority"), quickPurchaseAction: readSegment("quick-action") }),
    });
    if (version !== authorizationVersion) return;
    inventory = updated;
    renderLibrary();
    showToast(t("toast.prefsSaved"), t("toast.prefsSavedDesc"), "success");
  } catch (error) {
    showToast(t("toast.saveFailed"), friendlyError(error), "error");
    renderUserConfigControls();
  }
}

function showBitsBalance() {
  showToast(t("toast.credits"), t("toast.creditsDesc", { balance: formatNumber(getBalance()) }), "info");
}

// ---------- Toast ----------

const TOAST_ICONS = {
  success: '<svg viewBox="0 0 24 24"><path d="M20 6 9 17l-5-5"></path></svg>',
  error: '<svg viewBox="0 0 24 24"><path d="M18 6 6 18M6 6l12 12"></path></svg>',
  info: '<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="9"></circle><path d="M12 16v-4M12 8h.01"></path></svg>',
};

function showToast(title, desc, type = "info") {
  const toast = getEl("toast");
  if (!toast) return;
  toast.querySelector(".toast-title").textContent = title;
  getEl("toast-desc").textContent = desc || "";
  toast.querySelector(".toast-icon").innerHTML = TOAST_ICONS[type] || TOAST_ICONS.info;
  toast.classList.remove("info", "success", "error");
  toast.classList.add(type, "show");
  if (window.toastTimeout) clearTimeout(window.toastTimeout);
  // Longer messages (pending Bits, make-goods) stay up long enough to read.
  window.toastTimeout = setTimeout(() => toast.classList.remove("show"), Math.min(10000, Math.max(4000, String(desc || "").length * 70)));
}

// ---------- Events ----------
// Twitch's Content Security Policy blocks inline event-handler attributes, so every control is wired here.

document.addEventListener("click", (event) => {
  const tab = event.target.closest?.(".nav-tab[data-tab]");
  if (tab) return switchTab(tab.dataset.tab, tab);
  const el = event.target.closest?.("[data-action]");
  // A paused play button (aria-disabled) keeps focus but does nothing until its bar is full.
  if (!el || el.disabled || el.getAttribute("aria-disabled") === "true") return;
  const id = el.dataset.id;
  switch (el.dataset.action) {
    case "open": return openDrawerById(id, el);
    case "quick": return quickPurchase(id);
    case "filter": return filterCategory(el.dataset.kind, el);
    case "retry": return void loadStore();
    case "share": return requestIdShare();
    case "tab": return switchTab(el.dataset.target);
    case "redeem": return void redeemSaved(id);
    case "buy-free": return void triggerFreeItem(selectedItem, selectedAction);
    case "buy-bits": return void buyWithBits(selectedItem, selectedAction);
    case "buy-credits": return void buyWithCredits(selectedItem, selectedAction);
    case "preview": return togglePlayPreview();
    case "sound": return togglePreviewSound();
    case "close": return closeDrawer();
    case "credits": return showBitsBalance();
    default: return undefined;
  }
});

document.addEventListener("change", (event) => {
  const input = event.target;
  if (!(input instanceof HTMLInputElement) || input.type !== "radio") return;
  if (input.name === "fx-action") { checkoutNotice = null; setDrawerAction(input.value); }
  else if (input.name === "quick-priority" || input.name === "quick-action") void saveUserConfig();
});

getEl("search-bar")?.addEventListener("input", (event) => handleSearch(event.target.value));
getEl("preview-volume")?.addEventListener("input", (event) => onPreviewVolumeInput(event.target));
// A new message or action makes the last checkout's outcome old news.
getEl("tts-text-input")?.addEventListener("input", () => { checkoutNotice = null; onTtsTextInput(); });
getEl("tts-text-input")?.addEventListener("focus", (event) => {
  // Give the keyboard time to open, then keep the message box in view.
  setTimeout(() => event.target.scrollIntoView({ block: "center", behavior: "smooth" }), 300);
});
