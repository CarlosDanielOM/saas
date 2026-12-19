"""Check the voice tier docs (2026-11-24): Standard / Quality / AI Voices in English and Spanish HTML and text exports.

The four speech functions and the short note on older functions are documented, credit rules match the code,
old engine anchors still land, and readers never see the legacy provider names (Piper, Kokoro, Fish Audio, Dima Voice)
outside code, i.e. outside the legacy function names and voice IDs. Legal pages name the real fallback services.
"""
from html.parser import HTMLParser
import os
import re
from urllib.request import Request, urlopen

BASE = os.environ['SAAS_PREVIEW_URL'].rstrip('/')
PROVIDERS = re.compile(r'piper|kokoro|fish|dima voice', re.I)


def fetch(path):
    with urlopen(Request(BASE + path, headers={'User-Agent': 'DomDimaBot-standard-tts-docs/1.0'}), timeout=30) as response:
        assert response.status == 200, path
        return response.read().decode('utf-8')


class Main(HTMLParser):
    """Reader-visible text inside <main>, without <code>/<pre>; plus every element id on the page."""

    def __init__(self, html):
        super().__init__(convert_charrefs=True)
        self.depth = self.code = 0
        self.text, self.ids = [], set()
        self.feed(html)
        self.prose = ' '.join(' '.join(self.text).split())

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if attrs.get('id'):
            self.ids.add(attrs['id'])
        if tag == 'main':
            self.depth += 1
        elif tag in ('code', 'pre'):
            self.code += 1

    def handle_endtag(self, tag):
        if tag == 'main':
            self.depth -= 1
        elif tag in ('code', 'pre'):
            self.code -= 1

    def handle_data(self, data):
        if self.depth and not self.code:
            self.text.append(data)


def without_code(markdown):
    return re.sub(r'`[^`\n]*`', ' ', re.sub(r'```.*?```', ' ', markdown, flags=re.S))


FUNCTIONS = ['$(tts message)', '$(tts.standard message)', '$(tts.quality message)', '$(tts.ai message)',
             '$(tts.standard ef_dora message)', '$(tts.ai voice:gojo message)', '$(tts.speak …)', '$(tts.piper …)',
             '$(tts.kokoro voice_id …)', '$(tts.clone voice …)', '$(tts.fish voice …)']
FUNCTIONS_ES = [name.replace('message', 'mensaje').replace('voice_id', 'id_de_voz').replace('voice …', 'voz …') for name in FUNCTIONS]
PAGES = {
    '/tts/': {
        'prose': ['Choose a voice tier', 'Standard', 'Quality', 'AI Voices', 'Powered by MiniMax', 'Models may change to offer the best quality at these prices.', 'Female', 'Male', 'New channels start on Male',
                  'Voice tier', 'Default language', 'detect the language of each message', 'Japanese and Chinese voices always come from a backup provider',
                  'an AI voice preview never falls back to Standard', 'Edit nickname', '32-character hexadecimal voice ID',
                  '1 credit per 15 characters, rounded up.', '1.5 credits per character, rounded up.', 'Other voice',
                  'Standard keeps speaking when credits run out', 'Older functions still work',
                  '1 credit per 5 characters, rounded up', 'never fall back to Standard'],
        'code': FUNCTIONS + ['$(tts.quality English_Trustworth_Man message)', 'English_SereneWoman', 'Spanish_ThoughtfulMan', 'af_heart', 'am_michael', 'ef_dora', 'em_alex', 'em_santa'],
        'ids': ['choose-a-voice-engine', 'piper', 'kokoro', 'fish-audio', 'voice-tags-fish-audio-only', 'find-and-save-fish-voices',
                'call-a-fish-voice-in-commands', 'choose-a-voice-tier', 'standard', 'ai-voices', 'voice-tags-ai-voices-only'],
    },
    '/es/tts/': {
        'prose': ['Elige un nivel de voz', 'Estándar', 'Calidad', 'Voces IA', 'Con tecnología de MiniMax', 'Los modelos pueden cambiar para ofrecer la mejor calidad a estos precios.', 'Femenina', 'Masculina',
                  'Nivel de voz', 'Idioma por defecto', 'no detectan el idioma de cada mensaje', 'Las voces en japonés y chino siempre vienen de un proveedor de respaldo',
                  'una vista previa de Voces IA nunca usa Estándar como respaldo', 'Editar apodo', 'ID de voz hexadecimal de 32 caracteres',
                  '1 crédito por cada 15 caracteres, redondeado hacia arriba.', '1.5 créditos por carácter, redondeado hacia arriba.',
                  'Las funciones anteriores siguen funcionando', '1 crédito por cada 5 caracteres, redondeado hacia arriba', 'nunca usan Estándar como respaldo'],
        'code': FUNCTIONS_ES + ['$(tts.quality Spanish_SereneWoman mensaje)', 'English_Trustworth_Man', 'Spanish_ThoughtfulMan', 'af_heart', 'am_michael', 'ef_dora', 'em_alex', 'em_santa'],
        'ids': ['elegir-un-motor-de-voz', 'piper', 'kokoro', 'fish-audio', 'etiquetas-de-voz-solo-fish-audio', 'buscar-y-guardar-voces-de-fish',
                'usar-una-voz-de-fish-en-un-comando', 'elige-un-nivel-de-voz', 'estándar', 'voces-ia', 'etiquetas-de-voz-solo-voces-ia'],
    },
    '/commands/advanced/functions/': {
        'prose': ['Older functions still work', 'Standard costs 1 credit per 15 characters, rounded up', 'falls back to Standard'],
        'code': FUNCTIONS + ['$(tts.quality English_Trustworth_Man message)'], 'ids': [],
    },
    '/es/commands/advanced/functions/': {
        'prose': ['Las funciones anteriores siguen funcionando', 'Estándar cuesta 1 crédito por cada 15 caracteres'],
        'code': FUNCTIONS_ES + ['$(tts.quality Spanish_SereneWoman mensaje)'], 'ids': [],
    },
    '/dimafx/': {'prose': ['DimaFX uses Standard', 'Channel voice (from Text to Speech)', 'Female', 'Male', 'paid items'], 'code': [], 'ids': []},
    '/es/dimafx/': {'prose': ['DimaFX usa Estándar', 'Voz del canal (de Texto a voz)', 'Femenina', 'Masculina', 'artículos de pago'], 'code': [], 'ids': []},
    '/legal/dimafx-privacy/': {'prose': ['own speech server', 'OpenRouter', 'DeepInfra', 'Japanese or Chinese'], 'code': [], 'ids': []},
    '/es/legal/dimafx-privacy/': {'prose': ['servidor de voz de DomDimaBot', 'OpenRouter', 'DeepInfra', 'japonesa o china'], 'code': [], 'ids': []},
    '/plans/': {'prose': ['Every available Text to Speech voice tier is included on every plan'], 'code': [], 'ids': []},
    '/es/plans/': {'prose': ['Todos los niveles de voz disponibles de Texto a voz están incluidos en todos los planes'], 'code': [], 'ids': []},
}

for path, expected in PAGES.items():
    html = fetch(path)
    page = Main(html)
    for needle in expected['prose']:
        assert needle in page.prose, (path, 'prose', needle)
    for needle in expected['code']:
        assert needle in html.replace('&#x27;', "'"), (path, 'code', needle)
    for anchor in expected['ids']:
        assert anchor in page.ids, (path, 'anchor', anchor)
    if path in ('/tts/', '/es/tts/', '/commands/advanced/functions/', '/es/commands/advanced/functions/'):
        assert 'Quality voices are coming soon.' not in page.prose
        assert 'Las voces de Calidad llegarán pronto.' not in page.prose
        assert 'Coming soon.' not in page.prose
    leaked = PROVIDERS.findall(page.prose)
    assert not leaked, (path, 'provider name outside code', sorted(set(leaked)))
    text = fetch(path + 'index.txt')
    for needle in expected['prose'][:3]:
        assert needle in text, (path + 'index.txt', needle)
    leaked = PROVIDERS.findall(without_code(text))
    assert not leaked, (path + 'index.txt', 'provider name outside code', sorted(set(leaked)))

print(f'PASS docs: voice tiers, four speech functions, older-function note, credit rules, old anchors and no provider names '
      f'outside code on {len(PAGES)} English/Spanish pages and their text exports')
