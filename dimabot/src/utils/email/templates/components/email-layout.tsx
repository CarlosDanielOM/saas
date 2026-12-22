/**
 * Shared email layout, "one number" design: a card whose top answers the email with
 * a single giant number. The Go cron worker has the same layout in
 * cron-go-trio/internal/email; change both together.
 *
 * Mail clients drop or rewrite <style> blocks and ignore flexbox, so every
 * visual rule here is an inline style on a table-based React Email component.
 * The <style> block only adds optional extras (web font, phone padding).
 */

import type { CSSProperties, ReactNode } from 'react';
import {
    Html,
    Head,
    Heading,
    Body,
    Container,
    Section,
    Row,
    Column,
    Text,
    Button,
    Img,
    Link,
    Preview
} from '@react-email/components';

export type EmailLanguage = 'en' | 'es';
export type EmailTheme = 'light' | 'dark';

/** Callers pass whatever the user document holds; anything unknown falls back to English. */
export function resolveLanguage(language: string | null | undefined): EmailLanguage {
    return language === 'es' ? 'es' : 'en';
}

const SITE_URL = 'https://domdimabot.com';
const BRAND_URL = `${SITE_URL}/assets/brand`;
export const DOCS_URL = 'https://docs.domdimabot.com';
export const DISCORD_URL = 'https://discord.gg/HdubYrkPXt';

export function docsUrl(language: EmailLanguage, path = ''): string {
    return `${DOCS_URL}/${language === 'es' ? 'es/' : ''}${path}`;
}

/** Same values as `cron-go-trio/internal/email/layout.go`; every text color passes AA on its surface. */
export interface EmailPalette {
    theme: EmailTheme;
    bg: string;
    tile: string;
    hero: string;
    line: string;
    fg: string;
    muted: string;
    faint: string;
    accentText: string;
    gold: string;
    ok: string;
    raised: string;
}

const PALETTES: Record<EmailTheme, EmailPalette> = {
    dark: {
        theme: 'dark', bg: '#0f1115', tile: '#171a21', hero: '#221a3d', line: '#2a2f3b',
        fg: '#f5f7fb', muted: '#a7b0c2', faint: '#8b94a6', accentText: '#c4b5fd',
        gold: '#fbbf24', ok: '#86efac', raised: '#242936'
    },
    light: {
        theme: 'light', bg: '#f4f5f8', tile: '#ffffff', hero: '#efe8ff', line: '#e0e3eb',
        fg: '#14151a', muted: '#505869', faint: '#5b6373', accentText: '#6d28d9',
        gold: '#8a3f0c', ok: '#166534', raised: '#eceef3'
    }
};

export function getPalette(theme: EmailTheme = 'dark'): EmailPalette {
    return PALETTES[theme] ?? PALETTES.dark;
}

const FONT = "'Plus Jakarta Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif";

const FOOTER_COPY = {
    en: {
        dashboard: 'Dashboard',
        help: 'Help docs',
        discord: 'Discord',
        why: 'You received this email because you have a DomDimaBot account.'
    },
    es: {
        dashboard: 'Panel',
        help: 'Ayuda',
        discord: 'Discord',
        why: 'Recibes este correo porque tienes una cuenta de DomDimaBot.'
    }
};

interface EmailLayoutProps {
    preview: string;
    language: EmailLanguage;
    palette: EmailPalette;
    /** The one giant number that answers the email, e.g. "312" or "1". */
    number: string;
    /** Small word after the number, e.g. "peak viewers". */
    unit: string;
    title: string;
    children: ReactNode;
    dashboardLink?: string;
}

/** Sized by its length. When both cannot share one line on a phone, the unit moves below the number there. */
function HeroNumber({ palette: p, number, unit }: { palette: EmailPalette; number: string; unit: string }) {
    const digits = [...number].length;
    const long = digits > 3;
    const width = digits * (long ? 38 : 50);
    const below = width + [...unit].length * 14 > 280;
    // The same on a wide screen, where the text is about 1.4 times larger.
    const belowWide = width * 1.4 + [...unit].length * 17 > 440;
    return (
        <Text
            className={long ? 'lf-num lf-num-long' : 'lf-num'}
            style={{ margin: 0, fontSize: long ? '104px' : '124px', lineHeight: '110px', fontWeight: 800, letterSpacing: '-0.06em', color: p.fg }}
        >
            {number}{' '}
            <span className={below ? 'lf-unit lf-unit-below' : 'lf-unit'} style={{ fontSize: '32px', letterSpacing: '-0.02em', ...(belowWide ? { display: 'block', lineHeight: '44px' } : { whiteSpace: 'nowrap' }) }}>{unit}</span>
        </Text>
    );
}

export function EmailLayout({
    preview,
    language,
    palette: p,
    number,
    unit,
    title,
    children,
    dashboardLink = SITE_URL
}: EmailLayoutProps) {
    const f = FOOTER_COPY[language];
    const footerLink: CSSProperties = { color: p.muted, textDecoration: 'underline' };

    return (
        <Html lang={language} dir="ltr">
            <Head>
                <meta name="viewport" content="width=device-width" />
                <meta name="color-scheme" content={p.theme} />
                <meta name="supported-color-schemes" content={p.theme} />
                <style>{`
                    @import url('https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@400;600;700;800&display=swap');
                    @media only screen and (max-width: 520px) {
                        .lf-shell { padding: 22px 12px 32px !important; }
                        .lf-pad { padding-left: 20px !important; padding-right: 20px !important; }
                        .lf-num { font-size: 88px !important; line-height: 84px !important; }
                        .lf-num-long { font-size: 68px !important; line-height: 72px !important; }
                        .lf-unit { font-size: 25px !important; }
                        .lf-unit-below { display: block !important; line-height: 32px !important; }
                        .lf-title { font-size: 22px !important; line-height: 29px !important; }
                        .lf-btn { display: block !important; text-align: center !important; }
                    }
                `}</style>
                <title>{title}</title>
            </Head>
            <Preview>{preview}</Preview>
            <Body style={{ margin: 0, padding: 0, backgroundColor: p.bg, fontFamily: FONT, WebkitTextSizeAdjust: '100%' }}>
                <Container style={{ width: '100%', maxWidth: '600px', margin: '0 auto' }}>
                    <Section className="lf-shell" style={{ padding: '32px 16px 40px' }}>
                        {/* The alt text carries its own color, so the name reads when images are blocked. */}
                        <Link href={SITE_URL} style={{ display: 'block', padding: '0 4px 18px', textDecoration: 'none' }}>
                            <Img
                                src={`${BRAND_URL}/wordmark-on-${p.theme}.png`}
                                width="121"
                                height="36"
                                alt="DomDimaBot"
                                style={{ display: 'block', border: 0, color: p.fg, fontSize: '14px', lineHeight: '20px', fontWeight: 800 }}
                            />
                        </Link>

                        <Section style={{ backgroundColor: p.tile, border: `1px solid ${p.line}`, borderRadius: '20px', borderCollapse: 'separate' }}>
                            <Section className="lf-pad" style={{ backgroundColor: p.hero, borderRadius: '19px 19px 0 0', borderCollapse: 'separate', padding: '30px 36px 28px' }}>
                                <HeroNumber palette={p} number={number} unit={unit} />
                                <Heading as="h1" className="lf-title" style={{ margin: '12px 0 0', fontSize: '27px', lineHeight: '35px', fontWeight: 700, letterSpacing: '-0.015em', color: p.fg }}>
                                    {title}
                                </Heading>
                            </Section>
                            <Section className="lf-pad" style={{ padding: '30px 36px 34px' }}>
                                {children}
                            </Section>
                        </Section>

                        <Text style={{ margin: '22px 4px 0', fontSize: '14px', lineHeight: '22px', color: p.muted, textAlign: 'center' }}>
                            <Link href={dashboardLink} style={footerLink}>{f.dashboard}</Link>
                            &nbsp;&nbsp; · &nbsp;&nbsp;
                            <Link href={docsUrl(language)} style={footerLink}>{f.help}</Link>
                            &nbsp;&nbsp; · &nbsp;&nbsp;
                            <Link href={DISCORD_URL} style={footerLink}>{f.discord}</Link>
                        </Text>
                        <Text style={{ margin: '6px 4px 0', fontSize: '13px', lineHeight: '20px', color: p.faint, textAlign: 'center' }}>
                            {f.why}
                        </Text>
                    </Section>
                </Container>
            </Body>
        </Html>
    );
}

/* ---------- Building blocks ---------- */

export function Paragraph({ palette: p, children }: { palette: EmailPalette; children: ReactNode }) {
    return <Text style={{ margin: '0 0 22px', fontSize: '16px', lineHeight: '26px', color: p.muted }}>{children}</Text>;
}

/** Quiet line under the button. */
export function SmallPrint({ palette: p, children }: { palette: EmailPalette; children: ReactNode }) {
    return <Text style={{ margin: '20px 0 0', fontSize: '14px', lineHeight: '21px', color: p.muted }}>{children}</Text>;
}

export function SectionHeading({ palette: p, children }: { palette: EmailPalette; children: ReactNode }) {
    return (
        <Heading as="h2" style={{ margin: '0 0 10px', fontSize: '18px', lineHeight: '24px', fontWeight: 800, color: p.fg }}>
            {children}
        </Heading>
    );
}

/** Primary action. Solid #7c3aed + white passes AA in both themes. */
export function PrimaryButton({ href, children }: { href: string; children: ReactNode }) {
    return (
        <Button
            href={href}
            className="lf-btn"
            style={{
                backgroundColor: '#7c3aed',
                color: '#ffffff',
                borderRadius: '12px',
                padding: '15px 28px',
                fontSize: '16px',
                lineHeight: '20px',
                fontWeight: 700,
                textAlign: 'center',
                textDecoration: 'none',
                fontFamily: FONT
            }}
        >
            {children}
        </Button>
    );
}

/** "Button not working?" fallback with the raw URL, for links people must open. */
export function LinkFallback({ palette: p, href, label }: { palette: EmailPalette; href: string; label: string }) {
    return (
        <Text style={{ margin: '14px 0 0', fontSize: '13px', lineHeight: '19px', color: p.faint, wordBreak: 'break-all' }}>
            {label}{' '}
            <Link href={href} style={{ color: p.accentText, textDecoration: 'underline' }}>{href}</Link>
        </Text>
    );
}

/** Numbered (or checked) lines; `body` adds an explanation under the line. */
export function ItemList({ palette: p, items, checks = false }: { palette: EmailPalette; items: { title: string; body?: string }[]; checks?: boolean }) {
    return (
        <Section style={{ margin: '0 0 16px' }}>
            {items.map((item, index) => (
                <Row key={index}>
                    <Column style={{ width: '26px', verticalAlign: 'top', padding: '0 0 8px' }}>
                        <Text style={{ margin: 0, fontSize: '16px', lineHeight: '24px', fontWeight: 800, color: checks ? p.ok : p.accentText }}>{checks ? '✓' : index + 1}</Text>
                    </Column>
                    <Column style={{ verticalAlign: 'top', padding: '0 0 8px' }}>
                        <Text style={{ margin: 0, fontSize: '16px', lineHeight: '24px', fontWeight: item.body ? 700 : 400, color: p.fg }}>{item.title}</Text>
                        {item.body ? <Text style={{ margin: '0 0 6px', fontSize: '15px', lineHeight: '22px', color: p.muted }}>{item.body}</Text> : null}
                    </Column>
                </Row>
            ))}
        </Section>
    );
}

/** "Label ... value" lines. */
export function Facts({ palette: p, rows }: { palette: EmailPalette; rows: { label: string; value: string; tone?: 'gold' }[] }) {
    return (
        <Section style={{ borderBottom: `1px solid ${p.line}`, margin: '0 0 24px' }}>
            {rows.map((row, index) => (
                <Row key={index} style={{ borderTop: `1px solid ${p.line}` }}>
                    <Column style={{ padding: '12px 0', fontSize: '16px', lineHeight: '22px', color: p.muted }}>{row.label}</Column>
                    <Column align="right" style={{ padding: '12px 0 12px 10px', fontSize: '16px', lineHeight: '22px', fontWeight: 700, color: row.tone === 'gold' ? p.gold : p.fg, textAlign: 'right' }}>{row.value}</Column>
                </Row>
            ))}
        </Section>
    );
}
