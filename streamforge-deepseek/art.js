(function () {
  'use strict';

  var root = typeof window !== 'undefined' ? window : globalThis;
  var SF = root.SF || (root.SF = {});

  var W = 1920, H = 1080, HZ = 716;
  var SX = 1392, SY = 492, MX = 440, MY = 156;
  var B64 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=';

  function base64(s) {
    var out = '', i = 0, n = s.length;
    while (i < n) {
      var c1 = s.charCodeAt(i++);
      var c2 = i < n ? s.charCodeAt(i++) : NaN;
      var c3 = i < n ? s.charCodeAt(i++) : NaN;
      var e1 = c1 >> 2;
      var e2 = ((c1 & 3) << 4) | (isNaN(c2) ? 0 : c2 >> 4);
      var e3 = isNaN(c2) ? 64 : (((c2 & 15) << 2) | (isNaN(c3) ? 0 : c3 >> 6));
      var e4 = isNaN(c3) ? 64 : (c3 & 63);
      out += B64.charAt(e1) + B64.charAt(e2) + B64.charAt(e3) + B64.charAt(e4);
    }
    return out;
  }

  function rng(seed) {
    var t = seed >>> 0;
    return function () {
      t += 0x6D2B79F5;
      var r = Math.imul(t ^ (t >>> 15), 1 | t);
      r ^= r + Math.imul(r ^ (r >>> 7), 61 | r);
      return ((r ^ (r >>> 14)) >>> 0) / 4294967296;
    };
  }

  function f(v) { return String(Math.round(v * 10) / 10); }
  function f2(v) { return String(Math.round(v * 100) / 100); }
  function lerp(a, b, t) { return [a[0] + (b[0] - a[0]) * t, a[1] + (b[1] - a[1]) * t]; }

  function openPath(pts) {
    var s = 'M' + f(pts[0][0]) + ' ' + f(pts[0][1]);
    for (var i = 1; i < pts.length; i++) s += 'L' + f(pts[i][0]) + ' ' + f(pts[i][1]);
    return s;
  }

  function poly(pts) { return openPath(pts) + 'Z'; }

  function ridgePath(pts, bottom) {
    var s = openPath(pts);
    s += 'L' + f(pts[pts.length - 1][0]) + ' ' + f(bottom);
    s += 'L' + f(pts[0][0]) + ' ' + f(bottom) + 'Z';
    return s;
  }

  function serrate(anchors, jag, seed) {
    var rnd = rng(seed), pts = [anchors[0]];
    for (var i = 0; i < anchors.length - 1; i++) {
      var a = anchors[i], b = anchors[i + 1];
      var dx = b[0] - a[0], dy = b[1] - a[1];
      var n = Math.max(1, Math.ceil(Math.abs(dx) / 44));
      for (var k = 1; k <= n; k++) {
        var t = k / n;
        var x = a[0] + dx * t, y = a[1] + dy * t;
        if (k < n) {
          var slope = Math.abs(dy) / Math.max(1, Math.abs(dx));
          var amp = jag * (0.35 + 0.85 * rnd()) * (0.6 + Math.min(0.9, slope * 0.6));
          y -= amp;
          x += (rnd() - 0.5) * Math.min(10, Math.abs(dx) / n * 0.35);
        }
        pts.push([x, y]);
      }
    }
    return pts;
  }

  function sampleY(anchors, x) {
    if (x <= anchors[0][0]) return anchors[0][1];
    for (var i = 1; i < anchors.length; i++) {
      if (x <= anchors[i][0]) {
        var a = anchors[i - 1], b = anchors[i];
        return a[1] + (b[1] - a[1]) * ((x - a[0]) / (b[0] - a[0]));
      }
    }
    return anchors[anchors.length - 1][1];
  }

  function buildRidgeGroup(id, anchors, gradId, seed, opt) {
    opt = opt || {};
    var pts = serrate(anchors, opt.jag || 8, seed);
    var rnd = rng(seed + 101);
    var parts = ['<g id="' + id + '">'];
    parts.push('<path d="' + ridgePath(pts, HZ) + '" fill="url(#' + gradId + ')"/>');

    var facetOp = opt.facet !== undefined ? opt.facet : 0.4;
    var rimColor = opt.rim || '#ffb28f';
    var rimOp = opt.rimOp !== undefined ? opt.rimOp : 0.42;
    var rimW = opt.rimW || 1.6;
    var peaks = [];
    for (var i = 0; i < anchors.length; i++) {
      var p = anchors[i], prev = anchors[i - 1], next = anchors[i + 1];
      if ((!prev || p[1] <= prev[1] + 1) && (!next || p[1] <= next[1] + 1)) peaks.push(i);
    }

    for (var k = 0; k < peaks.length; k++) {
      var idx = peaks[k], P = anchors[idx];
      var litDir = P[0] < SX ? 1 : -1;
      var Q = anchors[idx + litDir];
      if (!Q || Q[1] <= P[1] + 8) {
        var alt = anchors[idx - litDir];
        if (alt && alt[1] > P[1] + 8) { Q = alt; litDir = -litDir; }
        else Q = null;
      }
      if (!Q) continue;

      var drop = Math.max(70, Math.min(330, HZ - P[1]));
      var t1 = 0.42 + rnd() * 0.22;
      var S = lerp(P, Q, t1);
      var dep = drop * (0.2 + rnd() * 0.16);
      var lat = 12 + drop * (0.07 + rnd() * 0.06);
      var I = [S[0] - litDir * lat, Math.min(HZ - 2, S[1] + dep)];
      parts.push('<path d="M' + f(P[0]) + ' ' + f(P[1]) + 'L' + f(S[0]) + ' ' + f(S[1]) + 'L' + f(I[0]) + ' ' + f(I[1]) + 'Z" fill="url(#facetWarm)" opacity="' + f2(facetOp * (0.75 + rnd() * 0.35)) + '"/>');

      if (opt.rim !== false) {
        parts.push('<path d="M' + f(P[0]) + ' ' + f(P[1]) + 'L' + f(S[0]) + ' ' + f(S[1]) + '" fill="none" stroke="' + rimColor + '" stroke-width="' + f2(rimW) + '" stroke-linecap="round" opacity="' + f2(rimOp * (0.7 + rnd() * 0.45)) + '"/>');
      }

      var q2 = anchors[idx - litDir];
      if (q2 && q2[1] > P[1] + 8) {
        var t2 = 0.48 + rnd() * 0.2;
        var S2 = lerp(P, q2, t2);
        var I2 = [S2[0] + litDir * (10 + drop * 0.05), Math.min(HZ - 2, S2[1] + drop * (0.12 + rnd() * 0.1))];
        parts.push('<path d="M' + f(P[0]) + ' ' + f(P[1]) + 'L' + f(S2[0]) + ' ' + f(S2[1]) + 'L' + f(I2[0]) + ' ' + f(I2[1]) + 'Z" fill="url(#facetCool)" opacity="' + f2(facetOp * 0.72) + '"/>');
      }

      if (opt.detail && rnd() < 0.68) {
        var u = 0.28 + rnd() * 0.25;
        var G0 = lerp(P, Q, u);
        var G1 = [G0[0] - litDir * (10 + rnd() * 20), G0[1] + drop * (0.18 + rnd() * 0.12)];
        parts.push('<path d="M' + f(G0[0]) + ' ' + f(G0[1]) + 'L' + f(G1[0]) + ' ' + f(G1[1]) + '" fill="none" stroke="' + rimColor + '" stroke-width="1" stroke-linecap="round" opacity="' + f2(facetOp * 0.7) + '"/>');
      }
    }
    return parts.join('') + '</g>';
  }

  function buildFir(id, Ht, Wd, T, seed) {
    var rnd = rng(seed);
    var lean = (rnd() - 0.5) * 18;
    function X(x, y) { return x + lean * (-y / Ht); }
    var R = [], L = [], spacing = Ht * 0.8 / T;
    var i;
    for (i = 0; i < T; i++) {
      var f0 = (i + 1) / T;
      var baseY = -Ht + Ht * 0.13 + Ht * 0.8 * ((i + 0.5) / T);
      var yr = baseY + (rnd() - 0.5) * Ht * 0.014;
      var wr = Wd * Math.pow(f0, 0.86) * (0.8 + 0.3 * rnd());
      var nyr = yr - spacing * (0.33 + 0.17 * rnd());
      var nxr = wr * (0.33 + 0.07 * rnd());
      R.push([wr, yr, nxr, nyr]);
      var yl = baseY + (rnd() - 0.5) * Ht * 0.014;
      var wl = Wd * Math.pow(f0, 0.86) * (0.8 + 0.3 * rnd());
      var nyl = yl - spacing * (0.33 + 0.17 * rnd());
      var nxl = wl * (0.33 + 0.07 * rnd());
      L.push([-wl, yl, -nxl, nyl]);
    }

    var d = 'M' + f(X(0, -Ht)) + ' ' + f(-Ht);
    for (i = 0; i < T; i++) {
      var r = R[i];
      d += 'L' + f(X(r[0], r[1])) + ' ' + f(r[1]);
      if (i < T - 1) d += 'L' + f(X(r[2], r[3])) + ' ' + f(r[3]);
    }
    var ty = -Ht * 0.055;
    d += 'L' + f(X(6, ty)) + ' ' + f(ty);
    d += 'L' + f(X(7, 0)) + ' 0';
    d += 'L' + f(X(-7, 0)) + ' 0';
    d += 'L' + f(X(-6, ty)) + ' ' + f(ty);
    for (i = T - 1; i >= 0; i--) {
      var l = L[i];
      d += 'L' + f(X(l[0], l[1])) + ' ' + f(l[1]);
      if (i > 0) d += 'L' + f(X(l[2], l[3])) + ' ' + f(l[3]);
    }
    d += 'Z';

    var hl = '';
    for (i = 0; i < T; i++) {
      var q = R[i];
      var hx1 = i < T - 1 ? X(q[2], q[3]) : X(4, ty);
      var hy1 = i < T - 1 ? q[3] : ty;
      var hx2 = X(q[0] * 0.94, q[1]);
      var hy2 = q[1] - Ht * 0.012;
      hl += 'M' + f(hx1) + ' ' + f(hy1) + 'L' + f(hx2) + ' ' + f(hy2);
    }

    return '<g id="' + id + '"><path d="' + d + '"/><path d="' + hl + '" fill="none" stroke="#ffa084" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" opacity=".5"/></g>';
  }

  function treeRows(rows, mirror) {
    var out = [];
    for (var i = 0; i < rows.length; i++) {
      var r = rows[i], s = f2(r[3]);
      var tr = mirror
        ? 'translate(' + f(r[1]) + ' ' + f(r[2]) + ') scale(-' + s + ' ' + s + ')'
        : 'translate(' + f(r[1]) + ' ' + f(r[2]) + ') scale(' + s + ')';
      out.push('<use href="#' + r[0] + '" transform="' + tr + '" fill="' + r[4] + '"/>');
    }
    return out.join('');
  }

  function miniTrees(profile, xs, scales, seed, fill) {
    var rnd = rng(seed), out = [], kinds = ['firA', 'firB', 'firC'];
    for (var i = 0; i < xs.length; i++) {
      var x = xs[i] + (rnd() - 0.5) * 6;
      var y = sampleY(profile, x) + 2 + rnd() * 3;
      var s = scales[i % scales.length] * (0.9 + rnd() * 0.2);
      var kind = kinds[Math.floor(rnd() * 3)];
      out.push('<use href="#' + kind + '" transform="translate(' + f(x) + ' ' + f(y) + ') scale(' + f2(s) + ')" fill="' + fill + '"/>');
    }
    return out.join('');
  }

  function closedCliff(pts) {
    return openPath(pts) + 'L' + f(pts[0][0]) + ' ' + H + 'Z';
  }

  function bandPoly(pts, offX, offY) {
    var inner = [];
    for (var i = 0; i < pts.length; i++) {
      inner.push([pts[i][0] + offX, Math.min(1090, pts[i][1] + offY)]);
    }
    return poly(pts.concat(inner.reverse()));
  }

  function cliffFacets(pts, inX, seed, count) {
    var rnd = rng(seed), out = [], segs = pts.length - 1, i;
    for (i = 0; i < count; i++) {
      var si = Math.floor(rnd() * segs);
      var a = pts[si], b = pts[si + 1];
      var t0 = rnd() * 0.85;
      var t1 = Math.min(1, t0 + 0.12 + rnd() * 0.28);
      var A = lerp(a, b, t0), B = lerp(a, b, t1);
      var m = [(A[0] + B[0]) / 2, (A[1] + B[1]) / 2];
      var d = 22 + rnd() * 150;
      var I = [m[0] + inX * (12 + rnd() * 72), Math.min(1082, m[1] + d)];
      var r = rnd(), fill, op;
      if (r < 0.38) { fill = 'url(#rockWarm)'; op = 0.38 + rnd() * 0.3; }
      else if (r < 0.66) { fill = 'url(#rockCool)'; op = 0.34 + rnd() * 0.3; }
      else { fill = 'url(#rockDark)'; op = 0.35 + rnd() * 0.35; }
      out.push('<path d="M' + f(A[0]) + ' ' + f(A[1]) + 'L' + f(B[0]) + ' ' + f(B[1]) + 'L' + f(I[0]) + ' ' + f(I[1]) + 'Z" fill="' + fill + '" opacity="' + f2(op) + '"/>');
    }
    for (i = 0; i < 18; i++) {
      var sj = Math.floor(rnd() * segs);
      var a2 = pts[sj], b2 = pts[sj + 1];
      var P = lerp(a2, b2, rnd());
      var len = 22 + rnd() * 70;
      var dx = inX * len * (0.4 + rnd() * 0.5);
      var dy = len * (0.55 + rnd() * 0.5);
      var q1 = [P[0] + dx * 0.45, P[1] + dy * 0.32];
      var q2 = [P[0] + dx * 0.72, P[1] + dy * 0.68];
      var q3 = [P[0] + dx, Math.min(1084, P[1] + dy)];
      var dark = rnd() < 0.6;
      out.push('<path d="M' + f(P[0] + inX * 4) + ' ' + f(P[1] + 5) + 'L' + f(q1[0]) + ' ' + f(q1[1]) + 'L' + f(q2[0]) + ' ' + f(q2[1]) + 'L' + f(q3[0]) + ' ' + f(q3[1]) + '" fill="none" stroke="' + (dark ? '#01020a' : '#ffc09a') + '" stroke-width="' + f2(dark ? 1 + rnd() * 1.4 : 0.8 + rnd() * 0.8) + '" opacity="' + f2(dark ? 0.35 + rnd() * 0.3 : 0.16 + rnd() * 0.16) + '" stroke-linecap="round" stroke-linejoin="round"/>');
    }
    return out.join('');
  }

  function buildStars() {
    var rnd = rng(1987), out = [];
    for (var i = 0; i < 96; i++) {
      var x = 14 + rnd() * (W - 28);
      var y = 14 + rnd() * rnd() * 450;
      var dx = x - SX, dy = y - SY;
      if (dx * dx + dy * dy < 250 * 250) continue;
      var mdx = x - MX, mdy = y - MY;
      if (mdx * mdx + mdy * mdy < 86 * 86) continue;
      if (x > 650 && x < 1270 && y > 110 && y < 390 && rnd() < 0.55) continue;
      var r = 0.55 + rnd() * rnd() * 1.7;
      var op = 0.28 + rnd() * 0.62;
      var col = rnd() < 0.62 ? '#f2f6ff' : (rnd() < 0.58 ? '#b9d1ff' : (rnd() < 0.55 ? '#ffe3c4' : '#d9c9ff'));
      out.push('<circle cx="' + f(x) + '" cy="' + f(y) + '" r="' + f2(r) + '" fill="' + col + '" opacity="' + f2(op) + '"/>');
    }
    return out.join('');
  }

  function buildSunRipples() {
    var rnd = rng(771), out = [];
    var cols = ['#ffe0b0', '#ffbd8a', '#ff9070', '#ff665c', '#ff4d56'];
    for (var y = 724; y < 1052; y += 5.5 + rnd() * 5.5) {
      var prog = (y - HZ) / 336;
      var baseW = 36 + prog * 120 + rnd() * 66;
      if (rnd() < 0.2) continue;
      var cx = SX + (rnd() - 0.5) * (18 + prog * 74);
      var w = baseW * (0.45 + rnd() * 0.75);
      var h = 1.8 + prog * 2.4 + rnd() * 2.2;
      var op = (0.9 - prog * 0.74) * (0.45 + rnd() * 0.55);
      var c = cols[Math.floor(rnd() * cols.length)];
      out.push('<rect x="' + f(cx - w / 2) + '" y="' + f(y) + '" width="' + f(w) + '" height="' + f(h) + '" rx="' + f(h / 2) + '" fill="' + c + '" opacity="' + f2(op) + '"/>');
      if (rnd() < 0.34) {
        var sw = 10 + rnd() * 30;
        var sx = cx + (rnd() < 0.5 ? -1 : 1) * (w * 0.62 + rnd() * 45);
        out.push('<rect x="' + f(sx - sw / 2) + '" y="' + f(y + 1 + rnd() * 6) + '" width="' + f(sw) + '" height="' + f(Math.max(1.2, h * 0.62)) + '" rx="' + f(h * 0.3) + '" fill="' + c + '" opacity="' + f2(op * 0.62) + '"/>');
      }
    }
    out.push('<use href="#spark" transform="translate(1392 738) scale(.92)" fill="#ffe5b8" opacity=".82"/>');
    out.push('<use href="#spark" transform="translate(1362 774) scale(.5)" fill="#ffd4a4" opacity=".62"/>');
    out.push('<use href="#spark" transform="translate(1422 816) scale(.64)" fill="#ffb48c" opacity=".5"/>');
    out.push('<use href="#spark" transform="translate(1338 862) scale(.4)" fill="#ffcf9f" opacity=".46"/>');
    return out.join('');
  }

  function buildMoonRipples() {
    var rnd = rng(913), out = [];
    var cols = ['#e3efff', '#a9cbff', '#739fff', '#587fe8'];
    for (var y = 722; y < 912; y += 7 + rnd() * 8) {
      var prog = (y - HZ) / 250;
      var w = (14 + prog * 72) * (0.5 + rnd() * 0.8);
      var cx = MX + (rnd() - 0.5) * (8 + prog * 32);
      var h = 1.2 + prog * 1.4 + rnd() * 1.1;
      var c = cols[Math.floor(rnd() * cols.length)];
      var op = (0.5 - prog * 0.36) * (0.45 + rnd() * 0.55);
      out.push('<rect x="' + f(cx - w / 2) + '" y="' + f(y) + '" width="' + f(w) + '" height="' + f(h) + '" rx="' + f(h / 2) + '" fill="' + c + '" opacity="' + f2(op) + '"/>');
    }
    out.push('<use href="#spark" transform="translate(440 732) scale(.52)" fill="#d8e8ff" opacity=".62"/>');
    return out.join('');
  }

  function buildShimmer() {
    var rnd = rng(421), out = [], i;
    for (i = 0; i < 40; i++) {
      var x = 620 + rnd() * 680;
      var y = 722 + rnd() * 335;
      var w = 18 + rnd() * 96;
      var pick = rnd();
      var c = pick < 0.45 ? '#8ea8ff' : (pick < 0.72 ? '#ffb08e' : '#5c6cc4');
      var op = 0.06 + rnd() * 0.15;
      var h = 1 + rnd() * 1.6;
      out.push('<rect x="' + f(x - w / 2) + '" y="' + f(y) + '" width="' + f(w) + '" height="' + f(h) + '" rx="' + f(h / 2) + '" fill="' + c + '" opacity="' + f2(op) + '"/>');
    }
    for (i = 0; i < 20; i++) {
      var x2 = 560 + rnd() * 820;
      var y2 = 740 + rnd() * 312;
      var w2 = 60 + rnd() * 180;
      var h2 = 1.5 + rnd() * 1.5;
      out.push('<rect x="' + f(x2 - w2 / 2) + '" y="' + f(y2) + '" width="' + f(w2) + '" height="' + f(h2) + '" rx="' + f(h2 / 2) + '" fill="#02040e" opacity="' + f2(0.24 + rnd() * 0.2) + '"/>');
    }
    return out.join('');
  }

  function buildMotes() {
    var rnd = rng(889), out = [], i;
    for (i = 0; i < 30; i++) {
      var x = 1180 + rnd() * 500;
      var y = 330 + rnd() * 520;
      var r = 1.2 + rnd() * 5.5;
      var col = rnd() < 0.6 ? '#ffd0a0' : '#ff8d78';
      out.push('<circle cx="' + f(x) + '" cy="' + f(y) + '" r="' + f(r) + '" fill="' + col + '" opacity="' + f2(0.05 + rnd() * 0.18) + '"/>');
    }
    for (i = 0; i < 12; i++) {
      var x2 = 150 + rnd() * 460;
      var y2 = 280 + rnd() * 480;
      var r2 = 1 + rnd() * 3.8;
      out.push('<circle cx="' + f(x2) + '" cy="' + f(y2) + '" r="' + f(r2) + '" fill="#a9c9ff" opacity="' + f2(0.04 + rnd() * 0.12) + '"/>');
    }
    return out.join('');
  }

  function grainMarkup() {
    var rnd = rng(603);
    var out = ['<pattern id="grain" width="220" height="220" patternUnits="userSpaceOnUse">'];
    var i;
    for (i = 0; i < 150; i++) {
      var x = rnd() * 220, y = rnd() * 220, r = 0.35 + rnd() * 0.95;
      var light = rnd() < 0.76;
      var col = light ? (rnd() < 0.72 ? '#fff1dd' : (rnd() < 0.5 ? '#ffbe9f' : '#bcd2ff')) : '#01020a';
      var op = light ? 0.12 + rnd() * 0.4 : 0.18 + rnd() * 0.3;
      out.push('<circle cx="' + f(x) + '" cy="' + f(y) + '" r="' + f2(r) + '" fill="' + col + '" opacity="' + f2(op) + '"/>');
    }
    for (i = 0; i < 18; i++) {
      var x2 = rnd() * 214, y2 = rnd() * 220, w = 0.6 + rnd() * 1.2, h = 0.5 + rnd() * 0.8;
      out.push('<rect x="' + f(x2) + '" y="' + f(y2) + '" width="' + f2(w) + '" height="' + f2(h) + '" fill="#fff3e2" opacity="' + f2(0.1 + rnd() * 0.25) + '"/>');
    }
    out.push('</pattern>');
    return out.join('');
  }

  // Alpine ridge anchors, far to near.
  var A1 = [[0,650],[120,642],[250,655],[390,628],[520,648],[640,634],[760,654],[860,646],[960,656],[1070,632],[1180,646],[1280,636],[1370,622],[1460,640],[1550,630],[1660,614],[1770,638],[1860,626],[1920,634]];
  var A2 = [[0,622],[85,606],[175,632],[262,584],[345,614],[425,600],[510,628],[590,594],[675,620],[760,606],[848,636],[930,614],[1018,590],[1100,610],[1185,580],[1260,608],[1335,564],[1395,588],[1460,574],[1530,552],[1600,584],[1680,556],[1760,594],[1840,570],[1920,598]];
  var A3 = [[0,574],[76,544],[152,586],[232,548],[306,580],[382,560],[460,602],[536,576],[612,616],[688,594],[766,628],[842,604],[920,632],[996,606],[1070,586],[1145,612],[1220,568],[1288,594],[1360,548],[1428,582],[1500,520],[1572,566],[1650,532],[1724,572],[1800,538],[1864,560],[1920,546]];
  var A4 = [[0,520],[68,488],[138,526],[218,498],[292,552],[368,542],[442,580],[520,556],[592,596],[664,576],[738,614],[812,598],[884,624],[956,604],[1028,626],[1098,592],[1164,604],[1232,574],[1298,586],[1358,562],[1412,592],[1468,590],[1528,544],[1580,566],[1640,492],[1700,538],[1764,504],[1832,542],[1884,512],[1920,530]];
  var A5 = [[0,482],[62,454],[124,476],[196,422],[264,462],[332,448],[400,502],[468,490],[534,548],[602,534],[668,584],[736,568],[802,620],[866,604],[930,646],[994,628],[1054,660],[1110,636],[1168,652],[1222,606],[1282,590],[1338,610],[1388,588],[1436,602],[1484,570],[1538,540],[1590,566],[1644,464],[1702,504],[1768,448],[1832,486],[1890,446],[1920,466]];
  var A6 = [[0,404],[58,430],[118,378],[180,424],[244,408],[306,472],[372,446],[438,514],[504,500],[570,558],[632,534],[696,590],[758,582],[822,626],[884,612],[946,642],[1004,624],[1064,654],[1122,628],[1182,650],[1240,622],[1298,642],[1356,606],[1414,634],[1472,592],[1532,618],[1596,550],[1652,584],[1712,512],[1770,556],[1830,462],[1888,430],[1920,452]];
  var A7 = [[0,354],[56,330],[118,300],[178,354],[240,394],[300,436],[362,480],[424,510],[488,554],[548,584],[606,622],[668,630],[730,656],[792,648],[852,676],[910,666],[968,690],[1024,674],[1084,688],[1142,652],[1200,658],[1260,622],[1322,636],[1382,594],[1444,614],[1504,558],[1566,584],[1628,528],[1688,558],[1746,480],[1802,512],[1854,412],[1900,370],[1920,386]];
  var A8L = [[0,326],[46,302],[92,340],[132,292],[170,330],[212,380],[252,398],[294,452],[340,466],[382,512],[432,528],[478,574],[526,592],[566,634],[608,652],[644,686],[682,716]];
  var A8R = [[1240,716],[1278,682],[1320,646],[1360,622],[1404,598],[1450,562],[1498,588],[1546,520],[1596,548],[1648,472],[1700,500],[1752,428],[1804,448],[1854,364],[1898,330],[1920,348]];

  var cliffL = [[0,588],[32,562],[58,600],[86,588],[120,640],[152,622],[184,670],[214,684],[244,730],[286,718],[314,768],[354,756],[388,814],[430,822],[464,876],[510,886],[550,940],[596,952],[634,1006],[680,1018],[722,1080]];
  var cliffR = [[1920,558],[1884,534],[1856,574],[1828,564],[1796,614],[1758,602],[1732,654],[1694,644],[1664,704],[1620,694],[1590,750],[1550,740],[1514,800],[1470,804],[1440,856],[1398,864],[1366,914],[1328,922],[1298,970],[1258,982],[1224,1028],[1186,1040],[1158,1080]];

  // Foreground firs: [symbol, x, y, scale, fill].
  var leftBack = [
    ['firA', 10, 608, 2.15, '#04081a'], ['firB', 62, 630, 1.8, '#050a1e'], ['firA', 114, 658, 1.52, '#04081b'],
    ['firB', 170, 696, 1.62, '#060b20'], ['firA', 228, 738, 1.26, '#05091c'], ['firC', 278, 754, 1.44, '#04081a'],
    ['firB', 340, 798, 1.32, '#050a1d'], ['firA', 394, 844, 1.1, '#04081a'], ['firC', 452, 888, 1.34, '#060a1e'],
    ['firB', 508, 916, 1.04, '#05091c'], ['firA', 566, 972, 0.95, '#04081a'], ['firC', 620, 1024, 1.02, '#050a1d'],
    ['firB', 676, 1050, 0.8, '#030714']
  ];
  var leftFront = [
    ['firC', 36, 688, 1.28, '#030714'], ['firB', 92, 716, 1.08, '#02050f'], ['firA', 148, 750, 1.16, '#030714'],
    ['firC', 204, 792, 1.22, '#040818'], ['firA', 264, 828, 0.94, '#02050f'], ['firB', 320, 864, 0.9, '#030714'],
    ['firC', 382, 910, 0.98, '#02050f'], ['firA', 434, 948, 0.78, '#040818'], ['firB', 490, 994, 0.78, '#02050f'],
    ['firC', 552, 1042, 0.82, '#030714']
  ];
  var rightBack = [
    ['firA', 1910, 582, 2.1, '#04081a'], ['firB', 1858, 604, 1.78, '#050a1e'], ['firA', 1808, 630, 1.55, '#04081b'],
    ['firC', 1752, 664, 1.7, '#060b20'], ['firA', 1702, 688, 1.35, '#05091c'], ['firB', 1642, 722, 1.3, '#04081a'],
    ['firA', 1588, 768, 1.2, '#050a1d'], ['firC', 1532, 792, 1.4, '#04081a'], ['firB', 1474, 828, 1.04, '#060a1e'],
    ['firA', 1420, 880, 0.95, '#05091c'], ['firC', 1368, 928, 0.98, '#04081a'], ['firB', 1312, 962, 0.88, '#050a1d'],
    ['firA', 1254, 1002, 0.8, '#030714'], ['firC', 1200, 1048, 0.8, '#040818']
  ];
  var rightFront = [
    ['firC', 1882, 634, 1.25, '#030714'], ['firB', 1828, 670, 1.08, '#02050f'], ['firA', 1768, 716, 1.1, '#030714'],
    ['firC', 1712, 754, 1.24, '#040818'], ['firA', 1654, 794, 0.92, '#02050f'], ['firB', 1596, 830, 0.9, '#030714'],
    ['firC', 1544, 878, 0.96, '#02050f'], ['firA', 1486, 924, 0.8, '#040818'], ['firB', 1430, 966, 0.78, '#02050f'],
    ['firC', 1374, 1012, 0.8, '#030714'], ['firA', 1314, 1046, 0.7, '#02050f']
  ];

  var cliffLPath = closedCliff(cliffL);
  var cliffRPath = closedCliff(cliffR);
  var cliffLTop = openPath(cliffL);
  var cliffRTop = openPath(cliffR);
  var P6 = serrate(A6, 14, 67);
  var P7 = serrate(A7, 17, 79);

  var treeDefs = [
    buildFir('firA', 260, 58, 12, 311),
    buildFir('firB', 220, 76, 11, 577),
    buildFir('firC', 170, 52, 10, 839)
  ].join('');

  var ridgeDefs = [
    buildRidgeGroup('r1', A1, 'rg1', 11, { jag: 4.5, facet: 0.34, rim: '#ffc3a2', rimOp: 0.46, rimW: 1.4, detail: true }),
    buildRidgeGroup('r2', A2, 'rg2', 23, { jag: 6, facet: 0.38, rim: '#ffb897', rimOp: 0.44, rimW: 1.5, detail: true }),
    buildRidgeGroup('r3', A3, 'rg3', 37, { jag: 7.5, facet: 0.4, rim: '#ffae90', rimOp: 0.42, rimW: 1.6, detail: true }),
    buildRidgeGroup('r4', A4, 'rg4', 41, { jag: 9, facet: 0.42, rim: '#ffa78d', rimOp: 0.4, rimW: 1.6, detail: true }),
    buildRidgeGroup('r5', A5, 'rg5', 53, { jag: 11, facet: 0.42, rim: '#ffa18b', rimOp: 0.36, rimW: 1.7, detail: true }),
    buildRidgeGroup('r6', A6, 'rg6', 67, { jag: 14, facet: 0.34, rim: '#ff9b87', rimOp: 0.28, rimW: 1.6, detail: true }),
    buildRidgeGroup('r7', A7, 'rg7', 79, { jag: 17, facet: 0.24, rim: '#cfc0ff', rimOp: 0.2, rimW: 1.5, detail: false }),
    buildRidgeGroup('r8a', A8L, 'rg8', 83, { jag: 16, facet: 0.2, rim: '#d3c4ff', rimOp: 0.16, rimW: 1.4, detail: false }),
    buildRidgeGroup('r8b', A8R, 'rg8', 97, { jag: 16, facet: 0.2, rim: '#ffb094', rimOp: 0.22, rimW: 1.4, detail: false })
  ].join('');

  var defs = [
    '<linearGradient id="sky" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#02040f"/><stop offset=".2" stop-color="#04081c"/><stop offset=".42" stop-color="#0a1030"/><stop offset=".58" stop-color="#161746"/><stop offset=".71" stop-color="#31205a"/><stop offset=".81" stop-color="#6e2f63"/><stop offset=".9" stop-color="#c44a5c"/><stop offset=".96" stop-color="#f47762"/><stop offset="1" stop-color="#ff9d78"/></linearGradient>',
    '<radialGradient id="sunHalo" gradientUnits="userSpaceOnUse" cx="1392" cy="492" r="470"><stop offset="0" stop-color="#ffd9a6" stop-opacity=".96"/><stop offset=".12" stop-color="#ffb27c" stop-opacity=".72"/><stop offset=".26" stop-color="#ff6f5a" stop-opacity=".42"/><stop offset=".46" stop-color="#ff3f60" stop-opacity=".18"/><stop offset=".7" stop-color="#942b72" stop-opacity=".055"/><stop offset="1" stop-color="#3a1c59" stop-opacity="0"/></radialGradient>',
    '<radialGradient id="sunHaloTight" gradientUnits="userSpaceOnUse" cx="1392" cy="492" r="250"><stop offset="0" stop-color="#fff2c8" stop-opacity=".62"/><stop offset=".3" stop-color="#ffb882" stop-opacity=".38"/><stop offset=".65" stop-color="#ff5f5a" stop-opacity=".12"/><stop offset="1" stop-color="#ff3f60" stop-opacity="0"/></radialGradient>',
    '<radialGradient id="sunG" cx=".5" cy=".5" r=".5" fx=".38" fy=".32"><stop offset="0" stop-color="#fff6d6"/><stop offset=".2" stop-color="#ffdfa0"/><stop offset=".44" stop-color="#ffa068"/><stop offset=".66" stop-color="#ff6650"/><stop offset=".85" stop-color="#ff3d45"/><stop offset="1" stop-color="#e0224a"/></radialGradient>',
    '<radialGradient id="moonHalo" gradientUnits="userSpaceOnUse" cx="440" cy="156" r="210"><stop offset="0" stop-color="#a9c7ff" stop-opacity=".32"/><stop offset=".35" stop-color="#7ea7ff" stop-opacity=".13"/><stop offset=".7" stop-color="#5a7de0" stop-opacity=".035"/><stop offset="1" stop-color="#4055cc" stop-opacity="0"/></radialGradient>',
    '<linearGradient id="moonGrad" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#ffffff"/><stop offset=".55" stop-color="#e1edff"/><stop offset="1" stop-color="#9fc0ff"/></linearGradient>',
    '<linearGradient id="cloudCool" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#bfd0ff" stop-opacity=".36"/><stop offset=".55" stop-color="#8f86d8" stop-opacity=".2"/><stop offset="1" stop-color="#5a489a" stop-opacity=".03"/></linearGradient>',
    '<linearGradient id="cloudPlum" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#e27b9c" stop-opacity=".42"/><stop offset=".45" stop-color="#9d4f91" stop-opacity=".26"/><stop offset="1" stop-color="#4b2a6e" stop-opacity=".04"/></linearGradient>',
    '<linearGradient id="cloudCoral" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffc29a" stop-opacity=".68"/><stop offset=".42" stop-color="#ff826c" stop-opacity=".44"/><stop offset="1" stop-color="#c33b68" stop-opacity=".05"/></linearGradient>',
    '<radialGradient id="centerDepth" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#02040f" stop-opacity=".56"/><stop offset=".5" stop-color="#02040f" stop-opacity=".34"/><stop offset="1" stop-color="#02040f" stop-opacity="0"/></radialGradient>',
    '<linearGradient id="rayGrad" x1="0" y1="1" x2="0" y2="0"><stop offset="0" stop-color="#ffc19a" stop-opacity=".24"/><stop offset=".45" stop-color="#ff987f" stop-opacity=".09"/><stop offset="1" stop-color="#ff7a6b" stop-opacity="0"/></linearGradient>',
    '<linearGradient id="hazeBand" gradientUnits="userSpaceOnUse" x1="0" y1="560" x2="0" y2="716"><stop offset="0" stop-color="#ffad90" stop-opacity="0"/><stop offset=".55" stop-color="#ff9e83" stop-opacity=".24"/><stop offset="1" stop-color="#ffd1ac" stop-opacity=".34"/></linearGradient>',
    '<linearGradient id="rg1" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#6b3c77"/><stop offset="1" stop-color="#412b67"/></linearGradient>',
    '<linearGradient id="rg2" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#50316f"/><stop offset="1" stop-color="#2c2459"/></linearGradient>',
    '<linearGradient id="rg3" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#3a2b68"/><stop offset="1" stop-color="#211f52"/></linearGradient>',
    '<linearGradient id="rg4" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#2b255f"/><stop offset="1" stop-color="#181a48"/></linearGradient>',
    '<linearGradient id="rg5" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#202052"/><stop offset="1" stop-color="#11143c"/></linearGradient>',
    '<linearGradient id="rg6" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#131638"/><stop offset="1" stop-color="#090c27"/></linearGradient>',
    '<linearGradient id="rg7" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#0b0f2b"/><stop offset="1" stop-color="#05081b"/></linearGradient>',
    '<linearGradient id="rg8" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#070a1e"/><stop offset="1" stop-color="#02040d"/></linearGradient>',
    '<linearGradient id="facetWarm" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffd0a4" stop-opacity=".5"/><stop offset=".5" stop-color="#ff8a70" stop-opacity=".22"/><stop offset="1" stop-color="#ff5260" stop-opacity="0"/></linearGradient>',
    '<linearGradient id="facetCool" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#a8c3ff" stop-opacity=".42"/><stop offset=".55" stop-color="#6f86e8" stop-opacity=".16"/><stop offset="1" stop-color="#3f4bb5" stop-opacity="0"/></linearGradient>',
    '<linearGradient id="lakeG" gradientUnits="userSpaceOnUse" x1="0" y1="716" x2="0" y2="1080"><stop offset="0" stop-color="#b84a61"/><stop offset=".06" stop-color="#8a3960"/><stop offset=".15" stop-color="#512b5a"/><stop offset=".3" stop-color="#281e4c"/><stop offset=".5" stop-color="#13173b"/><stop offset=".75" stop-color="#090d27"/><stop offset="1" stop-color="#030614"/></linearGradient>',
    '<linearGradient id="lakeFade" gradientUnits="userSpaceOnUse" x1="0" y1="716" x2="0" y2="1080"><stop offset="0" stop-color="#070b21" stop-opacity="0"/><stop offset=".22" stop-color="#070b21" stop-opacity=".22"/><stop offset=".55" stop-color="#05081b" stop-opacity=".58"/><stop offset="1" stop-color="#02040e" stop-opacity=".88"/></linearGradient>',
    '<linearGradient id="horizonMist" gradientUnits="userSpaceOnUse" x1="0" y1="716" x2="0" y2="756"><stop offset="0" stop-color="#ffc19a" stop-opacity=".55"/><stop offset=".4" stop-color="#ff8f78" stop-opacity=".22"/><stop offset="1" stop-color="#ff8f78" stop-opacity="0"/></linearGradient>',
    '<radialGradient id="sunLakeGlow" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#ffd0a0" stop-opacity=".72"/><stop offset=".25" stop-color="#ff8e70" stop-opacity=".46"/><stop offset=".55" stop-color="#ef4f64" stop-opacity=".2"/><stop offset=".8" stop-color="#9d2e72" stop-opacity=".06"/><stop offset="1" stop-color="#9d2e72" stop-opacity="0"/></radialGradient>',
    '<radialGradient id="moonLakeGlow" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#d2e3ff" stop-opacity=".5"/><stop offset=".35" stop-color="#97bdff" stop-opacity=".25"/><stop offset=".7" stop-color="#587be0" stop-opacity=".07"/><stop offset="1" stop-color="#587be0" stop-opacity="0"/></radialGradient>',
    '<linearGradient id="sunPillar" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffd1a2" stop-opacity=".58"/><stop offset=".35" stop-color="#ff8168" stop-opacity=".35"/><stop offset=".75" stop-color="#ff5160" stop-opacity=".12"/><stop offset="1" stop-color="#ff4a5e" stop-opacity="0"/></linearGradient>',
    '<linearGradient id="moonPillar" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#d6e6ff" stop-opacity=".42"/><stop offset=".5" stop-color="#94bbff" stop-opacity=".16"/><stop offset="1" stop-color="#6e94ff" stop-opacity="0"/></linearGradient>',
    '<linearGradient id="cliffG" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#11162f"/><stop offset=".28" stop-color="#090d22"/><stop offset=".65" stop-color="#040715"/><stop offset="1" stop-color="#02040d"/></linearGradient>',
    '<linearGradient id="rockWarm" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffc09a" stop-opacity=".55"/><stop offset=".35" stop-color="#ff8a70" stop-opacity=".28"/><stop offset="1" stop-color="#ff4f5c" stop-opacity="0"/></linearGradient>',
    '<linearGradient id="rockCool" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#a9c2ff" stop-opacity=".45"/><stop offset=".5" stop-color="#6887e8" stop-opacity=".18"/><stop offset="1" stop-color="#3d50b0" stop-opacity="0"/></linearGradient>',
    '<linearGradient id="rockDark" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#02040e" stop-opacity=".72"/><stop offset="1" stop-color="#01020a" stop-opacity=".25"/></linearGradient>',
    '<linearGradient id="rimGrad" gradientUnits="userSpaceOnUse" x1="0" y1="0" x2="1920" y2="0"><stop offset="0" stop-color="#ffc29a" stop-opacity=".38"/><stop offset=".28" stop-color="#ff9a7d" stop-opacity=".72"/><stop offset=".5" stop-color="#ffb08c" stop-opacity=".85"/><stop offset=".72" stop-color="#ffd0a2" stop-opacity="1"/><stop offset=".9" stop-color="#ff9278" stop-opacity=".62"/><stop offset="1" stop-color="#ff7f6e" stop-opacity=".42"/></linearGradient>',
    '<radialGradient id="vignette" cx=".5" cy=".46" r=".72"><stop offset="0" stop-color="#01020a" stop-opacity="0"/><stop offset=".56" stop-color="#01020a" stop-opacity="0"/><stop offset=".78" stop-color="#01020a" stop-opacity=".34"/><stop offset="1" stop-color="#01020a" stop-opacity=".82"/></radialGradient>',
    grainMarkup(),
    '<path id="spark" d="M0 -10C1.2 -2.2 2.2 -1.2 10 0C2.2 1.2 1.2 2.2 0 10C-1.2 2.2 -2.2 1.2 -10 0C-2.2 -1.2 -1.2 -2.2 0 -10Z"/>',
    '<path id="birdA" d="M-22 4C-14 -6 -6 -8 0 0C6 -8 14 -6 22 4C14 -2 7 -2 0 5C-7 -2 -14 -2 -22 4Z"/>',
    '<path id="birdB" d="M-20 5C-12 -10 -4 -12 0 -1C4 -12 12 -10 20 5C12 -3 6 -4 0 4C-6 -4 -12 -3 -20 5Z"/>',
    '<mask id="moonCut" maskUnits="userSpaceOnUse" x="386" y="100" width="130" height="130"><rect x="386" y="100" width="130" height="130" fill="#fff"/><circle cx="467" cy="149" r="37" fill="#000"/></mask>',
    '<clipPath id="sunClip"><circle cx="1392" cy="492" r="114"/></clipPath>',
    '<clipPath id="lakeClip"><rect x="0" y="716" width="1920" height="364"/></clipPath>',
    '<clipPath id="clipL"><path d="' + cliffLPath + '"/></clipPath>',
    '<clipPath id="clipR"><path d="' + cliffRPath + '"/></clipPath>',
    treeDefs,
    ridgeDefs
  ];

  var body = [];
  body.push('<rect x="0" y="0" width="1920" height="716" fill="url(#sky)"/>');
  body.push('<ellipse cx="900" cy="300" rx="660" ry="410" fill="url(#centerDepth)" opacity=".9"/>');

  // Sparse stars and a few cross glints.
  body.push(buildStars());
  body.push('<use href="#spark" transform="translate(222 96) scale(1.05)" fill="#eef4ff" opacity=".92"/>');
  body.push('<use href="#spark" transform="translate(494 62) scale(.55)" fill="#d7e4ff" opacity=".8"/>');
  body.push('<use href="#spark" transform="translate(688 172) scale(.7)" fill="#f5f7ff" opacity=".82"/>');
  body.push('<use href="#spark" transform="translate(1118 84) scale(.58)" fill="#dbe7ff" opacity=".74"/>');
  body.push('<use href="#spark" transform="translate(1684 118) scale(1.0)" fill="#fff0dd" opacity=".9"/>');
  body.push('<use href="#spark" transform="translate(1802 262) scale(.68)" fill="#d2e1ff" opacity=".78"/>');

  // High clouds, crescent moon, then the rest of the cloud deck.
  body.push('<path d="M-40 116C64 96 154 114 246 102C332 90 412 102 492 88C438 112 362 120 276 122C170 124 68 128 -40 140Z" fill="url(#cloudCool)" opacity=".8"/>');
  body.push('<circle cx="440" cy="156" r="210" fill="url(#moonHalo)"/>');
  body.push('<circle cx="440" cy="156" r="57" fill="none" stroke="#c4d8ff" stroke-width="1" opacity=".13"/>');
  body.push('<circle cx="440" cy="156" r="42" fill="url(#moonGrad)" mask="url(#moonCut)"/>');
  body.push('<circle cx="440" cy="156" r="42" fill="none" stroke="#eef4ff" stroke-width=".8" opacity=".22"/>');
  body.push('<use href="#spark" transform="translate(510 116) scale(.44)" fill="#eaf2ff" opacity=".82"/>');

  body.push('<path d="M996 286C1100 262 1192 280 1280 256C1362 234 1438 250 1518 238C1608 224 1688 234 1760 214C1690 244 1590 254 1488 268C1400 280 1322 266 1230 284C1148 300 1072 292 996 304Z" fill="url(#cloudPlum)" opacity=".65"/>');
  body.push('<path d="M-40 456C88 430 204 450 322 432C414 418 500 432 600 420C542 444 450 452 356 458C242 466 128 454 -40 480Z" fill="url(#cloudPlum)" opacity=".55"/>');
  body.push('<path d="M1016 566C1136 544 1256 562 1372 540C1502 516 1660 540 1830 510C1888 500 1902 502 1920 498L1920 524C1780 544 1640 538 1510 562C1390 584 1240 566 1120 584C1072 592 1040 586 1016 588Z" fill="url(#cloudCoral)" opacity=".62"/>');
  body.push('<path d="M-40 604C94 582 220 596 348 574C436 560 520 574 610 562C548 588 444 600 332 610C212 620 92 612 -40 628Z" fill="url(#cloudCoral)" opacity=".55"/>');
  body.push('<path d="M944 654C1084 628 1218 648 1352 624C1492 600 1672 626 1920 594L1920 624C1730 640 1566 624 1424 650C1290 674 1112 652 944 674Z" fill="url(#cloudCoral)" opacity=".62"/>');
  body.push('<path d="M1440 170C1536 156 1620 166 1710 146C1642 174 1548 178 1440 186Z" fill="url(#cloudCool)" opacity=".45"/>');

  // Solar rays, halo and vermilion sun.
  body.push('<path d="M1392 492L760 0L1000 0Z" fill="url(#rayGrad)"/>');
  body.push('<path d="M1392 492L1500 0L1640 0Z" fill="url(#rayGrad)" opacity=".8"/>');
  body.push('<path d="M1392 492L1870 80L1920 220Z" fill="url(#rayGrad)" opacity=".65"/>');
  body.push('<circle cx="1392" cy="492" r="470" fill="url(#sunHalo)"/>');
  body.push('<circle cx="1392" cy="492" r="250" fill="url(#sunHaloTight)"/>');
  body.push('<circle cx="1392" cy="492" r="118" fill="#ff6b54" opacity=".22"/>');
  body.push('<circle cx="1392" cy="492" r="114" fill="url(#sunG)"/>');
  body.push('<circle cx="1392" cy="492" r="114" fill="none" stroke="#ffc39a" stroke-width="2" opacity=".8"/>');
  body.push('<circle cx="1392" cy="492" r="105" fill="none" stroke="#ffe6bf" stroke-width="1.2" opacity=".38"/>');
  body.push('<g clip-path="url(#sunClip)">');
  body.push('<rect x="1270" y="536" width="244" height="6" fill="#6a2560" opacity=".55"/>');
  body.push('<rect x="1270" y="554" width="244" height="9" fill="#54225c" opacity=".62"/>');
  body.push('<rect x="1270" y="576" width="244" height="5" fill="#7d2a5e" opacity=".55"/>');
  body.push('<rect x="1270" y="590" width="244" height="11" fill="#44205a" opacity=".7"/>');
  body.push('<path d="M1270 516C1330 510 1400 518 1514 512" fill="none" stroke="#ffe3b7" stroke-width="2" opacity=".35"/>');
  body.push('</g>');
  body.push('<path d="M1218 558C1288 548 1352 562 1418 552C1472 544 1524 552 1572 544C1510 564 1450 564 1384 570C1320 576 1268 568 1218 572Z" fill="#3b1e58" opacity=".38"/>');
  body.push('<path d="M1306 590C1352 584 1398 590 1444 584C1400 596 1352 596 1306 596Z" fill="#ffb48e" opacity=".26"/>');

  // Flock of birds crossing toward the sun.
  var birds = [
    ['birdA', 468, 216, 0.35, 0.78], ['birdB', 503, 238, 0.42, 0.82], ['birdA', 545, 204, 0.4, 0.84],
    ['birdB', 600, 224, 0.55, 0.88], ['birdA', 645, 198, 0.6, 0.86], ['birdB', 688, 214, 0.75, 0.9],
    ['birdA', 722, 188, 0.72, 0.88], ['birdB', 760, 206, 0.9, 0.9], ['birdA', 808, 180, 0.52, 0.82],
    ['birdB', 1130, 318, 0.55, 0.78], ['birdA', 1176, 298, 0.68, 0.82], ['birdB', 1214, 328, 0.48, 0.74],
    ['birdA', 1262, 310, 0.42, 0.7]
  ];
  for (var bi = 0; bi < birds.length; bi++) {
    var b = birds[bi];
    body.push('<use href="#' + b[0] + '" transform="translate(' + b[1] + ' ' + b[2] + ') scale(' + b[3] + ')" fill="#050916" opacity="' + b[4] + '"/>');
  }

  // Many tiers of indigo alpine peaks.
  body.push('<use href="#r1"/>');
  body.push('<rect x="0" y="560" width="1920" height="156" fill="url(#hazeBand)" opacity=".7"/>');
  body.push('<use href="#r2"/>');
  body.push('<use href="#r3"/>');
  body.push('<use href="#r4"/>');
  body.push('<rect x="0" y="560" width="1920" height="156" fill="url(#hazeBand)" opacity=".42"/>');
  body.push('<use href="#r5"/>');
  body.push('<use href="#r6"/>');
  body.push(miniTrees(P6,
    [138, 166, 188, 232, 256, 284, 332, 354, 398, 432, 472, 512, 548, 1218, 1246, 1280, 1312, 1346, 1380, 1422, 1458, 1496, 1530, 1570, 1600, 1640],
    [0.085, 0.07, 0.095, 0.08, 0.09, 0.075, 0.1, 0.08, 0.095, 0.085, 0.1, 0.08, 0.09, 0.08, 0.075, 0.095, 0.085, 0.07, 0.1, 0.08, 0.09, 0.075, 0.095, 0.085, 0.1, 0.08],
    611, '#0b102c'));
  body.push('<use href="#r7"/>');
  body.push(miniTrees(P7,
    [250, 274, 296, 326, 346, 382, 414, 438, 472, 496, 530, 556, 590, 1130, 1160, 1190, 1220, 1252, 1286, 1320, 1352, 1380, 1424, 1452, 1488, 1512, 1552, 1582, 1610],
    [0.14, 0.12, 0.16, 0.13, 0.17, 0.12, 0.15, 0.13, 0.18, 0.15, 0.13, 0.16, 0.12, 0.13, 0.16, 0.12, 0.17, 0.14, 0.12, 0.16, 0.13, 0.18, 0.14, 0.12, 0.16, 0.15, 0.12, 0.17, 0.13],
    733, '#060a1e'));
  body.push('<use href="#r8a"/><use href="#r8b"/>');

  // Lake base, mirrored peaks, glow pillars and broken reflections.
  body.push('<rect x="0" y="716" width="1920" height="364" fill="url(#lakeG)"/>');
  body.push('<g clip-path="url(#lakeClip)">');
  body.push('<use href="#r1" transform="translate(0 1432) scale(1 -1)" opacity=".5"/>');
  body.push('<use href="#r2" transform="translate(0 1432) scale(1 -1)" opacity=".45"/>');
  body.push('<use href="#r3" transform="translate(0 1432) scale(1 -1)" opacity=".4"/>');
  body.push('<use href="#r4" transform="translate(0 1432) scale(1 -1)" opacity=".34"/>');
  body.push('<use href="#r5" transform="translate(0 1432) scale(1 -1)" opacity=".28"/>');
  body.push('<use href="#r6" transform="translate(0 1432) scale(1 -1)" opacity=".2"/>');
  body.push('<rect x="0" y="716" width="1920" height="364" fill="url(#lakeFade)"/>');
  body.push('<ellipse cx="1392" cy="744" rx="470" ry="115" fill="url(#sunLakeGlow)"/>');
  body.push('<ellipse cx="440" cy="748" rx="240" ry="105" fill="url(#moonLakeGlow)" opacity=".8"/>');
  body.push('<path d="M1348 716L1436 716L1560 1060L1248 1060Z" fill="url(#sunPillar)"/>');
  body.push('<path d="M420 716L460 716L506 980L374 980Z" fill="url(#moonPillar)"/>');
  body.push(buildSunRipples());
  body.push(buildMoonRipples());
  body.push(buildShimmer());
  body.push('</g>');
  body.push('<rect x="0" y="716" width="1920" height="40" fill="url(#horizonMist)" opacity=".7"/>');

  // Left foreground: backdrop firs, jagged cliff, lit facets, front firs.
  body.push(treeRows(leftBack, false));
  body.push('<path d="' + cliffLPath + '" fill="url(#cliffG)"/>');
  body.push('<g clip-path="url(#clipL)">');
  body.push('<path d="' + bandPoly(cliffL, 18, 80) + '" fill="url(#rockWarm)" opacity=".62"/>');
  body.push('<path d="' + bandPoly(cliffL, 42, 168) + '" fill="url(#rockDark)" opacity=".55"/>');
  body.push('<path d="' + bandPoly(cliffL, 70, 250) + '" fill="url(#rockCool)" opacity=".22"/>');
  body.push(cliffFacets(cliffL, 1, 301, 44));
  body.push('</g>');
  body.push('<path d="' + cliffLTop + '" fill="none" stroke="#ff7c67" stroke-width="10" opacity=".12" stroke-linejoin="round" stroke-linecap="round"/>');
  body.push('<path d="' + cliffLTop + '" fill="none" stroke="url(#rimGrad)" stroke-width="2.6" stroke-linejoin="round" stroke-linecap="round"/>');
  body.push(treeRows(leftFront, false));

  // Right foreground: backdrop firs, jagged cliff, lit facets, front firs.
  body.push(treeRows(rightBack, true));
  body.push('<path d="' + cliffRPath + '" fill="url(#cliffG)"/>');
  body.push('<g clip-path="url(#clipR)">');
  body.push('<path d="' + bandPoly(cliffR, -18, 80) + '" fill="url(#rockWarm)" opacity=".62"/>');
  body.push('<path d="' + bandPoly(cliffR, -42, 168) + '" fill="url(#rockDark)" opacity=".55"/>');
  body.push('<path d="' + bandPoly(cliffR, -70, 250) + '" fill="url(#rockCool)" opacity=".22"/>');
  body.push(cliffFacets(cliffR, -1, 409, 44));
  body.push('</g>');
  body.push('<path d="' + cliffRTop + '" fill="none" stroke="#ff7c67" stroke-width="10" opacity=".12" stroke-linejoin="round" stroke-linecap="round"/>');
  body.push('<path d="' + cliffRTop + '" fill="none" stroke="url(#rimGrad)" stroke-width="2.6" stroke-linejoin="round" stroke-linecap="round"/>');
  body.push(treeRows(rightFront, true));

  // Warm and cool motes, vignette and film grain.
  body.push(buildMotes());
  body.push('<rect x="0" y="0" width="1920" height="1080" fill="url(#vignette)"/>');
  body.push('<rect x="0" y="0" width="1920" height="1080" fill="url(#grain)" opacity=".55"/>');

  var svg = '<svg xmlns="http://www.w3.org/2000/svg" width="1920" height="1080" viewBox="0 0 1920 1080" preserveAspectRatio="xMidYMid slice"><defs>' + defs.join('') + '</defs>' + body.join('') + '</svg>';

  SF.landscape = 'data:image/svg+xml;base64,' + base64(svg);
})();
