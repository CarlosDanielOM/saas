// Self-contained maintenance page: no scripts, no external fonts, images or links, so it renders even when
// every other service is down. Dark first (Live First tokens), light via prefers-color-scheme, WCAG 2.2 AA
// contrast, one <main>, English plus Mexican Spanish.
// Retry-After on the response is retry advice for clients; the page never promises a return time.
export function maintenancePage() {
    return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark light">
<meta name="robots" content="noindex">
<title>Maintenance · DomDimaBot</title>
<style>
:root{--bg:#0f1115;--tile:#171a21;--fg:#f5f7fb;--muted:#a7b0c2;--line:rgba(255,255,255,.07);--kicker:#c4b5fd;--focus:#c4b5fd;--live:#ef4444}
@media (prefers-color-scheme: light){:root{--bg:#f4f5f8;--tile:#ffffff;--fg:#14151a;--muted:#596273;--line:rgba(15,17,21,.08);--kicker:#6d28d9;--focus:#6d28d9}}
*{box-sizing:border-box}
html,body{margin:0;background:var(--bg);color:var(--fg)}
body{font:16px/1.55 'Plus Jakarta Sans','Segoe UI',system-ui,-apple-system,sans-serif;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:16px}
main{width:100%;max-width:34rem;background:var(--tile);border:1px solid var(--line);border-radius:1.25rem;padding:1.5rem 1.25rem}
.kicker{display:flex;align-items:center;gap:.5rem;margin:0 0 .5rem;color:var(--kicker);font-weight:700;font-size:.8125rem;letter-spacing:.04em;text-transform:uppercase}
.dot{width:.625rem;height:.625rem;border-radius:50%;background:var(--live);flex:none}
h1{margin:0 0 .5rem;font-size:1.5rem;line-height:1.25}
h2{margin:0 0 .25rem;font-size:1.125rem;line-height:1.3}
p{margin:0 0 .75rem;color:var(--muted)}
section+section{margin-top:1.25rem;padding-top:1.25rem;border-top:1px solid var(--line)}
a{display:inline-flex;align-items:center;min-height:44px;padding:0 1rem;border-radius:.75rem;background:#7c3aed;color:#fff;font-weight:700;text-decoration:none}
a:focus-visible{outline:3px solid var(--focus);outline-offset:3px}
@media (min-width:560px){main{padding:2rem}h1{font-size:1.75rem}}
</style>
</head>
<body>
<main>
<section aria-labelledby="t-en">
<p class="kicker"><span class="dot" aria-hidden="true"></span>Maintenance</p>
<h1 id="t-en">DomDimaBot is down for planned maintenance</h1>
<p>We are working on our database. The site, the bot and overlays are paused until it is done.</p>
<p>Please try again later.</p>
<a href="">Try again</a>
</section>
<section lang="es-MX" aria-labelledby="t-es">
<p class="kicker"><span class="dot" aria-hidden="true"></span>Mantenimiento</p>
<h2 id="t-es">DomDimaBot está en mantenimiento programado</h2>
<p>Estamos trabajando en nuestra base de datos. El sitio, el bot y los overlays están en pausa hasta que terminemos.</p>
<p>Inténtalo de nuevo más tarde.</p>
<a href="">Intentar de nuevo</a>
</section>
</main>
</body>
</html>
`;
}
