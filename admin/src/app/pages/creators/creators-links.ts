import type { CreatorPlan, EngagementDays, EngagementPlatform } from '../../services/growth-api.service';

/*
 * Links into the Creators page. Reports import only this file, so a drill-down is a plain address and never loads the
 * creator list or sends a request on the report itself. Every link here must ask the creator list a question its rows
 * can answer exactly (see creators-model.ts); a number that the rows can't reproduce gets no link.
 */

export const CREATORS_PATH = '/creators';

export type CreatorFilter =
  | 'all'
  | 'active'
  | 'used'
  | 'enabled_only'
  | 'new_or_back'
  | 'retained'
  | 'stopped'
  | 'streamed'
  | 'used_live'
  | 'quiet_enabled'
  | 'disabled'
  | 'unknown';
export type CreatorBand = 'quiet' | 'exploring' | 'adopting' | 'integrated' | 'power';
export type CreatorSort = 'recent' | 'name' | 'uses' | 'streams' | 'time' | 'streak' | 'credits';

export interface CreatorsQuery {
  days?: EngagementDays;
  filter?: CreatorFilter;
  /** A module key: creators with a use of it. */
  module?: string;
  /** Count only uses linked to a stream, for `module` and `band`. */
  live?: boolean;
  band?: CreatorBand;
  plan?: CreatorPlan;
  platform?: EngagementPlatform;
  sort?: CreatorSort;
}

/** Query params for `[queryParams]`; defaults stay out so the address is short (30 days, everyone, most recent). */
export function creatorsParams(query: CreatorsQuery): Record<string, string> {
  const params: Record<string, string> = {};
  if (query.days && query.days !== 30) params['days'] = String(query.days);
  if (query.filter && query.filter !== 'all') params['filter'] = query.filter;
  if (query.module) params['module'] = query.module;
  if (query.live && (query.module || query.band)) params['use'] = 'live';
  if (query.band) params['band'] = query.band;
  if (query.plan) params['plan'] = query.plan;
  if (query.platform) params['platform'] = query.platform;
  if (query.sort && query.sort !== 'recent') params['sort'] = query.sort;
  return params;
}
