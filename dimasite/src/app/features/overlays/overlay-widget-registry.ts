import { BadgePercent, Bell, Clapperboard, Image, Layers3, Play, Puzzle, Radio, Sparkles, Type, Volume2, Zap, type LucideIconData } from 'lucide-angular';
import { OverlayBrandBannerSettingsComponent } from './overlay-brand-banner-settings.component';
import { bannerSpec, bannerWidths, placeBrandBanner } from './overlay-brand-banner-layout';
import { OverlayCustomWidgetComponent } from './overlay-custom-widget.component';
import { OverlayCustomWidgetFieldsComponent } from './overlay-custom-widget-fields.component';
import { OverlayCustomWidgetSettingsComponent } from './overlay-custom-widget-settings.component';
import { OverlayInteractionSettingsComponent } from './overlay-interaction-settings.component';
import { OverlayInteractionWidgetComponent } from './overlay-interaction-widget.component';
import { sampleInteraction, type InteractionKind, type InteractionPreview } from './overlay-interaction.model';
import type { OverlayWidget } from './overlay-model.generated';
import { getWidgetDefinition, validWidgetModuleConfig, widgetKinds, type WidgetKind, type WidgetPlacement } from './overlay-widget-contract.generated';
import type { OverlayWidgetModule, WidgetCreationContext, WidgetPreview } from './overlay-widget-module';

function moduleDefinition(kind: WidgetKind, icon: LucideIconData, extensions: Partial<OverlayWidgetModule> = {}): OverlayWidgetModule {
  const definition = getWidgetDefinition(kind)!;
  return {
    definition, nameKey: kind + 'Name', icon,
    createDefault: context => ({
      ...structuredClone(definition.defaults), id: context.id, kind, configVersion: definition.configVersion,
      x: context.position?.x ?? 40, y: context.position?.y ?? 40, ...definition.defaultSize, visible: true, locked: false
    }),
    ...extensions
  };
}
function interactionPreview(kind: InteractionKind, stages: InteractionPreview[]): WidgetPreview {
  return { defaultFixture: 'progress', fixtures: stages.map(id => ({ id, labelKey: 'interactionPreview_' + id })),
    create: (fixture, translate) => sampleInteraction(kind, stages.includes(fixture as InteractionPreview) ? fixture as InteractionPreview : 'progress', translate) };
}
/** A new logo banner: the smallest size its overlay allows, in the top right corner unless it was dropped somewhere. */
function brandBannerDefault(context: WidgetCreationContext): OverlayWidget {
  const base = moduleDefinition('brand-banner', BadgePercent).createDefault(context), canvas = context.canvas ?? { width: 1920, height: 1080 };
  const width = bannerWidths(bannerSpec(base), canvas).min, margin = Math.round(canvas.width / 48);
  return placeBrandBanner({ ...base, width, x: context.position?.x ?? canvas.width - width - margin, y: context.position?.y ?? margin }, {}, canvas);
}
/** Module registration is the frontend extension point. Stateful modules supply their own UI and fixtures. */
export const OVERLAY_WIDGET_MODULES: Readonly<Record<WidgetKind, OverlayWidgetModule>> = {
  poll: moduleDefinition('poll', Radio, { renderer: OverlayInteractionWidgetComponent, settings: OverlayInteractionSettingsComponent,
    preview: interactionPreview('poll', ['begin', 'progress', 'result', 'tie', 'canceled']) }),
  prediction: moduleDefinition('prediction', Sparkles, { renderer: OverlayInteractionWidgetComponent, settings: OverlayInteractionSettingsComponent,
    preview: interactionPreview('prediction', ['begin', 'progress', 'locked', 'result', 'canceled']) }),
  tts: moduleDefinition('tts', Volume2),
  trigger: moduleDefinition('trigger', Zap),
  clip: moduleDefinition('clip', Clapperboard),
  alert: moduleDefinition('alert', Bell, { createDefault: context => ({ ...moduleDefinition('alert', Bell).createDefault(context), designId: context.defaultDesignId }) }),
  text: moduleDefinition('text', Type),
  image: moduleDefinition('image', Image),
  video: moduleDefinition('video', Play),
  animation: moduleDefinition('animation', Sparkles),
  shape: moduleDefinition('shape', Layers3),
  // Layers are created from the Add panel's custom widget list (config.widgetId), never from the generic palette.
  custom: moduleDefinition('custom', Puzzle, { renderer: OverlayCustomWidgetComponent, settings: OverlayCustomWidgetSettingsComponent, sections: OverlayCustomWidgetFieldsComponent }),
  // The scene renderer draws the banner itself (outside design replays), so the module only adds its design picker.
  'brand-banner': moduleDefinition('brand-banner', BadgePercent, { settings: OverlayBrandBannerSettingsComponent, createDefault: brandBannerDefault,
    // Its art playing or paused on the Studio canvas ('' follows the reduced motion setting); there is no state to sample.
    preview: { defaultFixture: '', fixtures: [{ id: 'moving', labelKey: 'bannerPlay' }, { id: 'paused', labelKey: 'bannerPause' }], create: () => null } })
};
export function getWidgetModule(kind: unknown): OverlayWidgetModule | undefined {
  const definition = getWidgetDefinition(kind);
  return definition ? OVERLAY_WIDGET_MODULES[definition.kind] : undefined;
}
export function widgetModuleFor(widget: OverlayWidget, placement: WidgetPlacement): OverlayWidgetModule | undefined {
  return validWidgetModuleConfig(widget as unknown as Record<string, unknown>, placement) ? getWidgetModule(widget.kind) : undefined;
}
export function widgetPalette(placement: WidgetPlacement): WidgetKind[] {
  return widgetKinds(placement).filter(kind => getWidgetModule(kind)?.definition.palette?.[placement] !== false);
}
export function createWidget(kind: WidgetKind, context: WidgetCreationContext): OverlayWidget | null {
  const module = getWidgetModule(kind);
  return module?.definition.placements.includes(context.placement) ? module.createDefault(context) : null;
}
export function widgetFixture(widget: OverlayWidget, fixture?: string): string {
  const preview = getWidgetModule(widget.kind)?.preview;
  return preview?.fixtures.some(item => item.id === fixture) ? fixture! : preview?.defaultFixture ?? '';
}
