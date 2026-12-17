#!/usr/bin/env node
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(scriptDir, '..');
const tmpDir = path.join(repoRoot, 'tmp');
const editorRoot = fs.realpathSync(scriptDir);

const CLASSIC_SCRIPT_TYPES = new Set([
  '',
  'text/javascript',
  'application/javascript',
  'application/ecmascript',
  'text/ecmascript',
]);

function fail(message) {
  throw new Error(message);
}

function decodeEntities(value) {
  return value.replace(/&(#x[0-9a-f]+|#\d+|amp|quot|apos|lt|gt|nbsp);/gi, (match, entity) => {
    if (entity[0] === '#') {
      const hex = entity[1] === 'x' || entity[1] === 'X';
      const code = Number.parseInt(entity.slice(hex ? 2 : 1), hex ? 16 : 10);
      if (Number.isFinite(code) && code >= 0 && code <= 0x10ffff) {
        return String.fromCodePoint(code);
      }
      return match;
    }
    switch (entity.toLowerCase()) {
      case 'amp': return '&';
      case 'quot': return '"';
      case 'apos': return "'";
      case 'lt': return '<';
      case 'gt': return '>';
      case 'nbsp': return '\u00a0';
      default: return match;
    }
  });
}

function parseAttrs(raw) {
  const attrs = [];
  const re = /([^\s"'<>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
  let match;
  while ((match = re.exec(raw))) {
    const name = match[1];
    const value = match[2] !== undefined ? match[2]
      : match[3] !== undefined ? match[3]
      : match[4] !== undefined ? match[4]
      : '';
    attrs.push({
      name,
      lower: name.toLowerCase(),
      value: decodeEntities(value),
      raw: match[0],
    });
  }
  return attrs;
}

function hasAttr(attrs, name) {
  return attrs.some((attr) => attr.lower === name);
}

function getAttr(attrs, name) {
  const attr = attrs.find((item) => item.lower === name);
  return attr ? attr.value : null;
}

function serializeAttrs(attrs, exclude = new Set()) {
  return attrs
    .filter((attr) => !exclude.has(attr.lower))
    .map((attr) => ` ${attr.raw}`)
    .join('');
}

function escapeAttr(value) {
  return String(value)
    .replace(/&/g, '&amp;')
    .replace(/"/g, '&quot;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
}

function isInside(root, target) {
  const rel = path.relative(root, target);
  return rel === '' || (rel !== '..' && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel));
}

function resolveLocal(rawValue, label) {
  if (typeof rawValue !== 'string') fail(`${label}: missing resource path`);
  const value = rawValue.trim();
  if (!value) fail(`${label}: empty resource path`);
  if (value.includes('\0')) fail(`${label}: invalid NUL byte in path`);
  if (/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(value) || value.startsWith('//')) {
    fail(`${label}: remote or non-local resource is not allowed: ${value}`);
  }
  if (value.startsWith('/') || value.startsWith('\\') || /^[a-zA-Z]:/.test(value)) {
    fail(`${label}: absolute paths are not allowed: ${value}`);
  }

  let pathPart = value.split(/[?#]/, 1)[0];
  try {
    pathPart = decodeURIComponent(pathPart);
  } catch {
    fail(`${label}: invalid URL encoding in path: ${value}`);
  }
  if (!pathPart) fail(`${label}: empty resource path`);
  if (pathPart.includes('\0')) fail(`${label}: invalid NUL byte in path`);
  if (pathPart.startsWith('/') || pathPart.startsWith('\\') || /^[a-zA-Z]:/.test(pathPart)) {
    fail(`${label}: absolute paths are not allowed: ${value}`);
  }

  const candidate = path.resolve(editorRoot, pathPart);
  if (!isInside(editorRoot, candidate) || candidate === editorRoot) {
    fail(`${label}: path escapes the editor directory: ${value}`);
  }

  let real;
  try {
    real = fs.realpathSync(candidate);
  } catch {
    fail(`${label}: file not found: ${value}`);
  }
  if (!isInside(editorRoot, real) || real === editorRoot) {
    fail(`${label}: path escapes the editor directory: ${value}`);
  }

  let stat;
  try {
    stat = fs.statSync(real);
  } catch {
    fail(`${label}: cannot read file: ${value}`);
  }
  if (!stat.isFile()) fail(`${label}: not a regular file: ${value}`);

  return {
    real,
    content: fs.readFileSync(real, 'utf8'),
    label: path.relative(editorRoot, real) || value,
  };
}

function validateCss(css, label) {
  const withoutComments = css.replace(/\/\*[\s\S]*?\*\//g, '');
  if (/@import\b/i.test(withoutComments)) {
    fail(`${label}: @import is not supported in a single-file build`);
  }

  const urlRe = /url\(\s*(?:"([^"]*)"|'([^']*)'|([^)]*?))\s*\)/gi;
  let match;
  while ((match = urlRe.exec(withoutComments))) {
    const value = (match[1] ?? match[2] ?? match[3] ?? '').trim();
    if (!value) continue;
    if (value.startsWith('#') || /^data:/i.test(value)) continue;
    if (/^(?:https?:)?\/\//i.test(value) || /^[a-z][a-z0-9+.-]*:/i.test(value)) {
      fail(`${label}: remote resources are not allowed in CSS: ${value}`);
    }
    fail(`${label}: external local CSS url() is not supported in a single-file build: ${value}`);
  }
}

function inlineCss(css, label) {
  validateCss(css, label);
  return css.replace(/<\/style/gi, (match) => `<\\/${match.slice(2)}`);
}

function renderScript(attrs, code, label, isExternal) {
  const type = (getAttr(attrs, 'type') ?? '').trim().toLowerCase();

  if (type === 'module') {
    fail(`${label}: module scripts are not supported; use classic scripts`);
  }

  if (!isExternal && type && !CLASSIC_SCRIPT_TYPES.has(type)) {
    // Non-executable inline data blocks (for example application/json) stay as-is.
    return `<script${serializeAttrs(attrs)}>${code}</script>`;
  }

  if (isExternal && !CLASSIC_SCRIPT_TYPES.has(type)) {
    fail(`${label}: unsupported external script type "${type}"`);
  }

  if (isExternal && hasAttr(attrs, 'async')) {
    fail(`${label}: async scripts are not supported because execution order must be preserved`);
  }

  const attrsWithoutSource = serializeAttrs(attrs, new Set(['src', 'defer']));

  // `<!--` can put the HTML parser into the script escaped states. Keep that
  // rare case byte-exact via a classic data: script instead of inlining it.
  if (code.includes('<!--')) {
    const encoded = Buffer.from(code, 'utf8').toString('base64');
    return `<script${attrsWithoutSource} src="data:text/javascript;base64,${encoded}"></script>`;
  }

  // Prevent raw text from closing the script element while keeping JS semantics.
  const escaped = code.replace(/<\/script/gi, (match) => `<\\/${match.slice(2)}`);
  return `<script${attrsWithoutSource}>${escaped}</script>`;
}

function validateDocumentResources(html) {
  const styleRe = /<style\b[^>]*>([\s\S]*?)<\/style\s*>/gi;
  let styleMatch;
  while ((styleMatch = styleRe.exec(html))) {
    validateCss(styleMatch[1], 'inline <style>');
  }

  // Strip raw-text blocks before looking for resource attributes so strings
  // inside scripts/styles are not mistaken for HTML.
  const stripped = html.replace(/<(script|style)\b[^>]*>[\s\S]*?<\/\1\s*>/gi, '');

  const resourceAttrs = new Set([
    'src',
    'href',
    'xlink:href',
    'poster',
    'data',
    'background',
  ]);

  const checkResourceUrl = (url, description) => {
    const value = url.trim();
    if (!value || value.startsWith('#') || /^data:/i.test(value)) return;
    if (/^(?:[a-z][a-z0-9+.-]*:|\/\/)/i.test(value)) {
      fail(`remote resource is not allowed: ${description} (${value})`);
    }
    fail(`external local resource is not supported in a single-file build: ${description} (${value})`);
  };

  const tagRe = /<([a-zA-Z][\w:-]*)(\s[^<>]*?)?>/g;
  let tagMatch;
  while ((tagMatch = tagRe.exec(stripped))) {
    const tag = tagMatch[1].toLowerCase();
    if (tag === 'script' || tag === 'style' || tag === 'link') continue;
    const attrs = parseAttrs(tagMatch[2] ?? '');

    for (const attr of attrs) {
      if (attr.lower === 'style') {
        validateCss(attr.value, `<${tag} style>`);
        continue;
      }
      if (attr.lower === 'srcset') {
        for (const candidate of attr.value.split(',')) {
          const url = candidate.trim().split(/\s+/)[0] ?? '';
          if (url) checkResourceUrl(url, `<${tag} srcset>`);
        }
        continue;
      }
      if (!resourceAttrs.has(attr.lower)) continue;
      if (tag === 'a' && attr.lower === 'href') continue;
      if (tag === 'area' && attr.lower === 'href') continue;
      checkResourceUrl(attr.value, `<${tag} ${attr.name}>`);
    }
  }
}

function resolveOutputPath(arg) {
  if (!arg) fail('usage: node streamforge-deepseek/package.mjs tmp/<output>.html');
  if (arg.includes('\0')) fail('output path contains a NUL byte');
  const rawSegments = arg.split(/[\\/]+/);
  if (rawSegments.includes('..')) fail(`output path must not contain "..": ${arg}`);

  let outAbs = path.resolve(process.cwd(), arg);
  if (!path.isAbsolute(arg) && (!isInside(tmpDir, outAbs) || outAbs === tmpDir)) {
    const fromRepo = path.resolve(repoRoot, arg);
    if (isInside(tmpDir, fromRepo) && fromRepo !== tmpDir) outAbs = fromRepo;
  }
  if (!isInside(tmpDir, outAbs) || outAbs === tmpDir) {
    fail(`output path must be inside ${path.relative(repoRoot, tmpDir)}/: ${arg}`);
  }

  fs.mkdirSync(tmpDir, { recursive: true });
  const realTmp = fs.realpathSync(tmpDir);

  const parent = path.dirname(outAbs);
  let existing = parent;
  while (!fs.existsSync(existing)) {
    const next = path.dirname(existing);
    if (next === existing) break;
    existing = next;
  }
  if (!fs.existsSync(existing)) fail(`cannot resolve output directory: ${arg}`);
  const realExisting = fs.realpathSync(existing);
  if (!isInside(realTmp, realExisting)) {
    fail(`output path escapes ${path.relative(repoRoot, tmpDir)}/ via symlink: ${arg}`);
  }

  fs.mkdirSync(parent, { recursive: true });
  const realParent = fs.realpathSync(parent);
  if (!isInside(realTmp, realParent)) {
    fail(`output path escapes ${path.relative(repoRoot, tmpDir)}/ via symlink: ${arg}`);
  }

  const finalOut = path.join(realParent, path.basename(outAbs));
  if (!isInside(realTmp, finalOut) || finalOut === realTmp) {
    fail(`output path must be a file inside ${path.relative(repoRoot, tmpDir)}/: ${arg}`);
  }
  if (fs.existsSync(finalOut)) {
    const stat = fs.lstatSync(finalOut);
    if (stat.isSymbolicLink()) fail(`refusing to overwrite symlink output: ${arg}`);
    if (!stat.isFile()) fail(`output path is not a regular file: ${arg}`);
  }
  return finalOut;
}

function build() {
  const args = process.argv.slice(2);
  if (args.length !== 1) fail('usage: node streamforge-deepseek/package.mjs tmp/<output>.html');
  const outputPath = resolveOutputPath(args[0]);

  const index = resolveLocal('index.html', 'index.html');
  const html = index.content;

  validateDocumentResources(html);

  let fallbackCss = null;
  let fallbackCssReal = null;
  const stylesCssPath = path.join(editorRoot, 'styles.css');
  if (fs.existsSync(stylesCssPath)) {
    const styles = resolveLocal('styles.css', 'styles.css');
    fallbackCssReal = styles.real;
    fallbackCss = inlineCss(styles.content, styles.label);
  }

  const inlinedStyles = new Set();
  let fallbackInjected = false;
  let bodyClosed = false;
  const deferredScripts = [];

  const tokenRe = /<script\b([^>]*)>([\s\S]*?)<\/script\s*>|<link\b([^>]*?)\/?>|<\/head\s*>|<\/body\s*>/gi;

  let output = html.replace(tokenRe, (match, scriptAttrs, scriptBody, linkAttrs) => {
    const lower = match.toLowerCase();

    if (lower.startsWith('</head')) {
      let extra = '';
      if (fallbackCss !== null && !fallbackInjected && !inlinedStyles.has(fallbackCssReal)) {
        fallbackInjected = true;
        inlinedStyles.add(fallbackCssReal);
        extra = `<style data-source="styles.css">${fallbackCss}</style>`;
      }
      return extra + match;
    }

    if (lower.startsWith('</body')) {
      bodyClosed = true;
      const extra = [];
      if (fallbackCss !== null && !fallbackInjected && !inlinedStyles.has(fallbackCssReal)) {
        fallbackInjected = true;
        inlinedStyles.add(fallbackCssReal);
        extra.push(`<style data-source="styles.css">${fallbackCss}</style>`);
      }
      if (deferredScripts.length) extra.push(...deferredScripts);
      return (extra.length ? `${extra.join('\n')}\n` : '') + match;
    }

    if (scriptAttrs !== undefined && scriptBody !== undefined) {
      const attrs = parseAttrs(scriptAttrs);
      const isExternal = hasAttr(attrs, 'src');
      if (!isExternal) {
        return renderScript(attrs, scriptBody, 'inline <script>', false);
      }

      const rawSrc = getAttr(attrs, 'src');
      const resource = resolveLocal(rawSrc, `script src "${rawSrc}"`);
      const label = `script "${resource.label}"`;
      const snippet = renderScript(attrs, resource.content, label, true);
      if (hasAttr(attrs, 'defer')) {
        deferredScripts.push(snippet);
        return '';
      }
      return snippet;
    }

    if (linkAttrs !== undefined) {
      const attrs = parseAttrs(linkAttrs);
      const relTokens = (getAttr(attrs, 'rel') ?? '').toLowerCase().split(/\s+/).filter(Boolean);
      const href = getAttr(attrs, 'href');

      if (relTokens.includes('stylesheet')) {
        if (href === null) return match;
        const trimmedHref = href.trim();
        if (/^data:/i.test(trimmedHref)) return match;
        const resource = resolveLocal(href, `stylesheet href "${href}"`);
        if (fallbackInjected && resource.real === fallbackCssReal) return '';
        inlinedStyles.add(resource.real);
        const css = inlineCss(resource.content, `stylesheet "${resource.label}"`);
        const media = getAttr(attrs, 'media');
        const mediaAttr = media !== null ? ` media="${escapeAttr(media)}"` : '';
        return `<style data-source="${escapeAttr(resource.label)}"${mediaAttr}>${css}</style>`;
      }

      if (href !== null) {
        const value = href.trim();
        if (value && !value.startsWith('#') && !/^data:/i.test(value)) {
          if (/^(?:[a-z][a-z0-9+.-]*:|\/\/)/i.test(value)) {
            fail(`remote resource is not allowed: <link href="${value}">`);
          }
          fail(`external local link resource is not supported in a single-file build: <link href="${value}">`);
        }
      }
      return match;
    }

    return match;
  });

  if (!bodyClosed) {
    const tail = [];
    if (fallbackCss !== null && !fallbackInjected && !inlinedStyles.has(fallbackCssReal)) {
      fallbackInjected = true;
      inlinedStyles.add(fallbackCssReal);
      tail.push(`<style data-source="styles.css">${fallbackCss}</style>`);
    }
    if (deferredScripts.length) tail.push(...deferredScripts);
    if (tail.length) {
      output += `${output.endsWith('\n') ? '' : '\n'}${tail.join('\n')}\n`;
    }
  }

  fs.writeFileSync(outputPath, output, 'utf8');
  console.log(`Packaged ${path.relative(editorRoot, index.real)} into ${path.relative(repoRoot, outputPath)} (${Buffer.byteLength(output, 'utf8')} bytes)`);
}

try {
  build();
} catch (error) {
  console.error(`package.mjs: ${error && error.message ? error.message : String(error)}`);
  process.exitCode = 1;
}
