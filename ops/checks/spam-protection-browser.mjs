import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import fs from 'node:fs';
const require = createRequire((process.env.SAAS_BROWSER_TOOLS || '/opt/saas-browser-tools') + '/package.json');
const { chromium } = require('playwright');
const { default: AxeBuilder } = require('@axe-core/playwright');
const base = process.env.SAAS_PREVIEW_URL || 'http://127.0.0.1:4226';
const artifacts = process.env.SAAS_SCREENSHOTS || '/tmp/saas-spam-browser-solicitation';
fs.mkdirSync(artifacts, { recursive: true });
const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
try {
    const AXE_TAGS = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa'];
    const STRINGS = {
        en: { solicitation: 'Sexual solicitation', hint: /offer or ask for sexual content, services or contact[\s\S]*on by default and has its own check/,
            action: /Sexual solicitation has its own check with the same ban confidence, and either check can ban/,
            standardSafe: 'Safe from the other behaviors', solicitationSafe: 'Safe from sexual solicitation', legacySafe: 'Safe for selected categories' },
        es: { solicitation: 'Solicitudes sexuales', hint: /ofrecen o piden contenido, servicios o contacto sexual[\s\S]*activada por defecto y tiene su propia revisión/,
            action: /Las solicitudes sexuales tienen su propia revisión con la misma confianza para banear/,
            standardSafe: 'Seguro frente a las demás conductas', solicitationSafe: 'Seguro frente a solicitudes sexuales', legacySafe: 'Seguro para las categorías seleccionadas' }
    };
    const SAFE_KEYS = ['safe', 'standard_safe', 'solicitation_safe'];
    for (const [tier, language] of [['free', 'en'], ['premium', 'en'], ['pro', 'es']]) {
        const text = STRINGS[language];
        const context = await browser.newContext({ viewport: { width: 390, height: 844 }, reducedMotion: 'reduce', colorScheme: 'dark' });
        const twitch = { id: '999991', login: 'test', display_name: 'Test Streamer' };
        const app = { name: 'Test Streamer', email: 'test@example.invalid', language, plan_tier: tier,
            actived: true, chat_enabled: true, twitch_user_id: twitch.id, has_permissions: true, up_to_date_permissions: true, administrating: [] };
        await context.addInitScript(({ twitch, app, language }) => {
            localStorage.setItem('userLanguage', language);
            if (!localStorage.getItem('theme')) localStorage.setItem('theme', 'dark');
            localStorage.setItem('dimasite.session.v1', JSON.stringify({ version: 2, token: 'test-only', createdAt: new Date().toISOString(),
                expiresAt: new Date(Date.now() + 3600000).toISOString(), twitchUser: twitch, appUser: app, permissions: {} }));
        }, { twitch, app, language });
        // Deliberately omit spamProtection initially to test old settings responses.
        let settings = { channelID: twitch.id, channel: 'test', enabled: false, offenseWindowSeconds: 3600, settingsVersion: 1, rules: [] };
        const saves = [];
        await context.route('**/*', async route => {
            const url = new URL(route.request().url());
            if (url.origin === new URL(base).origin) return route.continue();
            if (url.hostname !== 'api.domdimabot.com') return route.abort();
            let data = {};
            if (url.pathname === '/auth/session') data = { twitch, app };
            else if (url.pathname.includes('/access')) data = { allowed: true, role: 'owner', planTier: tier };
            else if (url.pathname.endsWith('/settings')) {
                if (route.request().method() === 'PUT') {
                    const payload = route.request().postDataJSON();
                    saves.push(payload);
                    settings = { ...settings, ...payload, settingsVersion: settings.settingsVersion + 1 };
                }
                data = settings;
            } else if (url.pathname.endsWith('/logs')) data = { logs: [{ username: 'adbot', ruleID: 'builtin-spam-protection', ruleType: 'blacklist', action: 'ban', offenseNumber: 1, messageExcerpt: 'Buy viewers!', reason: 'Unsolicited ads', success: true, createdAt: new Date().toISOString() }], total: 1, limit: 10, skip: 0 };
            else if (url.pathname.endsWith('/decisions')) {
                // A plan's included reviews cost nothing; only a paid later-message review shows credits.
                const row = (id, extra) => ({ _id: id, username: 'adbot', messageText: 'Buy viewers!', ruleID: 'builtin-spam-protection', reviewSource: 'first_message', mode: 'semantic', verdict: 'allow', status: 'completed', scores: null, consequence: { status: 'allowed' }, charge: { credits: 0 }, createdAt: new Date().toISOString(), ...extra });
                // Sexual solicitation has its own safe score; `safe`/`violation` repeat the deciding group's pair.
                const decisions = [row('first', { messageOrdinal: 1, verdict: 'violation', messageText: 'dm me for spicy pics', scores: { violation: 0.995, spam: 0.04, ads: 0.12, self_promotion: 0.01, sexual_solicitation: 0.995, standard_safe: 0.9, solicitation_safe: 0.01, safe: 0.01 }, consequence: { action: 'ban', offenseNumber: 1, success: true } }),
                    // An older decision: one safe score for every selected behavior.
                    row('second', { messageOrdinal: 2, scores: { violation: 0.3, spam: 0.3, ads: 0.2, self_promotion: 0.01, safe: 0.8 } }), row('third', { messageOrdinal: 3 }),
                    ...(tier === 'free' ? [] : [row('later', { reviewSource: 'spam_continuous', charge: { credits: 5 } })])];
                data = { total: decisions.length, limit: 10, skip: 0, decisions };
            }
            return route.fulfill({ status: 200, json: { error: false, status: 200, data } });
        });
        if (context.routeWebSocket) await context.routeWebSocket('**/*', socket => socket.close());
        const page = await context.newPage();
        const errors = [];
        page.on('pageerror', error => errors.push(error.message));
        await page.goto(`${base}/test/modules/moderation`);
        const host = page.locator('app-moderation-page');
        const tile = host.locator('.lf-spam-protection');
        await tile.waitFor({ timeout: 60000 });
        const first = tile.locator('[data-spam-toggle=enabled]');
        const continuous = tile.locator('[data-spam-toggle=continuous]');
        const ruleToggle = host.getByRole('checkbox', { name: language === 'en' ? 'Rule filter' : 'Filtro de reglas', exact: true });
        assert.equal(await ruleToggle.isChecked(), false);
        assert.equal(await host.locator('.lf-head .lf-chip--ok').count(), 1, 'protection active while rules are off');
        assert.equal(await first.isChecked(), true);
        assert.equal(await first.isEnabled(), true, 'free protection editable on every tier');
        for (const category of ['spam', 'ads', 'self_promotion', 'sexual_solicitation']) assert.equal(await tile.locator(`[data-spam-category=${category}]`).isChecked(), true, `${category} on by default`);
        assert.deepEqual(await tile.locator('[data-spam-category]').evaluateAll(items => items.map(item => item.dataset.spamCategory)),
            ['spam', 'ads', 'self_promotion', 'sexual_solicitation', 'profanity', 'insults'], 'sexual solicitation listed right after self-promotion');
        const solicitation = tile.locator('[data-spam-category=sexual_solicitation]');
        assert.equal((await solicitation.locator('xpath=..').innerText()).trim(), text.solicitation);
        assert.equal(await solicitation.getAttribute('aria-describedby'), 'moderation-spam-solicitation-hint', 'the hint is read with the checkbox');
        assert.match(await tile.locator('#moderation-spam-solicitation-hint').innerText(), text.hint);
        assert.match(await tile.innerText(), text.action);
        for (const category of ['profanity', 'insults']) assert.equal(await tile.locator(`[data-spam-category=${category}]`).isChecked(), false);
        assert.equal(await continuous.isChecked(), false);
        assert.equal(await continuous.isDisabled(), tier === 'free', 'continuous review tier gate');
        assert.match(await tile.locator('[data-moderation-model-note]').innerText(), /GPT-6 Luna.*Span-1 Lite/s);
        assert.match(await tile.innerText(), language === 'en' ? /complex or ambiguous/ : /complejos o ambiguos/);
        const save = host.locator('.lf-save-bar button');
        for (const tag of ['mod', 'editor', 'admin']) assert.equal(await tile.locator(`[data-spam-exempt=${tag}]`).isChecked(), true);
        for (const tag of ['vip', 'sub', 'founder']) assert.equal(await tile.locator(`[data-spam-exempt=${tag}]`).isChecked(), false);
        await first.uncheck();
        await host.locator('.lf-head .lf-chip--muted').waitFor();
        await page.waitForFunction(() => document.querySelector('[data-spam-toggle=continuous]')?.disabled);
        await save.click();
        await page.waitForFunction(() => document.querySelector('app-moderation-page .lf-save-bar button')?.disabled);
        assert.deepEqual(saves.at(-1).spamProtection, { enabled: false, reviewAllMessages: false, categories: ['spam', 'ads', 'self_promotion', 'sexual_solicitation'], categoriesVersion: 2, thresholdPercent: 85, exemptTags: ['mod', 'editor', 'admin'] });
        assert.equal(saves.at(-1).enabled, false, 'saving opt-out preserves disabled ordinary rules');
        await first.check();
        await tile.locator('[data-spam-exempt=vip]').check();
        assert.equal(await tile.locator('[data-spam-exempt=mod]').isEnabled(), true, 'role exemptions editable on every plan');
        await tile.locator('[data-spam-category=spam]').uncheck();
        await tile.locator('[data-spam-category=self_promotion]').uncheck();
        await tile.locator('[data-spam-category=insults]').check();
        // Keyboard only: Tab reaches sexual solicitation right after self-promotion, and Space turns it off.
        await tile.locator('[data-spam-category=self_promotion]').focus();
        await page.keyboard.press('Tab');
        assert.equal(await page.evaluate(() => document.activeElement?.getAttribute('data-spam-category')), 'sexual_solicitation');
        assert.ok(await solicitation.evaluate(input => {
            const label = input.nextElementSibling;
            const rect = label.getBoundingClientRect();
            const visible = document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2);
            return parseFloat(getComputedStyle(label).outlineWidth) >= 2 && input.parentElement.contains(visible);
        }), 'keyboard focus is visible above the sticky save bar');
        await page.keyboard.press('Space');
        await page.waitForFunction(() => !document.querySelector('[data-spam-category=sexual_solicitation]')?.checked);
        const threshold = tile.locator('[data-spam-threshold]');
        assert.equal(await threshold.isDisabled(), tier === 'free');
        if (tier !== 'free') {
            await continuous.check();
            await threshold.fill('80');
        }
        await save.click();
        await page.waitForFunction(() => document.querySelector('app-moderation-page .lf-save-bar button')?.disabled);
        assert.deepEqual(saves.at(-1).spamProtection, { enabled: true, reviewAllMessages: tier !== 'free', categories: ['ads', 'insults'], categoriesVersion: 2, thresholdPercent: tier === 'free' ? 85 : 80, exemptTags: ['vip', 'mod', 'editor', 'admin'] });
        await page.reload();
        await tile.waitFor();
        assert.equal(await first.isChecked(), true);
        assert.equal(await continuous.isChecked(), tier !== 'free', 'saved setting survives reload');
        assert.equal(await tile.locator('[data-spam-exempt=vip]').isChecked(), true, 'saved role exemptions survive reload');
        assert.equal(await ruleToggle.isChecked(), false);
        assert.equal(await tile.locator('[data-spam-category=insults]').isChecked(), true);
        assert.equal(await tile.locator('[data-spam-category=self_promotion]').isChecked(), false);
        assert.equal(await solicitation.isChecked(), false, 'sexual solicitation turned off stays off after reload');
        assert.equal(await threshold.inputValue(), tier === 'free' ? '85' : '80');
        // Dark first (the reference look), then light: layout and WCAG 2.2 AA with the decision scores on screen.
        for (const theme of ['dark', 'light']) {
            await page.evaluate(value => localStorage.setItem('theme', value), theme);
            await page.emulateMedia({ colorScheme: theme });
            await page.reload();
            await tile.waitFor();
            await host.locator('[data-spam-safe]').first().waitFor({ state: 'attached' });
            assert.equal(await page.evaluate(() => document.documentElement.classList.contains('dark')), theme === 'dark', `${theme} theme applied`);
            for (const width of [320, 390, 1280]) {
                await page.setViewportSize({ width, height: width === 1280 ? 900 : 844 });
                assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1), false, `${tier}/${language}/${theme} overflow ${width}`);
                await page.screenshot({ path: `${artifacts}/${tier}-${language}-${theme}-${width}.png`, fullPage: true });
                const axe = await new AxeBuilder({ page }).include('app-moderation-page').withTags(AXE_TAGS).analyze();
                assert.deepEqual(axe.violations.map(item => ({ id: item.id, targets: item.nodes.map(node => node.target) })), [], `${tier}/${language}/${theme} ${width} axe`);
                // Phones show one panel at a time: check the decision scores in their own tab too.
                const tabs = host.locator('.lf-tabs .lf-tab');
                if (await tabs.first().isVisible()) {
                    await tabs.nth(3).click();
                    await host.locator('[data-spam-safe]').first().waitFor();
                    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1), false, `${tier}/${language}/${theme} decisions overflow ${width}`);
                    await page.screenshot({ path: `${artifacts}/${tier}-${language}-${theme}-${width}-decisions.png`, fullPage: true });
                    const scoresAxe = await new AxeBuilder({ page }).include('app-moderation-page').withTags(AXE_TAGS).analyze();
                    assert.deepEqual(scoresAxe.violations.map(item => ({ id: item.id, targets: item.nodes.map(node => node.target) })), [], `${tier}/${language}/${theme} ${width} decisions axe`);
                    await tabs.first().click();
                }
            }
        }
        assert.match(await host.innerText(), language === 'en' ? /First-message protection/ : /Protección del primer mensaje/);
        assert.match(await host.innerText(), language === 'en' ? /Second-message protection[\s\S]*Third-message protection/ : /Protección del segundo mensaje[\s\S]*Protección del tercer mensaje/);
        assert.match(await host.innerText(), language === 'en' ? /Premium the first two and Pro the first three/ : /Premium los dos primeros y Pro los tres primeros/);
        if (tier === 'free') assert.match(await host.locator('[data-moderation-credits]').first().innerText(), /No AI credits/);
        else assert.match(await host.locator('[data-moderation-credits]').last().innerText(), /5/);
        assert.equal(await host.locator('[data-moderation-credits]').count(), tier === 'free' ? 3 : 4);
        // Behavior scores and safe scores are listed apart: no safe score is ever shown as a behavior.
        const banned = host.locator('.lf-decision').filter({ hasText: 'dm me for spicy pics' });
        assert.deepEqual(await banned.locator('[data-spam-score]').evaluateAll(items => items.map(item => item.dataset.spamScore)), ['spam', 'ads', 'self_promotion', 'sexual_solicitation']);
        assert.deepEqual(await banned.locator('[data-spam-safe]').evaluateAll(items => items.map(item => item.dataset.spamSafe)), ['standard_safe', 'solicitation_safe'], 'split decisions show each check\'s safe score, not the repeated pair');
        assert.match(await banned.locator('[data-spam-score=sexual_solicitation]').innerText(), new RegExp(`${text.solicitation}[\\s\\S]*99\\.5%`));
        assert.match(await banned.locator('[data-spam-safe=standard_safe]').innerText(), new RegExp(`${text.standardSafe}[\\s\\S]*90\\.0%`));
        assert.match(await banned.locator('[data-spam-safe=solicitation_safe]').innerText(), new RegExp(`${text.solicitationSafe}[\\s\\S]*1\\.0%`));
        const older = host.locator('.lf-decision').nth(1);
        assert.deepEqual(await older.locator('[data-spam-safe]').evaluateAll(items => items.map(item => item.dataset.spamSafe)), ['safe']);
        assert.match(await older.locator('[data-spam-safe=safe]').innerText(), new RegExp(`${text.legacySafe}[\\s\\S]*80\\.0%`));
        for (const key of [...SAFE_KEYS, 'violation']) assert.equal(await host.locator(`[data-spam-score=${key}]`).count(), 0, `${key} is not a behavior`);
        assert.equal(await host.locator('.lf-spam-score').count(), 4 + 2 + 3 + 1);
        assert.deepEqual(errors, []);
        await context.close();
    }
    // Settings saved before sexual solicitation existed (no categoriesVersion): a non-empty selection gets it,
    // an empty one stays empty, and a switched-off protection stays off. Every save sends version 2 with the
    // full list, so turning it off afterwards is kept.
    for (const legacy of [
        { label: 'non-empty, off', protection: { enabled: false, reviewAllMessages: false, categories: ['spam', 'insults'], thresholdPercent: 85, exemptTags: ['mod'] }, shown: ['spam', 'sexual_solicitation', 'insults'] },
        { label: 'empty', protection: { enabled: true, reviewAllMessages: false, categories: [], thresholdPercent: 85, exemptTags: ['mod'] }, shown: [] }
    ]) {
        const context = await browser.newContext({ viewport: { width: 390, height: 844 }, reducedMotion: 'reduce', colorScheme: 'dark' });
        const twitch = { id: '999991', login: 'test', display_name: 'Test Streamer' };
        const app = { name: 'Test Streamer', email: 'test@example.invalid', language: 'en', plan_tier: 'premium',
            actived: true, chat_enabled: true, twitch_user_id: twitch.id, has_permissions: true, up_to_date_permissions: true, administrating: [] };
        await context.addInitScript(({ twitch, app }) => {
            localStorage.setItem('userLanguage', 'en');
            localStorage.setItem('theme', 'dark');
            localStorage.setItem('dimasite.session.v1', JSON.stringify({ version: 2, token: 'test-only', createdAt: new Date().toISOString(),
                expiresAt: new Date(Date.now() + 3600000).toISOString(), twitchUser: twitch, appUser: app, permissions: {} }));
        }, { twitch, app });
        let settings = { channelID: twitch.id, channel: 'test', enabled: false, offenseWindowSeconds: 3600, settingsVersion: 1, rules: [], spamProtection: legacy.protection };
        const saves = [];
        await context.route('**/*', async route => {
            const url = new URL(route.request().url());
            if (url.origin === new URL(base).origin) return route.continue();
            if (url.hostname !== 'api.domdimabot.com') return route.abort();
            let data = {};
            if (url.pathname === '/auth/session') data = { twitch, app };
            else if (url.pathname.includes('/access')) data = { allowed: true, role: 'owner', planTier: 'premium' };
            else if (url.pathname.endsWith('/settings')) {
                if (route.request().method() === 'PUT') {
                    const payload = route.request().postDataJSON();
                    saves.push(payload);
                    settings = { ...settings, ...payload, settingsVersion: settings.settingsVersion + 1 };
                }
                data = settings;
            } else if (url.pathname.endsWith('/logs')) data = { logs: [], total: 0, limit: 10, skip: 0 };
            else if (url.pathname.endsWith('/decisions')) data = { decisions: [], total: 0, limit: 10, skip: 0 };
            return route.fulfill({ status: 200, json: { error: false, status: 200, data } });
        });
        if (context.routeWebSocket) await context.routeWebSocket('**/*', socket => socket.close());
        const page = await context.newPage();
        const errors = [];
        page.on('pageerror', error => errors.push(error.message));
        await page.goto(`${base}/test/modules/moderation`);
        const host = page.locator('app-moderation-page');
        const tile = host.locator('.lf-spam-protection');
        await tile.waitFor({ timeout: 60000 });
        const checked = () => tile.locator('[data-spam-category]').evaluateAll(items => items.filter(item => item.checked).map(item => item.dataset.spamCategory));
        const save = host.locator('.lf-save-bar button');
        const saved = () => page.waitForFunction(() => document.querySelector('app-moderation-page .lf-save-bar button')?.disabled);
        assert.deepEqual(await checked(), legacy.shown, `${legacy.label}: shown categories`);
        assert.equal(await tile.locator('[data-spam-toggle=enabled]').isChecked(), legacy.protection.enabled, `${legacy.label}: on/off kept`);
        if (legacy.protection.enabled) await tile.locator('[data-spam-exempt=vip]').check();
        else await host.getByRole('checkbox', { name: 'Rule filter', exact: true }).check();
        await save.click();
        await saved();
        assert.deepEqual(saves.at(-1).spamProtection, { ...legacy.protection, categories: legacy.shown, categoriesVersion: 2,
            exemptTags: legacy.protection.enabled ? ['vip', 'mod'] : ['mod'] }, `${legacy.label}: saved with version 2 and the full list`);
        if (legacy.shown.length) {
            await tile.locator('[data-spam-toggle=enabled]').check();
            await tile.locator('[data-spam-category=sexual_solicitation]').uncheck();
            await save.click();
            await saved();
            assert.deepEqual(saves.at(-1).spamProtection.categories, ['spam', 'insults']);
            assert.equal(saves.at(-1).spamProtection.categoriesVersion, 2);
            await page.reload();
            await tile.waitFor();
            assert.deepEqual(await checked(), ['spam', 'insults'], `${legacy.label}: off survives reload once saved as version 2`);
        }
        assert.deepEqual(errors, []);
        await context.close();
    }
    console.log('PASS sexual solicitation category (default on, after self-promotion, hint, keyboard toggle, off persists with categoriesVersion 2, legacy non-empty/empty/disabled settings), split behavior and safe scores, independent protection/rule switches, role exemption defaults/selection/save/reload, 85% default, first-message controls, first/second/third-message labels by plan, free/Premium/Pro gates, legacy defaults, category defaults/selection, paid thresholds, save/reload, category scores/decisions and ad logs, EN/ES, 320/390/1280px in dark and light, WCAG 2.2 AA');
} finally { await browser.close(); }
