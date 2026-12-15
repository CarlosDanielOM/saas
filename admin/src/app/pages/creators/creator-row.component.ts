import { ChangeDetectionStrategy, Component, computed, input, output } from '@angular/core';
import { RouterLink } from '@angular/router';

import type { CreatorAccount } from '../../services/growth-api.service';
import { AvatarComponent } from '../../shared/avatar/avatar.component';
import { dateTime, formatCreditValue, formatCredits, formatNumber, formatUSD, plural, relativeTime } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { PLATFORM_LABEL, STATES } from '../engagement/engagement-model';
import { barWidth, formatSeconds, moduleLabel, rate } from '../growth/growth-model';
import { timelineLink } from '../creator-health/creator-health-links';
import { type CreatorStatus, type CreatorView, PLAN_LABEL } from './creators-model';

const STATUS: Record<CreatorStatus, { label: string; tone: string }> = {
  active: { label: 'Active', tone: 'ok' },
  enabled_only: { label: 'Bot on only', tone: 'accent' },
  stopped: { label: 'Stopped', tone: 'warn' },
  seen: { label: 'Seen live', tone: 'muted' },
  inactive: { label: 'Not active', tone: 'muted' },
};

interface AccountLinks extends CreatorAccount {
  key: string;
  label: string;
  workspace: string[] | null;
}

/**
 * One creator: a dense row (letter avatar, name, plan, status, last activity) that opens in place into the period's
 * activity, streams, modules, credits and linked accounts, with the Workspace, Engagement and Replays links. Only an
 * open Twitch row looks up its real picture, so a long list never fires one request per row.
 */
@Component({
  selector: 'app-creator-row',
  templateUrl: './creator-row.component.html',
  styleUrl: './creator-row.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, IconComponent, AvatarComponent],
})
export class CreatorRowComponent {
  readonly row = input.required<CreatorView>();
  readonly expanded = input(false);
  /** Whether the equal period before has data: none, part of it, or all of it. */
  readonly compare = input<'none' | 'partial' | 'full'>('full');
  readonly days = input(30);
  readonly toggle = output<void>();

  readonly num = formatNumber;
  readonly plural = plural;
  readonly seconds = formatSeconds;
  readonly planLabel = PLAN_LABEL;

  readonly id = computed(() => `cr-${this.row().key.replace(':', '-')}`);
  readonly status = computed(() => STATUS[this.row().status]);
  readonly period = computed(() => (this.days() === 365 ? 'last year' : `last ${this.days()} days`));
  readonly periodTitle = computed(() => (this.days() === 365 ? 'Last year' : `Last ${this.days()} days`));
  readonly before = computed(() => (this.days() === 365 ? 'year before' : `${this.days()} days before`));
  readonly daysParam = computed(() => (this.days() === 30 ? {} : { days: this.days() }));
  /** The creator's combined timeline: a plain link, opened for every linked account. */
  readonly timeline = computed(() => timelineLink(this.row().platform, this.row().channelID));

  readonly platforms = computed(() => {
    const names = [...new Set(this.row().accounts.map((a) => PLATFORM_LABEL[a.platform]))];
    return names.join(' + ');
  });

  readonly last = computed(() => {
    const r = this.row();
    return r.last_active_at
      ? { short: relativeTime(r.last_active_at), long: dateTime(r.last_active_at) }
      : { short: 'Not active', long: 'No feature use or bot-on stream in this period or the one before' };
  });

  /** "12 uses · 3 streams · Text to speech, Commands +2" */
  readonly summary = computed(() => {
    const r = this.row();
    const parts: string[] = [];
    if (r.uses) parts.push(plural(r.uses, 'use'));
    if (r.streams) parts.push(plural(r.streams, 'stream'));
    const top = this.modules().slice(0, 2).map((m) => m.label);
    if (top.length) parts.push(top.join(', ') + (this.modules().length > 2 ? ` +${this.modules().length - 2}` : ''));
    if (!parts.length) parts.push(r.status === 'stopped' ? `Active in the ${this.before()}` : 'No feature use');
    return parts.join(' · ');
  });

  readonly modules = computed(() => {
    const r = this.row();
    const max = Math.max(0, ...Object.values(r.modules));
    return Object.entries(r.modules)
      .map(([key, uses]) => ({ key, label: moduleLabel(key), uses, live: r.live_modules[key] ?? 0, width: barWidth(uses, max) }))
      .sort((a, b) => b.uses - a.uses || a.label.localeCompare(b.label));
  });
  /** Modules used only in a stream that the any-scope list doesn't carry (shouldn't happen, but never hide a use). */
  readonly liveOnly = computed(() => {
    const r = this.row();
    return Object.entries(r.live_modules)
      .filter(([key]) => !(r.modules[key] > 0))
      .map(([key, uses]) => ({ key, label: moduleLabel(key), uses }));
  });
  readonly liveUses = computed(() => Object.values(this.row().live_modules).reduce((sum, n) => sum + n, 0));

  readonly states = computed(() => {
    const r = this.row();
    return STATES.map((s) => ({ ...s, count: r[s.key] }));
  });
  readonly coverage = computed(() => {
    const r = this.row();
    return r.streams ? rate((r.used + r.quiet_enabled) / r.streams) : '—';
  });

  readonly history = computed(() => {
    const r = this.row();
    const now = r.active ? (r.enabled_only ? 'Active: went live with the bot on, no feature use' : 'Active: used a feature') : 'Not active';
    if (this.compare() === 'none') return { now, before: 'Not collected yet', change: null };
    const before = r.previous ? 'Active' : 'Not active';
    const change = r.active && r.previous ? 'Kept' : r.active ? 'New or back after a break' : r.previous ? 'Stopped' : null;
    return { now, before: this.compare() === 'partial' ? `${before} (partly collected)` : before, change };
  });

  readonly money = computed(() => {
    const r = this.row();
    return {
      any: r.credits > 0 || r.cost_usd !== null || r.missing_costs > 0,
      credits: formatCredits(r.credits),
      value: formatCreditValue(r.credits),
      cost: r.cost_usd === null ? 'Not recorded' : formatUSD(r.cost_usd),
    };
  });

  readonly accounts = computed<AccountLinks[]>(() =>
    this.row().accounts.map((a) => ({
      ...a,
      key: `${a.platform}:${a.channelID}`,
      label: PLATFORM_LABEL[a.platform],
      workspace: a.platform === 'twitch' ? ['/channels', a.channelID] : null,
    })),
  );
  readonly twitchAccounts = computed(() => this.accounts().filter((a) => a.workspace).length);
  /** The channel workspace exists for Twitch accounts only: the primary one, or the first linked Twitch account. */
  readonly workspace = computed(() => this.accounts().find((a) => a.workspace) ?? null);
}
