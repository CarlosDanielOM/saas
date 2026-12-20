import { FeedItem, FeedKind, FeedOutcome } from '../../services/feed-api.service';
import { formatCredits, formatDuration, formatNumber, formatShare, formatUSD } from '../format';

/**
 * How one feed row reads to the operator: a plain sentence, a secondary line, an icon and a tone.
 * All wording for the activity feed lives here so every page says the same thing the same way.
 */
export type FeedTone = 'ok' | 'muted' | 'warn' | 'danger' | 'live' | 'accent' | 'gold';

export interface FeedLine {
  icon: string;
  tone: FeedTone;
  /** The sentence. May name the command, the event or the viewer. */
  title: string;
  /** What was said or written (shown as a quote); null when the row has no text. */
  quote: string | null;
  /** A few short facts under the title ("fish · 49 characters"); null when the title says it all. */
  detail: string | null;
  /** What it cost, e.g. "74 credits" or "$0.0002"; null when it cost nothing worth showing. */
  cost: string | null;
}

export const FEED_KIND_LABEL: Record<FeedKind, { one: string; many: string; icon: string }> = {
  command: { one: 'Command', many: 'Commands', icon: 'command' },
  bot_message: { one: 'Bot message', many: 'Bot messages', icon: 'message' },
  twitch_event: { one: 'Twitch event', many: 'Twitch events', icon: 'twitch' },
  alert: { one: 'Chat alert', many: 'Chat alerts', icon: 'bell' },
  protection: { one: 'Chat protection', many: 'Chat protection', icon: 'shield' },
  voice: { one: 'Voice', many: 'Voice', icon: 'mic' },
  ai: { one: 'AI', many: 'AI', icon: 'sparkles' },
  assistant: { one: 'Assistant', many: 'Assistant', icon: 'bot' },
  mcp: { one: 'AI app', many: 'AI apps', icon: 'external' },
  docs: { one: 'Docs AI', many: 'Docs AI', icon: 'book' },
  credits: { one: 'Credits', many: 'Credits', icon: 'credits' },
  system: { one: 'System', many: 'System', icon: 'settings' },
  account: { one: 'Account', many: 'Accounts', icon: 'user' },
};

/** Plain names for Twitch event types: "a follow", used as "Follow alert sent", "New follower". */
const TWITCH_EVENT: Record<string, { happened: string; noun: string }> = {
  'channel.follow': { happened: 'New follower', noun: 'Follow' },
  'channel.subscribe': { happened: 'New sub', noun: 'Sub' },
  'channel.subscription.message': { happened: 'Resub message', noun: 'Resub' },
  'channel.subscription.gift': { happened: 'Gifted subs', noun: 'Gift sub' },
  'channel.subscription.end': { happened: 'Sub ended', noun: 'Sub end' },
  'channel.cheer': { happened: 'Cheered bits', noun: 'Bits' },
  'channel.bits.use': { happened: 'Used bits', noun: 'Bits' },
  'channel.bit.use': { happened: 'Used bits', noun: 'Bits' },
  'channel.raid': { happened: 'Raid', noun: 'Raid' },
  'channel.chat.notification': { happened: 'Chat announcement', noun: 'Chat announcement' },
  'stream.online': { happened: 'Stream started', noun: 'Stream start' },
  'stream.offline': { happened: 'Stream ended', noun: 'Stream end' },
  'channel.channel_points_custom_reward_redemption.add': { happened: 'Reward redeemed', noun: 'Reward' },
  'channel.update': { happened: 'Title or category changed', noun: 'Channel update' },
  'user.update': { happened: 'Twitch profile changed', noun: 'Profile update' },
  'channel.ban': { happened: 'Viewer banned by a mod', noun: 'Ban' },
  'channel.shoutout.receive': { happened: 'Shoutout received', noun: 'Shoutout' },
  'automod.message.hold': { happened: 'AutoMod held a message', noun: 'AutoMod hold' },
  'channel.chat.clear': { happened: 'Chat cleared', noun: 'Chat clear' },
  'channel.chat.clear_user_messages': { happened: "A viewer's messages were cleared", noun: 'Message clear' },
  'channel.chat.message_delete': { happened: 'Message deleted by a mod', noun: 'Message delete' },
  'channel.poll.begin': { happened: 'Poll started', noun: 'Poll' },
  'channel.poll.end': { happened: 'Poll ended', noun: 'Poll' },
  'channel.prediction.begin': { happened: 'Prediction started', noun: 'Prediction' },
  'channel.prediction.lock': { happened: 'Prediction locked', noun: 'Prediction' },
  'channel.prediction.end': { happened: 'Prediction ended', noun: 'Prediction' },
  'channel.hype_train.begin': { happened: 'Hype train started', noun: 'Hype train' },
  'channel.hype_train.end': { happened: 'Hype train ended', noun: 'Hype train' },
  'channel.ad_break.begin': { happened: 'Ad break started', noun: 'Ad break' },
  'channel.goal.begin': { happened: 'Goal started', noun: 'Goal' },
  'channel.goal.end': { happened: 'Goal ended', noun: 'Goal' },
};

/** "New follower" for a Twitch type; an unknown type is shown as it is rather than hidden. */
export function twitchEventLabel(type: string): string {
  return TWITCH_EVENT[type]?.happened ?? type;
}
export function twitchEventNoun(type: string): string {
  return TWITCH_EVENT[type]?.noun ?? type;
}

/** Why something did not happen, in the operator's words. Unknown codes are shown as written. */
const REASON: Record<string, string> = {
  cooldown: 'it is on cooldown',
  disabled: 'it is turned off',
  permission_denied: "this viewer isn't allowed to use it",
  permission_invalid: 'its permission rule is broken',
  error: 'something went wrong',
  held_for_moderation: 'Twitch held it for moderation',
  twitch_rejected: 'Twitch refused it',
  no_token: "the bot couldn't sign in to Twitch",
  exception: 'the bot hit an error',
  chat_disabled: 'chat is turned off for this channel',
  alert_disabled: 'this alert is turned off',
  follow_defense: 'follow protection was holding alerts',
  empty_message: 'the alert has no message',
  shared_chat: 'it came from a shared chat',
  stale: 'the event was too old',
  unsupported: "this kind isn't announced",
  legacy_bits: 'the newer bits event covers it',
  send_failed: "the message couldn't be sent",
  handler_error: 'the bot crashed while handling it',
  synthesis_failed: "the voice couldn't be generated",
  no_credits: 'the channel has no credits left',
  timeout: 'the review took too long',
  unavailable: 'the AI provider was down',
  rate_limited: 'the AI provider was rate limiting us',
  invalid_response: 'the AI answer could not be read',
  credits_unavailable: 'the channel has no credits left',
  quota_exhausted: 'the review limit was reached',
  plan_required: "the channel's plan doesn't include it",
  action_failed: 'Twitch refused the action',
  authorization_revoked: 'the streamer removed our access',
  user_removed: 'the Twitch account no longer exists',
  notification_failures_exceeded: 'Twitch could not reach us too many times',
  version_removed: 'Twitch retired this event version',
  usage: 'it was used without what it needs',
  // Voice requests that were never queued.
  empty_text: 'there was nothing to read',
  tts_disabled: 'TTS is turned off for this channel',
  text_rejected: "the TTS filters left nothing to read",
  no_voice: 'no voice is set up for it',
  no_speech_page: 'no speech page was open in OBS',
  queue_full: 'the TTS queue was full',
  busy: 'TTS was busy across all channels',
  streamer_not_found: 'the channel was not found',
  // How a voice message ended on stream.
  tts_skipped: 'a mod skipped it',
  tts_stopped: 'a mod or the stream ending stopped it before it played',
  pet_stopped: 'the desktop pet stopped reading it',
  pet_failed: "the desktop pet couldn't read it",
  pet_expired: 'the desktop pet took too long to read it',
  tts_cleared: 'a mod cleared the TTS queue',
  tts_refreshed: 'a mod reloaded the speech pages',
  stream_ended: 'the stream ended first',
  page_closed: 'the speech page closed before it played',
  page_closed_while_playing: 'the speech page closed while it was playing',
  not_played: 'it was made but no speech page took it',
  play_error: "the speech page couldn't start the sound (often a hidden OBS source)",
  media_error: "the speech page couldn't read the audio",
  download_error: "the speech page couldn't download the audio",
  stalled: 'the audio stopped loading',
  no_start: 'the speech page never started it',
  playback_timeout: "it didn't finish in time",
  queue_error: 'the TTS queue hit an error',
  suppression_unavailable: 'the speech slot was busy',
  outcome_unknown: 'the bot lost track of it',
  // Sign-ups and Twitch approvals (account rows).
  email_denied: "they didn't share an email on Twitch",
  missing_name: 'Twitch gave no username',
  billing_error: "the billing account couldn't be created",
  no_account: 'they have no account here yet',
  mod_failed: "the bot couldn't be made a moderator",
  chat_permission_missing: "Twitch hasn't allowed the bot in their chat yet",
  chat_join_failed: 'Twitch refused the bot for their chat',
  chat_check_failed: "Twitch's approval couldn't be checked",
};
export function reasonText(reason: string | null | undefined): string | null {
  if (!reason) return null;
  return REASON[reason] ?? reason.replace(/_/g, ' ');
}

const ACTION_DONE: Record<string, string> = { ban: 'Banned', timeout: 'Timed out', delete: 'Deleted a message from', warn: 'Warned' };
const ACTION_NOUN: Record<string, string> = { ban: 'Ban', timeout: 'Timeout', delete: 'Delete', warn: 'Warning' };
const RULE_NAME: Record<string, string> = { caps: 'Caps rule', links: 'Links rule', emote_spam: 'Emote spam rule', blacklist: 'Blocked words rule', builtin: 'Chat protection' };
const AI_OPERATION: Record<string, string> = {
  message: 'AI reply', final_response: 'AI reply', tool_reasoning: 'AI reply (thinking step)',
  stream_summary: 'Stream memory summary', weekly_summary: 'Weekly memory summary', monthly_summary: 'Monthly memory summary',
  pet_ask: 'Pet answer', planner: 'AI agent plan', coding_agent: 'AI agent step', vod_clip_recommendation: 'Clip recommendations',
};
const VOICE_SOURCE: Record<string, string> = {
  ast: 'command', redemption: 'reward', pet: 'pet', voice_preview: 'voice preview', oauth_desktop: 'desktop app', dimafx: 'DimaFX', overlay_test: 'overlay test',
};
const BOT_ORIGIN: Record<string, string> = {
  command: 'command reply', timer: 'timer', alert: 'alert', ai: 'AI reply', moderation: 'moderation notice',
  follow_defense: 'follow protection', redemption: 'reward', system: 'system', bot: 'bot',
};
const ADJUSTMENT: Record<string, string> = {
  manual_grant: 'granted by an admin', native_grant: 'plan credits', monthly_reset: 'monthly reset', purchased_pack: 'credit pack',
  subscription_credits: 'subscription credits', gifted_credits: 'gifted', refund: 'refund', correction: 'correction', activation: 'welcome credits',
};

const text = (value: unknown): string | null => (typeof value === 'string' && value ? value : null);
/** Voice tiers instead of engine ids (kokoro/piper = Standard, minimax = Quality, fish = AI Voices), plus which server spoke a Standard line. */
const VOICE_TIER: Record<string, string> = { kokoro: 'Standard voice', piper: 'Standard voice', minimax: 'Quality voice', fish: 'AI voice' };
const voiceTier = (value: unknown): string | null => { const id = text(value); return id ? VOICE_TIER[id] ?? id : null; };
const VOICE_BACKEND: Record<string, string> = { 'self-hosted': 'our server', openrouter: 'backup server' };
const voiceBackend = (data: Record<string, unknown>): string | null => {
  const backend = VOICE_BACKEND[text(data['backend']) ?? ''];
  const reason = text(data['fallbackReason']);
  return backend ? (backend === 'backup server' && reason ? `${backend} (${reason.replace(/_/g, ' ')})` : backend) : null;
};
const num = (value: unknown): number | null => (typeof value === 'number' && Number.isFinite(value) ? value : null);
const who = (item: FeedItem): string => item.actor?.name || item.actor?.login || 'a viewer';
const percent = (score: number | null): string | null => (score === null ? null : `${Math.round(score * 100)}%`);
const join = (...parts: Array<string | null | undefined | false>): string | null => parts.filter(Boolean).join(' · ') || null;
const because = (item: FeedItem): string => {
  const reason = reasonText(item.reason);
  return reason ? `: ${reason}` : '';
};

/** A row's own error text in a title: the full text is in the details. */
const clip = (value: string, max = 140): string => (value.length > max ? `${value.slice(0, max - 1).trimEnd()}…` : value);

/** What a speech page reported, as `movedBecause` and `endReason` store it ("play-error"). */
const PAGE_REASON: Record<string, string> = {
  'play-error': "couldn't start the sound", 'media-error': "couldn't read the audio", 'download-error': "couldn't download the audio",
  stalled: 'audio stopped loading', 'start-timeout': 'never started', 'no-start': 'never started', timeout: "didn't finish in time",
  disconnected: 'page closed', ended: 'finished', skip: 'skipped by a mod', clear: 'queue cleared by a mod', refresh: 'pages reloaded by a mod',
  output_unavailable: 'no speech page open', interrupted: 'stopped before it played', not_played: 'no speech page took it', stream_ended: 'stream ended',
  'pet:completed': 'read by the desktop pet', 'pet:cancelled': 'desktop pet stopped', 'pet:state_changed': 'desktop pet stopped', 'pet:failed': 'desktop pet failed',
};
function pageReason(reason: string): string {
  return PAGE_REASON[reason] ?? reason.replace(/[-_]/g, ' ');
}

/** Tone for an outcome when the kind has nothing more specific to say. */
function toneFor(outcome: FeedOutcome): FeedTone {
  return outcome === 'failed' ? 'danger' : outcome === 'blocked' ? 'warn' : outcome === 'skipped' ? 'muted' : 'ok';
}

function cost(item: FeedItem): string | null {
  if (item.credits !== null && item.credits !== 0) return item.credits < 0 ? `+${formatCredits(-item.credits, true)}` : formatCredits(item.credits, true);
  if (item.providerUSD !== null && item.providerUSD > 0) return formatUSD(item.providerUSD);
  return null;
}

/** "tiny_anvil followed", "Mossy_Fern cheered 500 bits": a Twitch event as a sentence about the viewer. */
function eventSentence(item: FeedItem): string {
  const data = item.data || {};
  const amount = num(data['amount']);
  const viewers = num(data['viewers']);
  const months = num(data['months']);
  const reward = text(data['rewardTitle']);
  const name = item.actor ? who(item) : null;
  switch (item.name) {
    case 'channel.follow': return name ? `${name} followed` : 'New follower';
    case 'channel.subscribe': return name ? `${name} subscribed` : 'New sub';
    case 'channel.subscription.message': return name ? `${name} resubscribed${months && months > 1 ? ` (${months} months)` : ''}` : 'Resub message';
    case 'channel.subscription.gift': return name ? `${name} gifted ${amount ?? 'some'} ${amount === 1 ? 'sub' : 'subs'}` : 'Gifted subs';
    case 'channel.subscription.end': return name ? `${name}'s sub ended` : 'Sub ended';
    case 'channel.cheer':
    case 'channel.bits.use':
    case 'channel.bit.use': return name ? `${name} cheered ${amount !== null ? formatNumber(amount) : ''} bits`.replace('  ', ' ') : 'Bits used';
    case 'channel.raid': return name ? `${name} raided${viewers !== null ? ` with ${formatNumber(viewers)} viewers` : ''}` : 'Raid';
    case 'channel.channel_points_custom_reward_redemption.add': return `${name ?? 'A viewer'} redeemed ${reward ? `“${reward}”` : 'a reward'}`;
    case 'channel.ban': return name ? `${name} was banned by a mod` : 'Viewer banned by a mod';
    case 'channel.shoutout.receive': return name ? `Shoutout from ${name}` : 'Shoutout received';
    case 'automod.message.hold': return name ? `AutoMod held a message from ${name}` : 'AutoMod held a message';
    case 'channel.chat.clear_user_messages': return name ? `${name}'s messages were cleared` : "A viewer's messages were cleared";
    default: return twitchEventLabel(item.name);
  }
}

export function feedLine(item: FeedItem): FeedLine {
  const data = item.data || {};
  const base = { icon: FEED_KIND_LABEL[item.kind]?.icon ?? 'info', tone: toneFor(item.outcome), quote: item.text, detail: null as string | null, cost: cost(item) };

  switch (item.kind) {
    case 'command': {
      const trigger = text(data['trigger']);
      const name = item.name;
      if (trigger === 'timer') {
        return { ...base, icon: 'timer', title: item.outcome === 'ok' ? `Timer ${name} posted` : `Timer ${name} didn't post${because(item)}` };
      }
      if (item.outcome === 'ok') return { ...base, title: `${name} answered ${who(item)}`, detail: trigger === 'keyword' ? 'Started by a keyword' : null };
      // The command's or the error's own words say more than a reason code.
      const error = text(data['error']);
      if (item.outcome === 'failed') {
        const generic = !item.reason || item.reason === 'error';
        return { ...base, title: `${name} failed for ${who(item)}${generic && error ? `: ${clip(error)}` : because(item)}`, detail: generic ? null : error };
      }
      if (item.reason === 'usage') return { ...base, title: `${name}: ${who(item)} left out what it needs`, detail: error ? `The bot replied how to use it` : null };
      return { ...base, title: `${name} didn't answer ${who(item)}${because(item)}` };
    }
    case 'bot_message': {
      const origin = item.name === 'bot' ? null : (BOT_ORIGIN[item.name] ?? item.name);
      if (item.outcome === 'ok') return { ...base, tone: 'accent', title: origin ? `Bot said (${origin})` : 'Bot said' };
      return { ...base, title: `Bot message not sent${because(item)}`, detail: text(data['twitchMessage']) };
    }
    case 'twitch_event': {
      if (item.outcome === 'failed') return { ...base, title: `${twitchEventNoun(item.name)} event${because(item)}`, detail: text(data['error']) };
      return {
        ...base, tone: 'accent',
        title: `${eventSentence(item)}${data['test'] === true ? ' (test)' : ''}`,
        quote: item.text ?? text(data['message']),
        detail: data['managed'] === false ? 'Not a reward Dima manages' : null,
      };
    }
    case 'alert': {
      const noun = twitchEventNoun(item.name);
      if (item.outcome === 'ok') return { ...base, title: `${noun} alert sent` };
      if (item.outcome === 'failed') return { ...base, title: `${noun} alert failed${because(item)}` };
      return { ...base, tone: 'warn', title: `${noun} alert not sent${because(item)}` };
    }
    case 'protection': {
      const action = text(data['action']);
      const ruleType = text(data['ruleType']) ?? 'builtin';
      const rule = RULE_NAME[ruleType] ?? 'Rule';
      const topScore = num(data['topScore']);
      const category = text(data['topCategory'])?.replace(/_/g, ' ');
      const scored = category && topScore !== null ? `${category} ${percent(topScore)}` : null;
      const model = text(data['model'])?.split('/').pop() ?? null;
      const detail = join(ruleType === 'builtin' ? null : rule, scored, model);
      if (item.reason === 'action_failed') {
        return { ...base, tone: 'warn', title: `${ACTION_NOUN[action ?? ''] ?? 'Action'} on ${who(item)} refused by Twitch`, detail: join(text(data['actionError']), scored) };
      }
      if (item.outcome === 'failed') return { ...base, tone: 'warn', title: `${who(item)}'s message was not reviewed${because(item)}`, detail: model };
      if (action && data['actionSucceeded'] === true) {
        return { ...base, tone: action === 'ban' ? 'live' : 'warn', title: `${ACTION_DONE[action] ?? action} ${who(item)}`, detail };
      }
      return { ...base, tone: 'muted', title: `${who(item)}'s message was allowed`, detail };
    }
    case 'voice': {
      const chars = num(data['chars']);
      const source = VOICE_SOURCE[text(data['source']) ?? ''] ?? text(data['source']);
      if (item.name === 'request') {
        // A voice request that never reached the queue; the quote is what they asked to be read.
        const error = text(data['error']);
        return {
          ...base, icon: 'mic',
          title: `Voice request from ${who(item)} not read${because(item)}`,
          detail: join(error && error !== reasonText(item.reason) ? error : null, source ? `from a ${source}` : null),
        };
      }
      if (item.name === 'playback') {
        const pages = num(data['pages']);
        const moved = text(data['movedBecause']);
        const detail = join(voiceTier(data['provider']), text(data['voice']), voiceBackend(data), chars !== null ? `${formatNumber(chars)} characters` : null,
          moved ? `moved to another speech page (${pageReason(moved)})` : null, data['everyPage'] === true && pages ? `played on ${pages} pages` : null);
        if (item.outcome === 'ok') return { ...base, tone: 'ok', title: `Voice message from ${who(item)} played`, detail };
        if (item.outcome === 'skipped') return { ...base, title: `Voice message from ${who(item)} not finished${because(item)}`, detail };
        const partly = data['heard'] === true && item.reason !== 'page_closed_while_playing' ? ' after it started' : '';
        return { ...base, title: `Voice message from ${who(item)} didn't play${partly}${because(item)}`, detail: join(detail, text(data['error'])) };
      }
      const detail = join(voiceTier(item.name), text(data['voice']), voiceBackend(data), chars !== null ? `${formatNumber(chars)} characters` : null, source ? `from a ${source}` : null);
      if (item.outcome === 'ok') return { ...base, title: `Voice for ${who(item)}`, detail };
      const fallback = text(data['fallback']);
      return {
        ...base,
        title: `Voice for ${who(item)} ${item.outcome === 'failed' ? 'failed' : 'skipped'}${because(item)}`,
        detail: join(detail, fallback ? `${voiceTier(fallback)} spoke instead` : null),
      };
    }
    case 'ai': {
      const label = AI_OPERATION[item.name] ?? item.name.replace(/_/g, ' ');
      const tokens = num(data['tokens']);
      return {
        ...base,
        title: `${label}${item.actor ? ` for ${who(item)}` : ''}`,
        detail: join(text(data['model'])?.split('/').pop(), tokens !== null ? `${formatNumber(tokens)} tokens` : null),
      };
    }
    case 'assistant': {
      const steps = num(data['steps']);
      const detail = join(item.name === 'expert' ? 'Expert' : 'Standard', steps !== null ? `${steps} ${steps === 1 ? 'step' : 'steps'}` : null,
        item.durationMs !== null ? formatDuration(item.durationMs) : null);
      if (item.outcome === 'failed') return { ...base, title: `Assistant failed for ${who(item)}${because(item)}`, detail };
      if (item.outcome === 'skipped') return { ...base, title: `${who(item)} stopped the assistant`, detail };
      return { ...base, tone: 'accent', title: `Assistant answered ${who(item)}`, detail };
    }
    case 'mcp': {
      const app = text(data['app']) ?? 'An AI app';
      const tool = `“${item.name.replace(/_/g, ' ')}”`;
      const late = text(data['late']);
      const detail = join(data['toolKind'] === 'write' && item.outcome === 'ok' ? (text(data['changeId']) ? 'change logged' : 'change not logged') : null,
        late === 'applied' ? 'it landed later' : late === 'failed' ? 'it never landed' : late === 'pending' ? 'still finishing' : null,
        item.durationMs !== null ? formatDuration(item.durationMs) : null);
      const forWho = item.actor ? ` for ${who(item)}` : '';
      const why = item.reason ? MCP_REASON[item.reason] ?? item.reason.replace(/_/g, ' ') : null;
      if (item.outcome === 'ok') return { ...base, tone: 'accent', title: `${app} used ${tool}${forWho}`, detail };
      if (item.outcome === 'failed') return { ...base, title: `${app}: ${tool} failed${forWho}${why ? `: ${why}` : ''}`, detail };
      return { ...base, title: `${app}: ${tool} refused${forWho}${why ? `: ${why}` : ''}`, detail };
    }
    case 'docs': {
      const feedback = text(data['feedback']);
      const detail = join(text(data['page']), feedback === 'helpful' ? 'Rated helpful' : feedback === 'unhelpful' ? 'Rated not helpful' : null);
      if (item.outcome === 'failed') return { ...base, title: `Docs AI could not answer${because(item)}`, detail };
      return { ...base, tone: 'accent', title: 'Docs AI answered a question', detail };
    }
    case 'credits': {
      const type = ADJUSTMENT[text(data['adjustmentType']) ?? ''] ?? text(data['adjustmentType'])?.replace(/_/g, ' ') ?? 'adjustment';
      const amount = item.credits ?? 0;
      return { ...base, tone: 'gold', title: amount <= 0 ? `Credits added (${type})` : `Credits removed (${type})` };
    }
    case 'account': return { ...base, quote: null, ...accountLine(item) };
    case 'system': {
      if (item.name === 'media_copy') return { ...base, ...copyLine(item) };
      if (item.name === 'eventsub.revoked') {
        return { ...base, icon: 'twitch', title: `Twitch stopped sending “${twitchEventLabel(text(data['type']) ?? '')}”${because(item)}` };
      }
      return { ...base, title: `${item.name.replace(/[._]/g, ' ')}${item.outcome === 'ok' ? '' : because(item)}` };
    }
  }
}

/** "signed up 94 days ago" from an account row's `accountDays`; null when unknown. */
function signedUpAgo(days: number | null): string | null {
  if (days === null) return null;
  if (days === 0) return 'signed up today';
  if (days === 1) return 'signed up yesterday';
  if (days < 60) return `signed up ${days} days ago`;
  if (days < 730) return `signed up ${Math.round(days / 30.44)} months ago`;
  return `signed up ${Math.round(days / 365.25)} years ago`;
}

/**
 * Sign-ups, sign-ins, Twitch approvals and the bot switched on or off (dimabot/ADMIN_CONSOLE.md → Activity log):
 * "luna_plays turned the bot back on", then "approved again after turning it off · signed up 5 months ago · free plan".
 */
function accountLine(item: FeedItem): Pick<FeedLine, 'icon' | 'tone' | 'title' | 'detail'> {
  const data = item.data || {};
  const name = item.actor?.name || item.actor?.login || item.text || 'Someone';
  const plan = text(data['plan']);
  const age = join(signedUpAgo(num(data['accountDays'])), plan ? `${plan} plan` : null);
  const forChannel = data['forChannel'] === true ? ' for this channel' : '';
  switch (item.name) {
    case 'signup': {
      if (item.outcome !== 'ok') return { icon: 'user', tone: toneFor(item.outcome), title: `${name} couldn't sign up${because(item)}`, detail: null };
      const referral = text(data['referral']);
      return { icon: 'user', tone: 'accent', title: `${name} signed up`, detail: join(data['language'] === 'es' ? 'Spanish' : null, referral ? `referral code ${referral}` : null) };
    }
    case 'signin':
      return { icon: 'user', tone: 'ok', title: `${name} signed in`, detail: join(age, data['botOn'] === true ? 'bot on' : data['botOn'] === false ? 'bot off' : null) };
    case 'access': {
      if (item.outcome !== 'ok') return { icon: 'twitch', tone: toneFor(item.outcome), title: `Twitch approval for ${name} didn't finish${because(item)}`, detail: null };
      switch (text(data['change'])) {
        case 'returned': return { icon: 'power', tone: 'accent', title: `${name} turned the bot back on`, detail: join('approved again after turning it off', age) };
        case 'repaired': return { icon: 'twitch', tone: 'ok', title: `${name} reconnected Twitch`, detail: join('the old approval had stopped working', age) };
        case 'updated': return { icon: 'twitch', tone: 'ok', title: `${name} approved the new Twitch permissions`, detail: age };
        case 'renewed': return { icon: 'twitch', tone: 'ok', title: `${name} reconnected Twitch`, detail: age };
        // "first" only means no approval was on file: a permission reset clears it too, so the age says which.
        default: return { icon: 'power', tone: 'accent', title: `${name} gave the bot full access`, detail: join('no earlier approval on file', age) };
      }
    }
    case 'bot':
      return { icon: 'power', tone: data['on'] === false ? 'muted' : 'ok', title: `${name} turned the bot ${data['on'] === false ? 'off' : 'on'}${forChannel}`, detail: null };
    case 'chat': {
      const on = data['on'] !== false;
      // Done by an admin: the actor is the admin, so name the channel, not them.
      const whose = data['forChannel'] === true ? (item.channel ? `${item.channel}'s` : 'this') : `${name}'s`;
      if (item.outcome !== 'ok') return { icon: 'message', tone: toneFor(item.outcome), title: `The bot couldn't ${on ? 'join' : 'leave'} ${whose} chat${because(item)}`, detail: null };
      return { icon: 'message', tone: on ? 'ok' : 'muted', title: on ? `${name} added the bot to chat${forChannel}` : `${name} removed the bot from chat${forChannel}`,
        detail: on && data['fullAccess'] === false ? 'without full access' : null };
    }
    default:
      return { icon: 'user', tone: toneFor(item.outcome), title: `${item.name.replace(/[._]/g, ' ')}${item.outcome === 'ok' ? '' : because(item)}`, detail: null };
  }
}

/** A trigger file's copy (dimabot/MEDIA_OPTIMIZE.md → What gets made) and the OBS page that played it. */
const COPY_LABEL: Record<string, string> = { vp9: 'WebM', hevc: 'HEVC', h264: 'H.264', webp: 'WebP', original: 'original' };
const COPY_PAGE: Record<string, string> = { trigger: 'Trigger page', dimafx: 'DimaFX', studio: 'Overlay Studio' };
/** Same thresholds as the API's isLaggy (dimabot/src/media_optimize/copy_reports.ts). */
const LAG_START_MS = 3000, LAG_DROPPED_SHARE = 0.05;
const seconds = (ms: number): string => (ms < 10_000 ? `${(ms / 1000).toFixed(1)} s` : formatDuration(ms));

/**
 * One showing of a trigger file on an OBS page (dimabot/MEDIA_OPTIMIZE.md → Copy reports): "Moon_meme · WebM copy",
 * then "loaded in 1.2 s · started in 0.4 s · 2 stalls (1.3 s) · 3% frames dropped · Overlay Studio" (zero parts left
 * out). A slow start, a stall or more than 5 % dropped frames marks the row as a warning: long loads, starts and stalls
 * point at the download, dropped frames and no hardware decode at the streaming PC. Hardware decode is the browser's
 * own estimate for a 1080p30 file of that format, so it is worded as a browser check, not a fact about this file.
 */
function copyLine(item: FeedItem): Pick<FeedLine, 'icon' | 'tone' | 'title' | 'detail'> {
  const data = item.data || {};
  const file = text(data['file']) ?? 'A trigger file';
  const kind = text(data['kind']);
  const copy = kind === 'original' ? 'original' : kind ? `${COPY_LABEL[kind] ?? kind} copy` : null;
  const page = COPY_PAGE[text(data['page']) ?? ''] ?? text(data['page']);
  const loadMs = num(data['loadMs']), startMs = num(data['startMs']), stalls = num(data['stalls']) ?? 0, stallMs = num(data['stallMs']) ?? 0;
  const dropped = num(data['dropped']), frames = num(data['frames']), stepDowns = num(data['stepDowns']) ?? 0;
  const icon = kind === 'webp' ? 'image' : 'play';
  // A switch happens when a copy fails to start in time or breaks while playing (the replacement resumes there).
  const gaveUp = stepDowns ? `switched copy ${stepDowns === 1 ? 'once' : `${stepDowns} times`}` : null;
  const facts = join(
    // A picture (and most unheld videos) loads and starts at once: one time is enough.
    loadMs !== null && loadMs >= 50 && !(startMs !== null && startMs >= 50 && seconds(loadMs) === seconds(startMs)) ? `loaded in ${seconds(loadMs)}` : null,
    startMs !== null && startMs >= 50 ? `started in ${seconds(startMs)}` : null,
    stalls ? `${stalls} ${stalls === 1 ? 'stall' : 'stalls'} (${stallMs >= 50 ? seconds(stallMs) : '<0.1 s'})` : null,
    dropped && frames ? `${formatShare(dropped, frames)} frames dropped` : null,
    data['hw'] === false ? 'no hardware decode (browser check)' : null,
    gaveUp,
  );
  if (item.outcome === 'failed' && item.reason === 'no_start') return { icon, tone: 'danger', title: `${file} didn't play`, detail: join(stepDowns ? `tried ${stepDowns + 1} copies` : null, page) };
  if (item.outcome === 'failed') return { icon, tone: 'danger', title: join(file, copy, 'failed while playing')!, detail: join(facts, page) };
  if (item.outcome === 'skipped') return { icon, tone: 'muted', title: `${file} stopped before it started`, detail: join(gaveUp, page) };
  const laggy = stalls > 0 || (startMs ?? 0) > LAG_START_MS || !!frames && (dropped ?? 0) / frames > LAG_DROPPED_SHARE;
  return { icon, tone: laggy ? 'warn' : 'ok', title: join(file, copy ?? 'copy unknown')!, detail: join(facts, page) };
}

/** Why an AI app's tool call was refused or failed, by the code the API returned. */
const MCP_REASON: Record<string, string> = {
  unsafe_content: 'the command text could act on the stream',
  invalid_input: 'the app sent invalid arguments',
  unknown_tool: 'there is no such tool',
  no_access: 'no access to the channel (or the connection was removed)',
  permission_denied: 'this account lacks the permission',
  insufficient_scope: "the app wasn't given that access",
  plan_required: 'it needs a higher plan',
  credits_exhausted: 'the channel is out of credits',
  credits_busy: 'too many paid calls at once',
  credits_not_set_up: 'credits are not set up for the channel',
  credits_unavailable: "credits couldn't be checked",
  busy: 'too many calls from the app at once',
  conflict: 'it changed in the meantime',
  outcome_unknown: 'it took too long, result unknown',
  failed: 'something went wrong',
};

/** Labels for the `data` keys shown in a row's details. Keys without a label are shown as they are. */
const DATA_LABEL: Record<string, string> = {
  func: 'Runs', trigger: 'Started by', live: 'Channel was live', origin: 'Came from', messageId: 'Twitch message', httpStatus: 'Twitch status',
  twitchMessage: 'Twitch said', amount: 'Amount', tier: 'Tier', months: 'Months', viewers: 'Viewers', rewardTitle: 'Reward', rewardCost: 'Reward cost',
  message: 'Message', test: 'Test event', failedDeliveries: 'Failed deliveries', event: 'Event', eventKey: 'Event', verdict: 'Verdict', status: 'Status',
  action: 'Action', actionSucceeded: 'Twitch accepted it', actionError: 'Twitch said', topCategory: 'Top category', topScore: 'Scored', model: 'Model',
  included: 'Included review', ruleType: 'Rule', source: 'Source', provider: 'Provider', chars: 'Characters', voice: 'Voice', category: 'Category',
  operation: 'Operation', tokens: 'Tokens', level: 'Level', steps: 'Steps', tools: 'Tool calls', errorCode: 'Error', units: 'Daily messages used',
  lang: 'Language', page: 'Page', feedback: 'Rating', rounds: 'Rounds', adjustmentType: 'Type', managed: 'Managed by Dima', fallback: 'Fallback',
  title: 'Title', moderator: 'Moderator', reason: 'Reason', permanent: 'Permanent', from: 'From', error: 'Error', type: 'Type', replyTo: 'Reply to',
  latencyMs: 'Time', subscriptionId: 'Subscription', rewardId: 'Reward id',
  heard: 'Someone heard it', pages: 'Speech pages it went to', movedBecause: 'Moved because the first page', everyPage: 'Played on every open page',
  endReason: 'Ended as',
  app: 'App', appId: 'App id', toolKind: 'Tool type', role: 'Acting as', changeId: 'Change', late: 'Late write',
  kind: 'Copy', file: 'File', triggerID: 'Trigger', eventId: 'Event', stepDowns: 'Copies given up', loadMs: 'Loaded in', startMs: 'Started in', stalls: 'Stalls',
  stallMs: 'Stalled for', dropped: 'Dropped frames', frames: 'Frames shown', hw: 'Hardware decode (browser check)',
  change: 'What it was', via: 'From', signedUp: 'Signed up', accountDays: 'Days since sign-up', plan: 'Plan', botOn: 'Bot was on',
  inChat: 'Bot was in chat', on: 'Turned on', forChannel: 'Done by an admin', fullAccess: 'Had full access', language: 'Language', referral: 'Referral code',
};

/** Internal values the operator should read in plain words. */
const VALUE: Record<string, Record<string, string>> = {
  trigger: { chat: 'A chat message', keyword: 'A keyword', timer: 'A timer', redemption: 'A reward', reference: 'Another command' },
  source: { ...VOICE_SOURCE, first_message: "The viewer's first messages", spam_continuous: 'Every message (opt-in)', rule: "A streamer's rule",
    chat: 'chat', moderation: 'chat protection', stream_summary: 'stream summary', admin_credit_grant: 'admin grant' },
  origin: BOT_ORIGIN,
  action: { ban: 'Ban', timeout: 'Timeout', delete: 'Delete the message', warn: 'Warning' },
  feedback: { helpful: 'Helpful', unhelpful: 'Not helpful' },
  level: { standard: 'Standard', expert: 'Expert' },
  adjustmentType: ADJUSTMENT,
  toolKind: { knowledge: 'Docs (free)', read: 'Read', write: 'Change' },
  role: { owner: 'Owner', admin: 'Admin' },
  late: { pending: 'Still finishing', applied: 'Landed later', failed: 'Never landed' },
  kind: COPY_LABEL,
  page: COPY_PAGE,
  change: { first: 'Full access, no earlier approval on file', returned: 'Back after turning the bot off', repaired: 'Reconnected after the approval stopped working',
    updated: 'Approved new permissions', renewed: 'Reconnected Twitch' },
  via: { register: 'Activate button', reconnect: 'Reconnect Twitch link' },
  language: { en: 'English', es: 'Spanish' },
};
const ZERO_HIDDEN = new Set(['stepDowns', 'stalls', 'stallMs', 'dropped', 'frames']);
/** Keys the row's sentence already covers, or that only mean something to the code. */
const HIDDEN = new Set(['message', 'verdict', 'ruleType', 'live', 'topCategory', 'category', 'event']);

/** The row's facts as label/value pairs for its details. */
export function feedFacts(item: FeedItem): Array<{ label: string; value: string; mono: boolean }> {
  const facts: Array<{ label: string; value: string; mono: boolean }> = [];
  const data = item.data || {};
  for (const [key, value] of Object.entries(data)) {
    if (value === null || value === '' || HIDDEN.has(key)) continue;
    // A media copy row's zero counts say nothing (no stall, nothing dropped, no copy given up).
    if (value === 0 && ZERO_HIDDEN.has(key)) continue;
    // A finished review is the normal case; only an unusual status is worth a line.
    if (key === 'status' && (value === 'completed' || value === 'matched')) continue;
    if (key === 'actionSucceeded') continue;
    let shown: string;
    if (key === 'action') shown = `${VALUE['action'][String(value)] ?? value}${data['actionSucceeded'] === false ? ' (Twitch refused)' : ''}`;
    else if (key === 'topScore' && typeof value === 'number') shown = `${text(data['topCategory'])?.replace(/_/g, ' ') ?? 'Highest'} ${Math.round(value * 100)}%`;
    else if ((key === 'latencyMs' || key === 'loadMs' || key === 'startMs' || key === 'stallMs') && typeof value === 'number') shown = formatDuration(value);
    else if ((key === 'movedBecause' || key === 'endReason') && typeof value === 'string') shown = pageReason(value);
    else if (typeof value === 'boolean') shown = value ? 'Yes' : 'No';
    else if (typeof value === 'number') shown = formatNumber(value);
    else shown = VALUE[key]?.[value] ?? reasonText(key === 'status' ? value : null) ?? String(value);
    // A built-in command's error is also what the bot said in chat.
    const label = key === 'error' && item.kind === 'command' && item.reason === 'usage' ? 'Bot replied' : DATA_LABEL[key] ?? key;
    facts.push({ label, value: shown, mono: /Id$|^eventKey$|^triggerID$/.test(key) });
  }
  if (item.durationMs !== null) facts.push({ label: item.kind === 'system' && item.name === 'media_copy' ? 'Played for' : 'Took', value: formatDuration(item.durationMs), mono: false });
  if (item.credits !== null) facts.push({ label: 'Credits', value: item.credits === 0 ? 'None (free)' : `${item.credits < 0 ? '+' : ''}${formatCredits(Math.abs(item.credits))}`, mono: false });
  if (item.providerUSD !== null && item.providerUSD > 0) facts.push({ label: 'Provider cost', value: formatUSD(item.providerUSD), mono: false });
  return facts;
}
