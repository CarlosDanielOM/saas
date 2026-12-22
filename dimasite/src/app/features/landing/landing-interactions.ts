import { type LandingLabels, type PlanKey, type VoiceKey, finderFill, planFinder } from './landing-view';

/** Chat lines kept in the demo; older ones scroll out of the box anyway. */
const LOG_LINES = 6;

const plainClick = (event: MouseEvent): boolean =>
  !(event.button || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey);

/** The strings the page carries for later writes, or null when they can't be read. */
export function readLandingLabels(root: HTMLElement): LandingLabels | null {
  try {
    return JSON.parse(root.dataset['lfLabels'] ?? '') as LandingLabels;
  } catch {
    return null;
  }
}

/**
 * The landing page's own controls: phone menu, in-page links, the stage demo, the command
 * switches and the plan finder. Framework-free, for both the static page (landing-runtime.ts)
 * and LandingPageComponent: they work on the rendered markup through its data-lf hooks and
 * bring no text of their own. Every listener is on `root`, so they end with it.
 */
export function wireLanding(root: HTMLElement): void {
  const all = (selector: string) => root.querySelectorAll<HTMLElement>(selector);
  const one = (selector: string) => root.querySelector<HTMLElement>(selector);
  const menu = one('[data-lf="menu"]');
  const nav = one('#lf-menu');
  const setMenu = (open: boolean) => {
    menu?.setAttribute('aria-expanded', String(open));
    nav?.classList.toggle('lf-nav__links--open', open);
  };

  const scrollTo = (id: string) => {
    const section = document.getElementById(id);
    if (!section) return;
    const calm = matchMedia('(prefers-reduced-motion: reduce)').matches;
    // Keyboard and screen-reader users continue from the section (it has tabindex -1).
    section.focus({ preventScroll: true });
    section.scrollIntoView({ behavior: calm ? 'auto' : 'smooth', block: 'start' });
  };

  // The stage: a button adds its chat lines and shows what happens on stream.
  const stage = one('[data-lf-stage]');
  const tryOut = (button: HTMLElement, name: string) => {
    const log = one('[data-lf-log]');
    const said = one('[data-lf-said]');
    const alert = one('[data-lf-alert]');
    const told = one('[data-lf-told]');
    if (!stage || !log || !said || !alert || !told) return;
    for (const line of all(`[data-lf-lines] > [data-lf-line="${name}"]`)) log.append(line.cloneNode(true));
    while (log.children.length > LOG_LINES) log.firstElementChild!.remove();
    said.hidden = name !== 'voice';
    alert.hidden = name !== 'follow';
    if (name === 'voice') {
      for (const part of ['who', 'what']) {
        said.querySelector(`[data-lf-${part}]`)!.textContent = button.dataset[part] ?? '';
      }
    }
    told.textContent = button.dataset['told'] ?? '';
    for (const other of all('[data-lf^="try:"]')) other.setAttribute('aria-pressed', String(other === button));
    // Restart the animations even when the same button is pressed twice.
    delete stage.dataset['lfStage'];
    void stage.offsetWidth;
    stage.dataset['lfStage'] = name;
  };

  // The plan finder.
  const slider = one('[data-lf-slider]') as HTMLInputElement | null;
  const drawFinder = () => {
    const labels = readLandingLabels(root);
    const voice = one('[data-lf^="voice:"][aria-pressed="true"]')?.dataset['lf']?.slice(6) as VoiceKey | undefined;
    if (!slider || !labels || !voice) return;
    const view = planFinder(Number(slider.value), voice, labels);
    slider.style.setProperty('--at', finderFill(Number(slider.value)));
    slider.setAttribute('aria-valuetext', view.valueText);
    one('[data-lf-messages]')!.textContent = view.messages;
    const verdict = one('[data-lf-verdict]')!;
    if (verdict.textContent !== view.verdict) verdict.textContent = view.verdict;
    for (const card of all('[data-lf-plan]')) {
      const plan = view.plans[card.dataset['lfPlan'] as PlanKey];
      card.classList.toggle('lf-plan--fits', plan.fits);
      card.classList.toggle('lf-plan--over', plan.over);
      card.querySelector<HTMLElement>('.lf-plan__tag')!.hidden = !plan.fits;
      card.querySelector<HTMLElement>('.lf-plan__bar i')!.style.width = `${plan.percent}%`;
      card.querySelector('[data-lf-use]')!.textContent = plan.use;
    }
  };
  slider?.addEventListener('input', drawFinder);
  // A browser that restores form values on reload.
  if (slider && slider.value !== slider.defaultValue) drawFinder();

  root.addEventListener('click', (event) => {
    const target = (event.target as Element).closest<HTMLElement>('[data-lf]');
    if (!target) return;
    const [action, value = ''] = target.dataset['lf']!.split(':');
    switch (action) {
      case 'menu':
        setMenu(target.getAttribute('aria-expanded') !== 'true');
        // The links sit before the button in the page: go to them, or Tab would skip the open menu.
        if (target.getAttribute('aria-expanded') === 'true') nav?.querySelector('a')?.focus();
        break;
      case 'scroll':
        // A real link; a plain click scrolls without leaving a URL with a query string.
        if (!plainClick(event)) break;
        event.preventDefault();
        setMenu(false);
        scrollTo(value);
        break;
      case 'try':
        tryOut(target, value);
        break;
      case 'option': {
        const on = target.getAttribute('aria-checked') !== 'true';
        target.setAttribute('aria-checked', String(on));
        one(`[data-lf-option="${value}"]`)!.hidden = !on;
        break;
      }
      case 'voice':
        for (const other of all('[data-lf^="voice:"]')) other.setAttribute('aria-pressed', String(other === target));
        drawFinder();
        break;
    }
  });
  root.addEventListener('keydown', (event) => {
    if (event.key !== 'Escape' || menu?.getAttribute('aria-expanded') !== 'true') return;
    setMenu(false);
    menu.focus();
  });
  // The open menu covers the page: close it when the focus moves on to something else.
  root.querySelector('header')?.addEventListener('focusout', (event) => {
    const next = event.relatedTarget as Node | null;
    if (next && !(event.currentTarget as Node).contains(next)) setMenu(false);
  });
}
