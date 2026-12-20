"""Check the chat-protection guidance (plan tiers, credits, exceptions) in rendered pages and text exports in both languages.

Run from the repository root with SAAS_PREVIEW_URL set by saas-ops.
"""
import os
import runpy
from html import unescape
from pathlib import Path
from urllib.request import urlopen

# Reuse the established export/link/discovery checks before feature assertions.
runpy.run_path(str(Path.cwd() / 'ops/checks/docs_llms.py'))
base = os.environ['SAAS_PREVIEW_URL'].rstrip('/')
for prefix, expected in [
    ('', [
        "chat protection automatically reviews their first message on Free, their first two messages on Premium, and their first three messages on Pro",
        "Sexual solicitation is on by default for new and existing channels. You can turn it off under What to detect. The bot checks it separately from the other categories in the same request.",
        "Enabling sexual solicitation adds input tokens and can increase credit usage",
        "Second and third messages are evaluated alongside what that chatter already sent earlier.",
        "None of these included new-chatter checks spend AI credits on any plan.",
        "continues checking every message after a chatter's included initial checks.",
        "encouraging viewers to follow the channel's own streamer is ignored",
        "the overall assessment for the matching category must also confirm that the message contains unwanted behavior.",
        "recognized service bots (such as Nightbot, StreamElements, SoundAlerts, and StreamlootsBot) are always bypassed.",
    ]),
    ('/es', [
        "la protección revisa automáticamente su primer mensaje en Gratis, sus primeros dos mensajes en Premium y sus primeros tres mensajes en Pro",
        "La categoría Solicitudes sexuales viene activada por defecto en canales nuevos y existentes. Puedes desactivarla en Qué detectar. El bot la evalúa por separado en la misma consulta que las demás categorías.",
        "Activar Solicitudes sexuales añade tokens de entrada y puede aumentar el consumo de créditos",
        "El segundo y el tercer mensaje se evalúan junto con lo que esa misma persona escribió antes.",
        "Ninguna de estas revisiones incluidas gasta créditos de IA en ningún plan.",
        "sigue revisando todos los mensajes posteriores a las revisiones iniciales incluidas.",
        "invitar a seguir al streamer dueño de este chat no cuenta",
        "la evaluación general de la categoría coincidente debe confirmar que el mensaje contiene una conducta no deseada antes de aplicar el ban.",
        "bots de servicio conocidos (como Nightbot, StreamElements, SoundAlerts y StreamlootsBot) siempre se omiten.",
    ]),
]:
    for suffix in ['/', '/index.txt']:
        with urlopen(base + prefix + '/moderation' + suffix, timeout=30) as response:
            assert response.status == 200
            # The site renders typographic apostrophes; compare with plain ones.
            text = ' '.join(unescape(response.read().decode('utf-8')).split()).replace('\u2019', "'")
        for sentence in expected:
            assert sentence in text, (prefix + '/moderation' + suffix, sentence)
        # The public pages describe behavior; they do not name the classifier models.
        for model in ['Span-1', 'Jev', 'GPT-6 Luna']:
            assert model not in text, (prefix + '/moderation' + suffix, model)
print('PASS English/Spanish chat protection: included checks by plan, earlier-message context, no credits, broadcaster promotion, overall check and service bots in rendered pages and text exports')
