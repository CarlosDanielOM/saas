/**
 * Welcome Email Template
 *
 * Sent right after the user activates the bot (approves its Twitch permissions).
 * Steps mirror the docs "Getting Started" guide from step 3 onward.
 */

import { Section, Text } from '@react-email/components';
import {
    EmailLayout,
    ItemList,
    Paragraph,
    PrimaryButton,
    SmallPrint,
    getPalette,
    resolveLanguage,
    docsUrl,
    DISCORD_URL,
    type EmailTheme
} from './components/email-layout.js';

interface WelcomeEmailProps {
    streamerName: string;
    discountCode?: string;
    dashboardLink: string;
    language?: string;
    theme?: EmailTheme;
}

const translations = {
    en: {
        preview: 'The bot is connected. Three quick steps and it’s live in your chat.',
        unit: 'quick steps',
        title: (name: string) => `You’re in, ${name}!`,
        lead: 'DomDimaBot is connected to your Twitch channel. Do these and it’s answering in your chat in about 5 minutes.',
        steps: [
            { title: 'Turn the bot on', body: 'On your dashboard, open Quick Actions and click “Turn the bot on”.' },
            { title: 'Add your first command', body: 'Go to Commands → Add Command, name it hello, save, and type !hello in your chat.' },
            { title: 'Pick your modules', body: 'Text to speech, alerts, chat moderation, clips and analytics. Each card shows its plan.' }
        ],
        giftLabel: 'Welcome gift',
        giftBody: 'Use this code at checkout if you upgrade to Premium or Pro.',
        button: 'Open my dashboard',
        helpPrefix: 'Stuck on a step? The ',
        helpGuide: 'getting started guide',
        helpMiddle: ' walks through each one, or ask us on ',
        helpSuffix: '.',
        subject: 'Welcome to DomDimaBot — let’s get your bot live'
    },
    es: {
        preview: 'El bot ya está conectado. Tres pasos rápidos y estará en tu chat.',
        unit: 'pasos rápidos',
        title: (name: string) => `¡Ya estás dentro, ${name}!`,
        lead: 'DomDimaBot ya está conectado a tu canal de Twitch. Haz esto y estará respondiendo en tu chat en unos 5 minutos.',
        steps: [
            { title: 'Enciende el bot', body: 'En tu panel, abre Acciones Rápidas y haz clic en “Encender el bot”.' },
            { title: 'Agrega tu primer comando', body: 'Ve a Comandos → Agregar Comando, llámalo hello, guarda y escribe !hello en tu chat.' },
            { title: 'Elige tus módulos', body: 'Texto a voz, alertas, moderación del chat, clips y analíticas. Cada tarjeta muestra su plan.' }
        ],
        giftLabel: 'Regalo de bienvenida',
        giftBody: 'Usa este código al pagar si mejoras a Premium o Pro.',
        button: 'Abrir mi panel',
        helpPrefix: '¿Te atoraste en un paso? La ',
        helpGuide: 'guía de inicio',
        helpMiddle: ' explica cada uno, o pregúntanos en ',
        helpSuffix: '.',
        subject: 'Bienvenido a DomDimaBot — pongamos tu bot en marcha'
    }
};

export function WelcomeEmail({
    streamerName,
    discountCode,
    dashboardLink,
    language,
    theme = 'dark'
}: WelcomeEmailProps) {
    const lang = resolveLanguage(language);
    const t = translations[lang];
    const p = getPalette(theme);
    const link = { color: p.accentText, textDecoration: 'underline' };

    return (
        <EmailLayout preview={t.preview} language={lang} palette={p} number={String(t.steps.length)} unit={t.unit} title={t.title(streamerName)} dashboardLink={dashboardLink}>
            <Paragraph palette={p}>{t.lead}</Paragraph>
            <ItemList palette={p} items={t.steps} />

            {discountCode ? (
                <Section style={{ backgroundColor: p.raised, borderRadius: '12px', padding: '16px 18px', margin: '0 0 24px' }}>
                    <Text style={{ margin: '0 0 4px', fontSize: '14px', lineHeight: '20px', fontWeight: 700, color: p.muted }}>{t.giftLabel}</Text>
                    <Text style={{ margin: '0 0 4px', fontSize: '24px', lineHeight: '30px', fontWeight: 800, color: p.fg }}>{discountCode}</Text>
                    <Text style={{ margin: 0, fontSize: '14px', lineHeight: '20px', color: p.muted }}>{t.giftBody}</Text>
                </Section>
            ) : null}

            <PrimaryButton href={dashboardLink}>{t.button}</PrimaryButton>

            <SmallPrint palette={p}>
                {t.helpPrefix}
                <a href={docsUrl(lang, 'getting-started/')} style={link}>{t.helpGuide}</a>
                {t.helpMiddle}
                <a href={DISCORD_URL} style={link}>Discord</a>
                {t.helpSuffix}
            </SmallPrint>
        </EmailLayout>
    );
}

export function getWelcomeEmailSubject(language: string = 'en'): string {
    return translations[resolveLanguage(language)].subject;
}
