/**
 * VOD Clip Analysis Finished Email Template
 *
 * Sent when the VOD clip recommender finishes and found moments to review.
 */

import {
    EmailLayout,
    Paragraph,
    PrimaryButton,
    SmallPrint,
    getPalette,
    resolveLanguage,
    type EmailTheme
} from './components/email-layout.js';

interface VodClipAnalysisFinishedEmailProps {
    streamerName: string;
    approvedCount: number;
    dashboardUrl: string;
    language?: string;
    theme?: EmailTheme;
}

const translations = {
    en: {
        subject: 'Your VOD clip moments are ready to review',
        preview: (count: number) => `We found ${count} likely clip moment${count === 1 ? '' : 's'} in your latest VOD.`,
        unit: (count: number) => count === 1 ? 'clip pick' : 'clip picks',
        title: (name: string) => `${name}, your clip picks from your latest VOD are ready`,
        body: 'Watch each preview, keep the ones you like and skip the rest.',
        temporary: 'Previews are temporary. Confirm the moments you want to keep from your dashboard.',
        cta: 'Review clip moments'
    },
    es: {
        subject: 'Tus momentos para clip del VOD están listos',
        preview: (count: number) => `Encontramos ${count} posible${count === 1 ? '' : 's'} momento${count === 1 ? '' : 's'} para clip en tu último VOD.`,
        unit: (count: number) => count === 1 ? 'clip sugerido' : 'clips sugeridos',
        title: (name: string) => `${name}, los clips sugeridos de tu último VOD están listos`,
        body: 'Mira cada preview, guarda los que te gusten y descarta el resto.',
        temporary: 'Los previews son temporales. Confirma los momentos que quieras guardar desde tu panel.',
        cta: 'Revisar momentos'
    }
};

export function VodClipAnalysisFinishedEmail({
    streamerName,
    approvedCount,
    dashboardUrl,
    language,
    theme = 'dark'
}: VodClipAnalysisFinishedEmailProps) {
    const lang = resolveLanguage(language);
    const t = translations[lang];
    const p = getPalette(theme);
    const count = Math.max(0, Number(approvedCount) || 0);

    return (
        <EmailLayout preview={t.preview(count)} language={lang} palette={p} number={String(count)} unit={t.unit(count)} title={t.title(streamerName)}>
            <Paragraph palette={p}>{t.body}</Paragraph>
            <PrimaryButton href={dashboardUrl}>{t.cta}</PrimaryButton>
            <SmallPrint palette={p}>{t.temporary}</SmallPrint>
        </EmailLayout>
    );
}

export function getVodClipAnalysisFinishedSubject(language: string = 'en'): string {
    return translations[resolveLanguage(language)].subject;
}
