import { Injectable, inject } from '@angular/core';
import { firstValueFrom } from 'rxjs';

import { BillingService } from './billing.service';
import {
  type UpgradeChoice,
  type UpgradePromptData,
  type UpgradeTierOffer,
  UpgradeModalService
} from './upgrade-modal.service';
import { SessionAuthService } from './session-auth.service';
import { LanguageService } from './language.service';
import {
  type ModuleId,
  type ModuleTierRequirement,
  type PlanTier,
  MODULE_TIER_REQUIREMENTS,
  getAvailableUpgradeTiers,
  getRequiredTierForModule,
  isModuleAccessible
} from '../features/modules/module-tier.model';

export type UpgradePromptResult =
  | { readonly kind: 'skipped' }
  | { readonly kind: 'cancelled' }
  | { readonly kind: 'already_subscribed' }
  | { readonly kind: 'redirected'; readonly tier: 'premium' | 'pro' }
  | { readonly kind: 'error'; readonly message: string };

const PREMIUM_BENEFIT_COUNT = 5;
const PRO_BENEFIT_COUNT = 6;

@Injectable({
  providedIn: 'root'
})
export class UpgradeService {
  private readonly billingService = inject(BillingService);
  private readonly modalService = inject(UpgradeModalService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly languageService = inject(LanguageService);

  async promptUpgradeForModule(input: {
    moduleId: ModuleId;
    source: string;
  }): Promise<UpgradePromptResult> {
    const req = MODULE_TIER_REQUIREMENTS[input.moduleId];
    const currentTier = this.getCurrentTier();

    if (isModuleAccessible(req, currentTier)) {
      return { kind: 'skipped' };
    }

    const availableTiers = getAvailableUpgradeTiers(req, currentTier);
    const offers = this.buildOffersForTiers(availableTiers, currentTier);
    const requiredTier = getRequiredTierForModule(req, currentTier);

    return this.runPrompt(
      {
        moduleId: input.moduleId,
        moduleName: this.t(`upgradeModal.moduleNames.${input.moduleId.replaceAll('.', '_')}`),
        requiredTier,
        currentTier,
        offers,
        state: 'offer',
        source: input.source
      }
    );
  }

  async promptUpgradeForAnyPlan(source: string): Promise<UpgradePromptResult> {
    const currentTier = this.getCurrentTier();
    const moduleId: ModuleId = 'analytics';

    if (currentTier === 'pro') {
      return { kind: 'skipped' };
    }

    const availableTiers: ('premium' | 'pro')[] = currentTier === 'free' ? ['premium', 'pro'] : ['pro'];
    const offers = this.buildOffersForTiers(availableTiers, currentTier);
    const requiredTier: PlanTier = currentTier === 'free' ? 'premium' : 'pro';

    return this.runPrompt(
      {
        moduleId,
        moduleName: this.t(`upgradeModal.moduleNames.${moduleId.replaceAll('.', '_')}`),
        requiredTier,
        currentTier,
        offers,
        state: 'offer',
        source
      }
    );
  }

  private async runPrompt(data: UpgradePromptData): Promise<UpgradePromptResult> {
    return new Promise<UpgradePromptResult>((resolve) => {
      this.modalService.open(data, (choice) => {
        this.handleChoice(choice, data, resolve).catch(() => {
          resolve({ kind: 'error', message: 'unexpected_error' });
        });
      });
    });
  }

  private async handleChoice(
    choice: UpgradeChoice,
    data: UpgradePromptData,
    resolve: (result: UpgradePromptResult) => void
  ): Promise<void> {
    if (choice.kind === 'cancel') {
      this.modalService.close();
      resolve({ kind: 'cancelled' });
      return;
    }

    if (choice.kind === 'already_subscribed') {
      this.modalService.close();
      resolve({ kind: 'already_subscribed' });
      return;
    }

    if (choice.kind === 'retry') {
      const retryTier = data.lastAttemptedTier;
      if (!retryTier) {
        this.modalService.close();
        resolve({ kind: 'cancelled' });
        return;
      }
      await this.processSubscribe(retryTier, resolve);
      return;
    }

    await this.processSubscribe(choice.tier, resolve);
  }

  private async processSubscribe(
    tier: 'premium' | 'pro',
    resolve: (result: UpgradePromptResult) => void
  ): Promise<void> {
    this.modalService.setLastAttemptedTier(tier);
    this.modalService.updateState('loading');

    try {
      const context = await firstValueFrom(this.billingService.getContext(tier));
      if (context.error || !context.data) {
        throw new Error(context.message ?? this.t('common.sliceAccessibility.billingStateError'));
      }

      if (context.data.scenario === 'active_no_change') {
        this.modalService.updateState('already_subscribed');
        return;
      }

      if (context.data.scenario === 'returning_winback') {
        this.modalService.updateState('winback');
      } else if (context.data.scenario === 'reactivate') {
        this.modalService.updateState('reactivate');
      }

      const baseUrl = window.location.origin + window.location.pathname;
      const successUrl = `${baseUrl}?upgrade=success&tier=${tier}`;
      const returnUrl = baseUrl;

      const checkout = await firstValueFrom(
        this.billingService.createCheckout({
          targetPlan: tier,
          successUrl,
          returnUrl
        })
      );

      if (checkout.error || !checkout.data?.checkoutUrl) {
        throw new Error(checkout.message ?? this.t('common.sliceAccessibility.checkoutCreateError'));
      }

      this.modalService.close();
      window.location.assign(checkout.data.checkoutUrl);
      resolve({ kind: 'redirected', tier });
    } catch (err) {
      const errorMessage = err instanceof Error ? err.message : this.t('common.sliceAccessibility.checkoutStartError');
      this.modalService.updateState('error', errorMessage);
    }
  }

  private buildOffersForTiers(
    tiers: readonly ('premium' | 'pro')[],
    currentTier: PlanTier
  ): UpgradeTierOffer[] {
    return tiers.map((tier) => this.buildOffer(tier, currentTier));
  }

  private buildOffer(tier: 'premium' | 'pro', currentTier: PlanTier): UpgradeTierOffer {
    const recommended = tier === 'pro' && currentTier === 'free';
    const benefitCount = tier === 'pro' ? PRO_BENEFIT_COUNT : PREMIUM_BENEFIT_COUNT;
    const benefits = Array.from({ length: benefitCount }, (_, index) =>
      this.t(`upgradeModal.tiers.${tier}.benefits.${index}`)
    );

    let ctaLabel: string;
    if (currentTier === 'free') {
      ctaLabel = tier === 'pro'
        ? this.t('upgradeModal.tiers.pro.cta')
        : this.t('upgradeModal.tiers.premium.cta');
    } else if (currentTier === 'premium' && tier === 'pro') {
      ctaLabel = this.t('upgradeModal.tiers.pro.upgradeCta');
    } else {
      ctaLabel = tier === 'pro'
        ? this.t('upgradeModal.tiers.pro.cta')
        : this.t('upgradeModal.tiers.premium.cta');
    }

    return {
      tier,
      name: tier === 'pro'
        ? this.t('upgradeModal.tiers.pro.name')
        : this.t('upgradeModal.tiers.premium.name'),
      priceLabel: tier === 'pro'
        ? this.t('upgradeModal.tiers.pro.price')
        : this.t('upgradeModal.tiers.premium.price'),
      benefits,
      recommended,
      ctaLabel
    };
  }

  private getCurrentTier(): PlanTier {
    return this.sessionAuth.session()?.appUser.plan_tier ?? 'free';
  }

  private t(key: string): string {
    return this.languageService.translate(key);
  }
}
