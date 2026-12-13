import { HttpClient, HttpErrorResponse } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable, map } from 'rxjs';

import { LinksService } from './links.service';

/**
 * The signed-in owner's choices for DomDimaBot's own growth statistics (dima-growth). They do not
 * control any other site measurement, billing, credits or usage forecasts.
 */
export interface GrowthPreferences {
  version: number;
  product_analytics: boolean;
  wrapped: boolean;
  personalization: boolean;
  same_product_offers: boolean;
  cross_product_offers: boolean;
}

export type GrowthChoice = Exclude<keyof GrowthPreferences, 'version'>;

/** Everything that depends on product_analytics (the engine rejects them on while it is off). */
export const DEPENDENT_CHOICES: readonly GrowthChoice[] = ['wrapped', 'personalization', 'same_product_offers', 'cross_product_offers'];
export const OPTIONAL_CHOICES: readonly GrowthChoice[] = ['personalization', 'same_product_offers', 'cross_product_offers'];
const ALL_CHOICES: readonly GrowthChoice[] = ['product_analytics', ...DEPENDENT_CHOICES];

/** Validates a plain API response; null when any field is missing or of the wrong type. */
export function parseGrowthPreferences(value: unknown): GrowthPreferences | null {
  if (!value || typeof value !== 'object') return null;
  const raw = value as Record<string, unknown>;
  if (typeof raw['version'] !== 'number' || !Number.isInteger(raw['version']) || raw['version'] < 0) return null;
  for (const key of ALL_CHOICES) {
    if (typeof raw[key] !== 'boolean') return null;
  }
  return {
    version: raw['version'] as number,
    product_analytics: raw['product_analytics'] as boolean,
    wrapped: raw['wrapped'] as boolean,
    personalization: raw['personalization'] as boolean,
    same_product_offers: raw['same_product_offers'] as boolean,
    cross_product_offers: raw['cross_product_offers'] as boolean
  };
}

/**
 * Applies one switch to a draft. Turning product statistics off turns the recap and every optional
 * purpose off too; the dependents cannot be turned on while it is off.
 */
export function applyGrowthChoice(draft: GrowthPreferences, choice: GrowthChoice, on: boolean): GrowthPreferences {
  if (choice === 'product_analytics') {
    if (on) return { ...draft, product_analytics: true };
    return { ...draft, product_analytics: false, wrapped: false, personalization: false, same_product_offers: false, cross_product_offers: false };
  }
  if (on && !draft.product_analytics) return draft;
  return { ...draft, [choice]: on };
}

/** Forces the invariant on any snapshot before it is sent. */
export function normalizeGrowthPreferences(prefs: GrowthPreferences): GrowthPreferences {
  return prefs.product_analytics ? { ...prefs } : applyGrowthChoice(prefs, 'product_analytics', false);
}

export function sameGrowthChoices(a: GrowthPreferences, b: GrowthPreferences): boolean {
  return ALL_CHOICES.every((key) => a[key] === b[key]);
}

/** Dependents that would switch off if product statistics were turned off now. */
export function choicesLostWithoutAnalytics(prefs: GrowthPreferences): GrowthChoice[] {
  return DEPENDENT_CHOICES.filter((key) => prefs[key]);
}

export function isGrowthConflict(error: unknown): boolean {
  return error instanceof HttpErrorResponse && error.status === 409;
}

@Injectable({ providedIn: 'root' })
export class GrowthPreferencesApiService {
  private readonly http = inject(HttpClient);
  private readonly links = inject(LinksService);

  private url(): string {
    return `${this.links.getApiUrl()}/growth/preferences`;
  }

  /** The owner's current snapshot. The normal interceptor adds the session token. */
  get(): Observable<GrowthPreferences> {
    return this.http.get<unknown>(this.url()).pipe(map((body) => this.parse(body)));
  }

  /** Sends the full snapshot with the version it was based on; 409 means it changed elsewhere. */
  put(prefs: GrowthPreferences): Observable<GrowthPreferences> {
    const body = normalizeGrowthPreferences(prefs);
    return this.http.put<unknown>(this.url(), body).pipe(map((response) => this.parse(response)));
  }

  private parse(body: unknown): GrowthPreferences {
    const parsed = parseGrowthPreferences(body);
    if (!parsed) throw new Error('Unexpected growth preferences response');
    return parsed;
  }
}
