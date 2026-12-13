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
  active_creators_1d: number; active_creators_7d: number; active_creators_30d: number;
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
}
