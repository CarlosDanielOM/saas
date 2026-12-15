import { HttpClient } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';
import { LinksService } from './links.service';
import { Envelope } from './api-util';

export interface ReportWindow { days: number; from: string; to: string; retention_years: number }
export interface ReturnWindow {
  from_hour_inclusive: number; to_hour_exclusive: number;
  eligible: number; returned: number; incomplete: number; rate: number | null;
}
export interface Membership {
  creators: number; previous_creators: number; retained_creators: number; rate: number | null;
}
export interface Measurements {
  tts_credits_spent: number; tts_characters: number; overlay_seconds: number; stream_seconds: number;
  commands_by_kind: Record<string, number>; tts_by_tier: Record<string, number>;
  moderation: Array<{action: string; reason: string; initiator: string; count: number}>;
}
export interface ChannelActivity {
  uses: number; active_channels: number; authorized_channels: number; ecosystem_channels: number; feature_configured: number;
}
export interface ModuleActivity extends ChannelActivity {
  active_creators: number; adopted_creators: number; lost_creators: number; retained_creators: number;
}
export interface EcosystemReport extends ChannelActivity {
  window: ReportWindow;
  /** Active = a successful module use (any scope, offline too) or a live stream seen with the bot on. */
  active_creators_1d: number; active_creators_7d: number; active_creators_30d: number;
  /** Active in the 30 days only through a live stream seen with the bot on, with no module use. Absent before Step 4.6. */
  enabled_only_creators?: number;
  new_creators: number; retained_creators: number; returning_creators: number; inactive_creators: number;
  goal: { year: number; active_creators: number; remaining: number; progress: number };
  modules: Record<string, ModuleActivity>;
  bands: Record<'exploring'|'adopting'|'integrated'|'power', Membership>;
  pairs: Array<Membership & { modules: [string, string] }>;
  retention: { days: number; signups: number; d1: ReturnWindow; d7: ReturnWindow; d30: ReturnWindow; d90: ReturnWindow };
  metrics: Record<string, Record<string, number>>;
  measurements: Measurements;
  streams: { identified: number; closed: number; seconds: number; modules_total: number; modules_average: number; modules_max: number };
}
export interface GrowthSummary {
  window: ReportWindow;
  visitors: number; signups: number; active_creators: number; active_channels: number;
  authorized_channels: number; ecosystem_channels: number; creators_3plus: number;
  modules: Record<string, number>;
  product_actions: Record<string, { events: number; creators: number }>;
  funnel: Array<{ step: string; unit: string; count: number; conversion_from_previous: number }>;
  acquisition: Array<{ source: string; visitors: number; signups: number; activated: number }>;
  attribution: { model: string; attributed_signups: number; unattributed_signups: number; attributed_activated: number };
  measurements: Measurements;
  enrollment: {
    visitors: number; registration_starts: number; visitors_started: number; signups: number;
    signups_after_start: number; authorized_creators: number;
    broadcasters: Record<'twitch'|'kick', {accounts: number;creators: number}>;
    first_configuration_creators: number; first_execution_creators: number; d7: ReturnWindow; d30: ReturnWindow;
  };
  samples: { events: number; visit_events: number; signup_events: number; link_events: number; module_used_events: number; module_activity_total: number };
}

export interface CommercialReport {
 window:{from:string;to:string;days:number}; first_event_at:string|null; events:number;
 subscriptions:{payments:number;first_payments:number;renewals:number;upgrades:number;downgrades:number;trial_starts:number;trial_conversions:number;cancellations:number;active_paid:number;premium:number;pro:number;mrr_usd:number|null;churned:number;starting_paid:number;churn_rate:number|null;signups:number;converted_signups:number;conversion_rate:number|null;avg_days_to_pay:number|null};
 revenue:{total_usd:number;subscription_usd:number;pack_usd:number;paying_creators:number;unknown_amounts:number;observed_ltv_usd:number|null;lifetime_payers:number};
 credits:{granted:number;consumed:number;debited:number;purchased:number;pack_orders:number;pack_buyers:number;repeat_buyers:number;avg_days_between_purchases:number|null;eligible_creators:number;converted_creators:number;pack_conversion_rate:number|null;by_plan:PlanRow[]};
 costs:{known_usd:number;missing:number;measured:number;contribution_usd:number|null;margin:number|null};
 features:FeatureRow[]; segments:{new_exploring:number;active_free:number;engaged_free:number;paying:number;frequent_buyers:number;at_risk:number;returning:number};
 daily:Array<{date:string;subscription_usd:number;pack_usd:number;cost_usd:number;credits:number;payments:number}>;
}
export interface PlanRow {plan:string;creators:number;consumed:number;avg_credits:number}
export interface FeatureRow {feature:string;creators:number;uses:number;credits:number;credit_value_usd:number;cost_usd:number|null;missing_costs:number;contribution_usd:number|null;margin:number|null;previous_creators:number;retained_creators:number;retention_rate:number|null;paid_creators:number}

/* ---------- Step 4.5: insights, experiments and delivery health (owner only, aggregates, no IDs) ---------- */

/** A rate over a mature base. `rate` is null when nobody is eligible yet (never a fake 0%). */
export interface Rate { eligible: number; converted: number; rate: number | null }
export type StageKey = 'registration' | 'authorization' | 'configuration' | 'activation' | 'repeat' | 'expansion';
export interface InsightStage {
  stage: StageKey; base: number; completed: number;
  median_seconds: number | null; p90_seconds: number | null;
  h1: Rate; h24: Rate; d7: Rate;
}
/** One cohort row: Dn counts creators in the closed day window [n, n+1) after signup. */
export interface Retention { key: string; creators: number; d1: Rate; d7: Rate; d14: Rate; d30: Rate; d60: Rate; d90: Rate }
export interface FeatureInsight {
  module: string; first: number; second: number; configured: number; never_used: number; used: number;
  abandoned: Rate; paid: Rate;
}
export type FeedName = 'acquisition' | 'enrollment' | 'runtime' | 'product' | 'commercial';
export interface FeedCoverage { source: FeedName | string; last_at: string | null; events: number; previous_events: number }
export interface ModuleTotals { module: string; last_use_at: string | null; last_save_at: string | null; uses: number; saves: number }
export interface InsightsReport {
  window: { from: string; to: string; days: number };
  signups: number;
  stages: InsightStage[];
  weeks: Retention[]; first_modules: Retention[]; plans: Retention[]; breadth: Retention[];
  activity: { weekly: Rate; monthly: Rate; inactive: number; reactivated: number; streaks: Array<{ weeks: number; creators: number }> };
  journeys: Array<{ first: string; second: string; creators: number }>;
  features: FeatureInsight[];
  coverage: FeedCoverage[];
  modules: ModuleTotals[];
}

export interface ExperimentArm { variant: 'control' | 'treatment'; exposed: number; activation_24h: Rate; retention_d7: Rate; conversion_d30: Rate }
export interface Experiment { name: string; enabled: boolean; rollout_percent: number; minimum_per_arm: number; ready: boolean; arms: ExperimentArm[] }
export interface ExperimentsReport { window: { from: string; to: string }; enabled: boolean; experiments: Experiment[] }

export interface ProducerHealth { name: string; last_seen_at: string | null; last_event_at: string | null; queued: number; dropped: number }
export interface QueueHealth {
  name: string; pending: number; dead: number; oldest_due_seconds: number | null;
  accepted: number; deduplicated: number; rejected: number; exhausted: number;
}
export interface CommercialHealth {
  source: string; cutoff_at: string; last_scan_at: string | null;
  accepted: number; deduplicated: number; rejected: number; failures: number; halted: boolean; lag_seconds: number | null;
}
export interface HealthReport { as_of: string; producers: ProducerHealth[]; queues: QueueHealth[]; commercial: CommercialHealth[] }

/* ---------- Step 4.6: stream engagement (owner only, aggregates, no IDs) ---------- */

export type EngagementDays = 7 | 30 | 90 | 365;
export type EngagementPlatform = 'twitch' | 'kick';
/**
 * Stream totals. A stream is one creator + platform + channel + stream with any evidence in the window. States are
 * exclusive: used (a real use), quiet_enabled (bot on, no use), disabled (only explicit "off"), unknown (the rest, an
 * end alone included). `enabled` can overlap `used`. Ratios are 0..1 fractions, null without a denominator.
 */
export interface EngagementTotals {
  creators: number; channels: number; streams: number; closed: number;
  used: number; quiet_enabled: number; disabled: number; unknown: number; enabled: number;
  coverage: number | null; use_rate: number | null;
  repeated_creators: number; longest_streak: number;
  /** Ended streams' length, clipped to the window and unioned per creator. Not bot uptime. */
  seconds: number; covered_seconds: number;
  uses: number; timed_uses: number; uses_per_hour: number | null; uses_per_stream: number | null;
  distinct_modules: number;
}
export interface EngagementModule { uses: number; streams: number; creators: number; per_hour: number | null }
export interface EngagementDay { date: string; streams: number; used: number; uses: number; seconds: number }
export interface EngagementReport {
  window: { from: string; to: string; days: number };
  totals: EngagementTotals;
  platforms: Record<EngagementPlatform, EngagementTotals>;
  active_creators: number; module_creators: number; enabled_only_creators: number;
  depth: { quiet: number; exploring: number; adopting: number; integrated: number; power: number };
  modules: Record<string, EngagementModule>;
  measurements: { tts_characters: number; tts_credits_spent: number; moderation: Array<{ action: string; reason: string; initiator: string; count: number }> };
  metrics: Record<string, Record<string, number>>;
  repeat: { eligible: number; returned: number; rate: number | null };
  daily: EngagementDay[];
  /** The creator's name, on a creator report only, when the API could resolve it safely. */
  name?: string;
}

/* ---------- Creators: one named row per linked creator (owner only, private) ---------- */

export type CreatorPlan = 'free' | 'premium' | 'pro' | 'unknown';
export interface CreatorAccount { platform: EngagementPlatform; channelID: string; name: string }
/**
 * One creator over the window, every linked account together. `active`/`previous` follow the engagement and ecosystem
 * rule (a successful module use in any scope, or a live stream seen with the bot on) for this and the equal window
 * before. Stream counts and time follow engagement exactly. `modules` counts every attributed use (offline too),
 * `live_modules` only stream-linked ones; both hold positive keys only. `cost_usd` is null when no cost was measured.
 */
export interface CreatorRow {
  name: string; platform: EngagementPlatform; channelID: string; plan: CreatorPlan; accounts: CreatorAccount[];
  active: boolean; previous: boolean; enabled_only: boolean; last_active_at: string | null;
  streams: number; used: number; quiet_enabled: number; disabled: number; unknown: number;
  seconds: number; longest_streak: number;
  uses: number; modules: Record<string, number>; live_modules: Record<string, number>;
  credits: number; cost_usd: number | null; missing_costs: number;
}
export interface CreatorsReport {
  window: { days: number; from: string; to: string };
  /** More creators matched than the 2,000 most recent the API returns. */
  truncated: boolean;
  /** Creators left out because no safe identity could be shown for them. */
  unresolved: number;
  creators: CreatorRow[];
}

/* ---------- Step 5: creator health and one creator's timeline (owner only, private, read-only) ---------- */

/**
 * The bot's first stream after a setup save: `no_setup` (no save in the window), `waiting` (no stream since),
 * `pending` (still open, no use yet), or the stream's state (`used`, `quiet_enabled`, `disabled`, `unknown`).
 */
export type FirstStream = 'no_setup' | 'waiting' | 'used' | 'quiet_enabled' | 'disabled' | 'unknown' | 'pending';
/**
 * One creator's streams over a period, the same states as engagement. `uses` and `modules` count stream-linked uses
 * only (positive keys); `active` also counts offline use and bot-on streams with no use.
 */
export interface HealthPeriod {
  streams: number; used: number; quiet_enabled: number; disabled: number; unknown: number;
  uses: number; modules: Record<string, number>; active: boolean;
}
export interface CreatorHealthRow {
  name: string; platform: EngagementPlatform; channelID: string; plan: CreatorPlan; accounts: CreatorAccount[];
  current: HealthPeriod; previous: HealthPeriod; last_active_at: string | null;
  /** The first observed setup save in the window (can be an edit of an older setup) and its module. */
  setup_at: string | null; setup_module: string | null;
  first_stream_at: string | null; first_stream: FirstStream; setup_used: boolean;
  /** Used on 2+ streams in the period before and on none of 2+ streams now. */
  lost_modules: string[];
  signup_at: string | null;
  /** First observed payment in the window (could be a renewal). */
  paid_at: string | null;
  /** Latest canceling or ended state seen in the window: a past signal, not the plan now. */
  cancel_at: string | null; cancel_status: 'canceling' | 'ended' | null;
  /** The 14 days before the event, event excluded; null without the event. */
  before_paid: HealthPeriod | null; before_cancel: HealthPeriod | null;
}
export interface CreatorHealthReport {
  window: { days: number; from: string; to: string };
  truncated: boolean;
  unresolved: number;
  creators: CreatorHealthRow[];
}

export type TimelineKind =
  | 'signup' | 'account_authorized' | 'dashboard_return' | 'feature_configured' | 'product_action' | 'stream'
  | 'offline_use' | 'subscription_paid' | 'subscription_state' | 'pack_paid' | 'replay';
export interface TimelineEvent {
  at: string; kind: TimelineKind;
  platform?: EngagementPlatform; module?: string; action?: string;
  state?: 'used' | 'quiet_enabled' | 'disabled' | 'unknown';
  modules?: Record<string, number>; count?: number; ended_at?: string;
  plan?: string; status?: string; amount_cents?: number;
  /** A replay session UUID: opens `/replays?session=…`. */
  session?: string; errors?: number; repeats?: number;
}
export interface CreatorTimelineReport {
  window: { days: number; from: string; to: string };
  /** More rows matched than the 300 most recent the API returns. */
  truncated: boolean;
  events: TimelineEvent[];
  name?: string;
}

@Injectable({ providedIn: 'root' })
export class GrowthApiService {
  private readonly http = inject(HttpClient);
  private readonly links = inject(LinksService);

  private read<T>(report: string, days?: number): Observable<Envelope<T>> {
    return this.http.get<Envelope<T>>(
      `${this.links.getApiUrl()}/admin-site/growth/${report}`,
      { params: days === undefined ? {} : { days }, timeout: 25_000 },
    );
  }
  ecosystem() { return this.read<EcosystemReport>('ecosystem'); }
  commercial(days = 30) { return this.read<CommercialReport>('commercial', days); }
  summary(days = 30) { return this.read<GrowthSummary>('summary', days); }
  /** Rolling period; 30 days is the API default, so it is sent only for other periods. */
  insights(days = 30) { return this.read<InsightsReport>('insights', days === 30 ? undefined : days); }
  experiments() { return this.read<ExperimentsReport>('experiments'); }
  /**
   * Stream engagement for everyone, or for the one creator behind a broadcaster account (the server resolves it and
   * covers every account linked to that creator). The period is always sent.
   */
  engagement(days: EngagementDays, broadcaster?: { platform: EngagementPlatform; channelID: string }) {
    const path = broadcaster ? `engagement/${broadcaster.platform}/${encodeURIComponent(broadcaster.channelID)}` : 'engagement';
    return this.read<EngagementReport>(path, days);
  }
  health() { return this.read<HealthReport>('health'); }
  /** Named creators for the owner; the period is always sent. Opened by the Creators page only, never by a report mount. */
  creators(days: EngagementDays) { return this.read<CreatorsReport>('creators', days); }
  /** Who may need help on stream; the period is always sent. Opened by the Creator health page only. */
  creatorHealth(days: EngagementDays) { return this.read<CreatorHealthReport>('creator-health', days); }
  /** One creator's combined timeline (every linked account); the period is always sent. */
  creatorTimeline(days: EngagementDays, broadcaster: { platform: EngagementPlatform; channelID: string }) {
    return this.read<CreatorTimelineReport>(`creator-timeline/${broadcaster.platform}/${encodeURIComponent(broadcaster.channelID)}`, days);
  }
}
