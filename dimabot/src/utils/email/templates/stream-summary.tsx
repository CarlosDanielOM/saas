/**
 * Stream Summary Email Template
 *
 * Sent after a stream ends and the AI-generated summary is saved.
 * Answers "how did my stream go?" first: the peak, then the headline, the recap and the numbers.
 * Rollback copy: the live email comes from cron-go-trio and also draws the viewer chart.
 */

import {
    EmailLayout,
    Facts,
    ItemList,
    Paragraph,
    PrimaryButton,
    SectionHeading,
    SmallPrint,
    getPalette,
    resolveLanguage,
    type EmailTheme
} from './components/email-layout.js';

interface StreamSummaryEmailProps {
    streamerName: string;
    streamDate: string;
    streamDuration: number; // in minutes
    headline: string;
    recapSnippet: string; // truncated to ~300 chars
    highlights: string[];
    stats: {
        averageViewers: number;
        peakViewers: number;
        follows: number;
        subs: number;
        bits: number;
        donations: number;
    };
    memoryCount: number;
    fullSummaryLink: string;
    dashboardLink: string;
    language?: string;
    theme?: EmailTheme;
}

const translations = {
    en: {
        peakUnit: 'peak viewers',
        liveUnit: 'live',
        avgViewers: 'Average viewers',
        follows: 'New followers',
        subs: 'Subs',
        duration: 'Stream time',
        memories: 'New bot memories',
        highlightsLabel: 'Moments to remember',
        button: 'Read the full recap',
        note: 'An AI wrote this from your chat and stream events, so double-check anything important.',
        subject: (date: string) => `Your stream recap: ${date}`
    },
    es: {
        peakUnit: 'espectadores de pico',
        liveUnit: 'en vivo',
        avgViewers: 'Promedio de espectadores',
        follows: 'Seguidores nuevos',
        subs: 'Subs',
        duration: 'Duración',
        memories: 'Recuerdos nuevos del bot',
        highlightsLabel: 'Momentos para recordar',
        button: 'Leer el resumen completo',
        note: 'Una IA escribió esto a partir de tu chat y los eventos del stream, así que revisa lo importante.',
        subject: (date: string) => `Tu resumen del stream: ${date}`
    }
};

function formatDuration(minutes: number): string {
    const safe = Math.max(0, Math.round(Number(minutes) || 0));
    const hours = Math.floor(safe / 60);
    const mins = safe % 60;
    return hours > 0 ? `${hours}h ${String(mins).padStart(2, '0')}m` : `${mins}m`;
}

/** Thousands separators; millions are shortened so the giant number always fits. */
function formatNumber(value: number): string {
    const num = Math.max(0, Math.round(Number(value) || 0));
    if (num >= 1_000_000) return `${(Math.floor(num / 100_000) / 10).toFixed(1).replace(/\.0$/, '')}M`;
    return num.toLocaleString('en-US');
}

export function StreamSummaryEmail({
    streamDuration,
    headline,
    recapSnippet,
    highlights,
    stats,
    memoryCount,
    fullSummaryLink,
    dashboardLink,
    language,
    theme = 'dark'
}: StreamSummaryEmailProps) {
    const lang = resolveLanguage(language);
    const t = translations[lang];
    const p = getPalette(theme);

    const hasPeak = stats.peakViewers >= 1;
    const number = hasPeak ? formatNumber(stats.peakViewers) : formatDuration(streamDuration);
    const unit = hasPeak ? t.peakUnit : t.liveUnit;
    const shownHighlights = (highlights || []).filter(Boolean).slice(0, 5);
    const rows: { label: string; value: string; tone?: 'gold' }[] = [
        { label: t.avgViewers, value: formatNumber(stats.averageViewers) },
        { label: t.duration, value: formatDuration(streamDuration) },
        { label: t.follows, value: formatNumber(stats.follows) },
        { label: t.subs, value: formatNumber(stats.subs) }
    ];
    if (stats.bits > 0) rows.push({ label: 'Bits', value: formatNumber(stats.bits), tone: 'gold' });
    if (memoryCount > 0) rows.push({ label: t.memories, value: String(memoryCount) });

    return (
        <EmailLayout preview={`${number} ${unit}. ${headline}`} language={lang} palette={p} number={number} unit={unit} title={headline} dashboardLink={dashboardLink}>
            {recapSnippet ? <Paragraph palette={p}>{recapSnippet}</Paragraph> : null}
            {shownHighlights.length > 0 ? (
                <>
                    <SectionHeading palette={p}>{t.highlightsLabel}</SectionHeading>
                    <ItemList palette={p} items={shownHighlights.map((title) => ({ title }))} />
                </>
            ) : null}
            <Facts palette={p} rows={rows} />
            <PrimaryButton href={fullSummaryLink}>{t.button}</PrimaryButton>
            <SmallPrint palette={p}>{t.note}</SmallPrint>
        </EmailLayout>
    );
}

export function getStreamSummaryEmailSubject(date: string, language: string = 'en'): string {
    return translations[resolveLanguage(language)].subject(date);
}
