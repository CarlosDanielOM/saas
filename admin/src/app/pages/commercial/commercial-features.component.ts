import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import type { CommercialReport, FeatureRow } from '../../services/growth-api.service';
import { formatCredits, formatNumber, formatShare, formatUSD, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { contributionText, featureContributionGap, featureIcon, featureLabel, formatRate, isLoss, marginText } from './commercial-format';

type Costs = CommercialReport['costs'];

/**
 * What each feature used in credits and what its recorded provider cost was. There is no per-feature
 * revenue: feature contribution is nominal credit value minus recorded cost, never called profit. The API
 * leaves it null when any use lacks a recorded cost; it is then "Not shown" with the reason, never a
 * ceiling. Each row opens for the full numbers.
 */
@Component({
  selector: 'app-commercial-features',
  template: `
    @let c = costs();
    <section class="lf-tile lf-tile--flush cmf" aria-labelledby="cm-features-h" data-cm-features>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="cm-features-h" tabindex="-1"><app-icon name="bolt" />Feature costs and contribution</h2>
      </div>
      <div class="cmf-intro">
        <p class="lf-note">
          Feature contribution is the nominal value of the credits a feature used (100,000 credits = $1) minus the provider cost recorded for it. It
          is not cash or profit: credits come from plans, packs and grants, and no feature has its own revenue. The page's overall figure uses gross
          billed dollars instead.
        </p>
        <div class="cmf-cover" data-cm-cost-cover>
          <p>
            @if (c.measured + c.missing > 0) {
              Provider cost is recorded for <b>{{ num(c.measured) }} of {{ plural(c.measured + c.missing, 'use') }}</b> ({{ share(c.measured, c.measured + c.missing) }}):
              <b>{{ usd(c.known_usd) }}</b>.
            } @else {
              No feature use in this window, so there is no cost to record.
            }
          </p>
          @if (c.measured + c.missing > 0) {
            <span class="lf-bar" aria-hidden="true"><span [style.width.%]="coverPct()"></span></span>
          }
          @if (c.missing > 0) {
            <p class="cmf-warn" data-cm-cost-missing>
              <app-icon name="alert" />{{ plural(c.missing, 'use') }} {{ c.missing === 1 ? 'has' : 'have' }} no recorded cost, so contribution and margin are not shown for the features
              {{ c.missing === 1 ? 'it belongs' : 'they belong' }} to, or for the overall figure.
            </p>
          }
        </div>
      </div>

      @if (rows().length) {
        <ul class="cmf-list">
          @for (row of rows(); track row.feature) {
            @let activityOnly = row.cost_usd === null && row.missing_costs === 0 && row.credits === 0;
            <li>
              <details class="cmf-row" [attr.data-cm-feature]="row.feature">
                <summary class="lf-row">
                  <app-icon class="cmf-icon" [name]="icon(row.feature)" />
                  <span class="lf-row__main">
                    <span class="lf-row__title">
                      {{ label(row.feature) }}
                      @if (activityOnly) {
                        <span class="lf-chip lf-chip--muted">Activity only</span>
                      } @else if (row.cost_usd === null) {
                        <span class="lf-chip lf-chip--muted">Cost not recorded</span>
                      } @else if (row.missing_costs > 0) {
                        <span class="lf-chip lf-chip--warn">Cost partly recorded</span>
                      } @else if (loss(row.contribution_usd)) {
                        <span class="lf-chip lf-chip--danger" data-cm-feature-loss>Cost above credit value</span>
                      }
                    </span>
                    <span class="lf-row__meta">{{ plural(row.creators, 'creator') }} · {{ plural(row.uses, 'use') }} · {{ creditsText(row.credits) }}</span>
                  </span>
                  <span class="cmf-end">
                    @if (activityOnly) {
                      <span class="lf-row__value">{{ num(row.paid_creators) }}</span>
                      <small>on paid plans</small>
                    } @else {
                    <span class="lf-row__value" [class.cmf-neg]="loss(row.contribution_usd)" [class.cmf-off]="row.contribution_usd === null">{{
                      contribution(row.contribution_usd)
                    }}</span>
                    <small>{{ row.contribution_usd === null ? 'cost incomplete' : row.margin === null ? 'margin unknown' : margin(row.margin) + ' margin' }}</small>
                    }
                  </span>
                  <app-icon class="cmf-chev" name="down" />
                </summary>
                <dl class="lf-dl cmf-dl">
                  @if (!activityOnly) {
                  <div><dt>Credits used</dt><dd>{{ creditsText(row.credits) }} (≈ {{ usd(row.credit_value_usd) }})</dd></div>
                  <div>
                    <dt>Recorded provider cost</dt>
                    <dd>{{ row.cost_usd === null ? 'Not recorded' : usd(row.cost_usd) }}</dd>
                  </div>
                  <div><dt>Uses without a recorded cost</dt><dd [class.cmf-warn-text]="row.missing_costs > 0">{{ num(row.missing_costs) }}</dd></div>
                  <div>
                    <dt>Contribution</dt>
                    <dd [class.cmf-neg]="loss(row.contribution_usd)">
                      @if (gap(row); as reason) {
                        Not shown: {{ reason }}
                      } @else {
                        {{ contribution(row.contribution_usd) }}
                      }
                    </dd>
                  </div>
                  <div><dt>Margin on credit value</dt><dd>{{ margin(row.margin) }}</dd></div>
                  }
                  <div><dt>Creators on a paid plan</dt><dd>{{ num(row.paid_creators) }} of {{ num(row.creators) }}</dd></div>
                  <div>
                    <dt>Last period's users active now</dt>
                    <dd>
                      @if (row.previous_creators > 0) {
                        {{ num(row.retained_creators) }} of {{ num(row.previous_creators) }} ({{ rate(row.retention_rate) }})
                      } @else {
                        No users in the previous {{ days() }} days
                      }
                    </dd>
                  </div>
                </dl>
                <p class="lf-note cmf-foot">
                  "Active now" counts creators who used {{ label(row.feature) }} in the previous {{ days() }} days and used any feature in this window.
                </p>
              </details>
            </li>
          }
        </ul>
      } @else {
        <p class="lf-empty cmf-empty" data-cm-features-empty><span>No feature used credits in this window.</span></p>
      }
    </section>
  `,
  styleUrl: './commercial-features.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class CommercialFeaturesComponent {
  readonly features = input.required<FeatureRow[]>();
  readonly costs = input.required<Costs>();
  /** Window length, for "the previous N days". */
  readonly days = input.required<number>();

  /** Biggest credit users first. */
  readonly rows = computed(() => [...(this.features() ?? [])].sort((a, b) => b.credits - a.credits || b.uses - a.uses));
  readonly coverPct = computed(() => {
    const { measured, missing } = this.costs();
    return measured + missing > 0 ? (measured / (measured + missing)) * 100 : 0;
  });

  readonly num = formatNumber;
  readonly usd = formatUSD;
  readonly plural = plural;
  readonly share = formatShare;
  readonly rate = formatRate;
  readonly label = featureLabel;
  readonly icon = featureIcon;
  readonly contribution = contributionText;
  readonly margin = marginText;
  readonly gap = featureContributionGap;
  readonly loss = isLoss;
  creditsText(value: number): string {
    return formatCredits(value, true);
  }
}
