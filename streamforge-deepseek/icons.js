/* StreamForge DeepSeek - inline outline icon set */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};

  var ICONS = {
    logo: '<path d="M17 4.5H8.5L5.5 7.5v2.5l3 3h7l3 3v2.5l-3 3H7"/><path d="M18.5 2.5l1.2 1.2-1.2 1.2-1.2-1.2z"/>',
    add: '<path d="M12 5v14M5 12h14"/>',
    close: '<path d="M6 6l12 12M18 6L6 18"/>',
    undo: '<path d="M9 5L4 10l5 5"/><path d="M4 10h11a5 5 0 0 1 5 5v4"/>',
    redo: '<path d="M15 5l5 5-5 5"/><path d="M20 10H9a5 5 0 0 0-5 5v4"/>',
    upload: '<path d="M12 16V4M7 9l5-5 5 5"/><path d="M4 16v3a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-3"/>',
    download: '<path d="M12 4v12M7 11l5 5 5-5"/><path d="M4 16v3a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-3"/>',
    export: '<path d="M14 4h6v6M20 4l-9 9"/><path d="M19 13v5a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1h5"/>',
    settings: '<path d="M20.7 9.8v4.4l-2.4.4-1.4 2 1.3 2-3.1 3.1-2-1.4-2 1.4-3.1-3.1 1.4-2-1.4-2-2.4-.4V9.8l2.4-.4 1.4-2-1.4-2 3.1-3.1 2 1.4 2-1.4 3.1 3.1-1.3 2 1.4 2z"/><circle cx="12" cy="12" r="3.2"/>',
    layers: '<path d="M12 3l9 5-9 5-9-5 9-5z"/><path d="M3 12l9 5 9-5"/><path d="M3 16l9 5 9-5"/>',
    templates: '<rect x="3.5" y="3.5" width="17" height="17" rx="2"/><path d="M3.5 9h17M9.5 9v11.5"/>',
    image: '<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="8.5" cy="9.5" r="1.5"/><path d="M21 15l-4.5-4.5L6 20"/>',
    text: '<path d="M5 6V4.5h14V6M12 4.5v15M8.5 19.5h7"/>',
    shape: '<rect x="3.5" y="3.5" width="10" height="10" rx="1.5"/><circle cx="15" cy="15" r="5.5"/>',
    rect: '<rect x="3.5" y="5.5" width="17" height="13" rx="1.5"/>',
    circle: '<circle cx="12" cy="12" r="8.5"/>',
    font: '<path d="M5 19L11.3 4.5h1.4L19 19M7.5 14h9M4 19h3M17 19h3"/>',
    assets: '<path d="M12 3l8 4.5v9L12 21l-8-4.5v-9L12 3z"/><path d="M4 7.5l8 4.5 8-4.5M12 12v9M8 5.25l8 4.5"/>',
    lock: '<rect x="4.5" y="10" width="15" height="10" rx="2"/><path d="M8 10V7.5a4 4 0 0 1 8 0V10"/><circle cx="12" cy="15" r="1.2"/>',
    unlock: '<rect x="4.5" y="10" width="15" height="10" rx="2"/><path d="M8 10V7.5a4 4 0 0 1 7.4-2"/><circle cx="12" cy="15" r="1.2"/>',
    eye: '<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z"/><circle cx="12" cy="12" r="2.8"/>',
    hidden: '<path d="M3 3l18 18"/><path d="M10.6 6.1A9.8 9.8 0 0 1 12 6c6 0 9.5 6 9.5 6a16 16 0 0 1-3.2 3.9M6.2 7.9A16 16 0 0 0 2.5 12s3.5 6 9.5 6c1.3 0 2.5-.3 3.6-.7"/><path d="M9.9 9.9a3 3 0 0 0 4.2 4.2"/>',
    up: '<path d="M12 19V5M6 11l6-6 6 6"/>',
    down: '<path d="M12 5v14M6 13l6 6 6-6"/>',
    left: '<path d="M19 12H5M11 6l-6 6 6 6"/>',
    right: '<path d="M5 12h14M13 6l6 6-6 6"/>',
    duplicate: '<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/>',
    trash: '<path d="M4 7h16M9 7V4.5h6V7M6.5 7l1 13h9l1-13M10 11v5.5M14 11v5.5"/>',
    play: '<path d="M7 4.5l12 7.5-12 7.5V4.5z"/>',
    pause: '<path d="M8 4.5v15M16 4.5v15"/>',
    stop: '<rect x="5.5" y="5.5" width="13" height="13" rx="1.5"/>',
    loop: '<path d="M17 2.5l3.5 3.5L17 9.5"/><path d="M3.5 11V9a3 3 0 0 1 3-3h14"/><path d="M7 21.5L3.5 18 7 14.5"/><path d="M20.5 13v2a3 3 0 0 1-3 3h-14"/>',
    keyframe: '<path d="M12 3.5L20 12l-8 8.5L4 12l8-8.5z"/><path d="M12 9l3 3-3 3-3-3 3-3z"/>',
    timeline: '<path d="M4 6h8M15 6h5M4 12h3M10 12h10M4 18h10M17 18h3"/>',
    bolt: '<path d="M13 2.5L4.5 13.5H11L10 21.5l8.5-11H12l1-8z"/>',
    events: '<rect x="3.5" y="5" width="17" height="15.5" rx="2"/><path d="M3.5 9.5h17M8 3v4M16 3v4"/><circle cx="12" cy="15" r="2"/>',
    rules: '<path d="M4 6h10M18 6h2M4 12h2M10 12h10M4 18h8M16 18h4"/><circle cx="16" cy="6" r="2"/><circle cx="8" cy="12" r="2"/><circle cx="14" cy="18" r="2"/>',
    fit: '<path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5"/><rect x="9" y="9" width="6" height="6" rx="1"/>',
    zoomIn: '<circle cx="10.5" cy="10.5" r="6.5"/><path d="M15.3 15.3L21 21M10.5 7.5v6M7.5 10.5h6"/>',
    zoomOut: '<circle cx="10.5" cy="10.5" r="6.5"/><path d="M15.3 15.3L21 21M7.5 10.5h6"/>',
    snap: '<path d="M5 4.5h5v8a2 2 0 0 0 4 0v-8h5v8a7 7 0 0 1-14 0v-8z"/><path d="M5 9h5M14 9h5"/>',
    grid: '<rect x="3.5" y="3.5" width="17" height="17" rx="1.5"/><path d="M3.5 9.2h17M3.5 14.8h17M9.2 3.5v17M14.8 3.5v17"/>',
    sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2.5v2.5M12 19v2.5M2.5 12H5M19 12h2.5M5.3 5.3l1.8 1.8M16.9 16.9l1.8 1.8M18.7 5.3l-1.8 1.8M7.1 16.9l-1.8 1.8"/>',
    moon: '<path d="M20.5 14.2A9 9 0 1 1 9.8 3.5a7 7 0 0 0 10.7 10.7z"/>',
    check: '<path d="M5 12.5l4.5 4.5L19 6.5"/>',
    chevronDown: '<path d="M6 9l6 6 6-6"/>',
    more: '<path d="M5 12h.01M12 12h.01M19 12h.01" stroke-width="2.4"/>',
    move: '<path d="M12 3v18M3 12h18M9 6l3-3 3 3M9 18l3 3 3-3M6 9l-3 3 3 3M18 9l3 3-3 3"/>',
    rotate: '<path d="M20.5 12a8.5 8.5 0 1 1-2.49-6.01"/><path d="M18 2.75V6h-3.25"/>',
    alignLeft: '<path d="M4 3.5v17M8 7h12M8 12h8M8 17h10"/>',
    alignCenter: '<path d="M12 3.5v17M6 7h12M8 12h8M5 17h14"/>',
    alignRight: '<path d="M20 3.5v17M4 7h12M8 12h8M6 17h10"/>',
    save: '<path d="M6 4h9.5L19.5 8v11a1 1 0 0 1-1 1h-13a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1z"/><path d="M8 4v5h7V4M8 20v-6h8v6"/>',
    open: '<path d="M3.5 8V6.5A1.5 1.5 0 0 1 5 5h4l2 2.5h6A1.5 1.5 0 0 1 18.5 9v1"/><path d="M3.5 9h16.8a1 1 0 0 1 .95 1.3l-2.2 8a1.5 1.5 0 0 1-1.45 1.1H5A1.5 1.5 0 0 1 3.5 18V9z"/>',
    menu: '<path d="M4 7h16M4 12h16M4 17h16"/>',
    edit: '<path d="M4 20l1-4.5L16.5 4a2.1 2.1 0 0 1 3 3L8 18.5 4 20z"/><path d="M14.5 6l3.5 3.5"/>',
    help: '<circle cx="12" cy="12" r="9"/><path d="M9.3 9.2a2.8 2.8 0 1 1 4.1 2.5c-.9.5-1.4 1.1-1.4 2.1"/><path d="M12 17.2h.01" stroke-width="2.4"/>'
  };

  function icon(name, size) {
    if (size === undefined) size = 18;
    if (typeof size !== 'number' || !isFinite(size) || size <= 0) size = 18;
    var body = Object.prototype.hasOwnProperty.call(ICONS, name) ? ICONS[name] : ICONS.help;
    return '<svg xmlns="http://www.w3.org/2000/svg" width="' + size + '" height="' + size +
      '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" ' +
      'stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">' +
      body + '</svg>';
  }

  SF.icon = icon;
})();
