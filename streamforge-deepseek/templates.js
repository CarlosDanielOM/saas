/* StreamForge templates module: premium editable presets, SVG artwork, cards. */
(function () {
  'use strict';

  var SF = window.SF;
  if (!SF) throw new Error('StreamForge namespace missing');

  var DEFAULT_FONT = 'system-ui, sans-serif';
  var SERIF_FONT = 'Georgia, serif';
  var MONO_FONT = '"Courier New", monospace';
  var DEFAULT_ID = 'aurora-observatory';

  var urlCache = {};
  var fallbackLandscapeUrl = null;
  var boundMount = null;

  function svgUrl(svg) {
    return 'data:image/svg+xml;base64,' + window.btoa(svg);
  }

  function cachedUrl(key, svg) {
    if (!urlCache[key]) urlCache[key] = svgUrl(svg);
    return urlCache[key];
  }

  function clone(value) {
    return JSON.parse(JSON.stringify(value));
  }

  function assign(target) {
    for (var i = 1; i < arguments.length; i++) {
      var src = arguments[i];
      if (!src) continue;
      for (var key in src) {
        if (Object.prototype.hasOwnProperty.call(src, key)) target[key] = src[key];
      }
    }
    return target;
  }

  function fallbackLandscapeSvg() {
    return '' +
      '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080">' +
      '<defs>' +
      '<linearGradient id="fsky" x1="0" y1="0" x2="0" y2="1">' +
      '<stop offset="0" stop-color="#0d0417"/><stop offset="0.42" stop-color="#4b1239"/>' +
      '<stop offset="0.68" stop-color="#c92e4a"/><stop offset="0.82" stop-color="#ff6a3d"/>' +
      '<stop offset="1" stop-color="#2a1430"/></linearGradient>' +
      '<radialGradient id="fsun" cx="0.5" cy="0.5" r="0.5">' +
      '<stop offset="0" stop-color="#fff3c4"/><stop offset="0.4" stop-color="#ffb347"/>' +
      '<stop offset="0.75" stop-color="#ff4d3d"/><stop offset="1" stop-color="#ff4d3d" stop-opacity="0"/>' +
      '</radialGradient>' +
      '<linearGradient id="flake" x1="0" y1="0" x2="0" y2="1">' +
      '<stop offset="0" stop-color="#ff8a5c" stop-opacity="0.85"/><stop offset="0.4" stop-color="#7c2442" stop-opacity="0.9"/>' +
      '<stop offset="1" stop-color="#0c0618"/></linearGradient>' +
      '</defs>' +
      '<rect width="1920" height="1080" fill="url(#fsky)"/>' +
      '<circle cx="1120" cy="560" r="310" fill="url(#fsun)"/>' +
      '<circle cx="1120" cy="540" r="118" fill="#ffe9b8" opacity="0.95"/>' +
      '<g fill="#ffe9d6" opacity="0.75">' +
      '<circle cx="240" cy="150" r="2.5"/><circle cx="420" cy="90" r="2"/><circle cx="620" cy="180" r="2.4"/>' +
      '<circle cx="820" cy="110" r="1.8"/><circle cx="1480" cy="160" r="2.6"/><circle cx="1660" cy="90" r="2"/>' +
      '<circle cx="1780" cy="240" r="2.2"/><circle cx="1300" cy="220" r="1.8"/><circle cx="520" cy="310" r="1.6"/>' +
      '</g>' +
      '<path d="M0 640 L260 470 L430 580 L620 430 L840 620 L1080 500 L1300 620 L1560 440 L1920 620 L1920 720 L0 720 Z" fill="#2b1030"/>' +
      '<path d="M0 670 L300 560 L520 650 L760 540 L980 650 L1240 560 L1500 660 L1740 570 L1920 660 L1920 760 L0 760 Z" fill="#1b0a22"/>' +
      '<rect y="700" width="1920" height="380" fill="url(#flake)"/>' +
      '<g stroke="#ffb787" stroke-opacity="0.35" stroke-width="3" fill="none">' +
      '<path d="M960 700 L960 1080"/><path d="M700 700 L520 1080"/><path d="M1220 700 L1400 1080"/>' +
      '</g>' +
      '<path d="M0 900 Q 300 870 600 905 T 1200 900 T 1920 905 L1920 1080 L0 1080 Z" fill="#120920"/>' +
      '<g fill="#0a0714">' +
      '<path d="M120 1080 L210 660 L300 1080 Z"/><path d="M300 1080 L370 750 L440 1080 Z"/>' +
      '<path d="M1560 1080 L1630 720 L1700 1080 Z"/><path d="M1700 1080 L1780 620 L1860 1080 Z"/>' +
      '<path d="M20 1080 L70 820 L120 1080 Z"/>' +
      '</g>' +
      '</svg>';
  }

  function getLandscape() {
    if (SF && typeof SF.landscape === 'string' && SF.landscape.indexOf('data:image/') === 0) {
      return SF.landscape;
    }
    if (!fallbackLandscapeUrl) fallbackLandscapeUrl = svgUrl(fallbackLandscapeSvg());
    return fallbackLandscapeUrl;
  }

  /* --------------------------------------------------------------------- */
  /* Original inline SVG artwork                                             */
  /* --------------------------------------------------------------------- */

  var AURORA_EMBLEM_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="240" height="240" viewBox="0 0 240 240">' +
    '<defs><radialGradient id="eg" cx="0.5" cy="0.5" r="0.5">' +
    '<stop offset="0" stop-color="#ff7a5c" stop-opacity="0.38"/>' +
    '<stop offset="1" stop-color="#ff7a5c" stop-opacity="0"/></radialGradient></defs>' +
    '<circle cx="120" cy="120" r="112" fill="url(#eg)"/>' +
    '<circle cx="120" cy="120" r="104" fill="none" stroke="#ffe4da" stroke-width="2" opacity="0.8"/>' +
    '<circle cx="120" cy="120" r="92" fill="none" stroke="#ff5a43" stroke-width="1.5" stroke-dasharray="2 9" opacity="0.95"/>' +
    '<g stroke="#ffcfc2" stroke-width="1.2" opacity="0.65" fill="none">' +
    '<path d="M120 12 L120 40"/><path d="M120 200 L120 228"/><path d="M12 120 L40 120"/><path d="M200 120 L228 120"/>' +
    '<path d="M44 44 L64 64"/><path d="M176 64 L196 44"/><path d="M44 196 L64 176"/><path d="M176 176 L196 196"/>' +
    '</g>' +
    '<path d="M120 52 L131 108 L188 120 L131 132 L120 188 L109 132 L52 120 L109 108 Z" fill="#fff1e6" stroke="#ff5a43" stroke-width="2" stroke-linejoin="round"/>' +
    '<circle cx="120" cy="120" r="10" fill="#ff4d3d"/>' +
    '<g fill="#ffe4da"><circle cx="120" cy="52" r="3"/><circle cx="188" cy="120" r="3"/><circle cx="120" cy="188" r="3"/><circle cx="52" cy="120" r="3"/></g>' +
    '<g fill="none" stroke="#ffcfc2" stroke-width="1" opacity="0.7">' +
    '<path d="M78 78 L92 92"/><path d="M162 78 L148 92"/><path d="M78 162 L92 148"/><path d="M162 162 L148 148"/>' +
    '</g>' +
    '</svg>';

  var GREENHOUSE_BACKDROP_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080">' +
    '<defs>' +
    '<linearGradient id="gbg" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#04140f"/><stop offset="0.55" stop-color="#0b3025"/><stop offset="1" stop-color="#061a13"/>' +
    '</linearGradient>' +
    '<radialGradient id="ghalo" cx="0.5" cy="0.36" r="0.6">' +
    '<stop offset="0" stop-color="#ffe1a0" stop-opacity="0.5"/><stop offset="0.45" stop-color="#d4af37" stop-opacity="0.16"/>' +
    '<stop offset="1" stop-color="#0b3025" stop-opacity="0"/></radialGradient>' +
    '<linearGradient id="gglass" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#ffe4a8" stop-opacity="0.4"/><stop offset="0.5" stop-color="#8fd3b4" stop-opacity="0.16"/>' +
    '<stop offset="1" stop-color="#08251c" stop-opacity="0.55"/></linearGradient>' +
    '<linearGradient id="ggold" x1="0" y1="0" x2="1" y2="1">' +
    '<stop offset="0" stop-color="#f8e6a8"/><stop offset="0.45" stop-color="#c9962f"/>' +
    '<stop offset="0.75" stop-color="#f1d27a"/><stop offset="1" stop-color="#a9791f"/></linearGradient>' +
    '<linearGradient id="gfloor" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#0a2a20"/><stop offset="1" stop-color="#04110d"/></linearGradient>' +
    '</defs>' +
    '<rect width="1920" height="1080" fill="url(#gbg)"/>' +
    '<rect width="1920" height="1080" fill="url(#ghalo)"/>' +
    '<g stroke="#d4af37" stroke-width="1" opacity="0.12" fill="none">' +
    '<path d="M120 100 L1800 100"/><path d="M120 900 L1800 900"/>' +
    '<path d="M240 100 L240 900"/><path d="M1680 100 L1680 900"/>' +
    '</g>' +
    '<path d="M430 900 L430 470 C430 250 640 130 960 130 C1280 130 1490 250 1490 470 L1490 900 Z" fill="url(#gglass)" stroke="url(#ggold)" stroke-width="12"/>' +
    '<path d="M472 900 L472 478 C472 286 664 172 960 172 C1256 172 1448 286 1448 478 L1448 900 Z" fill="none" stroke="#d4af37" stroke-width="2" opacity="0.5"/>' +
    '<g stroke="#d4af37" stroke-width="3" opacity="0.55" fill="none">' +
    '<path d="M720 190 L720 900"/><path d="M960 140 L960 900"/><path d="M1200 190 L1200 900"/>' +
    '<path d="M448 500 L1472 500"/>' +
    '<path d="M960 500 L560 240"/><path d="M960 500 L700 180"/><path d="M960 500 L1220 180"/><path d="M960 500 L1360 240"/>' +
    '</g>' +
    '<circle cx="1130" cy="340" r="96" fill="#ffe7a8" opacity="0.12"/>' +
    '<circle cx="1130" cy="340" r="58" fill="#ffeab0" opacity="0.95"/>' +
    '<g fill="#fff3c8" opacity="0.8">' +
    '<circle cx="520" cy="310" r="2.4"/><circle cx="640" cy="220" r="1.8"/><circle cx="760" cy="300" r="2.6"/>' +
    '<circle cx="1320" cy="250" r="2.2"/><circle cx="1400" cy="380" r="1.8"/><circle cx="870" cy="260" r="1.6"/>' +
    '<circle cx="600" cy="410" r="1.6"/><circle cx="1280" cy="430" r="2"/>' +
    '</g>' +
    '<g>' +
    '<path d="M650 160 L650 258" stroke="#c9962f" stroke-width="2" opacity="0.7"/>' +
    '<circle cx="650" cy="290" r="46" fill="#ffd98a" opacity="0.18"/>' +
    '<path d="M628 262 L672 262 L666 312 L634 312 Z" fill="#f4ecd8" stroke="#c9962f" stroke-width="2"/>' +
    '<path d="M636 262 L650 246 L664 262 Z" fill="#c9962f"/>' +
    '<path d="M1270 160 L1270 240" stroke="#c9962f" stroke-width="2" opacity="0.7"/>' +
    '<circle cx="1270" cy="272" r="40" fill="#ffd98a" opacity="0.16"/>' +
    '<path d="M1251 244 L1289 244 L1284 290 L1256 290 Z" fill="#f4ecd8" stroke="#c9962f" stroke-width="2"/>' +
    '<path d="M1257 244 L1270 230 L1283 244 Z" fill="#c9962f"/>' +
    '</g>' +
    '<rect x="316" y="130" width="38" height="770" fill="#061a13" stroke="url(#ggold)" stroke-width="3"/>' +
    '<rect x="1566" y="130" width="38" height="770" fill="#061a13" stroke="url(#ggold)" stroke-width="3"/>' +
    '<rect x="300" y="104" width="1320" height="34" rx="8" fill="#061a13" stroke="url(#ggold)" stroke-width="3"/>' +
    '<rect y="900" width="1920" height="180" fill="url(#gfloor)"/>' +
    '<g stroke="#d4af37" opacity="0.35" stroke-width="2" fill="none">' +
    '<path d="M0 900 L1920 900"/><path d="M0 940 L1920 940"/><path d="M0 1000 L1920 1000"/>' +
    '<path d="M960 900 L960 1080"/><path d="M960 900 L520 1080"/><path d="M960 900 L1400 1080"/>' +
    '<path d="M960 900 L120 1080"/><path d="M960 900 L1800 1080"/>' +
    '</g>' +
    '<g fill="none" stroke="#1f6b4f" stroke-width="12" stroke-linecap="round">' +
    '<path d="M0 0 C 160 120 180 290 100 460 C 60 550 80 620 130 690"/>' +
    '<path d="M80 0 C 260 100 330 250 300 430"/>' +
    '<path d="M1920 0 C 1760 120 1740 290 1820 460 C 1860 550 1840 620 1790 690"/>' +
    '<path d="M1840 0 C 1660 100 1590 250 1620 430"/>' +
    '</g>' +
    '<g fill="#2f8f66">' +
    '<g transform="translate(80 70) rotate(30)"><path d="M0 0 C 30 -22 62 -16 82 0 C 62 16 30 22 0 0 Z"/></g>' +
    '<g transform="translate(150 190) rotate(70)"><path d="M0 0 C 28 -20 58 -15 76 0 C 58 15 28 20 0 0 Z"/></g>' +
    '<g transform="translate(150 320) rotate(130)"><path d="M0 0 C 26 -18 54 -14 70 0 C 54 14 26 18 0 0 Z"/></g>' +
    '<g transform="translate(100 430) rotate(90)"><path d="M0 0 C 24 -17 50 -13 64 0 C 50 13 24 17 0 0 Z"/></g>' +
    '<g transform="translate(250 120) rotate(40)" fill="#3fa477"><path d="M0 0 C 30 -22 62 -16 82 0 C 62 16 30 22 0 0 Z"/></g>' +
    '<g transform="translate(300 270) rotate(100)" fill="#3fa477"><path d="M0 0 C 28 -20 58 -15 76 0 C 58 15 28 20 0 0 Z"/></g>' +
    '<g transform="translate(1840 70) rotate(150)"><path d="M0 0 C 30 -22 62 -16 82 0 C 62 16 30 22 0 0 Z"/></g>' +
    '<g transform="translate(1770 190) rotate(110)"><path d="M0 0 C 28 -20 58 -15 76 0 C 58 15 28 20 0 0 Z"/></g>' +
    '<g transform="translate(1770 320) rotate(50)"><path d="M0 0 C 26 -18 54 -14 70 0 C 54 14 26 18 0 0 Z"/></g>' +
    '<g transform="translate(1820 430) rotate(90)"><path d="M0 0 C 24 -17 50 -13 64 0 C 50 13 24 17 0 0 Z"/></g>' +
    '<g transform="translate(1670 120) rotate(140)" fill="#3fa477"><path d="M0 0 C 30 -22 62 -16 82 0 C 62 16 30 22 0 0 Z"/></g>' +
    '<g transform="translate(1620 270) rotate(80)" fill="#3fa477"><path d="M0 0 C 28 -20 58 -15 76 0 C 58 15 28 20 0 0 Z"/></g>' +
    '</g>' +
    '<g fill="#174d39">' +
    '<g transform="translate(60 540) rotate(-20)"><path d="M0 0 C 34 -24 70 -18 92 0 C 70 18 34 24 0 0 Z"/></g>' +
    '<g transform="translate(1860 540) rotate(200)"><path d="M0 0 C 34 -24 70 -18 92 0 C 70 18 34 24 0 0 Z"/></g>' +
    '</g>' +
    '<g fill="#0d3529" stroke="#2f8f66" stroke-width="2" opacity="0.95">' +
    '<path d="M0 1080 C 20 900 150 780 330 760 C 300 840 320 900 390 940 C 300 960 260 1010 240 1080 Z"/>' +
    '<path d="M1920 1080 C 1900 900 1770 780 1590 760 C 1620 840 1600 900 1530 940 C 1620 960 1660 1010 1680 1080 Z"/>' +
    '</g>' +
    '<g stroke="#3fa477" stroke-width="2" fill="none" opacity="0.5">' +
    '<path d="M40 1060 C 110 940 200 850 310 790"/><path d="M120 1010 C 170 930 230 880 300 850"/>' +
    '<path d="M1880 1060 C 1810 940 1720 850 1610 790"/><path d="M1800 1010 C 1750 930 1690 880 1620 850"/>' +
    '</g>' +
    '</svg>';

  var GREENHOUSE_ORNEMENT_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080">' +
    '<defs><linearGradient id="og" x1="0" y1="0" x2="1" y2="1">' +
    '<stop offset="0" stop-color="#f8e6a8"/><stop offset="0.5" stop-color="#c9962f"/>' +
    '<stop offset="1" stop-color="#f1d27a"/></linearGradient></defs>' +
    '<rect x="54" y="54" width="1812" height="972" fill="none" stroke="url(#og)" stroke-width="3" opacity="0.85"/>' +
    '<rect x="76" y="76" width="1768" height="928" fill="none" stroke="#d4af37" stroke-width="1.2" opacity="0.5"/>' +
    '<g fill="none" stroke="#d4af37" stroke-width="2.2" opacity="0.8">' +
    '<path d="M54 190 C 54 126 126 54 190 54"/><path d="M96 180 C 96 132 132 96 180 96"/>' +
    '<path d="M1866 190 C 1866 126 1794 54 1730 54"/><path d="M1824 180 C 1824 132 1788 96 1740 96"/>' +
    '<path d="M54 890 C 54 954 126 1026 190 1026"/><path d="M96 900 C 96 948 132 984 180 984"/>' +
    '<path d="M1866 890 C 1866 954 1794 1026 1730 1026"/><path d="M1824 900 C 1824 948 1788 984 1740 984"/>' +
    '</g>' +
    '<g fill="#d4af37" stroke="#f8e6a8" stroke-width="1">' +
    '<path d="M54 226 L68 240 L54 254 L40 240 Z"/><path d="M1866 226 L1880 240 L1866 254 L1852 240 Z"/>' +
    '<path d="M54 826 L68 840 L54 854 L40 840 Z"/><path d="M1866 826 L1880 840 L1866 854 L1852 840 Z"/>' +
    '</g>' +
    '<g fill="none" stroke="#d4af37" stroke-width="2" opacity="0.8">' +
    '<path d="M810 76 Q 960 4 1110 76"/><path d="M840 86 Q 960 28 1080 86"/>' +
    '<path d="M960 54 L960 88"/><path d="M900 64 L930 86"/><path d="M1020 64 L990 86"/>' +
    '</g>' +
    '<g fill="#d4af37"><circle cx="960" cy="44" r="5"/><circle cx="870" cy="66" r="3"/><circle cx="1050" cy="66" r="3"/></g>' +
    '<g fill="none" stroke="#d4af37" stroke-width="2" opacity="0.75">' +
    '<path d="M840 1004 Q 960 1056 1080 1004"/><path d="M960 1004 L960 1036"/>' +
    '</g>' +
    '<circle cx="960" cy="1044" r="4" fill="#d4af37"/>' +
    '<g fill="none" stroke="#d4af37" stroke-width="1.6" opacity="0.6">' +
    '<path d="M54 500 Q 82 540 54 580"/><path d="M1866 500 Q 1838 540 1866 580"/>' +
    '</g>' +
    '</svg>';

  var GREENHOUSE_SEAL_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="260" height="260" viewBox="0 0 260 260">' +
    '<defs>' +
    '<radialGradient id="sglow" cx="0.5" cy="0.5" r="0.5">' +
    '<stop offset="0" stop-color="#ffe1a0" stop-opacity="0.32"/><stop offset="1" stop-color="#ffe1a0" stop-opacity="0"/>' +
    '</radialGradient>' +
    '<linearGradient id="sgold" x1="0" y1="0" x2="1" y2="1">' +
    '<stop offset="0" stop-color="#f8e6a8"/><stop offset="0.5" stop-color="#c9962f"/><stop offset="1" stop-color="#f1d27a"/>' +
    '</linearGradient>' +
    '</defs>' +
    '<circle cx="130" cy="130" r="122" fill="url(#sglow)"/>' +
    '<circle cx="130" cy="130" r="108" fill="#08261d" fill-opacity="0.55" stroke="url(#sgold)" stroke-width="4"/>' +
    '<circle cx="130" cy="130" r="94" fill="none" stroke="#d4af37" stroke-width="1.5" stroke-dasharray="3 8" opacity="0.8"/>' +
    '<g fill="#3fa477" stroke="#d4af37" stroke-width="1.4">' +
    '<g transform="translate(74 196) rotate(-110)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(56 162) rotate(-90)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(48 124) rotate(-65)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(56 86) rotate(-40)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(74 52) rotate(-15)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(186 196) rotate(110)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(204 162) rotate(90)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(212 124) rotate(65)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(204 86) rotate(40)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '<g transform="translate(186 52) rotate(15)"><path d="M0 0 C 18 -11 38 -8 52 0 C 38 8 18 11 0 0 Z"/></g>' +
    '</g>' +
    '<path d="M130 74 L143 117 L186 130 L143 143 L130 186 L117 143 L74 130 L117 117 Z" fill="#f8e6a8" stroke="#c9962f" stroke-width="2"/>' +
    '<circle cx="130" cy="130" r="9" fill="#0b3025" stroke="#d4af37" stroke-width="2"/>' +
    '<g fill="#f8e6a8"><circle cx="130" cy="34" r="3"/><circle cx="226" cy="130" r="3"/><circle cx="130" cy="226" r="3"/><circle cx="34" cy="130" r="3"/></g>' +
    '</svg>';

  var NEON_BACKDROP_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080">' +
    '<defs>' +
    '<linearGradient id="nsky" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#05051c"/><stop offset="0.4" stop-color="#191150"/>' +
    '<stop offset="0.65" stop-color="#5b1a78"/><stop offset="0.82" stop-color="#c2247c"/>' +
    '<stop offset="1" stop-color="#2a0b4a"/></linearGradient>' +
    '<linearGradient id="nsun" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#fff27a"/><stop offset="0.45" stop-color="#ff9a3d"/>' +
    '<stop offset="1" stop-color="#ff2e88"/></linearGradient>' +
    '<linearGradient id="nocean" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#3a1466"/><stop offset="0.25" stop-color="#10104a"/>' +
    '<stop offset="1" stop-color="#041224"/></linearGradient>' +
    '<radialGradient id="nglow" cx="0.5" cy="0.5" r="0.5">' +
    '<stop offset="0" stop-color="#ffd166" stop-opacity="0.5"/><stop offset="0.6" stop-color="#ff2e88" stop-opacity="0.16"/>' +
    '<stop offset="1" stop-color="#ff2e88" stop-opacity="0"/></radialGradient>' +
    '<clipPath id="nclip"><circle cx="960" cy="500" r="250"/></clipPath>' +
    '</defs>' +
    '<rect width="1920" height="1080" fill="url(#nsky)"/>' +
    '<g fill="#d9e8ff" opacity="0.75">' +
    '<circle cx="150" cy="140" r="2.4"/><circle cx="360" cy="80" r="1.8"/><circle cx="540" cy="210" r="2"/>' +
    '<circle cx="720" cy="120" r="2.2"/><circle cx="1180" cy="100" r="2"/><circle cx="1390" cy="190" r="2.4"/>' +
    '<circle cx="1600" cy="90" r="1.8"/><circle cx="1780" cy="180" r="2.2"/><circle cx="1680" cy="320" r="1.6"/>' +
    '<circle cx="260" cy="330" r="1.8"/><circle cx="460" cy="390" r="2"/><circle cx="1440" cy="390" r="1.8"/>' +
    '<circle cx="800" cy="250" r="1.5"/><circle cx="1120" cy="280" r="1.5"/>' +
    '</g>' +
    '<circle cx="960" cy="500" r="430" fill="url(#nglow)"/>' +
    '<g clip-path="url(#nclip)">' +
    '<circle cx="960" cy="500" r="250" fill="url(#nsun)"/>' +
    '<g fill="#1a0f4e" opacity="0.85">' +
    '<rect x="680" y="530" width="560" height="8"/><rect x="680" y="552" width="560" height="10"/>' +
    '<rect x="680" y="576" width="560" height="12"/><rect x="680" y="602" width="560" height="14"/>' +
    '<rect x="680" y="630" width="560" height="17"/><rect x="680" y="660" width="560" height="20"/>' +
    '<rect x="680" y="692" width="560" height="24"/><rect x="680" y="726" width="560" height="28"/>' +
    '</g>' +
    '</g>' +
    '<path d="M0 620 L150 460 L290 570 L440 470 L590 620 Z" fill="#12083a" stroke="#00e5ff" stroke-width="2" opacity="0.9"/>' +
    '<path d="M1330 620 L1480 490 L1620 580 L1760 450 L1920 620 Z" fill="#12083a" stroke="#00e5ff" stroke-width="2" opacity="0.9"/>' +
    '<g stroke="#00e5ff" opacity="0.25" stroke-width="1" fill="none">' +
    '<path d="M150 460 L210 620"/><path d="M290 570 L290 620"/><path d="M440 470 L390 620"/>' +
    '<path d="M1760 450 L1700 620"/><path d="M1480 490 L1530 620"/>' +
    '</g>' +
    '<rect x="0" y="618" width="1920" height="4" fill="#ff2e88" opacity="0.8"/>' +
    '<rect x="0" y="620" width="1920" height="460" fill="url(#nocean)"/>' +
    '<g fill="#ff8a4c" opacity="0.55">' +
    '<rect x="850" y="642" width="220" height="6" rx="3"/><rect x="880" y="662" width="160" height="6" rx="3"/>' +
    '<rect x="820" y="684" width="280" height="7" rx="3.5"/><rect x="900" y="710" width="120" height="6" rx="3"/>' +
    '<rect x="780" y="736" width="360" height="8" rx="4"/><rect x="860" y="768" width="200" height="7" rx="3.5"/>' +
    '</g>' +
    '<g stroke="#00e5ff" stroke-width="2" opacity="0.4" fill="none">' +
    '<path d="M960 620 L-520 1080"/><path d="M960 620 L-140 1080"/><path d="M960 620 L300 1080"/>' +
    '<path d="M960 620 L660 1080"/><path d="M960 620 L960 1080"/><path d="M960 620 L1260 1080"/>' +
    '<path d="M960 620 L1620 1080"/><path d="M960 620 L2060 1080"/><path d="M960 620 L2440 1080"/>' +
    '</g>' +
    '<g stroke="#ff2e88" stroke-width="2" opacity="0.5" fill="none">' +
    '<path d="M0 650 L1920 650"/><path d="M0 692 L1920 692"/><path d="M0 746 L1920 746"/>' +
    '<path d="M0 816 L1920 816"/><path d="M0 906 L1920 906"/><path d="M0 1020 L1920 1020"/>' +
    '</g>' +
    '<g fill="none" stroke-linecap="round">' +
    '<path d="M0 884 Q 240 846 480 884 T 960 884 T 1440 884 T 1920 884" stroke="#00e5ff" stroke-width="4" opacity="0.7"/>' +
    '<path d="M0 920 Q 240 884 480 920 T 960 920 T 1440 920 T 1920 920" stroke="#ff2e88" stroke-width="3" opacity="0.65"/>' +
    '<path d="M0 1000 Q 320 950 640 1000 T 1280 1000 T 1920 1000" stroke="#ffd166" stroke-width="2.5" opacity="0.5"/>' +
    '</g>' +
    '<g fill="#06061c">' +
    '<path d="M250 1080 C 230 900 190 720 140 590 C 170 720 214 900 214 1080 Z"/>' +
    '<path d="M150 590 C 60 540 20 560 -30 620 C 60 590 110 610 150 620 Z"/>' +
    '<path d="M150 590 C 90 470 130 420 190 390 C 170 450 170 520 170 600 Z"/>' +
    '<path d="M150 590 C 230 470 320 460 390 500 C 310 520 250 560 190 620 Z"/>' +
    '<path d="M150 590 C 280 560 370 600 420 680 C 330 640 260 630 190 640 Z"/>' +
    '<path d="M150 590 C 190 500 250 430 320 400 C 280 470 230 550 190 610 Z"/>' +
    '<path d="M150 590 C 100 610 50 680 30 760 C 70 700 120 650 170 630 Z"/>' +
    '</g>' +
    '<g fill="#06061c">' +
    '<path d="M1700 1080 C 1716 960 1740 840 1770 760 C 1750 850 1724 960 1728 1080 Z"/>' +
    '<path d="M1770 760 C 1700 720 1650 740 1610 790 C 1680 765 1720 780 1770 790 Z"/>' +
    '<path d="M1770 760 C 1730 670 1760 630 1810 610 C 1790 660 1790 710 1790 770 Z"/>' +
    '<path d="M1770 760 C 1840 670 1900 670 1950 700 C 1890 710 1840 740 1800 780 Z"/>' +
    '<path d="M1770 760 C 1880 740 1940 780 1970 840 C 1900 810 1850 800 1800 800 Z"/>' +
    '</g>' +
    '<g fill="none" stroke="#ff2e88" stroke-width="2" opacity="0.5">' +
    '<path d="M140 590 C 90 470 130 420 190 390"/>' +
    '<path d="M150 590 C 230 470 320 460 390 500"/>' +
    '<path d="M1770 760 C 1840 670 1900 670 1950 700"/>' +
    '</g>' +
    '</svg>';

  var NEON_ORNAMENT_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080">' +
    '<rect x="46" y="46" width="1828" height="988" fill="none" stroke="#ff2e88" stroke-width="4"/>' +
    '<rect x="64" y="64" width="1792" height="952" fill="none" stroke="#00e5ff" stroke-width="1.5" opacity="0.75"/>' +
    '<g fill="none" stroke="#00e5ff" stroke-width="7" stroke-linecap="square">' +
    '<path d="M46 160 L46 46 L160 46"/><path d="M1760 46 L1874 46 L1874 160"/>' +
    '<path d="M46 920 L46 1034 L160 1034"/><path d="M1760 1034 L1874 1034 L1874 920"/>' +
    '</g>' +
    '<g fill="#ff2e88">' +
    '<rect x="46" y="46" width="22" height="22"/><rect x="1852" y="46" width="22" height="22"/>' +
    '<rect x="46" y="1012" width="22" height="22"/><rect x="1852" y="1012" width="22" height="22"/>' +
    '</g>' +
    '<g fill="#ffd166" opacity="0.85">' +
    '<rect x="900" y="46" width="20" height="5"/><rect x="1000" y="46" width="20" height="5"/>' +
    '<rect x="900" y="1029" width="20" height="5"/><rect x="1000" y="1029" width="20" height="5"/>' +
    '</g>' +
    '<g fill="#ff2e88" opacity="0.85">' +
    '<rect x="46" y="480" width="8" height="120"/><rect x="1866" y="480" width="8" height="120"/>' +
    '</g>' +
    '</svg>';

  var NEON_EMBLEM_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="260" height="260" viewBox="0 0 260 260">' +
    '<defs>' +
    '<radialGradient id="ne" cx="0.5" cy="0.5" r="0.5">' +
    '<stop offset="0" stop-color="#ff2e88" stop-opacity="0.4"/><stop offset="1" stop-color="#ff2e88" stop-opacity="0"/>' +
    '</radialGradient>' +
    '<linearGradient id="ns" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#ffd166"/><stop offset="1" stop-color="#ff2e88"/></linearGradient>' +
    '<clipPath id="nc"><circle cx="130" cy="130" r="66"/></clipPath>' +
    '</defs>' +
    '<circle cx="130" cy="130" r="122" fill="url(#ne)"/>' +
    '<circle cx="130" cy="130" r="104" fill="#070b2a" fill-opacity="0.65" stroke="#00e5ff" stroke-width="3"/>' +
    '<circle cx="130" cy="130" r="92" fill="none" stroke="#ff2e88" stroke-width="1.5" stroke-dasharray="4 7" opacity="0.85"/>' +
    '<g clip-path="url(#nc)">' +
    '<circle cx="130" cy="130" r="66" fill="url(#ns)"/>' +
    '<g fill="#070b2a" opacity="0.85">' +
    '<rect x="60" y="138" width="140" height="5"/><rect x="60" y="150" width="140" height="6"/>' +
    '<rect x="60" y="164" width="140" height="7"/><rect x="60" y="180" width="140" height="8"/>' +
    '</g>' +
    '</g>' +
    '<path d="M98 196 C 104 176 108 168 112 160 C 110 170 108 184 110 196 Z" fill="#070b2a"/>' +
    '<path d="M112 160 C 96 152 84 156 76 166 C 90 162 102 164 112 168 Z" fill="#070b2a"/>' +
    '<path d="M112 160 C 118 146 130 140 142 142 C 130 148 122 154 118 164 Z" fill="#070b2a"/>' +
    '<path d="M112 160 C 128 154 142 160 150 172 C 138 166 126 166 116 170 Z" fill="#070b2a"/>' +
    '<path d="M62 190 Q 88 180 114 190 T 166 190 T 198 190" fill="none" stroke="#00e5ff" stroke-width="4" stroke-linecap="round"/>' +
    '<path d="M78 204 Q 98 196 118 204 T 158 204" fill="none" stroke="#ff2e88" stroke-width="3" stroke-linecap="round" opacity="0.9"/>' +
    '<g fill="#00e5ff"><circle cx="130" cy="26" r="3"/><circle cx="234" cy="130" r="3"/><circle cx="130" cy="234" r="3"/><circle cx="26" cy="130" r="3"/></g>' +
    '</svg>';

  var THEATER_BACKDROP_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080">' +
    '<defs>' +
    '<radialGradient id="tbg" cx="0.5" cy="0.42" r="0.75">' +
    '<stop offset="0" stop-color="#4a1220"/><stop offset="0.55" stop-color="#26101a"/>' +
    '<stop offset="1" stop-color="#0f060b"/></radialGradient>' +
    '<linearGradient id="tgold" x1="0" y1="0" x2="1" y2="1">' +
    '<stop offset="0" stop-color="#f8e6a8"/><stop offset="0.45" stop-color="#c9a227"/>' +
    '<stop offset="0.75" stop-color="#f1d27a"/><stop offset="1" stop-color="#9f7416"/></linearGradient>' +
    '<linearGradient id="tcurtain" x1="0" y1="0" x2="1" y2="1">' +
    '<stop offset="0" stop-color="#8e1f2f"/><stop offset="0.45" stop-color="#5e1220"/>' +
    '<stop offset="1" stop-color="#2e0812"/></linearGradient>' +
    '<linearGradient id="tcurtain2" x1="1" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#8e1f2f"/><stop offset="0.45" stop-color="#5e1220"/>' +
    '<stop offset="1" stop-color="#2e0812"/></linearGradient>' +
    '<radialGradient id="tglow" cx="0.5" cy="0.5" r="0.5">' +
    '<stop offset="0" stop-color="#ffd98a" stop-opacity="0.55"/><stop offset="0.5" stop-color="#ff9a3d" stop-opacity="0.16"/>' +
    '<stop offset="1" stop-color="#ff9a3d" stop-opacity="0"/></radialGradient>' +
    '<linearGradient id="tfloor" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" stop-color="#2a0d14"/><stop offset="1" stop-color="#0c0408"/></linearGradient>' +
    '</defs>' +
    '<rect width="1920" height="1080" fill="url(#tbg)"/>' +
    '<g fill="none" stroke="#c9a227" opacity="0.1" stroke-width="2">' +
    '<path d="M960 110 L1200 240 L960 370 L720 240 Z"/>' +
    '<path d="M960 160 L1160 270 L960 380 L760 270 Z"/>' +
    '<path d="M480 300 L660 400 L480 500 L300 400 Z"/>' +
    '<path d="M1440 300 L1620 400 L1440 500 L1260 400 Z"/>' +
    '<path d="M960 500 L1200 630 L960 760 L720 630 Z"/>' +
    '</g>' +
    '<g fill="#ffe9b8" opacity="0.75">' +
    '<circle cx="520" cy="240" r="2.5"/><circle cx="700" cy="170" r="2"/><circle cx="1220" cy="190" r="2.4"/>' +
    '<circle cx="1420" cy="280" r="2"/><circle cx="640" cy="420" r="1.8"/><circle cx="1280" cy="400" r="2"/>' +
    '<circle cx="960" cy="130" r="2.2"/>' +
    '</g>' +
    '<rect y="890" width="1920" height="190" fill="url(#tfloor)"/>' +
    '<g stroke="#c9a227" opacity="0.35" stroke-width="2" fill="none">' +
    '<path d="M0 890 L1920 890"/><path d="M0 928 L1920 928"/>' +
    '<path d="M960 928 L400 1080"/><path d="M960 928 L760 1080"/><path d="M960 928 L960 1080"/>' +
    '<path d="M960 928 L1160 1080"/><path d="M960 928 L1520 1080"/>' +
    '</g>' +
    '<path d="M200 920 L200 400 C 200 170 530 96 960 96 C 1390 96 1720 170 1720 400 L1720 920" fill="none" stroke="url(#tgold)" stroke-width="26"/>' +
    '<path d="M236 920 L236 406 C 236 200 550 132 960 132 C 1370 132 1684 200 1684 406 L1684 920" fill="none" stroke="#f5e6c8" stroke-width="2.5" opacity="0.45"/>' +
    '<g fill="#ffe9b8">' +
    '<circle cx="200" cy="700" r="7"/><circle cx="200" cy="560" r="7"/><circle cx="214" cy="420" r="7"/>' +
    '<circle cx="264" cy="292" r="7"/><circle cx="376" cy="208" r="7"/><circle cx="560" cy="158" r="7"/>' +
    '<circle cx="760" cy="130" r="7"/><circle cx="960" cy="120" r="7"/><circle cx="1160" cy="130" r="7"/>' +
    '<circle cx="1360" cy="158" r="7"/><circle cx="1544" cy="208" r="7"/><circle cx="1656" cy="292" r="7"/>' +
    '<circle cx="1706" cy="420" r="7"/><circle cx="1720" cy="560" r="7"/><circle cx="1720" cy="700" r="7"/>' +
    '</g>' +
    '<path d="M0 0 L540 0 C 470 160 420 340 430 520 C 438 680 390 790 330 920 L0 920 Z" fill="url(#tcurtain)"/>' +
    '<path d="M1920 0 L1380 0 C 1450 160 1500 340 1490 520 C 1482 680 1530 790 1590 920 L1920 920 Z" fill="url(#tcurtain2)"/>' +
    '<g fill="none" stroke="#3a0a15" stroke-width="6" opacity="0.6">' +
    '<path d="M120 0 C 150 250 140 520 80 920"/><path d="M260 0 C 280 240 270 520 240 760"/>' +
    '<path d="M400 0 C 390 220 360 480 300 760"/>' +
    '<path d="M1800 0 C 1770 250 1780 520 1840 920"/><path d="M1660 0 C 1640 240 1650 520 1680 760"/>' +
    '<path d="M1520 0 C 1530 220 1560 480 1620 760"/>' +
    '</g>' +
    '<g fill="none" stroke="#c94b5c" stroke-width="3" opacity="0.35">' +
    '<path d="M200 0 C 220 240 210 500 170 840"/><path d="M1720 0 C 1700 240 1710 500 1750 840"/>' +
    '</g>' +
    '<path d="M0 0 L1920 0 L1920 160 C 1820 224 1730 164 1620 196 C 1500 232 1410 172 1300 196 C 1180 226 1090 174 960 206 C 830 174 740 226 620 196 C 510 172 420 232 300 196 C 190 164 100 224 0 160 Z" fill="#260910" stroke="url(#tgold)" stroke-width="4"/>' +
    '<g fill="#c9a227">' +
    '<circle cx="160" cy="186" r="5"/><circle cx="360" cy="206" r="5"/><circle cx="560" cy="200" r="5"/>' +
    '<circle cx="760" cy="202" r="5"/><circle cx="960" cy="204" r="5"/><circle cx="1160" cy="202" r="5"/>' +
    '<circle cx="1360" cy="200" r="5"/><circle cx="1560" cy="206" r="5"/><circle cx="1760" cy="186" r="5"/>' +
    '</g>' +
    '<path d="M0 660 Q 220 700 430 640" fill="none" stroke="url(#tgold)" stroke-width="16" opacity="0.9"/>' +
    '<path d="M1920 660 Q 1700 700 1490 640" fill="none" stroke="url(#tgold)" stroke-width="16" opacity="0.9"/>' +
    '<g fill="#c9a227"><path d="M430 648 L446 648 L456 760 L420 760 Z"/><circle cx="438" cy="652" r="12"/></g>' +
    '<g fill="#c9a227"><path d="M1474 648 L1490 648 L1500 760 L1464 760 Z"/><circle cx="1482" cy="652" r="12"/></g>' +
    '<g>' +
    '<path d="M330 120 L330 210" stroke="#c9a227" stroke-width="2" opacity="0.7"/>' +
    '<circle cx="330" cy="250" r="58" fill="url(#tglow)"/>' +
    '<path d="M304 214 L356 214 L348 286 L312 286 Z" fill="#ffd98a" fill-opacity="0.9" stroke="url(#tgold)" stroke-width="3"/>' +
    '<path d="M314 214 L330 194 L346 214 Z" fill="#c9a227"/>' +
    '<path d="M318 286 L342 286 L338 304 L322 304 Z" fill="#c9a227"/>' +
    '</g>' +
    '<g>' +
    '<path d="M1590 120 L1590 210" stroke="#c9a227" stroke-width="2" opacity="0.7"/>' +
    '<circle cx="1590" cy="250" r="58" fill="url(#tglow)"/>' +
    '<path d="M1564 214 L1616 214 L1608 286 L1572 286 Z" fill="#ffd98a" fill-opacity="0.9" stroke="url(#tgold)" stroke-width="3"/>' +
    '<path d="M1574 214 L1590 194 L1606 214 Z" fill="#c9a227"/>' +
    '<path d="M1578 286 L1602 286 L1598 304 L1582 304 Z" fill="#c9a227"/>' +
    '</g>' +
    '<g>' +
    '<path d="M760 126 L760 176" stroke="#c9a227" stroke-width="2" opacity="0.7"/>' +
    '<circle cx="760" cy="202" r="38" fill="url(#tglow)"/>' +
    '<path d="M744 180 L776 180 L770 224 L750 224 Z" fill="#ffd98a" fill-opacity="0.9" stroke="url(#tgold)" stroke-width="2.5"/>' +
    '<path d="M750 180 L760 166 L770 180 Z" fill="#c9a227"/>' +
    '</g>' +
    '<g>' +
    '<path d="M1160 126 L1160 176" stroke="#c9a227" stroke-width="2" opacity="0.7"/>' +
    '<circle cx="1160" cy="202" r="38" fill="url(#tglow)"/>' +
    '<path d="M1144 180 L1176 180 L1170 224 L1150 224 Z" fill="#ffd98a" fill-opacity="0.9" stroke="url(#tgold)" stroke-width="2.5"/>' +
    '<path d="M1150 180 L1160 166 L1170 180 Z" fill="#c9a227"/>' +
    '</g>' +
    '</svg>';

  var THEATER_ORNAMENT_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080">' +
    '<rect x="44" y="44" width="1832" height="992" fill="none" stroke="#c9a227" stroke-width="2.5" opacity="0.8"/>' +
    '<rect x="64" y="64" width="1792" height="952" fill="none" stroke="#c9a227" stroke-width="1" opacity="0.45"/>' +
    '<g fill="none" stroke="#c9a227" stroke-width="3" opacity="0.85">' +
    '<path d="M44 170 C 44 100 100 44 170 44"/>' +
    '<path d="M44 220 C 92 220 132 190 152 150 C 172 110 212 100 240 122 C 260 140 250 176 218 180 C 194 182 182 160 194 144"/>' +
    '<path d="M1750 44 C 1820 44 1876 100 1876 170"/>' +
    '<path d="M1700 44 C 1700 92 1730 132 1770 152 C 1810 172 1820 212 1798 240 C 1780 260 1744 250 1740 218 C 1738 194 1760 182 1776 194"/>' +
    '<path d="M44 910 C 44 980 100 1036 170 1036"/>' +
    '<path d="M44 860 C 92 860 132 890 152 930 C 172 970 212 980 240 958 C 260 940 250 904 218 900 C 194 898 182 920 194 936"/>' +
    '<path d="M1750 1036 C 1820 1036 1876 980 1876 910"/>' +
    '<path d="M1700 1036 C 1700 988 1730 948 1770 928 C 1810 908 1820 868 1798 840 C 1780 820 1744 830 1740 862 C 1738 886 1760 898 1776 886"/>' +
    '</g>' +
    '<g fill="#f5e6c8" stroke="#c9a227" stroke-width="1.5">' +
    '<path d="M120 104 L128 128 L152 136 L128 144 L120 168 L112 144 L88 136 L112 128 Z"/>' +
    '<path d="M1800 104 L1808 128 L1832 136 L1808 144 L1800 168 L1792 144 L1768 136 L1792 128 Z"/>' +
    '<path d="M120 912 L128 936 L152 944 L128 952 L120 976 L112 952 L88 944 L112 936 Z"/>' +
    '<path d="M1800 912 L1808 936 L1832 944 L1808 952 L1800 976 L1792 952 L1768 944 L1792 936 Z"/>' +
    '</g>' +
    '<g fill="none" stroke="#c9a227" stroke-width="2.5" opacity="0.85">' +
    '<path d="M800 64 Q 960 8 1120 64"/><path d="M840 74 Q 960 30 1080 74"/>' +
    '</g>' +
    '<path d="M960 20 L970 44 L996 54 L970 64 L960 88 L950 64 L924 54 L950 44 Z" fill="#f5e6c8" stroke="#c9a227" stroke-width="2"/>' +
    '<g fill="none" stroke="#c9a227" stroke-width="2" opacity="0.75">' +
    '<path d="M860 1016 Q 960 1058 1060 1016"/>' +
    '</g>' +
    '<g fill="#f5e6c8"><circle cx="960" cy="1038" r="4"/><circle cx="840" cy="1018" r="3"/><circle cx="1080" cy="1018" r="3"/></g>' +
    '<g fill="#c9a227" stroke="#f5e6c8" stroke-width="1">' +
    '<path d="M44 500 L58 514 L44 528 L30 514 Z"/><path d="M1876 500 L1890 514 L1876 528 L1862 514 Z"/>' +
    '</g>' +
    '</svg>';

  var THEATER_LANTERN_SVG =
    '<svg xmlns="http://www.w3.org/2000/svg" width="260" height="260" viewBox="0 0 260 260">' +
    '<defs>' +
    '<radialGradient id="tlg" cx="0.5" cy="0.55" r="0.5">' +
    '<stop offset="0" stop-color="#ffd98a" stop-opacity="0.45"/><stop offset="1" stop-color="#ffd98a" stop-opacity="0"/>' +
    '</radialGradient>' +
    '<linearGradient id="tgold2" x1="0" y1="0" x2="1" y2="1">' +
    '<stop offset="0" stop-color="#f8e6a8"/><stop offset="0.5" stop-color="#c9a227"/><stop offset="1" stop-color="#f1d27a"/>' +
    '</linearGradient>' +
    '</defs>' +
    '<circle cx="130" cy="146" r="114" fill="url(#tlg)"/>' +
    '<circle cx="130" cy="146" r="104" fill="none" stroke="#c9a227" stroke-width="2" opacity="0.75"/>' +
    '<circle cx="130" cy="146" r="92" fill="none" stroke="#f5e6c8" stroke-width="1" stroke-dasharray="2 8" opacity="0.5"/>' +
    '<g stroke="#f8e6a8" stroke-width="2" opacity="0.7">' +
    '<path d="M64 130 L44 122"/><path d="M70 104 L52 90"/><path d="M196 130 L216 122"/>' +
    '<path d="M190 104 L208 90"/><path d="M130 232 L130 248"/>' +
    '</g>' +
    '<circle cx="130" cy="28" r="8" fill="none" stroke="#c9a227" stroke-width="3"/>' +
    '<path d="M130 28 L130 76" stroke="#c9a227" stroke-width="4"/>' +
    '<path d="M112 76 C 112 52 148 52 148 76" fill="none" stroke="#c9a227" stroke-width="3"/>' +
    '<path d="M92 104 L168 104 L150 76 L110 76 Z" fill="url(#tgold2)" stroke="#f8e6a8" stroke-width="2"/>' +
    '<path d="M96 104 L164 104 L176 184 L84 184 Z" fill="#ffd98a" fill-opacity="0.92" stroke="url(#tgold2)" stroke-width="3"/>' +
    '<path d="M130 120 C 144 140 148 154 130 168 C 112 154 116 140 130 120 Z" fill="#e04b3a"/>' +
    '<path d="M130 136 C 137 146 139 153 130 161 C 121 153 123 146 130 136 Z" fill="#fff1c9"/>' +
    '<g stroke="#c9a227" stroke-width="1.5" opacity="0.55"><path d="M118 108 L112 180"/><path d="M142 108 L148 180"/></g>' +
    '<path d="M84 184 L176 184 L164 204 L96 204 Z" fill="url(#tgold2)" stroke="#f8e6a8" stroke-width="2"/>' +
    '<circle cx="130" cy="212" r="6" fill="#c9a227"/>' +
    '</svg>';

  /* --------------------------------------------------------------------- */
  /* Schema-safe item / track / event builders                               */
  /* --------------------------------------------------------------------- */

  function imageAsset(id, name, dataUrl, width, height) {
    return {
      id: id,
      name: name,
      mime: 'image/svg+xml',
      dataUrl: dataUrl,
      width: width,
      height: height
    };
  }

  function baseItem(id, type, name, x, y, width, height, extra) {
    var item = {
      id: id,
      type: type,
      name: name,
      x: x,
      y: y,
      width: width,
      height: height,
      opacity: 1,
      rotation: 0,
      scaleX: 1,
      scaleY: 1,
      hidden: false,
      locked: false
    };
    assign(item, extra);
    return item;
  }

  function textItem(id, name, content, x, y, width, height, style, itemExtra) {
    var s = style || {};
    var text = {
      content: content,
      fontFamily: s.fontFamily || DEFAULT_FONT,
      fontSize: s.fontSize || 48,
      fontWeight: s.fontWeight || 700,
      color: s.color || '#ffffff',
      align: s.align || 'left',
      lineHeight: s.lineHeight !== undefined ? s.lineHeight : 1.2,
      letterSpacing: s.letterSpacing !== undefined ? s.letterSpacing : 0,
      strokeColor: s.strokeColor || '#000000',
      strokeWidth: s.strokeWidth !== undefined ? s.strokeWidth : 0,
      shadowColor: s.shadowColor || '#000000',
      shadowBlur: s.shadowBlur !== undefined ? s.shadowBlur : 0
    };
    return baseItem(id, 'text', name, x, y, width, height, assign({ text: text }, itemExtra || {}));
  }

  function shapeItem(id, name, kind, fill, x, y, width, height, style, itemExtra) {
    var s = style || {};
    var shape = {
      kind: kind,
      fill: fill,
      stroke: s.stroke || '#ffffff',
      strokeWidth: s.strokeWidth !== undefined ? s.strokeWidth : 0,
      radius: s.radius !== undefined ? s.radius : (kind === 'roundRect' ? 24 : 0)
    };
    return baseItem(id, 'shape', name, x, y, width, height, assign({ shape: shape }, itemExtra || {}));
  }

  function imageItem(id, name, assetId, src, x, y, width, height, fit, itemExtra) {
    var linked = typeof assetId === 'string' && assetId !== '';
    var image = {
      assetId: assetId,
      src: linked ? '' : src,
      fit: fit || 'contain'
    };
    return baseItem(id, 'image', name, x, y, width, height, assign({ image: image }, itemExtra || {}));
  }

  function makeTrack(id, itemId, property, keys) {
    var keyPrefix = id.replace(/^trk_/, 'key_');
    return {
      id: id,
      itemId: itemId,
      property: property,
      keys: keys.map(function (entry, index) {
        return {
          id: keyPrefix + '_' + index,
          time: entry[0],
          value: entry[1],
          easing: entry[2] || 'easeInOut'
        };
      })
    };
  }

  function makeCondition(id, source, key, op, value) {
    return { id: id, source: source, key: key, op: op, value: value };
  }

  function makeAction(id, action) {
    action.id = id;
    return action;
  }

  function makeEvent(id, name, triggerType, minBits, conditions, actions) {
    return {
      id: id,
      name: name,
      enabled: true,
      trigger: { type: triggerType, minBits: minBits },
      conditions: conditions,
      actions: actions
    };
  }

  function makeProject(name, images, items, duration, tracks, events) {
    return {
      version: 1,
      meta: {
        name: name,
        width: 1920,
        height: 1080,
        background: 'transparent'
      },
      assets: {
        images: images,
        fonts: []
      },
      items: items,
      timeline: {
        duration: duration,
        loop: true,
        tracks: tracks
      },
      events: events
    };
  }

  /* --------------------------------------------------------------------- */
  /* Preset 1: Aurora Observatory (default, uses SF.landscape)               */
  /* --------------------------------------------------------------------- */

  function buildAurora() {
    var backdropUrl = getLandscape();
    var emblemUrl = cachedUrl('auroraEmblem', AURORA_EMBLEM_SVG);

    var images = [
      imageAsset('img_aurora_backdrop', 'Vermilion Sunset Backdrop', backdropUrl, 1920, 1080),
      imageAsset('img_aurora_emblem', 'Observatory Compass Emblem', emblemUrl, 240, 240)
    ];

    var items = [
      imageItem('itm_aurora_backdrop', 'Vermilion Sunset Backdrop', 'img_aurora_backdrop', backdropUrl,
        0, 0, 1920, 1080, 'cover', { locked: true }),
      shapeItem('itm_aurora_scrim_top', 'Top Scrim', 'rect', '#0d0509',
        0, 0, 1920, 280, {}, { opacity: 0.34 }),
      shapeItem('itm_aurora_scrim_bottom', 'Bottom Scrim', 'rect', '#080306',
        0, 800, 1920, 280, {}, { opacity: 0.6 }),
      shapeItem('itm_aurora_hairline_top', 'Top Hairline', 'rect', '#ffcfc2',
        120, 112, 1680, 2, {}, { opacity: 0.6 }),
      shapeItem('itm_aurora_hairline_bottom', 'Bottom Hairline', 'rect', '#ffcfc2',
        120, 968, 1680, 2, {}, { opacity: 0.5 }),
      shapeItem('itm_aurora_diamond_left', 'Corner Diamond Left', 'diamond', '#ff4d3d',
        100, 104, 16, 16, { stroke: '#ffe4da', strokeWidth: 1 }),
      shapeItem('itm_aurora_diamond_right', 'Corner Diamond Right', 'diamond', '#ff4d3d',
        1804, 104, 16, 16, { stroke: '#ffe4da', strokeWidth: 1 }),
      imageItem('itm_aurora_emblem', 'Observatory Compass Emblem', 'img_aurora_emblem', emblemUrl,
        896, 142, 128, 128, 'contain'),
      textItem('itm_aurora_brand', 'Brand Line', 'AURORA OBSERVATORY',
        360, 292, 1200, 52, {
          fontFamily: DEFAULT_FONT,
          fontSize: 30,
          fontWeight: 700,
          letterSpacing: 18,
          color: '#ffd9cc',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 12
        }),
      shapeItem('itm_aurora_rule_left', 'Accent Rule Left', 'rect', '#ffb8a8',
        790, 382, 136, 2, {}, { opacity: 0.75 }),
      shapeItem('itm_aurora_rule_right', 'Accent Rule Right', 'rect', '#ffb8a8',
        994, 382, 136, 2, {}, { opacity: 0.75 }),
      shapeItem('itm_aurora_accent_diamond', 'Accent Diamond', 'diamond', '#ff4d3d',
        951, 374, 18, 18, { stroke: '#ffd9cc', strokeWidth: 1 }),
      textItem('itm_aurora_title', 'Starting Soon Title', 'STARTING SOON',
        80, 428, 1760, 260, {
          fontFamily: DEFAULT_FONT,
          fontSize: 190,
          fontWeight: 900,
          letterSpacing: 8,
          color: '#fff7ec',
          align: 'center',
          lineHeight: 1.05,
          shadowColor: '#000000',
          shadowBlur: 36
        }),
      textItem('itm_aurora_subtitle', 'Subtitle Line', 'TUNING THE LENSES  /  THE SKY OPENS IN A MOMENT',
        260, 706, 1400, 44, {
          fontFamily: DEFAULT_FONT,
          fontSize: 26,
          fontWeight: 700,
          letterSpacing: 8,
          color: '#ffe7dd',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 10
        }),
      textItem('itm_aurora_footer', 'Footer Line', 'CYCLE 01  -  LIVE FROM THE RIDGE',
        120, 922, 820, 34, {
          fontFamily: DEFAULT_FONT,
          fontSize: 22,
          fontWeight: 700,
          letterSpacing: 5,
          color: '#ffd3c4',
          align: 'left',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 8
        }),
      shapeItem('itm_aurora_alert_card', 'Follower Alert Card', 'roundRect', '#170b10',
        1390, 750, 410, 184, { stroke: '#ff6b57', strokeWidth: 2, radius: 26 }, {
          opacity: 0.94,
          hidden: true
        }),
      shapeItem('itm_aurora_alert_accent', 'Follower Alert Accent', 'roundRect', '#ff4d3d',
        1390, 774, 6, 136, { radius: 3 }, { hidden: true }),
      textItem('itm_aurora_alert_label', 'Follower Alert Label', 'NEW FOLLOWER',
        1424, 778, 340, 30, {
          fontFamily: DEFAULT_FONT,
          fontSize: 20,
          fontWeight: 700,
          letterSpacing: 6,
          color: '#ff8a73',
          align: 'left',
          lineHeight: 1.2
        }, { hidden: true }),
      textItem('itm_aurora_alert_title', 'Follower Alert Title', 'Welcome to the observatory!',
        1424, 820, 350, 40, {
          fontFamily: DEFAULT_FONT,
          fontSize: 27,
          fontWeight: 700,
          color: '#fff4e8',
          align: 'left',
          lineHeight: 1.15
        }, { hidden: true }),
      textItem('itm_aurora_alert_note', 'Follower Alert Note', 'The sky is better with you here.',
        1424, 868, 350, 48, {
          fontFamily: DEFAULT_FONT,
          fontSize: 18,
          fontWeight: 400,
          color: '#ffd9cc',
          align: 'left',
          lineHeight: 1.3
        }, { hidden: true })
    ];

    var tracks = [
      makeTrack('trk_aurora_emblem_opacity', 'itm_aurora_emblem', 'opacity', [
        [0, 0.75, 'easeInOut'], [7500, 1, 'easeInOut'], [15000, 0.75, 'easeInOut'],
        [22500, 1, 'easeInOut'], [30000, 0.75, 'easeInOut']
      ]),
      makeTrack('trk_aurora_emblem_rotation', 'itm_aurora_emblem', 'rotation', [
        [0, 0, 'easeInOut'], [7500, 3.5, 'easeInOut'], [22500, -3.5, 'easeInOut'], [30000, 0, 'easeInOut']
      ]),
      makeTrack('trk_aurora_diamond_rotation', 'itm_aurora_accent_diamond', 'rotation', [
        [0, 0, 'linear'], [15000, 180, 'linear'], [30000, 360, 'linear']
      ])
    ];

    var events = [
      makeEvent('evt_aurora_follow', 'Follower welcome card', 'follow', 1,
        [makeCondition('cnd_aurora_follow_1', 'payload', 'user', 'exists', '')],
        [
          makeAction('act_aurora_follow_1', { type: 'setVar', name: 'followerMode', op: 'set', value: 'welcome' }),
          makeAction('act_aurora_follow_2', { type: 'showFor', itemId: 'itm_aurora_alert_card', durationMs: 8000 }),
          makeAction('act_aurora_follow_3', { type: 'showFor', itemId: 'itm_aurora_alert_accent', durationMs: 8000 }),
          makeAction('act_aurora_follow_4', { type: 'showFor', itemId: 'itm_aurora_alert_label', durationMs: 8000 }),
          makeAction('act_aurora_follow_5', { type: 'showFor', itemId: 'itm_aurora_alert_title', durationMs: 8000 }),
          makeAction('act_aurora_follow_6', { type: 'showFor', itemId: 'itm_aurora_alert_note', durationMs: 8000 })
        ]),
      makeEvent('evt_aurora_sub', 'Subscriber spotlight', 'sub', 1,
        [makeCondition('cnd_aurora_sub_1', 'payload', 'tier', 'gte', '1000')],
        [
          makeAction('act_aurora_sub_1', { type: 'setVar', name: 'spotlight', op: 'set', value: 'on' }),
          makeAction('act_aurora_sub_2', { type: 'animate', itemId: 'itm_aurora_emblem', preset: 'pop', durationMs: 900 })
        ]),
      makeEvent('evt_aurora_bits', 'Constellation pulse', 'bits', 100,
        [makeCondition('cnd_aurora_bits_1', 'payload', 'amount', 'gte', '100')],
        [
          makeAction('act_aurora_bits_1', { type: 'setVar', name: 'skyEnergy', op: 'add', value: '1' }),
          makeAction('act_aurora_bits_2', { type: 'animate', itemId: 'itm_aurora_emblem', preset: 'pulse', durationMs: 800 })
        ])
    ];

    return makeProject('Aurora Observatory', images, items, 30000, tracks, events);
  }

  /* --------------------------------------------------------------------- */
  /* Preset 2: Gilded Greenhouse                                             */
  /* --------------------------------------------------------------------- */

  function buildGreenhouse() {
    var backdropUrl = cachedUrl('greenhouseBackdrop', GREENHOUSE_BACKDROP_SVG);
    var ornamentUrl = cachedUrl('greenhouseOrnament', GREENHOUSE_ORNEMENT_SVG);
    var sealUrl = cachedUrl('greenhouseSeal', GREENHOUSE_SEAL_SVG);

    var images = [
      imageAsset('img_greenhouse_backdrop', 'Glasshouse at Dusk', backdropUrl, 1920, 1080),
      imageAsset('img_greenhouse_ornament', 'Gilded Art Deco Frame', ornamentUrl, 1920, 1080),
      imageAsset('img_greenhouse_seal', 'Botanical Gold Seal', sealUrl, 260, 260)
    ];

    var items = [
      imageItem('itm_greenhouse_backdrop', 'Glasshouse at Dusk', 'img_greenhouse_backdrop', backdropUrl,
        0, 0, 1920, 1080, 'cover', { locked: true }),
      imageItem('itm_greenhouse_ornament', 'Gilded Art Deco Frame', 'img_greenhouse_ornament', ornamentUrl,
        0, 0, 1920, 1080, 'fill', { opacity: 0.92 }),
      imageItem('itm_greenhouse_seal', 'Botanical Gold Seal', 'img_greenhouse_seal', sealUrl,
        888, 110, 144, 144, 'contain'),
      textItem('itm_greenhouse_brand', 'Brand Line', 'THE CONSERVATORY AT DUSK',
        360, 294, 1200, 44, {
          fontFamily: DEFAULT_FONT,
          fontSize: 27,
          fontWeight: 700,
          letterSpacing: 14,
          color: '#f4ecd8',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 12
        }),
      textItem('itm_greenhouse_title', 'Greenhouse Title', 'GILDED GREENHOUSE',
        100, 348, 1720, 180, {
          fontFamily: SERIF_FONT,
          fontSize: 146,
          fontWeight: 700,
          letterSpacing: 4,
          color: '#f4ecd8',
          align: 'center',
          lineHeight: 1.1,
          shadowColor: '#000000',
          shadowBlur: 28
        }),
      shapeItem('itm_greenhouse_rule_left', 'Accent Rule Left', 'rect', '#d4af37',
        760, 552, 140, 2, {}, { opacity: 0.85 }),
      shapeItem('itm_greenhouse_rule_right', 'Accent Rule Right', 'rect', '#d4af37',
        1020, 552, 140, 2, {}, { opacity: 0.85 }),
      shapeItem('itm_greenhouse_diamond', 'Accent Diamond', 'diamond', '#d4af37',
        951, 543, 18, 18, { stroke: '#f8e6b0', strokeWidth: 1 }),
      shapeItem('itm_greenhouse_plaque', 'Starting Soon Plaque', 'roundRect', '#d4af37',
        760, 600, 400, 74, { stroke: '#f8e6b0', strokeWidth: 2, radius: 36 }),
      textItem('itm_greenhouse_plaque_text', 'Plaque Label', 'STARTING SOON',
        760, 618, 400, 38, {
          fontFamily: DEFAULT_FONT,
          fontSize: 25,
          fontWeight: 700,
          letterSpacing: 9,
          color: '#0b2f24',
          align: 'center',
          lineHeight: 1.2
        }),
      textItem('itm_greenhouse_subtitle', 'Subtitle Line', 'Warm light, rare blooms, and good company',
        360, 706, 1200, 44, {
          fontFamily: SERIF_FONT,
          fontSize: 29,
          fontWeight: 400,
          color: '#f8e6b0',
          align: 'center',
          lineHeight: 1.25,
          shadowColor: '#000000',
          shadowBlur: 10
        }),
      textItem('itm_greenhouse_footer', 'Footer Line', 'LIVE FROM THE GLASSHOUSE  /  TAKE A SEAT',
        260, 966, 1400, 30, {
          fontFamily: DEFAULT_FONT,
          fontSize: 19,
          fontWeight: 700,
          letterSpacing: 5,
          color: '#c9a45c',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 8
        }),
      shapeItem('itm_greenhouse_alert_card', 'Follower Alert Card', 'roundRect', '#082018',
        120, 748, 430, 190, { stroke: '#d4af37', strokeWidth: 2, radius: 22 }, {
          opacity: 0.94,
          hidden: true
        }),
      shapeItem('itm_greenhouse_alert_accent', 'Follower Alert Accent', 'roundRect', '#d4af37',
        120, 770, 6, 146, { radius: 3 }, { hidden: true }),
      textItem('itm_greenhouse_alert_label', 'Follower Alert Label', 'NEW FOLLOWER',
        154, 772, 360, 30, {
          fontFamily: DEFAULT_FONT,
          fontSize: 20,
          fontWeight: 700,
          letterSpacing: 6,
          color: '#ffcf70',
          align: 'left',
          lineHeight: 1.2
        }, { hidden: true }),
      textItem('itm_greenhouse_alert_title', 'Follower Alert Title', 'A new guest enters the garden',
        154, 814, 370, 40, {
          fontFamily: SERIF_FONT,
          fontSize: 26,
          fontWeight: 700,
          color: '#f4ecd8',
          align: 'left',
          lineHeight: 1.15
        }, { hidden: true }),
      textItem('itm_greenhouse_alert_note', 'Follower Alert Note', 'Welcome to the glasshouse.',
        154, 862, 360, 44, {
          fontFamily: DEFAULT_FONT,
          fontSize: 19,
          fontWeight: 400,
          color: '#d9e8d9',
          align: 'left',
          lineHeight: 1.3
        }, { hidden: true })
    ];

    var tracks = [
      makeTrack('trk_greenhouse_seal_opacity', 'itm_greenhouse_seal', 'opacity', [
        [0, 0.72, 'easeInOut'], [7500, 1, 'easeInOut'], [15000, 0.72, 'easeInOut'],
        [22500, 1, 'easeInOut'], [30000, 0.72, 'easeInOut']
      ]),
      makeTrack('trk_greenhouse_seal_y', 'itm_greenhouse_seal', 'y', [
        [0, 110, 'easeInOut'], [7500, 102, 'easeInOut'], [15000, 110, 'easeInOut'],
        [22500, 118, 'easeInOut'], [30000, 110, 'easeInOut']
      ]),
      makeTrack('trk_greenhouse_ornament_opacity', 'itm_greenhouse_ornament', 'opacity', [
        [0, 0.82, 'easeInOut'], [15000, 0.98, 'easeInOut'], [30000, 0.82, 'easeInOut']
      ]),
      makeTrack('trk_greenhouse_plaque_scale', 'itm_greenhouse_plaque', 'scaleX', [
        [0, 1, 'easeInOut'], [7500, 1.02, 'easeInOut'], [15000, 1, 'easeInOut'],
        [22500, 1.02, 'easeInOut'], [30000, 1, 'easeInOut']
      ])
    ];

    var events = [
      makeEvent('evt_greenhouse_follow', 'Garden welcome card', 'follow', 1,
        [makeCondition('cnd_greenhouse_follow_1', 'payload', 'user', 'exists', '')],
        [
          makeAction('act_greenhouse_follow_1', { type: 'setVar', name: 'gardenGuest', op: 'set', value: 'arrived' }),
          makeAction('act_greenhouse_follow_2', { type: 'showFor', itemId: 'itm_greenhouse_alert_card', durationMs: 8000 }),
          makeAction('act_greenhouse_follow_3', { type: 'showFor', itemId: 'itm_greenhouse_alert_accent', durationMs: 8000 }),
          makeAction('act_greenhouse_follow_4', { type: 'showFor', itemId: 'itm_greenhouse_alert_label', durationMs: 8000 }),
          makeAction('act_greenhouse_follow_5', { type: 'showFor', itemId: 'itm_greenhouse_alert_title', durationMs: 8000 }),
          makeAction('act_greenhouse_follow_6', { type: 'showFor', itemId: 'itm_greenhouse_alert_note', durationMs: 8000 })
        ]),
      makeEvent('evt_greenhouse_sub', 'Bloom spotlight', 'sub', 1,
        [makeCondition('cnd_greenhouse_sub_1', 'payload', 'tier', 'gte', '1000')],
        [
          makeAction('act_greenhouse_sub_1', { type: 'setVar', name: 'bloomMode', op: 'set', value: 'gold' }),
          makeAction('act_greenhouse_sub_2', { type: 'animate', itemId: 'itm_greenhouse_seal', preset: 'pop', durationMs: 900 })
        ]),
      makeEvent('evt_greenhouse_bits', 'Firefly burst', 'bits', 100,
        [makeCondition('cnd_greenhouse_bits_1', 'payload', 'amount', 'gte', '100')],
        [
          makeAction('act_greenhouse_bits_1', { type: 'setVar', name: 'fireflies', op: 'add', value: '1' }),
          makeAction('act_greenhouse_bits_2', { type: 'animate', itemId: 'itm_greenhouse_seal', preset: 'pulse', durationMs: 800 })
        ])
    ];

    return makeProject('Gilded Greenhouse', images, items, 30000, tracks, events);
  }

  /* --------------------------------------------------------------------- */
  /* Preset 3: Neon Tide                                                     */
  /* --------------------------------------------------------------------- */

  function buildNeonTide() {
    var backdropUrl = cachedUrl('neonBackdrop', NEON_BACKDROP_SVG);
    var ornamentUrl = cachedUrl('neonOrnament', NEON_ORNAMENT_SVG);
    var emblemUrl = cachedUrl('neonEmblem', NEON_EMBLEM_SVG);

    var images = [
      imageAsset('img_neon_backdrop', 'Synthwave Tide at Dusk', backdropUrl, 1920, 1080),
      imageAsset('img_neon_ornament', 'Neon Chrome Frame', ornamentUrl, 1920, 1080),
      imageAsset('img_neon_emblem', 'Retro Sun Crest', emblemUrl, 260, 260)
    ];

    var items = [
      imageItem('itm_neon_backdrop', 'Synthwave Tide at Dusk', 'img_neon_backdrop', backdropUrl,
        0, 0, 1920, 1080, 'cover', { locked: true }),
      imageItem('itm_neon_ornament', 'Neon Chrome Frame', 'img_neon_ornament', ornamentUrl,
        0, 0, 1920, 1080, 'fill', { opacity: 0.9 }),
      imageItem('itm_neon_emblem', 'Retro Sun Crest', 'img_neon_emblem', emblemUrl,
        892, 112, 136, 136, 'contain'),
      textItem('itm_neon_brand', 'Brand Line', 'HIGH TIDE FREQUENCY  //  SYNTHWAVE RADIO',
        260, 282, 1400, 40, {
          fontFamily: MONO_FONT,
          fontSize: 24,
          fontWeight: 700,
          letterSpacing: 10,
          color: '#00e5ff',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 12
        }),
      textItem('itm_neon_title', 'Neon Title', 'NEON TIDE',
        80, 334, 1760, 250, {
          fontFamily: DEFAULT_FONT,
          fontSize: 202,
          fontWeight: 900,
          letterSpacing: 18,
          color: '#ffeaf4',
          align: 'center',
          lineHeight: 1.05,
          strokeColor: '#00e5ff',
          strokeWidth: 2,
          shadowColor: '#ff2e88',
          shadowBlur: 38
        }),
      shapeItem('itm_neon_badge', 'Starting Soon Badge', 'roundRect', '#0b0f33',
        720, 600, 480, 66, { stroke: '#00e5ff', strokeWidth: 2, radius: 33 }, { opacity: 0.9 }),
      textItem('itm_neon_badge_text', 'Badge Label', 'STARTING SOON',
        720, 616, 480, 36, {
          fontFamily: MONO_FONT,
          fontSize: 25,
          fontWeight: 700,
          letterSpacing: 10,
          color: '#00e5ff',
          align: 'center',
          lineHeight: 1.2
        }),
      shapeItem('itm_neon_underline', 'Wave Underline', 'rect', '#ff2e88',
        860, 680, 200, 3, {}, { opacity: 0.85 }),
      textItem('itm_neon_subtitle', 'Subtitle Line', 'CRUISING THE SYNTH WAVES  /  STREAM LIVE SHORTLY',
        260, 706, 1400, 40, {
          fontFamily: MONO_FONT,
          fontSize: 23,
          fontWeight: 700,
          letterSpacing: 5,
          color: '#ffd166',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 10
        }),
      textItem('itm_neon_footer_left', 'Footer Left', 'CH 88.4 FM',
        120, 948, 420, 28, {
          fontFamily: MONO_FONT,
          fontSize: 19,
          fontWeight: 700,
          letterSpacing: 5,
          color: '#ff7ab8',
          align: 'left',
          lineHeight: 1.2
        }),
      textItem('itm_neon_footer_right', 'Footer Right', 'EST. 1986',
        1380, 948, 420, 28, {
          fontFamily: MONO_FONT,
          fontSize: 19,
          fontWeight: 700,
          letterSpacing: 5,
          color: '#ff7ab8',
          align: 'right',
          lineHeight: 1.2
        }),
      shapeItem('itm_neon_alert_card', 'Follower Alert Card', 'roundRect', '#090b2c',
        1370, 730, 440, 190, { stroke: '#ff2e88', strokeWidth: 2, radius: 18 }, {
          opacity: 0.94,
          hidden: true
        }),
      shapeItem('itm_neon_alert_accent', 'Follower Alert Accent', 'roundRect', '#00e5ff',
        1370, 750, 6, 150, { radius: 3 }, { hidden: true }),
      textItem('itm_neon_alert_label', 'Follower Alert Label', 'NEW FOLLOWER',
        1402, 752, 380, 28, {
          fontFamily: MONO_FONT,
          fontSize: 19,
          fontWeight: 700,
          letterSpacing: 6,
          color: '#00e5ff',
          align: 'left',
          lineHeight: 1.2
        }, { hidden: true }),
      textItem('itm_neon_alert_title', 'Follower Alert Title', 'Welcome aboard, night rider',
        1402, 794, 390, 40, {
          fontFamily: DEFAULT_FONT,
          fontSize: 25,
          fontWeight: 700,
          color: '#ffeaf4',
          align: 'left',
          lineHeight: 1.15
        }, { hidden: true }),
      textItem('itm_neon_alert_note', 'Follower Alert Note', 'Neon mode engaged.',
        1402, 842, 370, 40, {
          fontFamily: MONO_FONT,
          fontSize: 18,
          fontWeight: 400,
          color: '#a9c7ff',
          align: 'left',
          lineHeight: 1.3
        }, { hidden: true })
    ];

    var tracks = [
      makeTrack('trk_neon_emblem_rotation', 'itm_neon_emblem', 'rotation', [
        [0, 0, 'linear'], [30000, 360, 'linear']
      ]),
      makeTrack('trk_neon_title_scale_x', 'itm_neon_title', 'scaleX', [
        [0, 1, 'easeInOut'], [7500, 1.025, 'easeInOut'], [15000, 1, 'easeInOut'],
        [22500, 1.025, 'easeInOut'], [30000, 1, 'easeInOut']
      ]),
      makeTrack('trk_neon_title_scale_y', 'itm_neon_title', 'scaleY', [
        [0, 1, 'easeInOut'], [7500, 1.025, 'easeInOut'], [15000, 1, 'easeInOut'],
        [22500, 1.025, 'easeInOut'], [30000, 1, 'easeInOut']
      ]),
      makeTrack('trk_neon_ornament_opacity', 'itm_neon_ornament', 'opacity', [
        [0, 0.78, 'easeInOut'], [15000, 0.95, 'easeInOut'], [30000, 0.78, 'easeInOut']
      ])
    ];

    var events = [
      makeEvent('evt_neon_follow', 'Tide welcome card', 'follow', 1,
        [makeCondition('cnd_neon_follow_1', 'payload', 'user', 'exists', '')],
        [
          makeAction('act_neon_follow_1', { type: 'setVar', name: 'tideCrew', op: 'set', value: 'arrived' }),
          makeAction('act_neon_follow_2', { type: 'showFor', itemId: 'itm_neon_alert_card', durationMs: 8000 }),
          makeAction('act_neon_follow_3', { type: 'showFor', itemId: 'itm_neon_alert_accent', durationMs: 8000 }),
          makeAction('act_neon_follow_4', { type: 'showFor', itemId: 'itm_neon_alert_label', durationMs: 8000 }),
          makeAction('act_neon_follow_5', { type: 'showFor', itemId: 'itm_neon_alert_title', durationMs: 8000 }),
          makeAction('act_neon_follow_6', { type: 'showFor', itemId: 'itm_neon_alert_note', durationMs: 8000 })
        ]),
      makeEvent('evt_neon_sub', 'Synth boost', 'sub', 1,
        [makeCondition('cnd_neon_sub_1', 'payload', 'tier', 'gte', '1000')],
        [
          makeAction('act_neon_sub_1', { type: 'setVar', name: 'boost', op: 'set', value: 'engaged' }),
          makeAction('act_neon_sub_2', { type: 'animate', itemId: 'itm_neon_emblem', preset: 'pop', durationMs: 900 })
        ]),
      makeEvent('evt_neon_bits', 'Solar flare', 'bits', 100,
        [makeCondition('cnd_neon_bits_1', 'payload', 'amount', 'gte', '100')],
        [
          makeAction('act_neon_bits_1', { type: 'setVar', name: 'solarFlare', op: 'add', value: '1' }),
          makeAction('act_neon_bits_2', { type: 'animate', itemId: 'itm_neon_title', preset: 'pulse', durationMs: 750 })
        ])
    ];

    return makeProject('Neon Tide', images, items, 30000, tracks, events);
  }

  /* --------------------------------------------------------------------- */
  /* Preset 4: Lantern Theater                                               */
  /* --------------------------------------------------------------------- */

  function buildLanternTheater() {
    var backdropUrl = cachedUrl('theaterBackdrop', THEATER_BACKDROP_SVG);
    var ornamentUrl = cachedUrl('theaterOrnament', THEATER_ORNAMENT_SVG);
    var emblemUrl = cachedUrl('theaterLantern', THEATER_LANTERN_SVG);

    var images = [
      imageAsset('img_theater_backdrop', 'Velvet Curtain Stage', backdropUrl, 1920, 1080),
      imageAsset('img_theater_ornament', 'Gold Theater Flourishes', ornamentUrl, 1920, 1080),
      imageAsset('img_theater_lantern', 'Hanging Lantern Crest', emblemUrl, 260, 260)
    ];

    var items = [
      imageItem('itm_theater_backdrop', 'Velvet Curtain Stage', 'img_theater_backdrop', backdropUrl,
        0, 0, 1920, 1080, 'cover', { locked: true }),
      imageItem('itm_theater_ornament', 'Gold Theater Flourishes', 'img_theater_ornament', ornamentUrl,
        0, 0, 1920, 1080, 'fill', { opacity: 0.92 }),
      imageItem('itm_theater_lantern', 'Hanging Lantern Crest', 'img_theater_lantern', emblemUrl,
        900, 108, 120, 120, 'contain'),
      textItem('itm_theater_brand', 'Brand Line', 'TONIGHT AT THE LANTERN THEATER',
        300, 276, 1320, 40, {
          fontFamily: SERIF_FONT,
          fontSize: 26,
          fontWeight: 700,
          letterSpacing: 10,
          color: '#f5e6c8',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 12
        }),
      textItem('itm_theater_title', 'Theater Title', 'CURTAIN UP',
        100, 336, 1720, 240, {
          fontFamily: SERIF_FONT,
          fontSize: 196,
          fontWeight: 700,
          letterSpacing: 6,
          color: '#f5e6c8',
          align: 'center',
          lineHeight: 1.05,
          shadowColor: '#000000',
          shadowBlur: 34
        }),
      shapeItem('itm_theater_rule_left', 'Accent Rule Left', 'rect', '#c9a227',
        760, 590, 146, 2, {}, { opacity: 0.85 }),
      shapeItem('itm_theater_rule_right', 'Accent Rule Right', 'rect', '#c9a227',
        1014, 590, 146, 2, {}, { opacity: 0.85 }),
      shapeItem('itm_theater_diamond', 'Accent Diamond', 'diamond', '#c9a227',
        951, 581, 18, 18, { stroke: '#f5e6c8', strokeWidth: 1 }),
      shapeItem('itm_theater_plaque', 'Starting Soon Marquee', 'roundRect', '#c9a227',
        700, 622, 520, 78, { stroke: '#f5e6c8', strokeWidth: 2, radius: 10 }),
      textItem('itm_theater_plaque_text', 'Marquee Label', 'STARTING SOON',
        700, 640, 520, 42, {
          fontFamily: DEFAULT_FONT,
          fontSize: 28,
          fontWeight: 700,
          letterSpacing: 12,
          color: '#1a0b12',
          align: 'center',
          lineHeight: 1.2
        }),
      textItem('itm_theater_subtitle', 'Subtitle Line', 'Find your seat. The house lights dim in a moment.',
        360, 730, 1200, 44, {
          fontFamily: SERIF_FONT,
          fontSize: 29,
          fontWeight: 400,
          color: '#f5e6c8',
          align: 'center',
          lineHeight: 1.25,
          shadowColor: '#000000',
          shadowBlur: 10
        }),
      textItem('itm_theater_footer', 'Footer Line', 'LIVE PERFORMANCE  -  ONE NIGHT ONLY',
        260, 968, 1400, 30, {
          fontFamily: DEFAULT_FONT,
          fontSize: 19,
          fontWeight: 700,
          letterSpacing: 5,
          color: '#c9a227',
          align: 'center',
          lineHeight: 1.2,
          shadowColor: '#000000',
          shadowBlur: 8
        }),
      shapeItem('itm_theater_alert_card', 'Follower Alert Card', 'roundRect', '#2a0d16',
        1280, 726, 500, 196, { stroke: '#c9a227', strokeWidth: 2, radius: 14 }, {
          opacity: 0.95,
          hidden: true
        }),
      shapeItem('itm_theater_alert_accent', 'Follower Alert Accent', 'roundRect', '#e04b3a',
        1280, 748, 6, 152, { radius: 3 }, { hidden: true }),
      textItem('itm_theater_alert_label', 'Follower Alert Label', 'NEW FOLLOWER',
        1314, 748, 420, 28, {
          fontFamily: DEFAULT_FONT,
          fontSize: 19,
          fontWeight: 700,
          letterSpacing: 6,
          color: '#c9a227',
          align: 'left',
          lineHeight: 1.2
        }, { hidden: true }),
      textItem('itm_theater_alert_title', 'Follower Alert Title', 'A new patron takes a seat',
        1314, 790, 430, 40, {
          fontFamily: SERIF_FONT,
          fontSize: 27,
          fontWeight: 700,
          color: '#f5e6c8',
          align: 'left',
          lineHeight: 1.15
        }, { hidden: true }),
      textItem('itm_theater_alert_note', 'Follower Alert Note', 'Welcome to the matinee.',
        1314, 838, 420, 40, {
          fontFamily: SERIF_FONT,
          fontSize: 19,
          fontWeight: 400,
          color: '#e8c9b0',
          align: 'left',
          lineHeight: 1.3
        }, { hidden: true })
    ];

    var tracks = [
      makeTrack('trk_theater_lantern_rotation', 'itm_theater_lantern', 'rotation', [
        [0, -3, 'easeInOut'], [7500, 3, 'easeInOut'], [15000, -3, 'easeInOut'],
        [22500, 3, 'easeInOut'], [30000, -3, 'easeInOut']
      ]),
      makeTrack('trk_theater_lantern_opacity', 'itm_theater_lantern', 'opacity', [
        [0, 0.78, 'easeInOut'], [7500, 1, 'easeInOut'], [15000, 0.78, 'easeInOut'],
        [22500, 1, 'easeInOut'], [30000, 0.78, 'easeInOut']
      ]),
      makeTrack('trk_theater_plaque_scale', 'itm_theater_plaque', 'scaleX', [
        [0, 1, 'easeInOut'], [7500, 1.03, 'easeInOut'], [15000, 1, 'easeInOut'],
        [22500, 1.03, 'easeInOut'], [30000, 1, 'easeInOut']
      ])
    ];

    var events = [
      makeEvent('evt_theater_follow', 'Patron welcome card', 'follow', 1,
        [makeCondition('cnd_theater_follow_1', 'payload', 'user', 'exists', '')],
        [
          makeAction('act_theater_follow_1', { type: 'setVar', name: 'newPatron', op: 'set', value: 'seated' }),
          makeAction('act_theater_follow_2', { type: 'showFor', itemId: 'itm_theater_alert_card', durationMs: 8000 }),
          makeAction('act_theater_follow_3', { type: 'showFor', itemId: 'itm_theater_alert_accent', durationMs: 8000 }),
          makeAction('act_theater_follow_4', { type: 'showFor', itemId: 'itm_theater_alert_label', durationMs: 8000 }),
          makeAction('act_theater_follow_5', { type: 'showFor', itemId: 'itm_theater_alert_title', durationMs: 8000 }),
          makeAction('act_theater_follow_6', { type: 'showFor', itemId: 'itm_theater_alert_note', durationMs: 8000 })
        ]),
      makeEvent('evt_theater_sub', 'Standing ovation', 'sub', 1,
        [makeCondition('cnd_theater_sub_1', 'payload', 'tier', 'gte', '1000')],
        [
          makeAction('act_theater_sub_1', { type: 'setVar', name: 'ovation', op: 'set', value: 'raised' }),
          makeAction('act_theater_sub_2', { type: 'animate', itemId: 'itm_theater_lantern', preset: 'pop', durationMs: 900 })
        ]),
      makeEvent('evt_theater_bits', 'Applause burst', 'bits', 100,
        [makeCondition('cnd_theater_bits_1', 'payload', 'amount', 'gte', '100')],
        [
          makeAction('act_theater_bits_1', { type: 'setVar', name: 'applause', op: 'add', value: '1' }),
          makeAction('act_theater_bits_2', { type: 'animate', itemId: 'itm_theater_lantern', preset: 'pulse', durationMs: 800 })
        ])
    ];

    return makeProject('Lantern Theater', images, items, 30000, tracks, events);
  }

  /* --------------------------------------------------------------------- */
  /* Template registry and public API                                        */
  /* --------------------------------------------------------------------- */

  var DEFS = {
    'aurora-observatory': {
      id: 'aurora-observatory',
      name: 'Aurora Observatory',
      description: 'Neon vermilion sunset over a mountain lake with editorial starting-soon typography and a follower welcome card.',
      swatch: ['#12060a', '#5b1436', '#ff4d3d', '#ffd9cc', '#fff7ec'],
      build: buildAurora,
      thumb: function () { return getLandscape(); }
    },
    'gilded-greenhouse': {
      id: 'gilded-greenhouse',
      name: 'Gilded Greenhouse',
      description: 'Emerald glasshouse at dusk with gold art-deco framing, botanical vines and a gilded starting-soon plaque.',
      swatch: ['#04140f', '#0b3025', '#d4af37', '#f4ecd8', '#3fa477'],
      build: buildGreenhouse,
      thumb: function () { return cachedUrl('greenhouseBackdrop', GREENHOUSE_BACKDROP_SVG); }
    },
    'neon-tide': {
      id: 'neon-tide',
      name: 'Neon Tide',
      description: 'Synthwave sun, palm silhouettes and neon waves framed in cyan and magenta with a retro broadcast crest.',
      swatch: ['#05051c', '#5b1a78', '#ff2e88', '#00e5ff', '#ffd166'],
      build: buildNeonTide,
      thumb: function () { return cachedUrl('neonBackdrop', NEON_BACKDROP_SVG); }
    },
    'lantern-theater': {
      id: 'lantern-theater',
      name: 'Lantern Theater',
      description: 'Velvet burgundy curtains, golden proscenium and glowing lanterns for a classic marquee starting-soon scene.',
      swatch: ['#1a0b12', '#4a1220', '#c9a227', '#f5e6c8', '#e04b3a'],
      build: buildLanternTheater,
      thumb: function () { return cachedUrl('theaterBackdrop', THEATER_BACKDROP_SVG); }
    }
  };

  var ORDER = ['aurora-observatory', 'gilded-greenhouse', 'neon-tide', 'lantern-theater'];

  function list() {
    return ORDER.map(function (id) {
      var def = DEFS[id];
      return {
        id: def.id,
        name: def.name,
        description: def.description,
        swatch: def.swatch.slice()
      };
    });
  }

  function createDefault() {
    return clone(buildAurora());
  }

  function getDef(id) {
    var resolved = id === undefined || id === null || id === '' ? DEFAULT_ID : id;
    var def = Object.prototype.hasOwnProperty.call(DEFS, resolved) ? DEFS[resolved] : null;
    if (!def) throw new Error('Unknown template: ' + resolved);
    return def;
  }

  function applyProject(id, history) {
    var def = getDef(id);
    var project = clone(def.build());
    if (!SF.store || typeof SF.store.replaceProject !== 'function') {
      throw new Error('Store is not ready');
    }
    SF.store.replaceProject(project, {
      label: 'Apply template: ' + def.name,
      source: 'templates',
      history: history
    });
    if (typeof SF.store.setSelection === 'function') SF.store.setSelection([], 'replace');
    return clone(project);
  }

  function apply(id) {
    return applyProject(id === undefined ? DEFAULT_ID : id, true);
  }

  function getMount() {
    if (SF.util && typeof SF.util.$ === 'function') {
      var found = SF.util.$('#sf-template-list');
      if (found) return found;
    }
    return typeof document !== 'undefined' ? document.getElementById('sf-template-list') : null;
  }

  function renderCards(mount) {
    while (mount.firstChild) mount.removeChild(mount.firstChild);

    list().forEach(function (meta) {
      var def = DEFS[meta.id];
      var card = document.createElement('article');
      card.className = 'sf-template-card';
      card.setAttribute('data-template-id', meta.id);

      var img = document.createElement('img');
      img.className = 'sf-thumb';
      img.src = def.thumb();
      img.alt = meta.name + ' template artwork';

      var body = document.createElement('div');
      body.className = 'sf-template-body';

      var name = document.createElement('h3');
      name.className = 'sf-template-name';
      name.textContent = meta.name;

      var desc = document.createElement('p');
      desc.className = 'sf-template-note';
      desc.textContent = meta.description;

      var button = document.createElement('button');
      button.type = 'button';
      button.className = 'sf-btn primary';
      button.setAttribute('data-template-action', 'apply');
      button.textContent = 'Apply template';
      button.setAttribute('aria-label', 'Apply ' + meta.name + ' template');

      body.appendChild(name);
      body.appendChild(desc);
      body.appendChild(button);
      card.appendChild(img);
      card.appendChild(body);
      mount.appendChild(card);
    });
  }

  function onMountClick(event) {
    var target = event.target;
    if (!target || typeof target.closest !== 'function') return;
    var button = target.closest('[data-template-action="apply"]');
    if (!button) return;
    var card = button.closest('.sf-template-card');
    if (!card) return;

    var id = card.getAttribute('data-template-id');
    if (!id) return;
    event.preventDefault();

    var def;
    try {
      def = getDef(id);
    } catch (error) {
      if (SF.bus && typeof SF.bus.emit === 'function') {
        SF.bus.emit('toast', { message: error.message || 'Template not found', kind: 'error' });
      }
      return;
    }

    var confirmed = window.confirm(
      'Replace the current project with "' + def.name + '"? This can be undone with Undo.'
    );
    if (!confirmed) return;

    try {
      applyProject(id, true);
      if (SF.bus && typeof SF.bus.emit === 'function') {
        SF.bus.emit('toast', { message: def.name + ' template applied', kind: 'ok' });
      }
    } catch (error) {
      if (SF.bus && typeof SF.bus.emit === 'function') {
        SF.bus.emit('toast', {
          message: error && error.message ? error.message : 'Could not apply template',
          kind: 'error'
        });
      }
    }
  }

  function init() {
    var mount = getMount();
    if (mount) {
      renderCards(mount);
      if (boundMount !== mount) {
        mount.addEventListener('click', onMountClick);
        boundMount = mount;
      }
    }

    if (SF.store && typeof SF.store.isFresh === 'function' && SF.store.isFresh()) {
      applyProject(DEFAULT_ID, false);
    }
  }

  var api = {
    list: list,
    createDefault: createDefault,
    apply: apply,
    init: init
  };

  SF.templates = api;
  if (!SF.modules) SF.modules = {};
  SF.modules.templates = { init: init };
})();
