export type SpamCategory = 'spam' | 'ads' | 'self_promotion' | 'sexual_solicitation' | 'profanity' | 'insults';
/** Safe scores are not categories: `safe` is the deciding group's, the others each group's own (see the moderation page). */
export type SpamSafeScore = 'safe' | 'solicitation_safe' | 'standard_safe';
export type SpamExemptTag = 'vip' | 'mod' | 'sub' | 'founder' | 'editor' | 'admin';
/**
 * `categoriesVersion: 2` means `categories` already says whether sexual solicitation is on. Older settings
 * (no version) predate it: a non-empty selection gets it added, an empty one stays empty.
 */
export interface SpamProtection { enabled: boolean; reviewAllMessages: boolean; categories?: SpamCategory[]; categoriesVersion?: number; thresholdPercent?: number; exemptTags?: SpamExemptTag[] }
import type { PermissionExpression } from './permission-expression.model';

export type ModerationRuleType = 'caps' | 'links' | 'emote_spam' | 'blacklist';
export type ModerationAction = 'off' | 'warn' | 'delete' | 'timeout' | 'ban';
export type CapsThresholdMode = 'count' | 'percentage';
export type OffenseStepKey = 'firstOffense' | 'secondOffense' | 'thirdOffense';

export interface ModerationOffenseStep {
  action: ModerationAction;
  timeoutSeconds: number;
}

export interface ModerationRule {
  id: string;
  type: ModerationRuleType;
  enabled: boolean;
  firstOffense: ModerationOffenseStep;
  secondOffense: ModerationOffenseStep;
  thirdOffense: ModerationOffenseStep;
  reason: string;
  exemptUserLevel: number;
  exemptExpression?: PermissionExpression | null;
  capsThresholdMode: CapsThresholdMode;
  minCapsCount: number;
  maxCapsPercentage: number;
  minMessageLength: number;
  allowlistDomains: string[];
  maxEmoteCount: number;
  terms: string[];
  patterns?: ModerationPattern[];
  semantic?: ModerationSemanticPolicy;
  variations?: ModerationVariations;
}

export type VariationMode = 'off' | 'common' | 'broad';
export interface GeneratedVariation { term: string; spellings: string[]; pattern: ModerationPattern; version: string; allowSpaces?: boolean }
export interface ModerationVariations { mode: VariationMode; allowSpaces?: boolean; entries: GeneratedVariation[]; overrides?: Array<{ term: string; source: string }> }
export interface VariationJob { id: string; state: 'pending' | 'processing' | 'completed' | 'failed'; entries: GeneratedVariation[]; error: string }
export type VariationResponse = ApiEnvelope<VariationJob>;

export interface ModerationPattern {
  id: string;
  source: string;
  boundary: 'whole_word' | 'anywhere';
  ignoreCase: boolean;
}

export interface ModerationSemanticPolicy {
  enabled: boolean;
  thresholdPercent?: number;
  policy: string;
  examples: Array<{ message: string; label: 'allow' | 'violation' }>;
  onUncertain: 'allow_and_log';
}

export interface ModerationDecisionEntry {
  _id: string;
  username: string;
  messageText: string;
  ruleID: string;
  reviewSource?: 'rule' | 'first_message' | 'spam_continuous';
  /** Reviews included with the plan: which of the chatter's first messages this was (1, 2 or 3). */
  messageOrdinal?: number;
  mode: 'literal' | 'regex' | 'semantic';
  verdict: 'allow' | 'violation' | 'uncertain';
  status: string;
  scores: Partial<Record<SpamCategory | SpamSafeScore | 'violation', number>> | null;
  consequence: { status: string; action?: ModerationAction; offenseNumber?: number; success?: boolean };
  charge: { credits: number };
  createdAt: string;
}
export type ModerationDecisionsResponse = ApiEnvelope<{ decisions: ModerationDecisionEntry[]; total: number; limit: number; skip: number }>;

export interface ModerationSettings {
  channelID: string;
  channel: string;
  enabled: boolean;
  spamProtection?: SpamProtection;
  offenseWindowSeconds: number;
  rules: ModerationRule[];
  settingsVersion: number;
  createdAt?: string;
  updatedAt?: string;
}

export interface ModerationActionLogEntry {
  _id?: string;
  channelID: string;
  userID: string;
  username: string;
  ruleID: string;
  ruleType: ModerationRuleType;
  action: ModerationAction;
  offenseNumber: number;
  reason: string;
  messageID: string;
  messageExcerpt: string;
  success: boolean;
  errorMessage: string | null;
  createdAt: string;
}

export interface ApiEnvelope<T> {
  error: boolean;
  message?: string;
  status?: number;
  data?: T;
}

export type ModerationSettingsResponse = ApiEnvelope<ModerationSettings>;

export type ModerationLogsResponse = ApiEnvelope<{
  logs: ModerationActionLogEntry[];
  total: number;
  limit: number;
  skip: number;
}>;

export interface ModerationSettingsPayload {
  enabled: boolean;
  spamProtection?: SpamProtection;
  offenseWindowSeconds: number;
  rules: ModerationRule[];
}

export const MODERATION_ACTION_OPTIONS: readonly ModerationAction[] = [
  'off',
  'warn',
  'delete',
  'timeout',
  'ban'
];

export const MODERATION_RULE_TYPES: readonly ModerationRuleType[] = [
  'caps',
  'links',
  'emote_spam',
  'blacklist'
];

export const MODERATION_DEFAULTS = {
  offenseWindowSeconds: 3600,
  exemptUserLevel: 7,
  minCapsCount: 8,
  maxCapsPercentage: 70,
  minMessageLength: 10,
  maxEmoteCount: 10,
  maxRules: 20,
  minOffenseWindowSeconds: 60,
  maxOffenseWindowSeconds: 86400,
  maxTimeoutSeconds: 1209600
};

export function buildNewModerationRule(type: ModerationRuleType, reason: string): ModerationRule {

  return {
    id: crypto.randomUUID(),
    type,
    enabled: true,
    firstOffense: { action: 'warn', timeoutSeconds: 60 },
    secondOffense: { action: 'delete', timeoutSeconds: 60 },
    thirdOffense: { action: 'timeout', timeoutSeconds: 60 },
    reason,
    exemptUserLevel: MODERATION_DEFAULTS.exemptUserLevel,
    exemptExpression: null,
    capsThresholdMode: 'count',
    minCapsCount: MODERATION_DEFAULTS.minCapsCount,
    maxCapsPercentage: MODERATION_DEFAULTS.maxCapsPercentage,
    minMessageLength: MODERATION_DEFAULTS.minMessageLength,
    allowlistDomains: [],
    maxEmoteCount: MODERATION_DEFAULTS.maxEmoteCount,
    terms: [],
    patterns: [],
    variations: { mode: 'off', entries: [] },
    semantic: { enabled: false, thresholdPercent: 85, policy: '', examples: [], onUncertain: 'allow_and_log' }
  };
}
