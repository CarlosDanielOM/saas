"""Every same-site #anchor link on every docs page lands on a real element, then the standard harness.

Wording changes rename headings, and Starlight builds anchors from heading text, so a reworded
heading silently breaks links into it. This walks every page in the sitemap (English and
Spanish), collects element ids, and checks each same-site link with a fragment. It also checks
anchors that app code links to (the Dima assistant's docs tool descriptions).

SAAS_PREVIEW_URL is supplied by saas-ops verify. Also usable against production:
SAAS_PREVIEW_URL=https://docs.domdimabot.com python3 ops/checks/docs_anchors.py
Set DOCS_ANCHORS_ONLY=1 to skip the standard harness (docs_llms.py, docs_visuals.py) afterwards.
"""
import os
import re
import runpy
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urljoin, urlsplit
from urllib.request import Request, urlopen

BASE = os.environ['SAAS_PREVIEW_URL'].rstrip('/')
ORIGIN = 'https://docs.domdimabot.com'
CHECKS = Path(__file__).resolve().parent if Path(__file__).name == 'docs_anchors.py' else Path.cwd() / 'ops/checks'
# Linked from dimabot/src/site_agent (tool descriptions and docs ids).
# The old engine anchors stay (hidden ids above the renamed headings) so links from before 2026-11-24 still land.
APP_ANCHORS = ['/tts/#choose-a-voice-engine', '/tts/#piper', '/tts/#kokoro', '/tts/#voice-tags-fish-audio-only', '/es/tts/#elegir-un-motor-de-voz',
               '/tts/#choose-a-voice-tier', '/tts/#standard', '/tts/#ai-voices', '/es/tts/#estándar']


def fetch(path):
    with urlopen(Request(BASE + path, headers={'User-Agent': 'DomDimaBot-docs-anchors/1.0'}), timeout=30) as response:
        assert response.status == 200, path
        return response.read().decode('utf-8')


class Page(HTMLParser):
    def __init__(self, html):
        super().__init__(convert_charrefs=True)
        self.ids, self.links = set(), []
        self.feed(html)

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if attrs.get('id'):
            self.ids.add(attrs['id'])
        if attrs.get('name') and tag == 'a':
            self.ids.add(attrs['name'])
        if tag == 'a' and attrs.get('href'):
            self.links.append(attrs['href'])


def site_path(href, page_path):
    url = urljoin(ORIGIN + page_path, href)
    parts = urlsplit(url)
    if f'{parts.scheme}://{parts.netloc}' != ORIGIN:
        return None, None
    path = parts.path if parts.path.endswith('/') or '.' in parts.path.rsplit('/', 1)[-1] else parts.path + '/'
    return path, unquote(parts.fragment)


index = fetch('/sitemap-index.xml')
pages = []
for sitemap in re.findall(r'<loc>([^<]+)</loc>', index):
    for loc in re.findall(r'<loc>([^<]+)</loc>', fetch(urlsplit(sitemap).path)):
        pages.append(urlsplit(loc).path)
assert len(pages) >= 60, f'sitemap lists only {len(pages)} pages'

parsed = {path: Page(fetch(path)) for path in pages}
problems, checked = [], 0
for path, page in parsed.items():
    for href in page.links:
        target, fragment = site_path(href, path)
        if not target or not fragment or fragment == '_top' or not target.endswith('/'):
            continue
        checked += 1
        if target not in parsed:
            problems.append(f'{path}: {href} -> page {target} is not in the sitemap')
        elif fragment not in parsed[target].ids:
            problems.append(f'{path}: {href} -> no #{fragment} on {target}')
for anchor in APP_ANCHORS:
    target, fragment = anchor.split('#')
    if fragment not in parsed.get(target, Page('')).ids:
        problems.append(f'app code links to {anchor}, which no longer exists')
assert not problems, 'Broken docs anchors:\n  ' + '\n  '.join(problems)
print(f'Docs anchors: {len(pages)} pages, {checked} same-site anchor links and {len(APP_ANCHORS)} app anchors resolve.')

if os.environ.get('DOCS_ANCHORS_ONLY') != '1':
    runpy.run_path(str(CHECKS / 'docs_llms.py'), run_name='__main__')
    runpy.run_path(str(CHECKS / 'docs_visuals.py'), run_name='__main__')
