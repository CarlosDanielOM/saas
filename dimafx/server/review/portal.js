/* DimaFX review sandbox: a browser-only simulation for reviewers.
 *
 * Nothing here talks to Twitch, the DimaFX API, a wallet or a provider. The only requests are to this
 * server's own review session routes: GET /review/session (204 while valid) and POST /review/logout.
 * Demo data lives in this tab's sessionStorage and is wiped on sign-out, on expiry and by Reset.
 * Everything is built with DOM methods and textContent (never innerHTML), and there are no inline
 * styles or handlers, so the page runs under the review CSP (script-src 'self'; style-src 'self').
 */
(() => {
  'use strict';

  const STATE_KEY = 'dimafx-review-demo-v1';
  const PREFS_KEY = 'dimafx-review-prefs-v1';
  const SESSION_URL = '/review/session';
  const LOGOUT_URL = '/review/logout';
  const START_URL = '/review/';
  const POLL_MS = 60_000;
  const SESSION_MAX_MS = 2 * 60 * 60 * 1000;
  const VIEWER = 'SampleViewer';
  const STREAMER = 'SampleStreamer';
  const BITS_AMOUNTS = [5, 10, 25, 50, 100, 200, 500, 1000];
  const KINDS = ['alert', 'sound', 'tts'];
  const EFFECTS = ['confetti', 'stars', 'glow', 'wave', 'shake'];
  const SOUNDS = ['pop', 'chime', 'fanfare', 'none'];
  const TONES = ['violet', 'gold', 'green', 'pink', 'blue'];
  const MAX_CHARS = [60, 120, 200];
  const WALK = ['play', 'overlay', 'bits', 'queue', 'items', 'voice'];

  // ---------------------------------------------------------------- strings (English, Mexican Spanish)
  const STRINGS = {
    en: {
      docTitle: 'DimaFX review sandbox', docTitleEnded: 'Review session ended · DimaFX',
      skip: 'Skip to main content', simChip: 'Simulation', language: 'Language',
      darkTheme: 'Dark theme', reset: 'Reset demo', logout: 'Sign out', signingOut: 'Signing out…',
      kicker: 'Private review sandbox', title: 'Try DimaFX without a stream',
      lead: 'Play sample alerts as a viewer, watch them on a sample overlay, and manage the queue and items as the streamer. It all runs in this browser tab.',
      guarantees: 'What this sandbox does not do', noBits: 'No real Bits', noAccount: 'No Twitch account or OBS',
      noNetwork: 'Nothing leaves this tab', sessionLimit: 'Session ends within 2 hours',
      walkTitle: 'Walkthrough', walkProgress: '{n} of {total} done', showMe: 'Show me', done: 'Done',
      walk_play_t: 'Play a free item', walk_play_b: 'In the viewer panel, open “Wave Hello” and play it. Free items play in one tap.',
      walk_overlay_t: 'Watch the overlay', walk_overlay_b: 'The alert shows on the sample overlay. Turn on Sound to hear effects and voices.',
      walk_bits_t: 'Try simulated Bits', walk_bits_b: 'Open “Say It on Stream”, type a message and confirm. The confirmation is a stand-in for Twitch’s; no Bits are used.',
      walk_queue_t: 'Manage the queue', walk_queue_b: 'Use Test on a few items in the streamer’s list, then Skip, Remove or Clear them.',
      walk_items_t: 'Change the items', walk_items_b: 'Edit, add, switch off or delete an item. The viewer panel updates right away.',
      walk_voice_t: 'Pick a voice and rules', walk_voice_b: 'Choose the voice for viewer messages, add a blocked word or change the cooldowns.',
      diffTitle: 'What is simulated here, and what the live extension does', diffTopic: 'Topic', diffHere: 'In this sandbox', diffLive: 'In the live extension',
      diff_bits: 'Bits', diff_bits_h: 'A simulated confirmation. No Bits are used and nothing is charged.', diff_bits_l: 'Twitch shows its own confirmation and uses the viewer’s real Bits.',
      diff_overlay: 'Overlay', diff_overlay_h: 'The preview on this page.', diff_overlay_l: 'Plays in the streamer’s OBS browser source, for everyone watching.',
      diff_voice: 'Voices', diff_voice_h: 'Voices that run on your device (nothing is sent anywhere), or captions when there are none.', diff_voice_l: 'Voices from our server, chosen by the streamer.',
      diff_mod: 'Moderation', diff_mod_h: 'Blocked words and a simple local rule for links.', diff_mod_l: 'The channel’s blocked words, then an AI check, before any Bits are used.',
      diff_cd: 'Cooldowns', diff_cd_h: 'The same three timers, counted in this browser for one sample viewer.', diff_cd_l: 'Enforced by our server for every viewer.',
      diff_amounts: 'Bits amounts', diff_amounts_h: 'A short list of amounts.', diff_amounts_l: 'Every amount Twitch offers, from 5 to 10,000 Bits.',
      diff_data: 'Your data', diff_data_h: 'Kept only in this tab. Wiped when you sign out, reset or the session ends.', diff_data_l: 'Saved on our servers for the streamer’s channel.',
      workspace: 'Sandbox views', tabViewer: 'Viewer', tabOverlay: 'Overlay & queue', tabStreamer: 'Streamer',
      viewerTitle: 'Viewer panel', viewerNote: 'What a viewer sees under the stream. You are the sample viewer.', viewerSections: 'Viewer panel sections',
      vpTitle: 'Play something on {streamer}’s stream', vpOn: 'Overlay connected (sample)', vpPaused: 'Overlay paused: alerts wait',
      vpAs: 'Viewing as {viewer}', vpItems: 'Items', vpSaved: 'Saved', vpEmpty: 'The streamer has nothing on offer right now.',
      vpWait: 'You can play again in {s}s.', savedHint: 'Saved copies play later without using Bits again.',
      savedEmpty: 'Nothing saved yet. Bits items can be saved for later.', free: 'Free', bitsN: '{n} Bits', secs: '{s}s',
      tileWaiting: 'ready soon', tileAria: '{name}, {pricing}', play: 'Play', playAria: 'Play saved {name}',
      playNow: 'Play now · {pricing}', saveFor: 'Save for later · {pricing}',
      consBits: 'Plays on {streamer}’s sample overlay for everyone right away. Simulated: no Bits are used.',
      consFree: 'Plays on {streamer}’s sample overlay for everyone right away.', consSave: 'Saving puts it in your Saved tab to play later.',
      waitAll: 'Ready in {s}s.', waitShared: 'Channel cooldown {s}s', waitViewer: 'Your cooldown {s}s', waitItem: 'This item {s}s',
      kind_alert: 'Alert', kind_sound: 'Sound', kind_tts: 'Viewer message (voice)',
      kind_alert_d: 'An animated alert on the overlay.', kind_sound_d: 'A sound effect with a small animation.', kind_tts_d: 'The viewer types a message and your chosen voice reads it.',
      yourMessage: 'Your message', msgHelp: 'Your name shows on stream with the message. {n}/{max}',
      msgRequired: 'Type a message first.', msgTooLong: 'Keep it to {max} characters.',
      refusedWord: 'This message can’t play: it contains a blocked word. Nothing was used.',
      refusedLink: 'This message can’t play: links aren’t allowed. Nothing was used.',
      bitsTitle: 'Simulated Bits confirmation', bitsSim: 'In the live extension Twitch shows its own confirmation here. This sample uses no Bits.',
      bitsDescPlay: 'Play “{name}” on {streamer}’s stream.', bitsDescSave: 'Save “{name}” to play later.', bitsConfirm: 'Use {n} Bits (simulated)',
      cancel: 'Cancel', close: 'Close',
      toastQueued: '“{name}” is in the queue.', toastSaved: '“{name}” is in your Saved tab.', toastWait: 'Wait {s}s before playing again.',
      overlayTitle: 'Stream overlay', overlayNote: 'What OBS would show on stream. Here it is a preview on this page.', sampleScene: 'Sample scene',
      stageIdle: 'Waiting for the next alert', stagePaused: 'Overlay paused: alerts wait in the queue', sound: 'Sound', pauseOverlay: 'Pause overlay',
      ovPlayed: 'played {name}', ovTest: 'Streamer test', stageLive: 'Now on the overlay: {who} {what}', stageLiveMsg: 'Now on the overlay: {who} says “{text}”',
      voiceNoteOff: 'Sound is off: viewer messages show as captions.', voiceNoteNone: 'No voice available: viewer messages show as captions.',
      voiceNoteOn: 'Viewer messages use {voice}, with captions.',
      queueTitle: 'Queue', clearQueue: 'Clear queue', queueEmpty: 'The queue is empty. Play an item as the viewer, or use Test in the streamer’s items.',
      qIdle: 'Nothing playing.', qPlaying: 'Playing “{name}”.', qWaiting1: '1 waiting.', qWaitingN: '{n} waiting.', qPausedNote: 'Overlay paused.',
      stPlaying: 'Playing', stWaiting: 'Waiting', srcBits: '{n} simulated Bits', srcFree: 'Free', srcSaved: 'Saved copy', srcTest: 'Streamer test',
      skip: 'Skip', remove: 'Remove', skipAria: 'Skip {name}', removeAria: 'Remove {name} from the queue',
      clearTitle: 'Clear the queue?', clearDesc1: 'Removes 1 waiting alert. The one playing now finishes; use Skip to stop it.',
      clearDescN: 'Removes {n} waiting alerts. The one playing now finishes; use Skip to stop it.', clearOk: 'Clear queue',
      toastCleared: 'Queue cleared.', toastSkipped: 'Skipped “{name}”.', toastRemoved: 'Removed “{name}” from the queue.', toastNothing: 'Nothing is waiting.',
      streamerTitle: 'Streamer dashboard', streamerNote: 'A sample of the streamer’s DimaFX page: items, moderation, voice and cooldowns.',
      streamerSections: 'Streamer sections', stItems: 'Items', stMod: 'Moderation', stSettings: 'Voice & cooldowns',
      newItem: 'New item', itemsEmpty: 'No items. Add one, or reset the demo to get the samples back.', itemsSummary: '{on} of {total} on offer',
      test: 'Test', edit: 'Edit', testAria: 'Test {name} on the overlay', editAria: 'Edit {name}', deleteAria: 'Delete {name}', onAria: '{name} on offer',
      cdChip: '{s}s item cooldown', testMessage: 'This is a test message from the streamer.',
      statPlays: 'Alerts played', statBits: 'Simulated Bits', statSaved: 'Saved copies',
      newItemTitle: 'New item', editItemTitle: 'Edit “{name}”', stepKind: 'What it does', stepLook: 'How it looks and sounds', stepDetails: 'Name, Bits and timing',
      effect: 'Animation', soundFx: 'Sound', tone: 'Colour', name: 'Name', description: 'Description (optional)', bitsField: 'Bits',
      itemCd: 'Item cooldown, seconds', itemCdHelp: 'Blank or 0: only the channel and viewer cooldowns.', maxChars: 'Longest message, characters',
      onOffer: 'On offer in the viewer panel', saveItem: 'Save item', nameRequired: 'Give the item a name.', cdInvalid: 'Use a whole number from 0 to {max}.',
      eff_confetti: 'Confetti', eff_stars: 'Stars', eff_glow: 'Glow', eff_wave: 'Wave', eff_shake: 'Shake',
      snd_pop: 'Pop', snd_chime: 'Chime', snd_fanfare: 'Fanfare', snd_none: 'No sound',
      tone_violet: 'Violet', tone_gold: 'Gold', tone_green: 'Green', tone_pink: 'Pink', tone_blue: 'Blue',
      charsN: '{n} characters',
      toastItemSaved: '“{name}” saved. The viewer panel shows the change.', toastItemDeleted: '“{name}” deleted.',
      toastItemOn: '“{name}” is on offer.', toastItemOff: '“{name}” is hidden from viewers.',
      deleteTitle: 'Delete “{name}”?', deleteDesc: 'It disappears from the viewer panel. Alerts already in the queue still play.',
      deleteDescSaved: 'It disappears from the viewer panel and the viewer’s {n} saved copies are removed. In the live extension you choose whether saved copies come back as credits.',
      deleteOk: 'Delete item',
      modIntro: 'Viewer messages are checked before any Bits are used. Refused messages never play and use nothing.',
      blockedTitle: 'Blocked words', blockedNote: 'A message containing one of these words is refused.', addWord: 'Add a word', add: 'Add',
      removeWord: 'Remove {word}', wordEmpty: 'Type a word first.', wordExists: 'That word is already on the list.', blockedEmpty: 'No blocked words.',
      autoTitle: 'Automatic check', autoNote: 'In the live extension an AI model also reviews each message. Here a simple local rule stands in: links and blocked words are refused.',
      logTitle: 'Recent decisions', logEmpty: 'No messages checked yet. Try “Say It on Stream” in the viewer panel.',
      logOk: 'Allowed', logWord: 'Refused: blocked word “{word}”', logLink: 'Refused: link',
      voiceTitle: 'Voice for viewer messages', voiceNote: 'You choose the voice. Viewers never see a voice picker.', voice: 'Voice',
      voiceOptDefault: 'Automatic: {name}', voiceOptNone: 'Captions only (no voice)',
      voiceCount1: '1 voice runs on this device.', voiceCountN: '{n} voices run on this device.',
      voiceNone: 'No voice runs on this device, so messages show as captions.',
      rate: 'Speed', rateSlow: 'Slow', rateNormal: 'Normal', rateFast: 'Fast', testVoice: 'Test the voice',
      voiceSample: 'Thanks for the follow! This is how viewer messages sound.', toastNoVoice: 'No voice available here: messages show as captions.',
      cdTitle: 'Cooldowns', cdNote: 'Three timers run at once. A viewer waits for whichever ends last.',
      cdShared: 'Channel cooldown (everyone), seconds', cdViewer: 'Per-viewer cooldown, seconds',
      cdItemNote: 'Each item can add its own timer in its settings (blank or 0 adds none).', saveCooldowns: 'Save cooldowns', cdSaved: 'Cooldowns saved.',
      resetTitle: 'Reset the demo?', resetDesc: 'Brings back the sample items and settings, and clears the queue, saved copies and decisions.',
      toastReset: 'Demo reset to the samples.',
      endedTitle: 'Your review session ended', endedCopy: 'The sample data in this tab was cleared. Open your original invitation link to start a new session.',
      endedLink: 'Back to the start page',
      s_confetti_name: 'Confetti Burst', s_confetti_desc: 'A burst of confetti across the stream.',
      s_wave_name: 'Wave Hello', s_wave_desc: 'A friendly wave on stream.',
      s_say_name: 'Say It on Stream', s_say_desc: 'Type a message and a voice reads it on stream with your name.',
      s_fanfare_name: 'Victory Fanfare', s_fanfare_desc: 'A short trumpet fanfare with stars.',
      s_glow_name: 'Neon Glow', s_glow_desc: 'The alert glows in neon.',
      s_shake_name: 'Big Shake', s_shake_desc: 'Shakes the alert with a pop.',
    },
    es: {
      docTitle: 'DimaFX · espacio de revisión', docTitleEnded: 'Sesión de revisión terminada · DimaFX',
      skip: 'Saltar al contenido principal', simChip: 'Simulación', language: 'Idioma',
      darkTheme: 'Tema oscuro', reset: 'Reiniciar demo', logout: 'Cerrar sesión', signingOut: 'Cerrando sesión…',
      kicker: 'Espacio privado de revisión', title: 'Prueba DimaFX sin transmitir',
      lead: 'Reproduce alertas de ejemplo como espectador, míralas en un overlay de ejemplo y administra la fila y los artículos como streamer. Todo corre en esta pestaña.',
      guarantees: 'Lo que este espacio no hace', noBits: 'Sin Bits reales', noAccount: 'Sin cuenta de Twitch ni OBS',
      noNetwork: 'Nada sale de esta pestaña', sessionLimit: 'La sesión termina en 2 horas o menos',
      walkTitle: 'Recorrido', walkProgress: '{n} de {total} listos', showMe: 'Muéstrame', done: 'Listo',
      walk_play_t: 'Reproduce un artículo gratis', walk_play_b: 'En el panel del espectador, abre “Saludo” y reprodúcelo. Los artículos gratis se reproducen con un toque.',
      walk_overlay_t: 'Mira el overlay', walk_overlay_b: 'La alerta aparece en el overlay de ejemplo. Activa el Sonido para oír efectos y voces.',
      walk_bits_t: 'Prueba Bits simulados', walk_bits_b: 'Abre “Dilo en la transmisión”, escribe un mensaje y confirma. La confirmación sustituye a la de Twitch; no se usan Bits.',
      walk_queue_t: 'Administra la fila', walk_queue_b: 'Usa Probar en algunos artículos de la lista del streamer y luego Saltar, Quitar o Vaciar.',
      walk_items_t: 'Cambia los artículos', walk_items_b: 'Edita, agrega, desactiva o borra un artículo. El panel del espectador se actualiza al instante.',
      walk_voice_t: 'Elige voz y reglas', walk_voice_b: 'Elige la voz de los mensajes, agrega una palabra bloqueada o cambia los tiempos de espera.',
      diffTitle: 'Qué se simula aquí y qué hace la extensión real', diffTopic: 'Tema', diffHere: 'En este espacio', diffLive: 'En la extensión real',
      diff_bits: 'Bits', diff_bits_h: 'Una confirmación simulada. No se usan Bits y no se cobra nada.', diff_bits_l: 'Twitch muestra su propia confirmación y usa los Bits reales del espectador.',
      diff_overlay: 'Overlay', diff_overlay_h: 'La vista previa de esta página.', diff_overlay_l: 'Se reproduce en la fuente de navegador de OBS del streamer, para todos.',
      diff_voice: 'Voces', diff_voice_h: 'Las voces que corren en tu dispositivo (no se envía nada), o subtítulos si no hay ninguna.', diff_voice_l: 'Voces de nuestro servidor, elegidas por el streamer.',
      diff_mod: 'Moderación', diff_mod_h: 'Palabras bloqueadas y una regla local sencilla para enlaces.', diff_mod_l: 'Las palabras bloqueadas del canal y luego una revisión con IA, antes de usar Bits.',
      diff_cd: 'Tiempos de espera', diff_cd_h: 'Los mismos tres temporizadores, contados en este navegador para un espectador de ejemplo.', diff_cd_l: 'Nuestro servidor los aplica a cada espectador.',
      diff_amounts: 'Cantidades de Bits', diff_amounts_h: 'Una lista corta de cantidades.', diff_amounts_l: 'Todas las cantidades que ofrece Twitch, de 5 a 10,000 Bits.',
      diff_data: 'Tus datos', diff_data_h: 'Solo en esta pestaña. Se borran al cerrar sesión, al reiniciar o cuando termina la sesión.', diff_data_l: 'Se guardan en nuestros servidores para el canal del streamer.',
      workspace: 'Vistas del espacio', tabViewer: 'Espectador', tabOverlay: 'Overlay y fila', tabStreamer: 'Streamer',
      viewerTitle: 'Panel del espectador', viewerNote: 'Lo que ve un espectador debajo de la transmisión. Tú eres el espectador de ejemplo.', viewerSections: 'Secciones del panel del espectador',
      vpTitle: 'Reproduce algo en la transmisión de {streamer}', vpOn: 'Overlay conectado (ejemplo)', vpPaused: 'Overlay en pausa: las alertas esperan',
      vpAs: 'Viendo como {viewer}', vpItems: 'Artículos', vpSaved: 'Guardados', vpEmpty: 'El streamer no tiene nada disponible por ahora.',
      vpWait: 'Puedes reproducir otra vez en {s} s.', savedHint: 'Las copias guardadas se reproducen después sin usar Bits otra vez.',
      savedEmpty: 'Aún no guardas nada. Los artículos con Bits se pueden guardar para después.', free: 'Gratis', bitsN: '{n} Bits', secs: '{s} s',
      tileWaiting: 'disponible pronto', tileAria: '{name}, {pricing}', play: 'Reproducir', playAria: 'Reproducir {name} guardado',
      playNow: 'Reproducir ahora · {pricing}', saveFor: 'Guardar para después · {pricing}',
      consBits: 'Se reproduce en el overlay de ejemplo de {streamer} para todos al instante. Simulado: no se usan Bits.',
      consFree: 'Se reproduce en el overlay de ejemplo de {streamer} para todos al instante.', consSave: 'Al guardarlo va a tu pestaña Guardados para reproducirlo después.',
      waitAll: 'Disponible en {s} s.', waitShared: 'Espera del canal {s} s', waitViewer: 'Tu espera {s} s', waitItem: 'Este artículo {s} s',
      kind_alert: 'Alerta', kind_sound: 'Sonido', kind_tts: 'Mensaje del espectador (voz)',
      kind_alert_d: 'Una alerta animada en el overlay.', kind_sound_d: 'Un efecto de sonido con una pequeña animación.', kind_tts_d: 'El espectador escribe un mensaje y la voz que elegiste lo lee.',
      yourMessage: 'Tu mensaje', msgHelp: 'Tu nombre aparece en la transmisión con el mensaje. {n}/{max}',
      msgRequired: 'Primero escribe un mensaje.', msgTooLong: 'Usa {max} caracteres o menos.',
      refusedWord: 'Este mensaje no se puede reproducir: tiene una palabra bloqueada. No se usó nada.',
      refusedLink: 'Este mensaje no se puede reproducir: no se permiten enlaces. No se usó nada.',
      bitsTitle: 'Confirmación de Bits simulada', bitsSim: 'En la extensión real Twitch muestra aquí su propia confirmación. Este ejemplo no usa Bits.',
      bitsDescPlay: 'Reproducir “{name}” en la transmisión de {streamer}.', bitsDescSave: 'Guardar “{name}” para reproducirlo después.', bitsConfirm: 'Usar {n} Bits (simulado)',
      cancel: 'Cancelar', close: 'Cerrar',
      toastQueued: '“{name}” está en la fila.', toastSaved: '“{name}” está en tu pestaña Guardados.', toastWait: 'Espera {s} s para reproducir otra vez.',
      overlayTitle: 'Overlay de la transmisión', overlayNote: 'Lo que mostraría OBS en la transmisión. Aquí es una vista previa en esta página.', sampleScene: 'Escena de ejemplo',
      stageIdle: 'Esperando la siguiente alerta', stagePaused: 'Overlay en pausa: las alertas esperan en la fila', sound: 'Sonido', pauseOverlay: 'Pausar overlay',
      ovPlayed: 'reprodujo {name}', ovTest: 'Prueba del streamer', stageLive: 'Ahora en el overlay: {who} {what}', stageLiveMsg: 'Ahora en el overlay: {who} dice “{text}”',
      voiceNoteOff: 'El sonido está apagado: los mensajes se muestran como subtítulos.', voiceNoteNone: 'No hay voz disponible: los mensajes se muestran como subtítulos.',
      voiceNoteOn: 'Los mensajes usan {voice}, con subtítulos.',
      queueTitle: 'Fila', clearQueue: 'Vaciar fila', queueEmpty: 'La fila está vacía. Reproduce un artículo como espectador o usa Probar en los artículos del streamer.',
      qIdle: 'No se reproduce nada.', qPlaying: 'Reproduciendo “{name}”.', qWaiting1: '1 en espera.', qWaitingN: '{n} en espera.', qPausedNote: 'Overlay en pausa.',
      stPlaying: 'Reproduciendo', stWaiting: 'En espera', srcBits: '{n} Bits simulados', srcFree: 'Gratis', srcSaved: 'Copia guardada', srcTest: 'Prueba del streamer',
      skip: 'Saltar', remove: 'Quitar', skipAria: 'Saltar {name}', removeAria: 'Quitar {name} de la fila',
      clearTitle: '¿Vaciar la fila?', clearDesc1: 'Quita 1 alerta en espera. La que se reproduce ahora termina; usa Saltar para detenerla.',
      clearDescN: 'Quita {n} alertas en espera. La que se reproduce ahora termina; usa Saltar para detenerla.', clearOk: 'Vaciar fila',
      toastCleared: 'Fila vaciada.', toastSkipped: 'Se saltó “{name}”.', toastRemoved: 'Se quitó “{name}” de la fila.', toastNothing: 'No hay nada en espera.',
      streamerTitle: 'Panel del streamer', streamerNote: 'Un ejemplo de la página DimaFX del streamer: artículos, moderación, voz y tiempos de espera.',
      streamerSections: 'Secciones del streamer', stItems: 'Artículos', stMod: 'Moderación', stSettings: 'Voz y tiempos',
      newItem: 'Nuevo artículo', itemsEmpty: 'No hay artículos. Agrega uno o reinicia la demo para recuperar los ejemplos.', itemsSummary: '{on} de {total} disponibles',
      test: 'Probar', edit: 'Editar', testAria: 'Probar {name} en el overlay', editAria: 'Editar {name}', deleteAria: 'Borrar {name}', onAria: '{name} disponible',
      cdChip: 'espera del artículo {s} s', testMessage: 'Este es un mensaje de prueba del streamer.',
      statPlays: 'Alertas reproducidas', statBits: 'Bits simulados', statSaved: 'Copias guardadas',
      newItemTitle: 'Nuevo artículo', editItemTitle: 'Editar “{name}”', stepKind: 'Qué hace', stepLook: 'Cómo se ve y suena', stepDetails: 'Nombre, Bits y tiempos',
      effect: 'Animación', soundFx: 'Sonido', tone: 'Color', name: 'Nombre', description: 'Descripción (opcional)', bitsField: 'Bits',
      itemCd: 'Espera del artículo, segundos', itemCdHelp: 'Vacío o 0: solo las esperas del canal y del espectador.', maxChars: 'Mensaje más largo, caracteres',
      onOffer: 'Disponible en el panel del espectador', saveItem: 'Guardar artículo', nameRequired: 'Ponle un nombre al artículo.', cdInvalid: 'Usa un número entero de 0 a {max}.',
      eff_confetti: 'Confeti', eff_stars: 'Estrellas', eff_glow: 'Brillo', eff_wave: 'Saludo', eff_shake: 'Sacudida',
      snd_pop: 'Pop', snd_chime: 'Campanita', snd_fanfare: 'Fanfarria', snd_none: 'Sin sonido',
      tone_violet: 'Violeta', tone_gold: 'Dorado', tone_green: 'Verde', tone_pink: 'Rosa', tone_blue: 'Azul',
      charsN: '{n} caracteres',
      toastItemSaved: '“{name}” guardado. El panel del espectador ya muestra el cambio.', toastItemDeleted: '“{name}” borrado.',
      toastItemOn: '“{name}” está disponible.', toastItemOff: '“{name}” está oculto para los espectadores.',
      deleteTitle: '¿Borrar “{name}”?', deleteDesc: 'Desaparece del panel del espectador. Las alertas que ya están en la fila se reproducen igual.',
      deleteDescSaved: 'Desaparece del panel del espectador y se quitan las {n} copias guardadas del espectador. En la extensión real eliges si las copias guardadas regresan como créditos.',
      deleteOk: 'Borrar artículo',
      modIntro: 'Los mensajes de los espectadores se revisan antes de usar Bits. Los mensajes rechazados nunca se reproducen y no usan nada.',
      blockedTitle: 'Palabras bloqueadas', blockedNote: 'Se rechaza un mensaje que tenga alguna de estas palabras.', addWord: 'Agregar una palabra', add: 'Agregar',
      removeWord: 'Quitar {word}', wordEmpty: 'Primero escribe una palabra.', wordExists: 'Esa palabra ya está en la lista.', blockedEmpty: 'No hay palabras bloqueadas.',
      autoTitle: 'Revisión automática', autoNote: 'En la extensión real un modelo de IA también revisa cada mensaje. Aquí una regla local sencilla lo sustituye: se rechazan enlaces y palabras bloqueadas.',
      logTitle: 'Decisiones recientes', logEmpty: 'Aún no se revisan mensajes. Prueba “Dilo en la transmisión” en el panel del espectador.',
      logOk: 'Permitido', logWord: 'Rechazado: palabra bloqueada “{word}”', logLink: 'Rechazado: enlace',
      voiceTitle: 'Voz para los mensajes', voiceNote: 'Tú eliges la voz. Los espectadores nunca ven un selector de voz.', voice: 'Voz',
      voiceOptDefault: 'Automática: {name}', voiceOptNone: 'Solo subtítulos (sin voz)',
      voiceCount1: 'Hay 1 voz en este dispositivo.', voiceCountN: 'Hay {n} voces en este dispositivo.',
      voiceNone: 'No hay voces en este dispositivo, así que los mensajes se muestran como subtítulos.',
      rate: 'Velocidad', rateSlow: 'Lenta', rateNormal: 'Normal', rateFast: 'Rápida', testVoice: 'Probar la voz',
      voiceSample: '¡Gracias por seguirme! Así suenan los mensajes de los espectadores.', toastNoVoice: 'Aquí no hay voz disponible: los mensajes se muestran como subtítulos.',
      cdTitle: 'Tiempos de espera', cdNote: 'Corren tres temporizadores a la vez. El espectador espera al que termine al último.',
      cdShared: 'Espera del canal (todos), segundos', cdViewer: 'Espera por espectador, segundos',
      cdItemNote: 'Cada artículo puede sumar su propio temporizador en su configuración (vacío o 0 no suma nada).', saveCooldowns: 'Guardar tiempos', cdSaved: 'Tiempos guardados.',
      resetTitle: '¿Reiniciar la demo?', resetDesc: 'Regresa los artículos y ajustes de ejemplo y vacía la fila, las copias guardadas y las decisiones.',
      toastReset: 'La demo regresó a los ejemplos.',
      endedTitle: 'Tu sesión de revisión terminó', endedCopy: 'Se borraron los datos de ejemplo de esta pestaña. Abre tu enlace de invitación original para empezar otra sesión.',
      endedLink: 'Volver a la página de inicio',
      s_confetti_name: 'Lluvia de confeti', s_confetti_desc: 'Una lluvia de confeti en toda la transmisión.',
      s_wave_name: 'Saludo', s_wave_desc: 'Un saludo amistoso en la transmisión.',
      s_say_name: 'Dilo en la transmisión', s_say_desc: 'Escribe un mensaje y una voz lo lee en la transmisión con tu nombre.',
      s_fanfare_name: 'Fanfarria de victoria', s_fanfare_desc: 'Una fanfarria corta con estrellas.',
      s_glow_name: 'Brillo neón', s_glow_desc: 'La alerta brilla en neón.',
      s_shake_name: 'Gran sacudida', s_shake_desc: 'Sacude la alerta con un pop.',
    },
  };

  // ---------------------------------------------------------------- storage (every access may throw)
  const store = {
    get(area, key) { try { return window[area].getItem(key); } catch { return null; } },
    set(area, key, value) { try { window[area].setItem(key, value); } catch { /* storage blocked */ } },
    remove(area, key) { try { window[area].removeItem(key); } catch { /* storage blocked */ } },
  };

  const prefs = (() => {
    let saved = {};
    try { saved = JSON.parse(store.get('localStorage', PREFS_KEY) || '{}') || {}; } catch { saved = {}; }
    const systemDark = !window.matchMedia || !window.matchMedia('(prefers-color-scheme: light)').matches;
    const browserEs = (navigator.language || '').toLowerCase().startsWith('es');
    return {
      lang: saved.lang === 'es' || saved.lang === 'en' ? saved.lang : (browserEs ? 'es' : 'en'),
      theme: saved.theme === 'light' || saved.theme === 'dark' ? saved.theme : (systemDark ? 'dark' : 'light'),
      sound: saved.sound === true,
    };
  })();
  const savePrefs = () => store.set('localStorage', PREFS_KEY, JSON.stringify(prefs));

  // ---------------------------------------------------------------- demo state
  const uid = () => Math.random().toString(36).slice(2, 10) + Date.now().toString(36).slice(-4);

  function sampleItems() {
    return [
      { sample: 'wave', kind: 'alert', effect: 'wave', tone: 'green', sound: 'chime', bits: 0, cooldown: 60 },
      { sample: 'confetti', kind: 'alert', effect: 'confetti', tone: 'violet', sound: 'pop', bits: 50, cooldown: 0 },
      { sample: 'say', kind: 'tts', effect: 'glow', tone: 'gold', sound: 'chime', bits: 100, cooldown: 0, maxChars: 120 },
      { sample: 'fanfare', kind: 'sound', effect: 'stars', tone: 'gold', sound: 'fanfare', bits: 25, cooldown: 0 },
      { sample: 'glow', kind: 'alert', effect: 'glow', tone: 'blue', sound: 'none', bits: 10, cooldown: 0 },
      { sample: 'shake', kind: 'alert', effect: 'shake', tone: 'pink', sound: 'pop', bits: 200, cooldown: 0 },
    ].map((item) => ({ id: `s-${item.sample}`, name: null, desc: null, maxChars: 120, onOffer: true, ...item }));
  }

  function freshState(startedAt = Date.now()) {
    return {
      v: 1, startedAt,
      items: sampleItems(),
      queue: [], playing: null, saved: [],
      cooldowns: { shared: 0, viewer: 0, items: {} },
      settings: { sharedCd: 3, viewerCd: 10, voice: '', rate: 1, paused: false, blocked: ['spoiler', 'scam', 'estafa'] },
      log: [], stats: { plays: 0, bits: 0 },
      walk: Object.fromEntries(WALK.map((step) => [step, false])),
    };
  }

  const isObj = (value) => value && typeof value === 'object' && !Array.isArray(value);
  const int = (value, min, max, fallback) => (Number.isInteger(value) && value >= min && value <= max ? value : fallback);
  const pick = (value, list, fallback) => (list.includes(value) ? value : fallback);
  const str = (value, max) => (typeof value === 'string' ? value.slice(0, max) : null);

  function cleanItem(raw) {
    if (!isObj(raw) || typeof raw.id !== 'string') return null;
    const sample = typeof raw.sample === 'string' && STRINGS.en[`s_${raw.sample}_name`] ? raw.sample : null;
    const name = str(raw.name, 40);
    if (!sample && !name) return null;
    return {
      id: raw.id.slice(0, 40), sample, name, desc: str(raw.desc, 100),
      kind: pick(raw.kind, KINDS, 'alert'), effect: pick(raw.effect, EFFECTS, 'confetti'), tone: pick(raw.tone, TONES, 'violet'),
      sound: pick(raw.sound, SOUNDS, 'none'), bits: raw.bits === 0 ? 0 : pick(raw.bits, BITS_AMOUNTS, 50),
      cooldown: int(raw.cooldown, 0, 3600, 0), maxChars: pick(raw.maxChars, MAX_CHARS, 120), onOffer: raw.onOffer !== false,
    };
  }

  function cleanEntry(raw) {
    if (!isObj(raw) || typeof raw.id !== 'string') return null;
    const item = cleanItem({ ...raw, id: String(raw.itemId || 'x') });
    if (!item) return null;
    return {
      id: raw.id, itemId: item.id, sample: item.sample, name: item.name, kind: item.kind, effect: item.effect, tone: item.tone, sound: item.sound,
      who: str(raw.who, 40) || VIEWER, text: str(raw.text, 200) || '', source: pick(raw.source, ['bits', 'free', 'saved', 'test'], 'free'), bits: int(raw.bits, 0, 10000, 0),
    };
  }

  function loadState() {
    let raw = null;
    try { raw = JSON.parse(store.get('sessionStorage', STATE_KEY) || 'null'); } catch { raw = null; }
    if (!isObj(raw) || raw.v !== 1 || !Number.isFinite(raw.startedAt)) return freshState();
    const base = freshState(raw.startedAt);
    const items = Array.isArray(raw.items) ? raw.items.map(cleanItem).filter(Boolean) : base.items;
    const ids = new Set(items.map((item) => item.id));
    const queue = (Array.isArray(raw.queue) ? raw.queue : []).map(cleanEntry).filter(Boolean);
    // An alert that was playing when the tab reloaded plays again from the start.
    const playing = cleanEntry(raw.playing);
    if (playing) queue.unshift(playing);
    const settings = isObj(raw.settings) ? raw.settings : {};
    const cds = isObj(raw.cooldowns) ? raw.cooldowns : {};
    return {
      ...base, items, queue, playing: null,
      saved: (Array.isArray(raw.saved) ? raw.saved : []).filter((s) => isObj(s) && typeof s.id === 'string' && ids.has(s.itemId)).map((s) => ({ id: s.id, itemId: s.itemId })),
      cooldowns: {
        shared: Number.isFinite(cds.shared) ? cds.shared : 0, viewer: Number.isFinite(cds.viewer) ? cds.viewer : 0,
        items: isObj(cds.items) ? Object.fromEntries(Object.entries(cds.items).filter(([key, value]) => ids.has(key) && Number.isFinite(value))) : {},
      },
      settings: {
        sharedCd: int(settings.sharedCd, 0, 600, 3), viewerCd: int(settings.viewerCd, 0, 3600, 10),
        voice: typeof settings.voice === 'string' ? settings.voice.slice(0, 300) : '', rate: pick(settings.rate, [0.85, 1, 1.2], 1),
        paused: settings.paused === true,
        blocked: Array.isArray(settings.blocked) ? settings.blocked.filter((w) => typeof w === 'string' && w.trim()).map((w) => w.slice(0, 30)).slice(0, 50) : base.settings.blocked,
      },
      log: (Array.isArray(raw.log) ? raw.log : []).filter((entry) => isObj(entry) && Number.isFinite(entry.at)).slice(0, 20).map((entry) => ({
        at: entry.at, text: str(entry.text, 200) || '', verdict: pick(entry.verdict, ['ok', 'word', 'link'], 'ok'), word: str(entry.word, 30) || '',
      })),
      stats: { plays: int(raw.stats?.plays, 0, 1e6, 0), bits: int(raw.stats?.bits, 0, 1e9, 0) },
      walk: Object.fromEntries(WALK.map((step) => [step, raw.walk?.[step] === true])),
    };
  }

  let S = loadState();
  let ended = false;
  const save = () => { if (!ended) store.set('sessionStorage', STATE_KEY, JSON.stringify(S)); };
  const clearDemo = () => store.remove('sessionStorage', STATE_KEY);

  // ---------------------------------------------------------------- helpers
  const $ = (id) => document.getElementById(id);
  const locale = () => (prefs.lang === 'es' ? 'es-MX' : 'en-US');
  function t(key, vars) {
    let text = STRINGS[prefs.lang][key] ?? STRINGS.en[key] ?? key;
    if (vars) text = text.replace(/\{(\w+)\}/g, (match, name) => (name in vars ? String(vars[name]) : match));
    return text;
  }
  const num = (value) => new Intl.NumberFormat(locale()).format(value);
  const itemName = (item) => item.name || (item.sample ? t(`s_${item.sample}_name`) : '');
  const itemDesc = (item) => (item.desc ?? (item.sample ? t(`s_${item.sample}_desc`) : '')) || '';
  const pricing = (item) => (item.bits > 0 ? t('bitsN', { n: num(item.bits) }) : t('free'));

  const SVG = 'http://www.w3.org/2000/svg';
  const ICONS = {
    confetti: ['M4 20l4.5-11 6.5 6.5z', 'M13 4v2M18 6l-1.5 1.5M20 11h-2M15.5 2.5l.5 1', 'M10 13l1 1'],
    stars: ['M12 3l2.6 5.6 6 .7-4.5 4.1 1.2 6L12 16.5 6.7 19.4l1.2-6L3.4 9.3l6-.7z'],
    glow: ['M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8z', 'M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4'],
    wave: ['M8 13V6.5a1.5 1.5 0 0 1 3 0V12', 'M11 11V4.5a1.5 1.5 0 0 1 3 0V11', 'M14 11V6.5a1.5 1.5 0 0 1 3 0v6.5a7 7 0 0 1-7 7 6 6 0 0 1-5.2-3L3 13.5a1.5 1.5 0 0 1 2.6-1.5L8 15'],
    shake: ['M3 12l3-5 3 10 3-10 3 10 3-10 3 5'],
    tts: ['M4 5h16v10H10l-5 4v-4H4z', 'M8 9h8M8 12h5'],
    sound: ['M9 18V5l11-2v13', 'M9 18a3 3 0 1 1-6 0 3 3 0 0 1 6 0z', 'M20 16a3 3 0 1 1-6 0 3 3 0 0 1 6 0z'],
    bits: ['M12 2l7 7-7 13L5 9z', 'M5 9h14M12 2v20'],
    play: ['M7 5v14l12-7z'], skip: ['M5 5l10 7-10 7z', 'M19 5v14'], trash: ['M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13'],
    edit: ['M4 20h4L19 9l-4-4L4 16z', 'M13.5 6.5l4 4'], remove: ['M6 6l12 12M18 6L6 18'], save: ['M6 3h12v18l-6-4-6 4z'],
    clock: ['M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z', 'M12 7v5l3 2'], check: ['M5 12l5 5 9-10'], arrow: ['M5 12h14M13 6l6 6-6 6'],
  };
  function icon(name, cls = 'ico') {
    const svg = document.createElementNS(SVG, 'svg');
    svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('class', cls);
    for (const d of ICONS[name] || []) {
      const path = document.createElementNS(SVG, 'path');
      path.setAttribute('d', d);
      svg.append(path);
    }
    return svg;
  }

  /** h('button', { class: 'btn', type: 'button', data: { action: 'x' }, aria: { label: 'y' }, text: 'z' }, ...children) */
  function h(tag, props = {}, ...children) {
    const el = document.createElement(tag);
    for (const [key, value] of Object.entries(props)) {
      if (value === undefined || value === null || value === false) continue;
      if (key === 'class') el.className = value;
      else if (key === 'text') el.textContent = value;
      else if (key === 'data') for (const [k, v] of Object.entries(value)) el.dataset[k] = v;
      else if (key === 'aria') for (const [k, v] of Object.entries(value)) el.setAttribute(`aria-${k}`, v);
      else if (value === true) el.setAttribute(key, '');
      else el.setAttribute(key, value);
    }
    for (const child of children.flat()) if (child !== null && child !== undefined && child !== false) el.append(child);
    return el;
  }

  /** Rebuilds a container and gives focus back to the element with the same data-key, or to `fallback()`. */
  function rebuild(container, build, fallback) {
    const active = document.activeElement;
    const key = active && container.contains(active) ? active.dataset.key : null;
    const hadFocus = active && container.contains(active);
    container.replaceChildren(...build());
    if (!hadFocus) return;
    const again = key ? container.querySelector(`[data-key="${CSS.escape(key)}"]`) : null;
    if (again) again.focus();
    else (fallback?.() || container.closest('[tabindex]') || $('main')).focus();
  }

  function art(item, size = '') {
    const glyph = item.kind === 'tts' ? 'tts' : item.kind === 'sound' ? 'sound' : item.effect;
    return h('span', { class: `art art--${item.effect} tone-${item.tone}${size ? ` art--${size}` : ''}`, 'aria-hidden': 'true' },
      h('span', { class: 'art__spark' }), h('span', { class: 'art__spark' }), h('span', { class: 'art__spark' }),
      icon(glyph, 'art__ico'));
  }

  function pricePill(item, extra = '') {
    return item.bits > 0
      ? h('span', { class: `pill pill--bits${extra}` }, icon('bits'), h('span', { text: num(item.bits) }), h('span', { class: 'sr-only', text: ' Bits' }))
      : h('span', { class: `pill pill--free${extra}`, text: t('free') });
  }

  let toastTimer = 0;
  function toast(text) {
    const el = $('toast');
    el.textContent = '';
    clearTimeout(toastTimer);
    // A fresh text node makes screen readers announce repeated messages too.
    requestAnimationFrame(() => {
      el.textContent = text;
      el.classList.add('is-on');
      toastTimer = setTimeout(() => el.classList.remove('is-on'), 4500);
    });
  }

  function markWalk(step) {
    if (S.walk[step]) return;
    S.walk[step] = true;
    save();
    renderWalk();
  }

  // ---------------------------------------------------------------- cooldowns
  /** The three timers for one item: channel (everyone), this viewer, this item for this viewer. Longest wins. */
  function waits(item) {
    const now = Date.now();
    const left = (until) => Math.max(0, Math.ceil((until - now) / 1000));
    const parts = { shared: left(S.cooldowns.shared), viewer: left(S.cooldowns.viewer), item: item ? left(S.cooldowns.items[item.id] || 0) : 0 };
    return { ...parts, max: Math.max(parts.shared, parts.viewer, parts.item) };
  }
  function startCooldowns(item) {
    const now = Date.now();
    S.cooldowns.shared = now + S.settings.sharedCd * 1000;
    S.cooldowns.viewer = now + S.settings.viewerCd * 1000;
    if (item.cooldown > 0) S.cooldowns.items[item.id] = now + item.cooldown * 1000;
  }
  function waitText(w) {
    const parts = [];
    if (w.shared) parts.push(t('waitShared', { s: w.shared }));
    if (w.viewer) parts.push(t('waitViewer', { s: w.viewer }));
    if (w.item) parts.push(t('waitItem', { s: w.item }));
    return `${t('waitAll', { s: w.max })} ${parts.join(' · ')}`;
  }

  // ---------------------------------------------------------------- moderation (local stand-in)
  const fold = (text) => text.normalize('NFD').replace(/\p{M}/gu, '').toLocaleLowerCase();
  const escapeRe = (text) => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  function moderate(text) {
    const folded = fold(text);
    for (const word of S.settings.blocked) {
      if (new RegExp(`(^|[^\\p{L}\\p{N}])${escapeRe(fold(word))}($|[^\\p{L}\\p{N}])`, 'u').test(folded)) return { verdict: 'word', word };
    }
    if (/(https?:\/\/|www\.|\b[a-z0-9-]+\.(com|net|org|tv|gg|io|ly|me|co|mx|xyz)\b)/i.test(text)) return { verdict: 'link', word: '' };
    return { verdict: 'ok', word: '' };
  }
  function logDecision(text, result) {
    S.log.unshift({ at: Date.now(), text: text.slice(0, 200), verdict: result.verdict, word: result.word });
    S.log = S.log.slice(0, 20);
  }

  // ---------------------------------------------------------------- sound effects (Web Audio, generated here)
  let audio = null;
  function audioCtx() {
    if (!audio) {
      const Ctx = window.AudioContext || window.webkitAudioContext;
      if (!Ctx) return null;
      try { audio = new Ctx(); } catch { return null; }
    }
    if (audio.state === 'suspended') audio.resume().catch(() => {});
    return audio;
  }
  function note(ctx, freq, at, dur, type = 'sine', peak = 0.12, slideTo = 0) {
    const osc = ctx.createOscillator();
    const gain = ctx.createGain();
    osc.type = type;
    osc.frequency.setValueAtTime(freq, at);
    if (slideTo) osc.frequency.exponentialRampToValueAtTime(slideTo, at + dur);
    gain.gain.setValueAtTime(0.0001, at);
    gain.gain.exponentialRampToValueAtTime(peak, at + 0.015);
    gain.gain.exponentialRampToValueAtTime(0.0001, at + dur);
    osc.connect(gain).connect(ctx.destination);
    osc.start(at);
    osc.stop(at + dur + 0.05);
  }
  function playSfx(kind) {
    if (!prefs.sound || kind === 'none') return;
    const ctx = audioCtx();
    if (!ctx) return;
    const now = ctx.currentTime + 0.02;
    if (kind === 'pop') { note(ctx, 420, now, 0.18, 'triangle', 0.16, 1100); note(ctx, 1500, now + 0.08, 0.12, 'sine', 0.06); }
    if (kind === 'chime') { note(ctx, 880, now, 0.5); note(ctx, 1318.5, now + 0.14, 0.7); }
    if (kind === 'fanfare') [523.25, 659.25, 783.99, 1046.5].forEach((freq, i) => note(ctx, freq, now + i * 0.13, i === 3 ? 0.7 : 0.16, 'triangle', 0.11));
  }

  // ---------------------------------------------------------------- voices (installed in this browser only)
  // Only voices that run on this device (localService): network voices would send the text to a provider.
  const synth = 'speechSynthesis' in window ? window.speechSynthesis : null;
  const voices = () => { try { return synth ? synth.getVoices().filter((v) => v && v.localService === true) : []; } catch { return []; } };
  /** The automatic choice: a local voice for the page language (the device default first), else any local voice. */
  function autoVoice(list) {
    const want = prefs.lang === 'es' ? 'es' : 'en';
    const match = list.filter((v) => (v.lang || '').toLowerCase().startsWith(want));
    return match.find((v) => v.default) || match[0] || list.find((v) => v.default) || list[0] || null;
  }
  /** A real local voice object, or null for captions only. */
  function chosenVoice() {
    const list = voices();
    if (!list.length || S.settings.voice === 'none') return null;
    return list.find((v) => v.voiceURI === S.settings.voice) || autoVoice(list);
  }
  function speak(text, { onEnd, onFail } = {}) {
    const voice = chosenVoice();
    if (!synth || !voice || typeof SpeechSynthesisUtterance === 'undefined') return false;
    try {
      synth.cancel();
      const utterance = new SpeechSynthesisUtterance(text);
      utterance.voice = voice;
      utterance.lang = voice.lang;
      utterance.rate = S.settings.rate;
      utterance.onend = () => onEnd?.();
      utterance.onerror = () => onFail?.();
      synth.speak(utterance);
      return true;
    } catch {
      return false;
    }
  }
  const stopSpeech = () => { try { synth?.cancel(); } catch { /* ignore */ } };

  // ---------------------------------------------------------------- queue and playback
  let playTimer = 0;
  let playToken = 0;

  function entryFor(item, source, text = '') {
    return {
      id: uid(), itemId: item.id, sample: item.sample, name: item.name, kind: item.kind, effect: item.effect, tone: item.tone, sound: item.sound,
      who: source === 'test' ? STREAMER : VIEWER, text, source, bits: source === 'bits' ? item.bits : 0,
    };
  }

  function enqueue(entry) {
    S.queue.push(entry);
    save();
    pump();
    renderQueue();
  }

  function pump() {
    if (ended || S.playing || S.settings.paused || !S.queue.length) return;
    S.playing = S.queue.shift();
    save();
    startPlayback(S.playing);
  }

  function startPlayback(entry) {
    const token = ++playToken;
    const finishLater = (ms) => { clearTimeout(playTimer); playTimer = setTimeout(() => token === playToken && finish(entry.id, false), ms); };
    renderStage();
    markWalk('overlay');
    playSfx(entry.sound);
    if (entry.kind === 'tts' && entry.text) {
      const estimate = Math.min(20_000, Math.max(4500, entry.text.length * 75));
      const spoke = prefs.sound && speak(entry.text, {
        onEnd: () => token === playToken && finishLater(900),
        onFail: () => token === playToken && finishLater(estimate),
      });
      // Captions always show; with a voice the alert also waits for the speech (with a safety limit).
      finishLater(spoke ? Math.max(estimate * 2, 9000) : estimate);
    } else {
      finishLater(entry.kind === 'sound' ? 4200 : 5200);
    }
  }

  function finish(id, skipped) {
    if (!S.playing || S.playing.id !== id) return;
    clearTimeout(playTimer);
    playToken++;
    if (S.playing.kind === 'tts') stopSpeech();
    if (!skipped) S.stats.plays++;
    S.playing = null;
    save();
    renderStage();
    renderStats();
    pump();
    renderQueue();
  }

  function stopPlayback() {
    clearTimeout(playTimer);
    playToken++;
    stopSpeech();
  }

  // ---------------------------------------------------------------- dialogs
  function openDialog(dialog, opener) {
    dialog.opener_ = opener || document.activeElement;
    if (!dialog.open) dialog.showModal();
  }
  function closeDialog(dialog) { if (dialog.open) dialog.close(); }
  function wireDialog(dialog) {
    dialog.addEventListener('close', () => {
      const opener = dialog.opener_;
      dialog.opener_ = null;
      if (ended) return;
      if (opener?.isConnected && !opener.closest('dialog:not([open])')) opener.focus();
    });
    // A click on the backdrop (outside the inner box) closes it, like Escape.
    dialog.addEventListener('click', (event) => { if (event.target === dialog) dialog.close(); });
  }

  let confirmAction = null;
  function confirmDialog({ title, desc, ok, onOk }, opener) {
    $('confirm-title').textContent = title;
    $('confirm-desc').textContent = desc;
    $('confirm-ok').textContent = ok;
    confirmAction = onOk;
    openDialog($('confirm-dlg'), opener);
    $('confirm-dlg').querySelector('[data-close]').focus();
  }

  // ---------------------------------------------------------------- viewer panel
  let detailId = null;
  let detailOpener = null;
  let detailTried = false;
  let bitsMode = 'play';

  const offered = () => S.items.filter((item) => item.onOffer);

  let gridSig = '';
  function renderViewer(force = false) {
    $('vp-title').textContent = t('vpTitle', { streamer: STREAMER });
    $('vp-as').textContent = t('vpAs', { viewer: VIEWER });
    const status = $('vp-status');
    status.className = `chip ${S.settings.paused ? 'chip--warn' : 'chip--ok'}`;
    status.replaceChildren(h('span', { class: `dot${S.settings.paused ? '' : ' dot--live'}`, 'aria-hidden': 'true' }), document.createTextNode(S.settings.paused ? t('vpPaused') : t('vpOn')));

    const list = offered();
    const sig = JSON.stringify([prefs.lang, list.map((i) => [i.id, itemName(i), i.bits, i.kind, i.effect, i.tone])]);
    if (force || sig !== gridSig) {
      gridSig = sig;
      rebuild($('vp-grid'), () => list.map((item) => h('li', { class: 'vp__cell' },
        h('button', { type: 'button', class: 'tile-btn', data: { action: 'open-item', id: item.id, key: `tile-${item.id}` } },
          art(item),
          h('span', { class: 'tile-btn__name', text: itemName(item) }),
          h('span', { class: 'tile-btn__foot' }, pricePill(item), h('span', { class: 'tile-btn__wait', 'aria-hidden': 'true' }, icon('clock'), h('span', { class: 'tile-btn__secs' }))),
        ))), () => $('vp-grid').querySelector('button') || $('vp-tab-items'));
      $('vp-empty').hidden = list.length > 0;
    }
    renderSaved();
    updateCountdowns();
  }

  let savedSig = '';
  function renderSaved(force = false) {
    const rows = S.saved.map((s) => ({ s, item: S.items.find((i) => i.id === s.itemId) })).filter((r) => r.item);
    $('vp-saved-count').textContent = num(rows.length);
    const sig = JSON.stringify([prefs.lang, rows.map((r) => [r.s.id, itemName(r.item)])]);
    if (!force && sig === savedSig) return;
    savedSig = sig;
    rebuild($('vp-saved'), () => rows.map(({ s, item }) => h('li', { class: 'saved-row' },
      art(item, 'sm'),
      h('span', { class: 'saved-row__name', text: itemName(item) }),
      h('button', { type: 'button', class: 'btn btn--sm btn--primary', data: { action: 'play-saved', id: s.id, key: `saved-${s.id}` }, aria: { label: t('playAria', { name: itemName(item) }), disabled: String(waits(item).max > 0) } },
        icon('play'), h('span', { text: t('play') })),
    )), () => $('vp-saved').querySelector('button') || $('vp-tab-saved'));
    $('vp-saved-empty').hidden = rows.length > 0;
  }

  /** Runs every half second: tile badges, the panel's wait line, the open detail sheet. */
  function updateCountdowns() {
    const general = waits(null);
    for (const button of $('vp-grid').querySelectorAll('[data-action="open-item"]')) {
      const item = S.items.find((i) => i.id === button.dataset.id);
      if (!item) continue;
      const w = waits(item);
      const waiting = w.max > 0;
      if (button.classList.contains('is-waiting') !== waiting || !button.hasAttribute('aria-label')) {
        button.classList.toggle('is-waiting', waiting);
        button.setAttribute('aria-label', `${t('tileAria', { name: itemName(item), pricing: pricing(item) })}${waiting ? `, ${t('tileWaiting')}` : ''}`);
      }
      button.querySelector('.tile-btn__secs').textContent = waiting ? t('secs', { s: w.max }) : '';
    }
    for (const button of $('vp-saved').querySelectorAll('[data-action="play-saved"]')) {
      const saved = S.saved.find((s) => s.id === button.dataset.id);
      const item = saved && S.items.find((i) => i.id === saved.itemId);
      if (item) button.setAttribute('aria-disabled', String(waits(item).max > 0));
    }
    const wait = $('vp-wait');
    wait.hidden = general.max === 0;
    wait.textContent = general.max ? t('vpWait', { s: general.max }) : '';
    if ($('detail-dlg').open) updateDetailWait();
  }

  function openDetail(id, opener) {
    const item = S.items.find((i) => i.id === id);
    if (!item) return;
    detailId = id;
    detailOpener = opener;
    detailTried = false;
    $('detail-title').textContent = itemName(item);
    $('detail-art').replaceChildren(art(item, 'lg'));
    $('detail-desc').textContent = itemDesc(item);
    $('detail-desc').hidden = !itemDesc(item);
    $('detail-kind').replaceChildren(pricePill(item), h('span', { class: 'chip chip--muted', text: t(`kind_${item.kind}`) }));
    const isTts = item.kind === 'tts';
    $('detail-msg-field').hidden = !isTts;
    const msg = $('detail-msg');
    msg.value = '';
    msg.maxLength = item.maxChars;
    msg.removeAttribute('aria-invalid');
    $('detail-msg-error').hidden = true;
    updateMsgHelp();
    $('detail-play').replaceChildren(icon('play'), h('span', { text: t('playNow', { pricing: pricing(item) }) }));
    $('detail-consequence').textContent = `${item.bits > 0 ? t('consBits', { streamer: STREAMER }) : t('consFree', { streamer: STREAMER })}${item.bits > 0 && !isTts ? ` ${t('consSave')}` : ''}`;
    const saveBtn = $('detail-save');
    saveBtn.hidden = !(item.bits > 0 && !isTts);
    saveBtn.replaceChildren(icon('save'), h('span', { text: t('saveFor', { pricing: pricing(item) }) }));
    updateDetailWait();
    openDialog($('detail-dlg'), opener);
    (isTts ? msg : $('detail-play')).focus();
  }

  function updateMsgHelp() {
    const item = S.items.find((i) => i.id === detailId);
    if (!item) return;
    $('detail-msg-help').textContent = t('msgHelp', { n: $('detail-msg').value.length, max: item.maxChars });
  }

  function updateDetailWait() {
    const item = S.items.find((i) => i.id === detailId);
    if (!item) return;
    const w = waits(item);
    const el = $('detail-wait');
    el.hidden = w.max === 0;
    el.textContent = w.max ? waitText(w) : '';
    $('detail-play').setAttribute('aria-disabled', String(w.max > 0));
    $('detail-play').setAttribute('aria-describedby', w.max ? 'detail-wait detail-consequence' : 'detail-consequence');
  }

  function validateMessage(item, show) {
    const text = $('detail-msg').value.trim();
    let error = '';
    if (!text) error = t('msgRequired');
    else if (text.length > item.maxChars) error = t('msgTooLong', { max: item.maxChars });
    if (show || detailTried) {
      const box = $('detail-msg-error');
      box.textContent = error;
      box.hidden = !error;
      if (error) $('detail-msg').setAttribute('aria-invalid', 'true'); else $('detail-msg').removeAttribute('aria-invalid');
    }
    return error ? null : text;
  }

  function detailPlay() {
    const item = S.items.find((i) => i.id === detailId);
    if (!item) return;
    const w = waits(item);
    if (w.max > 0) { toast(t('toastWait', { s: w.max })); return; }
    let text = '';
    if (item.kind === 'tts') {
      detailTried = true;
      text = validateMessage(item, true);
      if (text === null) { $('detail-msg').focus(); return; }
      // Checked before any (simulated) Bits are used, as in the live extension.
      const result = moderate(text);
      logDecision(text, result);
      save();
      renderMod();
      if (result.verdict !== 'ok') {
        const box = $('detail-msg-error');
        box.textContent = result.verdict === 'word' ? t('refusedWord') : t('refusedLink');
        box.hidden = false;
        $('detail-msg').setAttribute('aria-invalid', 'true');
        $('detail-msg').focus();
        return;
      }
    }
    if (item.bits > 0) { openBits(item, 'play', text); return; }
    doPlay(item, 'free', text);
  }

  let pendingText = '';
  function openBits(item, mode, text = '') {
    bitsMode = mode;
    pendingText = text;
    $('bits-desc').textContent = mode === 'save' ? t('bitsDescSave', { name: itemName(item), streamer: STREAMER }) : t('bitsDescPlay', { name: itemName(item), streamer: STREAMER });
    $('bits-amount').replaceChildren(pricePill(item, ' pill--lg'));
    $('bits-confirm').textContent = t('bitsConfirm', { n: num(item.bits) });
    openDialog($('bits-dlg'), document.activeElement);
    $('bits-confirm').focus();
  }

  function bitsConfirmed() {
    const item = S.items.find((i) => i.id === detailId);
    closeDialog($('bits-dlg'));
    if (!item) return;
    if (bitsMode === 'save') {
      S.saved.push({ id: uid(), itemId: item.id });
      S.stats.bits += item.bits;
      markWalk('bits');
      save();
      closeDialog($('detail-dlg'));
      renderSaved();
      renderStats();
      toast(t('toastSaved', { name: itemName(item) }));
      return;
    }
    const w = waits(item);
    if (w.max > 0) { toast(t('toastWait', { s: w.max })); return; }
    doPlay(item, 'bits', pendingText);
  }

  function doPlay(item, source, text) {
    startCooldowns(item);
    if (source === 'bits') { S.stats.bits += item.bits; markWalk('bits'); }
    if (source === 'free') markWalk('play');
    closeDialog($('detail-dlg'));
    enqueue(entryFor(item, source, text));
    renderStats();
    updateCountdowns();
    toast(t('toastQueued', { name: itemName(item) }));
  }

  function playSaved(savedId, button) {
    const index = S.saved.findIndex((s) => s.id === savedId);
    const item = index >= 0 && S.items.find((i) => i.id === S.saved[index].itemId);
    if (!item) return;
    const w = waits(item);
    if (w.max > 0) { toast(t('toastWait', { s: w.max })); return; }
    S.saved.splice(index, 1);
    startCooldowns(item);
    enqueue(entryFor(item, 'saved'));
    renderSaved();
    renderStats();
    updateCountdowns();
    toast(t('toastQueued', { name: itemName(item) }));
    if (!button.isConnected) ($('vp-saved').querySelector('button') || $('vp-tab-saved')).focus();
  }

  // ---------------------------------------------------------------- overlay stage
  let stageShown = null;
  function renderStage() {
    const layer = $('stage-layer');
    const entry = S.playing;
    $('stage-idle').hidden = Boolean(entry) || S.settings.paused;
    $('stage-paused').hidden = !S.settings.paused || Boolean(entry);
    $('pause-btn').setAttribute('aria-pressed', String(S.settings.paused));
    $('sound-btn').setAttribute('aria-pressed', String(prefs.sound));
    renderVoiceNote();
    const key = entry ? `${entry.id}|${prefs.lang}` : null;
    if (key === stageShown) return;
    const fresh = !entry || !stageShown || !stageShown.startsWith(`${entry.id}|`);
    stageShown = key;
    if (!entry) { layer.replaceChildren(); return; }
    const name = itemName(entry);
    const who = entry.source === 'test' ? t('ovTest') : entry.who;
    const sparks = entry.effect === 'confetti' || entry.effect === 'stars' ? 14 : 0;
    layer.replaceChildren(h('div', { class: `ov ov--${entry.effect} tone-${entry.tone}${fresh ? '' : ' ov--still'}` },
      h('div', { class: 'ov__fx' }, Array.from({ length: sparks }, () => h('span', { class: 'ov__spark' }))),
      h('div', { class: 'ov__card' },
        h('span', { class: 'ov__icon' }, icon(entry.kind === 'tts' ? 'tts' : entry.kind === 'sound' ? 'sound' : entry.effect)),
        h('div', { class: 'ov__text' },
          h('p', { class: 'ov__who', text: who }),
          h('p', { class: 'ov__what', text: t('ovPlayed', { name }) }),
          entry.kind === 'tts' && entry.text ? h('p', { class: 'ov__quote', text: `“${entry.text}”` }) : null))));
    if (fresh) {
      $('stage-live').textContent = entry.kind === 'tts' && entry.text
        ? t('stageLiveMsg', { who, text: entry.text })
        : t('stageLive', { who, what: t('ovPlayed', { name }) });
    }
  }

  function renderVoiceNote() {
    const voice = chosenVoice();
    let text;
    if (!prefs.sound) text = t('voiceNoteOff');
    else if (!voice) text = t('voiceNoteNone');
    else text = t('voiceNoteOn', { voice: voice.name });
    $('voice-note').textContent = text;
  }

  // ---------------------------------------------------------------- queue list
  function sourceText(entry) {
    if (entry.source === 'bits') return t('srcBits', { n: num(entry.bits) });
    return t({ free: 'srcFree', saved: 'srcSaved', test: 'srcTest' }[entry.source]);
  }
  function queueRow(entry, playing, position) {
    const name = itemName(entry);
    return h('li', { class: `row qrow${playing ? ' qrow--playing' : ''}` },
      h('span', { class: 'qrow__pos', 'aria-hidden': 'true', text: playing ? '' : String(position) }, playing ? icon('play') : null),
      art(entry, 'sm'),
      h('div', { class: 'row__main' },
        h('p', { class: 'row__title' }, h('span', { text: name }), h('span', { class: `chip ${playing ? 'chip--live' : 'chip--muted'}`, text: playing ? t('stPlaying') : t('stWaiting') })),
        h('p', { class: 'row__meta', text: `${entry.source === 'test' ? STREAMER : entry.who} · ${sourceText(entry)}` }),
        entry.text ? h('p', { class: 'row__quote', text: `“${entry.text}”` }) : null),
      h('div', { class: 'row__actions' },
        playing
          ? h('button', { type: 'button', class: 'btn btn--sm', data: { action: 'q-skip', id: entry.id, key: `q-skip-${entry.id}` }, aria: { label: t('skipAria', { name }) } }, icon('skip'), h('span', { text: t('skip') }))
          : h('button', { type: 'button', class: 'btn btn--sm btn--danger-ghost', data: { action: 'q-remove', id: entry.id, key: `q-rm-${entry.id}` }, aria: { label: t('removeAria', { name }) } }, icon('remove'), h('span', { text: t('remove') }))));
  }

  let queueFocusHint = null;
  function renderQueue() {
    const list = $('queue-list');
    const rows = [];
    if (S.playing) rows.push(queueRow(S.playing, true, 0));
    S.queue.forEach((entry, i) => rows.push(queueRow(entry, false, i + 1)));
    rebuild(list, () => rows, () => {
      const hint = queueFocusHint;
      queueFocusHint = null;
      return (hint && list.querySelector(hint)) || list.querySelector('button') || $('queue-title');
    });
    $('queue-empty').hidden = rows.length > 0;
    const parts = [S.playing ? t('qPlaying', { name: itemName(S.playing) }) : t('qIdle')];
    if (S.queue.length) parts.push(S.queue.length === 1 ? t('qWaiting1') : t('qWaitingN', { n: num(S.queue.length) }));
    if (S.settings.paused) parts.push(t('qPausedNote'));
    $('queue-summary').textContent = parts.join(' ');
    $('clear-btn').setAttribute('aria-disabled', String(S.queue.length === 0));
    const count = $('tab-queue-count');
    const total = S.queue.length + (S.playing ? 1 : 0);
    count.hidden = total === 0;
    count.textContent = num(total);
    renderStage();
  }

  function skip(id) {
    if (!S.playing || S.playing.id !== id) return;
    const name = itemName(S.playing);
    queueFocusHint = '[data-action="q-skip"]';
    markWalk('queue');
    finish(id, true);
    toast(t('toastSkipped', { name }));
  }

  function removeEntry(id) {
    const index = S.queue.findIndex((entry) => entry.id === id);
    if (index < 0) return;
    const [entry] = S.queue.splice(index, 1);
    const next = S.queue[index] || S.queue[index - 1];
    queueFocusHint = next ? `[data-key="q-rm-${CSS.escape(next.id)}"]` : '[data-action="q-skip"]';
    markWalk('queue');
    save();
    renderQueue();
    toast(t('toastRemoved', { name: itemName(entry) }));
  }

  function clearQueue(opener) {
    if (!S.queue.length) { toast(t('toastNothing')); return; }
    const n = S.queue.length;
    confirmDialog({
      title: t('clearTitle'), desc: n === 1 ? t('clearDesc1') : t('clearDescN', { n: num(n) }), ok: t('clearOk'),
      onOk: () => { S.queue = []; markWalk('queue'); save(); renderQueue(); toast(t('toastCleared')); },
    }, opener);
  }

  // ---------------------------------------------------------------- streamer: items
  function renderItems() {
    const on = S.items.filter((i) => i.onOffer).length;
    $('items-summary').textContent = t('itemsSummary', { on: num(on), total: num(S.items.length) });
    rebuild($('items-list'), () => S.items.map((item) => {
      const name = itemName(item);
      return h('li', { class: `row irow${item.onOffer ? '' : ' irow--off'}` },
        art(item, 'md'),
        h('div', { class: 'row__main' },
          h('p', { class: 'row__title' }, h('span', { text: name }), pricePill(item)),
          h('p', { class: 'row__meta', text: [t(`kind_${item.kind}`), item.cooldown > 0 ? t('cdChip', { s: num(item.cooldown) }) : null, itemDesc(item)].filter(Boolean).join(' · ') })),
        h('div', { class: 'row__actions' },
          h('button', { type: 'button', class: 'btn btn--sm', data: { action: 'test-item', id: item.id, key: `test-${item.id}` }, aria: { label: t('testAria', { name }) } }, icon('play'), h('span', { text: t('test') })),
          h('button', { type: 'button', class: 'btn btn--sm', data: { action: 'edit-item', id: item.id, key: `edit-${item.id}` }, aria: { label: t('editAria', { name }) } }, icon('edit'), h('span', { text: t('edit') })),
          h('input', { type: 'checkbox', class: 'switch', role: 'switch', checked: item.onOffer, data: { action: 'toggle-item', id: item.id, key: `on-${item.id}` }, aria: { label: t('onAria', { name }) } }),
          h('button', { type: 'button', class: 'icon-btn icon-btn--danger', data: { action: 'delete-item', id: item.id, key: `del-${item.id}` }, aria: { label: t('deleteAria', { name }) } }, icon('trash'))));
    }), () => $('items-list').querySelector('button') || $('new-item-btn'));
    $('items-empty').hidden = S.items.length > 0;
  }

  function renderStats() {
    const rows = [[t('statPlays'), num(S.stats.plays)], [t('statBits'), num(S.stats.bits)], [t('statSaved'), num(S.saved.length)]];
    $('stats').replaceChildren(...rows.map(([label, value]) => h('div', { class: 'stat' }, h('dt', { text: label }), h('dd', { text: value }))));
  }

  function testItem(id) {
    const item = S.items.find((i) => i.id === id);
    if (!item) return;
    enqueue(entryFor(item, 'test', item.kind === 'tts' ? t('testMessage') : ''));
    toast(t('toastQueued', { name: itemName(item) }));
  }

  function toggleItem(id, on) {
    const item = S.items.find((i) => i.id === id);
    if (!item) return;
    item.onOffer = on;
    markWalk('items');
    save();
    renderItems();
    renderViewer();
    toast(on ? t('toastItemOn', { name: itemName(item) }) : t('toastItemOff', { name: itemName(item) }));
  }

  function deleteItem(id, opener) {
    const item = S.items.find((i) => i.id === id);
    if (!item) return;
    const savedCount = S.saved.filter((s) => s.itemId === id).length;
    const name = itemName(item);
    confirmDialog({
      title: t('deleteTitle', { name }),
      desc: savedCount ? t('deleteDescSaved', { n: num(savedCount) }) : t('deleteDesc'),
      ok: t('deleteOk'),
      onOk: () => {
        const index = S.items.findIndex((i) => i.id === id);
        S.items = S.items.filter((i) => i.id !== id);
        S.saved = S.saved.filter((s) => s.itemId !== id);
        delete S.cooldowns.items[id];
        markWalk('items');
        save();
        const next = S.items[index] || S.items[index - 1];
        renderItems();
        renderViewer();
        renderStats();
        (next ? $('items-list').querySelector(`[data-key="del-${CSS.escape(next.id)}"]`) : $('new-item-btn'))?.focus();
        toast(t('toastItemDeleted', { name }));
      },
    }, opener);
  }

  // Item editor
  let editingId = null;
  let editorTried = false;
  function fillSelect(select, options, value) {
    select.replaceChildren(...options.map(([val, label]) => h('option', { value: String(val), text: label })));
    select.value = String(value);
  }
  function editorValues() {
    const form = $('item-form');
    return {
      kind: form.querySelector('input[name="kind"]:checked')?.value || 'alert',
      effect: $('f-effect').value, sound: $('f-sound').value,
      tone: form.querySelector('input[name="tone"]:checked')?.value || 'violet',
      name: $('f-name').value.trim(), desc: $('f-desc').value.trim(), bits: Number($('f-bits').value),
      cdRaw: $('f-cd').value.trim(), maxChars: Number($('f-max').value), onOffer: $('f-on').checked,
    };
  }
  function renderEditorPreview() {
    const v = editorValues();
    $('f-preview').replaceChildren(art({ kind: v.kind, effect: v.effect, tone: v.tone }, 'lg'));
    $('f-max-field').hidden = v.kind !== 'tts';
  }
  function openEditor(id, opener) {
    const item = id ? S.items.find((i) => i.id === id) : null;
    editingId = item ? item.id : null;
    editorTried = false;
    const v = item || { kind: 'alert', effect: 'confetti', tone: 'violet', sound: 'pop', bits: 50, cooldown: 0, maxChars: 120, onOffer: true };
    $('item-title').textContent = item ? t('editItemTitle', { name: itemName(item) }) : t('newItemTitle');
    $('kind-choices').replaceChildren(...KINDS.map((kind) => h('label', { class: 'choice' },
      h('input', { type: 'radio', name: 'kind', value: kind, class: 'choice__input', checked: v.kind === kind }),
      h('span', { class: 'choice__box' },
        h('span', { class: 'choice__name' }, icon(kind === 'tts' ? 'tts' : kind === 'sound' ? 'sound' : 'confetti'), h('span', { text: t(`kind_${kind}`) })),
        h('span', { class: 'choice__desc', text: t(`kind_${kind}_d`) })))));
    fillSelect($('f-effect'), EFFECTS.map((e) => [e, t(`eff_${e}`)]), v.effect);
    fillSelect($('f-sound'), SOUNDS.map((s) => [s, t(`snd_${s}`)]), v.sound);
    $('f-tones').replaceChildren(...TONES.map((tone) => h('label', { class: `tone tone-${tone}` },
      h('input', { type: 'radio', name: 'tone', value: tone, class: 'tone__input', checked: v.tone === tone }),
      h('span', { class: 'sr-only', text: t(`tone_${tone}`) }))));
    $('f-name').value = item ? itemName(item) : '';
    $('f-desc').value = item ? itemDesc(item) : '';
    fillSelect($('f-bits'), [[0, t('free')], ...BITS_AMOUNTS.map((n) => [n, t('bitsN', { n: num(n) })])], v.bits);
    $('f-cd').value = v.cooldown ? String(v.cooldown) : '';
    fillSelect($('f-max'), MAX_CHARS.map((n) => [n, t('charsN', { n })]), v.maxChars);
    $('f-on').checked = v.onOffer;
    for (const id2 of ['f-name', 'f-cd']) { $(id2).removeAttribute('aria-invalid'); $(`${id2}-error`).hidden = true; }
    renderEditorPreview();
    openDialog($('item-dlg'), opener);
    $('f-name').focus();
  }
  function validateEditor(show) {
    const v = editorValues();
    const errors = {};
    if (!v.name) errors['f-name'] = t('nameRequired');
    if (v.cdRaw && !(/^\d+$/.test(v.cdRaw) && Number(v.cdRaw) <= 3600)) errors['f-cd'] = t('cdInvalid', { max: 3600 });
    if (show || editorTried) {
      for (const id of ['f-name', 'f-cd']) {
        const box = $(`${id}-error`);
        box.textContent = errors[id] || '';
        box.hidden = !errors[id];
        if (errors[id]) $(id).setAttribute('aria-invalid', 'true'); else $(id).removeAttribute('aria-invalid');
      }
    }
    return { v, errors };
  }
  function saveEditor() {
    editorTried = true;
    const { v, errors } = validateEditor(true);
    const first = Object.keys(errors)[0];
    if (first) { $(first).focus(); return; }
    let item = editingId ? S.items.find((i) => i.id === editingId) : null;
    if (!item) {
      item = { id: `i-${uid()}`, sample: null, name: null, desc: null };
      S.items.push(item);
    }
    const sampleName = item.sample ? t(`s_${item.sample}_name`) : null;
    const sampleDesc = item.sample ? t(`s_${item.sample}_desc`) : null;
    Object.assign(item, {
      name: sampleName && v.name === sampleName ? null : v.name.slice(0, 40),
      desc: sampleDesc !== null && v.desc === sampleDesc ? null : v.desc.slice(0, 100),
      kind: pick(v.kind, KINDS, 'alert'), effect: pick(v.effect, EFFECTS, 'confetti'), tone: pick(v.tone, TONES, 'violet'),
      sound: pick(v.sound, SOUNDS, 'none'), bits: v.bits === 0 ? 0 : pick(v.bits, BITS_AMOUNTS, 50),
      cooldown: v.cdRaw ? Number(v.cdRaw) : 0, maxChars: pick(v.maxChars, MAX_CHARS, 120), onOffer: v.onOffer,
    });
    if (!item.cooldown) delete S.cooldowns.items[item.id];
    markWalk('items');
    save();
    const wasNew = !editingId;
    closeDialog($('item-dlg'));
    renderItems();
    renderViewer();
    if (wasNew) $('items-list').querySelector(`[data-key="edit-${CSS.escape(item.id)}"]`)?.focus();
    toast(t('toastItemSaved', { name: itemName(item) }));
  }

  // ---------------------------------------------------------------- streamer: moderation
  function renderMod() {
    rebuild($('blocked-list'), () => S.settings.blocked.map((word) => h('li', { class: 'pill-word' },
      h('span', { text: word }),
      h('button', { type: 'button', class: 'pill-word__x', data: { action: 'remove-word', word, key: `word-${word}` }, aria: { label: t('removeWord', { word }) } }, icon('remove')))),
    () => $('blocked-list').querySelector('button') || $('blocked-input'));
    if (!S.settings.blocked.length) $('blocked-list').append(h('li', { class: 'note', text: t('blockedEmpty') }));
    const time = new Intl.DateTimeFormat(locale(), { hour: 'numeric', minute: '2-digit', second: '2-digit' });
    $('mod-log').replaceChildren(...S.log.map((entry) => h('li', { class: `log__row log__row--${entry.verdict === 'ok' ? 'ok' : 'no'}` },
      h('span', { class: 'log__verdict' }, icon(entry.verdict === 'ok' ? 'check' : 'remove'),
        h('span', { text: entry.verdict === 'ok' ? t('logOk') : entry.verdict === 'word' ? t('logWord', { word: entry.word }) : t('logLink') })),
      h('span', { class: 'log__text', text: `“${entry.text}”` }),
      h('time', { class: 'log__time', datetime: new Date(entry.at).toISOString(), text: time.format(entry.at) }))));
    $('mod-log-empty').hidden = S.log.length > 0;
  }

  function addWord() {
    const input = $('blocked-input');
    const word = input.value.trim().slice(0, 30);
    const error = $('blocked-error');
    let message = '';
    if (!word) message = t('wordEmpty');
    else if (S.settings.blocked.some((w) => fold(w) === fold(word))) message = t('wordExists');
    error.textContent = message;
    error.hidden = !message;
    if (message) { input.setAttribute('aria-invalid', 'true'); input.setAttribute('aria-describedby', 'blocked-error'); input.focus(); return; }
    input.removeAttribute('aria-invalid');
    input.removeAttribute('aria-describedby');
    S.settings.blocked.push(word);
    input.value = '';
    markWalk('voice');
    save();
    renderMod();
    input.focus();
  }

  function removeWord(word) {
    const index = S.settings.blocked.indexOf(word);
    if (index < 0) return;
    S.settings.blocked.splice(index, 1);
    const next = S.settings.blocked[index] || S.settings.blocked[index - 1];
    markWalk('voice');
    save();
    renderMod();
    (next ? $('blocked-list').querySelector(`[data-key="word-${CSS.escape(next)}"]`) : $('blocked-input')).focus();
  }

  // ---------------------------------------------------------------- streamer: voice and cooldowns
  function langLabel(code) {
    const base = (code || '').split(/[-_]/)[0];
    try { return new Intl.DisplayNames([locale()], { type: 'language' }).of(base) || code || '—'; } catch { return code || '—'; }
  }
  function renderSettings() {
    const list = voices();
    const select = $('voice-select');
    const groups = new Map();
    for (const voice of list) {
      const label = langLabel(voice.lang);
      if (!groups.has(label)) groups.set(label, []);
      groups.get(label).push(voice);
    }
    // The viewer's language first, then the rest alphabetically.
    const mine = langLabel(prefs.lang);
    const ordered = [...groups.keys()].sort((a, b) => (a === mine ? -1 : b === mine ? 1 : a.localeCompare(b, locale())));
    const options = [];
    const auto = autoVoice(list);
    if (auto) options.push(h('option', { value: '', text: t('voiceOptDefault', { name: auto.name }) }));
    for (const label of ordered) {
      options.push(h('optgroup', { label }, groups.get(label).map((voice) => h('option', { value: voice.voiceURI, text: voice.name }))));
    }
    options.push(h('option', { value: 'none', text: t('voiceOptNone') }));
    select.replaceChildren(...options);
    const known = S.settings.voice === 'none' || S.settings.voice === '' || list.some((v) => v.voiceURI === S.settings.voice);
    select.value = !list.length ? 'none' : known ? S.settings.voice : '';
    $('voice-status').textContent = !list.length ? t('voiceNone') : list.length === 1 ? t('voiceCount1') : t('voiceCountN', { n: num(list.length) });
    $('voice-test-btn').setAttribute('aria-disabled', String(!list.length || select.value === 'none'));
    for (const button of $('rate-seg').querySelectorAll('[data-rate]')) button.setAttribute('aria-pressed', String(Number(button.dataset.rate) === S.settings.rate));
    if (document.activeElement !== $('cd-shared')) $('cd-shared').value = String(S.settings.sharedCd);
    if (document.activeElement !== $('cd-viewer')) $('cd-viewer').value = String(S.settings.viewerCd);
    renderVoiceNote();
  }

  function saveCooldowns() {
    const shared = $('cd-shared').value.trim();
    const viewer = $('cd-viewer').value.trim();
    const ok = (value, max) => /^\d+$/.test(value) && Number(value) <= max;
    const error = $('cd-error');
    $('cd-shared').removeAttribute('aria-invalid');
    $('cd-viewer').removeAttribute('aria-invalid');
    if (!ok(shared, 600)) { error.textContent = `${t('cdShared')}: ${t('cdInvalid', { max: 600 })}`; error.hidden = false; $('cd-shared').setAttribute('aria-invalid', 'true'); $('cd-shared').focus(); return; }
    if (!ok(viewer, 3600)) { error.textContent = `${t('cdViewer')}: ${t('cdInvalid', { max: 3600 })}`; error.hidden = false; $('cd-viewer').setAttribute('aria-invalid', 'true'); $('cd-viewer').focus(); return; }
    error.hidden = true;
    S.settings.sharedCd = Number(shared);
    S.settings.viewerCd = Number(viewer);
    markWalk('voice');
    save();
    $('cd-status').textContent = t('cdSaved');
  }

  // ---------------------------------------------------------------- walkthrough and comparison
  const WALK_TARGET = {
    play: () => ['viewer', $('vp-grid').querySelector('[data-id="s-wave"]') || $('vp-grid').querySelector('button') || $('vp-tab-items')],
    overlay: () => ['overlay', $('sound-btn')],
    bits: () => ['viewer', $('vp-grid').querySelector('[data-id="s-say"]') || $('vp-grid').querySelector('button') || $('vp-tab-items')],
    queue: () => { selectTab($('st-tab-items')); return ['streamer', $('items-list').querySelector('[data-action="test-item"]') || $('new-item-btn')]; },
    items: () => { selectTab($('st-tab-items')); return ['streamer', $('new-item-btn')]; },
    voice: () => { selectTab($('st-tab-set')); return ['streamer', $('voice-select')]; },
  };
  function renderWalk() {
    const done = WALK.filter((step) => S.walk[step]).length;
    $('walk-progress').textContent = t('walkProgress', { n: done, total: WALK.length });
    rebuild($('walk-steps'), () => WALK.map((step, i) => h('li', { class: `walk__step${S.walk[step] ? ' is-done' : ''}` },
      h('span', { class: 'walk__num', 'aria-hidden': 'true' }, S.walk[step] ? icon('check') : String(i + 1)),
      h('div', { class: 'walk__text' },
        h('p', { class: 'walk__title' }, h('span', { text: t(`walk_${step}_t`) }), S.walk[step] ? h('span', { class: 'sr-only', text: ` (${t('done')})` }) : null),
        h('p', { class: 'walk__body', text: t(`walk_${step}_b`) })),
      h('button', { type: 'button', class: 'btn btn--sm btn--ghost', data: { action: 'walk-go', step, key: `walk-${step}` }, aria: { label: `${t('showMe')}: ${t(`walk_${step}_t`)}` } },
        h('span', { text: t('showMe') }), icon('arrow')))));
  }
  function walkGo(step) {
    const [panel, target] = WALK_TARGET[step]();
    showPanel(panel);
    if (!target) return;
    target.scrollIntoView({ block: 'center', behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
    target.focus({ preventScroll: true });
  }
  function renderDiff() {
    const rows = ['bits', 'overlay', 'voice', 'mod', 'cd', 'amounts', 'data'];
    $('diff-body').replaceChildren(...rows.map((row) => h('div', { class: 'diff__row', role: 'row' },
      h('span', { role: 'rowheader', class: 'diff__topic', text: t(`diff_${row}`) }),
      h('span', { role: 'cell', class: 'diff__here' }, h('span', { class: 'diff__tag', 'aria-hidden': 'true', text: t('diffHere') }), h('span', { text: t(`diff_${row}_h`) })),
      h('span', { role: 'cell', class: 'diff__live' }, h('span', { class: 'diff__tag', 'aria-hidden': 'true', text: t('diffLive') }), h('span', { text: t(`diff_${row}_l`) })))));
  }

  // ---------------------------------------------------------------- tabs
  const WS = { viewer: 'tab-viewer', overlay: 'tab-overlay', streamer: 'tab-streamer' };
  function selectTab(tab, focus = false) {
    const list = tab.closest('[role="tablist"]');
    for (const other of list.querySelectorAll('[role="tab"]')) {
      const on = other === tab;
      other.setAttribute('aria-selected', String(on));
      other.tabIndex = on ? 0 : -1;
      const panel = $(other.getAttribute('aria-controls'));
      if (list.id === 'ws-tabs') panel.classList.toggle('is-active', on);
      else panel.hidden = !on;
    }
    if (focus) tab.focus();
  }
  function showPanel(name) { selectTab($(WS[name])); }
  function wireTabs(list) {
    list.addEventListener('click', (event) => { const tab = event.target.closest('[role="tab"]'); if (tab) selectTab(tab); });
    list.addEventListener('keydown', (event) => {
      const tabs = [...list.querySelectorAll('[role="tab"]')];
      const index = tabs.indexOf(document.activeElement);
      if (index < 0) return;
      const move = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[event.key];
      let next = null;
      if (move) next = tabs[(index + move + tabs.length) % tabs.length];
      else if (event.key === 'Home') next = tabs[0];
      else if (event.key === 'End') next = tabs[tabs.length - 1];
      if (!next) return;
      event.preventDefault();
      selectTab(next, true);
    });
  }

  // ---------------------------------------------------------------- language and theme
  function applyStatic() {
    const root = document.documentElement;
    root.lang = prefs.lang === 'es' ? 'es-MX' : 'en';
    root.classList.toggle('dark', prefs.theme === 'dark');
    document.title = ended ? t('docTitleEnded') : t('docTitle');
    for (const el of document.querySelectorAll('[data-i18n]')) el.textContent = t(el.dataset.i18n);
    for (const el of document.querySelectorAll('[data-i18n-aria-label]')) el.setAttribute('aria-label', t(el.dataset.i18nAriaLabel));
    $('lang-en').setAttribute('aria-pressed', String(prefs.lang === 'en'));
    $('lang-es').setAttribute('aria-pressed', String(prefs.lang === 'es'));
    $('theme-btn').setAttribute('aria-pressed', String(prefs.theme === 'dark'));
  }

  function renderAll() {
    applyStatic();
    renderWalk();
    renderDiff();
    renderViewer(true);
    renderSaved(true);
    renderQueue();
    renderItems();
    renderStats();
    renderMod();
    renderSettings();
  }

  function setLang(lang) {
    if (prefs.lang === lang) return;
    prefs.lang = lang;
    savePrefs();
    if (ended) applyStatic(); else renderAll();
  }

  // ---------------------------------------------------------------- session
  let pollTimer = 0;
  let checking = false;
  let lastCheck = 0;

  async function checkSession(force = false) {
    if (ended || checking) return;
    if (!force && Date.now() - lastCheck < 3000) return;
    checking = true;
    lastCheck = Date.now();
    try {
      const response = await fetch(SESSION_URL, { method: 'GET', credentials: 'same-origin', cache: 'no-store', redirect: 'manual' });
      if (response.status === 204) return;
      // 401: the session ended; 404: the review period is over; a redirect means the server wants a new sign-in.
      if ([401, 403, 404, 410, 419, 440].includes(response.status) || response.type === 'opaqueredirect') endSession();
    } catch {
      // Offline or the server is restarting: keep the demo and try again at the next check.
    } finally {
      checking = false;
    }
  }

  function stopEverything() {
    stopPlayback();
    clearInterval(pollTimer);
    clearInterval(tickTimer);
    clearTimeout(toastTimer);
    for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
    if (audio) audio.close().catch(() => {});
    audio = null;
  }

  function endSession() {
    if (ended) return;
    ended = true;
    stopEverything();
    clearDemo();
    S = freshState();
    $('app').hidden = true;
    $('app').replaceChildren();
    $('reset-btn').hidden = true;
    $('logout-btn').hidden = true;
    $('toast').textContent = '';
    applyStatic();
    $('ended').hidden = false;
    $('ended-title').focus();
  }

  async function logout() {
    const button = $('logout-btn');
    button.setAttribute('aria-disabled', 'true');
    button.querySelector('.btn__label').textContent = t('signingOut');
    ended = true;
    stopEverything();
    clearDemo();
    try {
      await fetch(LOGOUT_URL, { method: 'POST', credentials: 'same-origin', cache: 'no-store', redirect: 'manual' });
    } catch {
      // The server ends the session on its own within two hours; the demo data is already gone.
    }
    location.replace(START_URL);
  }

  // ---------------------------------------------------------------- events
  function onClick(event) {
    const button = event.target.closest('button');
    // Language and theme keep working on the "session ended" screen.
    if (button?.id === 'lang-en' || button?.id === 'lang-es') { setLang(button.id === 'lang-es' ? 'es' : 'en'); return; }
    if (button?.id === 'theme-btn') { prefs.theme = prefs.theme === 'dark' ? 'light' : 'dark'; savePrefs(); applyStatic(); return; }
    if (ended) return;
    const closer = event.target.closest('[data-close]');
    if (closer) { closeDialog(closer.closest('dialog')); return; }
    const el = event.target.closest('[data-action]');
    if (el) {
      const { action, id } = el.dataset;
      // Saved plays stay clickable while cooling down: they explain the wait instead of doing nothing.
      if (el.getAttribute('aria-disabled') === 'true' && action !== 'play-saved') return;
      if (action === 'open-item') openDetail(id, el);
      else if (action === 'play-saved') playSaved(id, el);
      else if (action === 'q-skip') skip(id);
      else if (action === 'q-remove') removeEntry(id);
      else if (action === 'test-item') testItem(id);
      else if (action === 'edit-item') openEditor(id, el);
      else if (action === 'delete-item') deleteItem(id, el);
      else if (action === 'remove-word') removeWord(el.dataset.word);
      else if (action === 'walk-go') walkGo(el.dataset.step);
      return;
    }
    const target = event.target.closest('button');
    if (!target) return;
    switch (target.id) {
      case 'reset-btn':
        confirmDialog({
          title: t('resetTitle'), desc: t('resetDesc'), ok: t('reset'),
          onOk: () => {
            stopPlayback();
            S = freshState(S.startedAt);
            save();
            renderAll();
            toast(t('toastReset'));
          },
        }, target);
        break;
      case 'logout-btn': if (target.getAttribute('aria-disabled') !== 'true') logout(); break;
      case 'sound-btn':
        prefs.sound = !prefs.sound;
        savePrefs();
        if (prefs.sound) audioCtx(); else stopSpeech();
        renderStage();
        break;
      case 'pause-btn':
        S.settings.paused = !S.settings.paused;
        save();
        renderViewer();
        renderQueue();
        if (!S.settings.paused) { pump(); renderQueue(); }
        break;
      case 'clear-btn': clearQueue(target); break;
      case 'new-item-btn': openEditor(null, target); break;
      case 'detail-play': detailPlay(); break;
      case 'detail-save': {
        const item = S.items.find((i) => i.id === detailId);
        if (item && item.bits > 0) openBits(item, 'save');
        break;
      }
      case 'bits-confirm': bitsConfirmed(); break;
      case 'confirm-ok': {
        const action = confirmAction;
        confirmAction = null;
        const dialog = $('confirm-dlg');
        const opener = dialog.opener_;
        // Deleting removes the opener, so the action places focus itself.
        if (action && /^del-/.test(opener?.dataset?.key || '')) dialog.opener_ = null;
        closeDialog(dialog);
        action?.();
        break;
      }
      case 'voice-test-btn':
        if (target.getAttribute('aria-disabled') === 'true' || !speak(t('voiceSample'))) toast(t('toastNoVoice'));
        else markWalk('voice');
        break;
      default:
        if (target.dataset.rate) {
          S.settings.rate = Number(target.dataset.rate);
          markWalk('voice');
          save();
          renderSettings();
        }
    }
  }

  function wire() {
    document.addEventListener('click', onClick);
    document.addEventListener('change', (event) => {
      if (ended) return;
      const el = event.target;
      if (el.dataset?.action === 'toggle-item') toggleItem(el.dataset.id, el.checked);
      else if (el.id === 'voice-select') { S.settings.voice = el.value; markWalk('voice'); save(); renderSettings(); }
      else if (el.closest?.('#item-form')) { renderEditorPreview(); if (editorTried) validateEditor(false); }
    });
    document.addEventListener('input', (event) => {
      if (event.target.id === 'detail-msg') {
        updateMsgHelp();
        const item = S.items.find((i) => i.id === detailId);
        if (item && detailTried) validateMessage(item, false);
      } else if (event.target.closest?.('#item-form') && editorTried) validateEditor(false);
    });
    $('item-form').addEventListener('submit', (event) => { event.preventDefault(); saveEditor(); });
    $('blocked-form').addEventListener('submit', (event) => { event.preventDefault(); addWord(); });
    $('cd-form').addEventListener('submit', (event) => { event.preventDefault(); saveCooldowns(); });
    // Enter in the message box plays (Shift+Enter is a new line).
    $('detail-msg').addEventListener('keydown', (event) => { if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) { event.preventDefault(); detailPlay(); } });
    for (const dialog of document.querySelectorAll('dialog')) wireDialog(dialog);
    $('confirm-dlg').addEventListener('close', () => { confirmAction = null; });
    for (const list of document.querySelectorAll('[role="tablist"]')) wireTabs(list);
    if (synth) {
      try { synth.addEventListener('voiceschanged', () => { if (!ended) renderSettings(); }); } catch { /* old browsers */ }
    }
    // Session: a periodic check, and one each time the reviewer comes back to the tab.
    pollTimer = setInterval(() => checkSession(true), POLL_MS);
    document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') checkSession(); });
    window.addEventListener('focus', () => checkSession());
    window.addEventListener('online', () => checkSession(true));
    window.addEventListener('pageshow', (event) => { if (event.persisted) checkSession(true); });
    window.addEventListener('pagehide', () => stopSpeech());
  }

  let tickTimer = 0;
  function tick() {
    if (ended) return;
    // The server ends every session within two hours of sign-in; this tab never outlives that.
    if (Date.now() - S.startedAt >= SESSION_MAX_MS) { endSession(); return; }
    updateCountdowns();
  }

  // ---------------------------------------------------------------- start
  wire();
  renderAll();
  pump();
  renderQueue();
  save();
  tickTimer = setInterval(tick, 500);
  checkSession(true);
})();
