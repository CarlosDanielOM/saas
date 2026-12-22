// The landing page (/ and /es): stage demo, command switches, plan finder, menu, live board states and
// the sign-in, plan and Discord actions, on the static page and on the Angular fallback.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/landing-v2.mjs
import assert from 'node:assert/strict';
import { axe, layouts, noOverflow, open, reply, shot, withBrowser } from './lib/browser-kit.mjs';

const endpoint = '/config/site/analytics';
const avatar = 'data:image/svg+xml,<svg xmlns="http://www.w3.org/2000/svg" width="72" height="72"/>';
const channel = (n, extra = {}) => ({
  channelID: String(999000 + n), channel: `fixture_${n}`, viewers: 1300 - n, botPlatforms: ['twitch'], planTier: 'free', profileImageUrl: avatar, ...extra,
});
const board = (liveChannels, extra = {}) => ({
  registeredUsers: 250, authorizedAccounts: 120, totalMessages: 4012345, totalCommands: 5586,
  liveUsers: liveChannels.length, totalLiveViewers: 42, liveChannels, ...extra,
});
const TEXT = {
  en: { h1: 'DomDimaBot runs your Twitch chat while you stream', live: '7 channels live', one: '1 channel live', none: 'Nobody is live right now', offline: 'Live right now', yours: 'Your channel here', follow: 'Someone follows', scam: 'A scam message', login: 'Login with Twitch', join: 'Join Discord',
    free: "Free covers it. You'd use 86% of its monthly credits.", enough: 'Free is enough.', beyond: 'More than Pro includes.', premium: /^Premium covers it/, standard: 'Standard', quality: 'Quality', ai: 'AI Voices', choose: 'Choose Premium', subs: 'Subscribers only', menu: 'Menu', pricing: 'Pricing', compare: 'Compare everything in each plan' },
  es: { h1: 'DomDimaBot cuida tu chat de Twitch mientras haces stream', live: '7 canales en vivo', one: '1 canal en vivo', none: 'Nadie está en vivo en este momento', offline: 'En vivo ahora', yours: 'Tu canal aquí', follow: 'Alguien te sigue', scam: 'Un mensaje de estafa', login: 'Iniciar sesión con Twitch', join: 'Unirse a Discord',
    free: 'Gratis te alcanza. Usarías 86% de sus créditos del mes.', enough: 'Con Gratis te alcanza.', beyond: 'Es más de lo que incluye Pro.', premium: /^Premium te alcanza/, standard: 'Estándar', quality: 'Calidad', ai: 'Voces IA', choose: 'Elegir Premium', subs: 'Solo suscriptores', menu: 'Menú', pricing: 'Precios', compare: 'Comparar todo lo que incluye cada plan' },
};
const answers = (snapshot) => ({ method, path }) => {
  if (method === 'POST' && path === '/growth/acquisition') return reply(202, {});
  if (method === 'GET' && path === endpoint) return snapshot;
};
const seven = Array.from({ length: 7 }, (_, i) => channel(i + 1, i === 0 ? { planTier: 'pro' } : i > 3 ? { botPlatforms: [] } : {}));

async function interactions(page, T, label) {
  const button = (name) => page.getByRole('button', { name, exact: true });
  await page.getByRole('heading', { level: 1, name: T.h1, exact: true }).waitFor();

  // Stage: each button changes the chat and the screen, and tells screen readers.
  const log = page.locator('[data-lf-log]');
  const told = page.locator('[data-lf-told]');
  const alert = page.locator('[data-lf-alert]');
  const said = page.locator('[data-lf-said]');
  assert.ok(await said.isVisible() && !(await alert.isVisible()), `${label} stage starts with a spoken message`);
  await button(T.follow).click();
  assert.ok(await alert.isVisible() && !(await said.isVisible()), `${label} follow shows the alert`);
  assert.match(await told.textContent(), /new_viewer/);
  await button('!discord').click();
  assert.ok(!(await alert.isVisible()) && !(await said.isVisible()), `${label} a command only answers in chat`);
  assert.match(await log.locator('li').last().textContent(), /^DomDimaBot:/);
  await button(T.scam).click();
  assert.equal(await log.locator('li').last().locator('em').count(), 1, `${label} scam line says it was banned`);
  assert.equal(await log.locator('li').last().getAttribute('hidden'), null);
  await page.locator('[data-lf="try:voice"]').click();
  assert.ok(await said.isVisible(), `${label} speech is back`);
  assert.match(await said.textContent(), /new_viewer.*(hello chat|hola chat)/);
  // A repeated button adds its own lines once each time (they used to double).
  const lines = async () => (await log.locator('li').allTextContents()).map((text) => text.trim());
  await button(T.scam).click();
  const before = await lines();
  await button(T.scam).click();
  assert.deepEqual((await lines()).slice(0, -1), before.slice(1), `${label} a second press adds one line`);
  for (let i = 0; i < 4; i++) await button('!discord').click();
  assert.equal(await log.locator('li').count(), 6, `${label} the chat keeps six lines`);
  assert.equal(await button('!discord').getAttribute('aria-pressed'), 'true');
  assert.equal(await button(T.follow).getAttribute('aria-pressed'), 'false');

  // Command bench: the switch works from the keyboard.
  const subs = page.getByRole('switch', { name: T.subs });
  await subs.focus();
  await page.keyboard.press('Space');
  assert.equal(await subs.getAttribute('aria-checked'), 'false');
  assert.ok(!(await page.getByText('-ul=tier1', { exact: true }).isVisible()), `${label} option leaves the command`);
  await page.keyboard.press('Space');
  assert.ok(await page.getByText('-ul=tier1', { exact: true }).isVisible(), `${label} option returns`);

  // Plan finder: the prerendered answer, then slider (keyboard) and voices.
  const verdict = page.locator('[data-lf-verdict]');
  const slider = page.locator('[data-lf-slider]');
  const marked = () => page.locator('.lf-plan--fits').evaluateAll((cards) => cards.map((card) => card.dataset.lfPlan));
  assert.equal(await verdict.textContent(), T.free);
  assert.deepEqual(await marked(), ['free']);
  await button(T.ai).click();
  assert.match(await verdict.textContent(), T.premium, `${label} AI Voices need Premium`);
  assert.deepEqual(await marked(), ['premium']);
  assert.equal(await page.locator('.lf-plan__tag:visible').count(), 1);
  await slider.focus();
  await page.keyboard.press('End');
  assert.equal(await page.locator('[data-lf-messages]').textContent(), '5,000');
  assert.match(await slider.getAttribute('aria-valuetext'), /^5,000 /);
  assert.ok((await verdict.textContent()).startsWith(T.beyond));
  assert.deepEqual(await marked(), []);
  // The chosen voice stands out from its group by 3:1 (WCAG 1.4.11), which axe does not measure.
  const ratio = await page.locator('.lf-pick [aria-pressed="true"]').evaluate((pill) => {
    const paint = document.createElement('canvas').getContext('2d', { willReadFrequently: true });
    const under = (el) => (el ? [...under(el.parentElement), getComputedStyle(el).backgroundColor] : []);
    const light = (colors) => {
      for (const color of colors) { paint.fillStyle = color; paint.fillRect(0, 0, 1, 1); }
      const [r, g, b] = [...paint.getImageData(0, 0, 1, 1).data].map((v) => (v / 255 <= 0.03928 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4));
      return 0.2126 * r + 0.7152 * g + 0.0722 * b;
    };
    const [a, b] = [light(under(pill)), light(under(pill.parentElement))].sort((x, y) => y - x);
    return (a + 0.05) / (b + 0.05);
  });
  assert.ok(ratio >= 3, `${label} chosen voice against its group: ${ratio.toFixed(2)}:1`);
  await button(T.standard).click();
  assert.ok((await verdict.textContent()).startsWith(T.enough));
  assert.deepEqual(await marked(), ['free']);
  assert.equal(await page.locator('.lf-plan--over').count(), 0, `${label} Standard never runs over`);
  await button(T.quality).click();
  await slider.focus();
  await page.keyboard.press('Home');
  assert.equal(await page.locator('[data-lf-messages]').textContent(), '10');
  // Every arrow press changes the amount (a third of the steps used to repeat it).
  const amounts = ['10'];
  for (let i = 0; i < 8; i++) {
    await page.keyboard.press('ArrowRight');
    amounts.push(await page.locator('[data-lf-messages]').textContent());
  }
  assert.equal(new Set(amounts).size, 9, `${label} slider steps ${amounts}`);
  await page.keyboard.press('Home');

  await page.locator('.lf-compare summary').click();
  assert.deepEqual((await page.locator('.lf-compare').getByRole('columnheader').allTextContents()).map((text) => text.trim()).slice(1), ['Premium', 'Pro'], `${label} plan names are column headers at every width`);
  const cut = await page.locator('.lf-compare :is(th, td)').evaluateAll((cells) => cells.filter((cell) => cell.scrollWidth > cell.clientWidth + 1).map((cell) => cell.textContent));
  assert.deepEqual(cut, [], `${label} plan table cells fit`);
  assert.equal(await page.getByRole('row').count(), 16, `${label} plan table rows`);
}

await withBrowser(async (browser) => {
  for (const layout of layouts({ widths: [320, 390, 1280] })) for (const lang of ['en', 'es']) {
    const T = TEXT[lang];
    const path = lang === 'es' ? '/es' : '/';
    const label = `${path} ${layout.label}`;
    const view = await open(browser, { ...layout, lang, path, api: answers(board(seven)) });
    const { page } = view;
    try {
      // Live board: totals, headline, five rows, tags, then the reader's own row.
      await page.getByText(T.live, { exact: true }).waitFor();
      assert.equal(await page.locator('[data-lf-stat="messagesReceived"]').textContent(), '4,012,345');
      const rows = page.locator('[data-lf-rows] > li');
      assert.equal(await rows.count(), 6, `${label} five channels and one's own`);
      assert.match(await rows.first().textContent(), /fixture_1.*Pro.*1\.3k/s);
      assert.match(await rows.nth(4).textContent(), /Bot off|Bot apagado/);
      assert.match(await rows.last().textContent(), new RegExp(T.yours));
      // The drawings come from <symbol>s, also on /es and with a query string.
      const drawn = await page.locator('svg:has(> use)').evaluateAll((all) => all.filter((svg) => svg.checkVisibility()).map((svg) => svg.getBBox().width));
      assert.ok(drawn.length >= 5 && drawn.every((width) => width > 0), `${label} drawings are empty: ${drawn}`);
      await shot(page, `landing-${lang}-${layout.theme}-${layout.width}`, { fullPage: true });
      await noOverflow(page, label);
      await axe(page, { label });
      await interactions(page, T, label);
      await noOverflow(page, `${label} after use`);
      await axe(page, { label: `${label} after use` });

      // In-page links scroll and move focus, on phones from the menu; the URL stays.
      const menu = page.getByRole('button', { name: T.menu, exact: true });
      const before = page.url();
      const nav = page.locator('#lf-menu');
      if (layout.width < 1080) {
        assert.ok(!(await nav.isVisible()), `${label} menu starts closed`);
        await menu.click();
        await shot(page, `landing-menu-${lang}-${layout.theme}-${layout.width}`);
        await page.keyboard.press('Escape');
        assert.ok(!(await nav.isVisible()) && await menu.evaluate((el) => el === document.activeElement), `${label} Escape closes the menu`);
        // Keyboard: the open menu takes the focus, and closes when Tab goes on to the page behind it.
        await menu.press('Enter');
        assert.ok(await nav.getByRole('link').first().evaluate((el) => el === document.activeElement), `${label} the menu's first link has the focus`);
        for (let i = 0; i < 12 && await page.evaluate(() => !!document.activeElement.closest('header')); i++) await page.keyboard.press('Tab');
        assert.ok(!(await nav.isVisible()) && await page.evaluate(() => !!document.activeElement.closest('main')), `${label} the menu closes behind the focus`);
        await menu.click();
      }
      await nav.getByRole('link', { name: T.pricing, exact: true }).click();
      await page.locator('#pricing:focus').waitFor();
      assert.equal(page.url(), before);
      if (layout.width < 1080) assert.equal(await menu.getAttribute('aria-expanded'), 'false');
      const top = await page.locator('#pricing').evaluate((el) => el.getBoundingClientRect().top);
      assert.ok(Math.abs(top) < 120, `${label} pricing under the header, at ${top}`);
      view.assertClean({ label });
      console.log('PASS', label);
    } finally {
      await view.close();
    }
  }

  // Board states: one channel, nobody, and an API that does not answer.
  for (const [name, answer, headline] of [['one', board([channel(1)]), 'one'], ['none', board([]), 'none'], ['offline', reply(503, { error: true }), 'offline']]) {
    const view = await open(browser, { path: '/', api: answers(answer) });
    try {
      const { page } = view;
      if (name === 'offline') await page.locator('.lf-feed[data-lf-status="reconnecting"]').waitFor();
      await page.getByText(TEXT.en[headline], { exact: true }).waitFor();
      assert.ok(await page.getByText('Your channel here', { exact: true }).isVisible(), name);
      if (name === 'offline') assert.equal(await page.locator('[data-lf-stat="messagesReceived"]').textContent(), '3,900,000+');
      await axe(page, { label: `board ${name}` });
      view.assertClean({ label: name });
    } finally {
      await view.close();
    }
  }
  console.log('PASS board states: one, nobody, offline');

  // A refresh changes the rows and keeps the focus on the reader's own row.
  {
    let reads = 0;
    const view = await open(browser, { path: '/?utm_source=check', api: ({ method, path }) => answers(board([channel(++reads)]))({ method, path }) });
    try {
      const { page } = view;
      await page.locator('[data-lf-rows] .lf-row b').first().waitFor();
      await page.locator('.lf-row--yours').focus();
      const first = await page.locator('[data-lf-rows] b').first().textContent();
      await page.waitForFunction((name) => document.querySelector('[data-lf-rows] b').textContent !== name, first, { timeout: 15000 });
      assert.ok(await page.locator('.lf-row--yours:focus').count(), 'focus stays on the last row');
      console.log('PASS board refresh keeps the focus');
    } finally {
      await view.close();
    }
  }

  // The drawing moves (Angular can lose keyframe names in the built CSS), and motion that starts by itself is over
  // within five seconds (WCAG 2.2.2). A reader who asks for less motion gets none.
  for (const reducedMotion of [false, true]) {
    const view = await open(browser, { path: '/', reducedMotion, api: answers(board(seven)) });
    try {
      const { page } = view;
      const moving = () => page.evaluate(() => document.getAnimations().filter((move) => move.animationName)
        .map((move) => ({ name: move.animationName.replace(/^.*_lf-/, 'lf-'), end: move.effect.getComputedTiming().endTime })));
      await page.getByRole('heading', { level: 1 }).waitFor();
      const start = await moving();
      assert.deepEqual(start.map(({ name }) => name), reducedMotion ? [] : ['lf-blink']);
      assert.ok(start.every(({ end }) => end <= 5000), `motion ends within 5 s: ${JSON.stringify(start)}`);
      const names = async (press) => { await press.click(); return [...new Set((await moving()).map(({ name }) => name))].filter((name) => name !== 'lf-blink').sort(); };
      assert.deepEqual(await names(page.locator('[data-lf="try:voice"]')), reducedMotion ? [] : ['lf-ping', 'lf-pop', 'lf-rise', 'lf-talk', 'lf-wave']);
      assert.deepEqual(await names(page.getByRole('button', { name: TEXT.en.follow, exact: true })), reducedMotion ? [] : ['lf-ping', 'lf-pop-centred', 'lf-rise']);
    } finally {
      await view.close();
    }
  }
  console.log('PASS motion plays, ends by itself and respects reduced motion');

  // Sign-in, plan and Discord. Nothing leaves the test: the addresses are answered here.
  for (const lang of ['en', 'es']) {
    const T = TEXT[lang];
    for (const [what, act, plan] of [
      ['login', (page) => page.locator('main').getByRole('button', { name: T.login, exact: true }).first(), null],
      ['own row', (page) => page.getByRole('button', { name: T.yours }), null],
      ['plan', (page) => page.getByRole('button', { name: T.choose, exact: true }), 'premium'],
    ]) {
      const view = await open(browser, { lang, width: 1280, height: 900, api: answers(board([])) });
      try {
        const { page, context } = view;
        let visits = 0;
        await context.route(/^https:\/\/id\.twitch\.tv\//, (route) => {
          visits++;
          return route.fulfill({ contentType: 'text/html', body: 'twitch' });
        });
        await view.goto(lang === 'es' ? '/es' : '/');
        await act(page).click();
        await page.waitForURL(/id\.twitch\.tv/);
        assert.equal(visits, 1, `${lang} ${what}: one trip to Twitch`);
        // The plan waits in this tab's storage: read it back on a plain file of the site.
        await view.goto('/robots.txt');
        assert.equal(await page.evaluate(() => sessionStorage.getItem('billing.pendingPlan')), plan, `${lang} ${what}: the chosen plan`);
      } finally {
        await view.close();
      }
    }
    const view = await open(browser, { lang, api: answers(board([])), path: lang === 'es' ? '/es' : '/' });
    try {
      await view.context.route(/discord/, (route) => route.fulfill({ contentType: 'text/html', body: 'discord' }));
      const [popup] = await Promise.all([view.context.waitForEvent('page'), view.page.locator('main').getByRole('button', { name: T.join, exact: true }).click()]);
      await popup.waitForURL(/discord/);
    } finally {
      await view.close();
    }
  }
  console.log('PASS sign-in, plan choice and Discord in both languages');

  // A Spanish reader on / gets Angular, which must behave the same; so must a language change there.
  if (process.env.SAAS_TARGET === 'site') {
    const view = await open(browser, { lang: 'es', width: 1280, height: 900, path: '/', api: answers(board(seven)) });
    try {
      const { page } = view;
      await page.getByText(TEXT.es.live, { exact: true }).waitFor();
      await interactions(page, TEXT.es, 'Angular /');
      await page.locator('[data-lf="language"]').click();
      await page.getByRole('heading', { level: 1, name: TEXT.en.h1, exact: true }).waitFor();
      await interactions(page, TEXT.en, 'Angular / after the switch to English');
      view.assertClean({ label: 'Angular' });
      console.log('PASS Angular fallback in Spanish and after switching to English');
    } finally {
      await view.close();
    }
  }
});
