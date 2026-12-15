import { afterEach, describe, expect, it } from 'vitest';

import { collectReplayBoxes, isInPrivateZone, isSensitiveField, replayControlOf, replayRoleOf, type SchematicView } from './replay-schematic';

function html(markup: string): HTMLElement {
  const root = document.createElement('div');
  root.innerHTML = markup;
  document.body.appendChild(root);
  return root;
}

interface Placed {
  el: Element;
  rect: { left: number; top: number; right: number; bottom: number };
}

/** Gives elements fixed rectangles and hit-tests the last (top-most) one that contains a point. */
function place(items: Placed[], width = 400, height = 800): SchematicView {
  for (const { el, rect } of items) {
    (el as HTMLElement).getBoundingClientRect = () =>
      ({ ...rect, x: rect.left, y: rect.top, width: rect.right - rect.left, height: rect.bottom - rect.top, toJSON: () => ({}) }) as DOMRect;
  }
  return {
    width,
    height,
    hitTest: (x, y) => {
      for (let i = items.length - 1; i >= 0; i--) {
        const { el, rect } = items[i];
        if (x >= rect.left && x < rect.right && y >= rect.top && y < rect.bottom) return el;
      }
      return null;
    }
  };
}

afterEach(() => {
  document.body.innerHTML = '';
});

describe('replay roles', () => {
  it('classifies controls and landmarks from markup only', () => {
    const root = html(`
      <nav id="nav"></nav><h2 id="h"></h2><section id="s"></section><div class="lf-tile" id="tile"></div>
      <a id="link" href="/x"></a><a id="back" class="lf-back" href="/y"></a>
      <button id="plain" type="button"></button>
      <form><button id="submit"></button><input id="text" /><input id="search" type="search" /></form>
      <button id="del" type="button"><app-lf-icon name="trash"></app-lf-icon></button>
      <button id="add" type="button"><app-lf-icon name="plus"></app-lf-icon></button>
      <button id="danger" type="button" class="lf-btn lf-btn--danger"></button>
      <button id="close" type="button" class="lf-modal__close"></button>
      <button id="chip" type="button" class="lf-chip" aria-pressed="true"></button>
      <button id="menu" type="button" aria-haspopup="menu"></button>
      <input id="box" type="checkbox" /><span id="sw" role="switch"></span><select id="sel"></select>
      <button id="tab" role="tab"></button><div id="dlg" role="dialog"></div>
      <button id="explicit" data-replay-role="help"></button><button id="bogus" data-replay-role="secret"></button>
      <p id="text-only"></p>
    `);
    const role = (id: string) => replayRoleOf(root.querySelector(`#${id}`)!);
    expect(role('nav')).toBe('nav');
    expect(role('h')).toBe('heading');
    expect(role('s')).toBe('panel');
    expect(role('tile')).toBe('panel');
    expect(role('link')).toBe('link');
    expect(role('back')).toBe('back');
    expect(role('plain')).toBe('button');
    expect(role('submit')).toBe('save');
    expect(role('text')).toBe('field');
    expect(role('search')).toBe('search');
    expect(role('del')).toBe('delete');
    expect(role('add')).toBe('add');
    expect(role('danger')).toBe('delete');
    expect(role('close')).toBe('cancel');
    expect(role('chip')).toBe('filter');
    expect(role('menu')).toBe('menu');
    expect(role('box')).toBe('toggle');
    expect(role('sw')).toBe('toggle');
    expect(role('sel')).toBe('select');
    expect(role('tab')).toBe('tab');
    expect(role('dlg')).toBe('dialog');
    expect(role('explicit')).toBe('help');
    expect(role('bogus')).toBe('button');
    expect(role('text-only')).toBeNull();
  });

  it('finds the control an event hit', () => {
    const root = html('<section><button id="b"><span id="inner"></span></button></section>');
    expect(replayControlOf(root.querySelector('#inner'))).toBe(root.querySelector('#b'));
    expect(replayControlOf(root.querySelector('section'))).toBeNull();
  });
});

describe('replay private zones', () => {
  it('covers chat, the assistant, billing, editors, media, frames and sensitive fields', () => {
    const root = html(`
      <div data-replay-private><button id="a"></button></div>
      <app-assistant-root><button id="b"></button></app-assistant-root>
      <app-upgrade-modal><button id="c"></button></app-upgrade-modal>
      <textarea id="d"></textarea><div contenteditable="true"><span id="e"></span></div>
      <div contenteditable="false"><span id="f"></span></div>
      <ul role="log"><li id="g"></li></ul><iframe id="h"></iframe><video id="i"></video>
      <input id="pw" type="password" /><input id="mail" type="email" /><input id="tok" name="apiToken" />
      <input id="otp" autocomplete="one-time-code" /><input id="plain" name="commandName" />
    `);
    const at = (id: string) => isInPrivateZone(root.querySelector(`#${id}`));
    for (const id of ['a', 'b', 'c', 'd', 'e', 'g', 'h', 'i', 'pw', 'mail', 'tok', 'otp']) expect(at(id), id).toBe(true);
    expect(at('f')).toBe(false);
    expect(at('plain')).toBe(false);
    expect(isSensitiveField(root.querySelector('#plain')!)).toBe(false);
    expect(isSensitiveField(root.querySelector('#pw')!)).toBe(true);
  });
});

describe('replay boxes', () => {
  it('returns only roles and clipped geometry for visible, non-private controls', () => {
    const root = html(`
      <section id="panel"><h2 id="title">Secret title</h2>
        <button id="del" type="button"><app-lf-icon name="trash"></app-lf-icon>Delete Airhorn</button>
        <input id="pw" type="password" value="hunter2" />
        <div data-replay-private id="zone"><button id="hidden"></button></div>
      </section>
    `);
    const $ = (id: string) => root.querySelector(`#${id}`)!;
    const view = place([
      { el: $('panel'), rect: { left: 0, top: 0, right: 400, bottom: 800 } },
      { el: $('title'), rect: { left: 20, top: 20, right: 380, bottom: 60 } },
      { el: $('del'), rect: { left: 20, top: 100, right: 200, bottom: 144 } },
      { el: $('pw'), rect: { left: 20, top: 200, right: 380, bottom: 244 } },
      { el: $('zone'), rect: { left: 0, top: 300, right: 400, bottom: 500 } },
      { el: $('hidden'), rect: { left: 20, top: 320, right: 200, bottom: 364 } }
    ]);
    const boxes = collectReplayBoxes(view);
    expect(boxes.map((box) => box.role).sort()).toEqual(['delete', 'heading', 'panel']);
    for (const box of boxes) {
      expect(Object.keys(box).sort()).toEqual(['h', 'role', 'w', 'x', 'y']);
      expect(box.x + box.w).toBeLessThanOrEqual(1000);
      expect(box.y + box.h).toBeLessThanOrEqual(1000);
    }
    // Largest first.
    expect(boxes[0].role).toBe('panel');
    expect(JSON.stringify(boxes)).not.toMatch(/Secret|Airhorn|hunter2|zone|title|pw/);
  });

  it('keeps at most 32 boxes, the most telling roles first', () => {
    const buttons = Array.from({ length: 60 }, (_, i) => `<button id="b${i}" type="button"></button>`).join('');
    const root = html(`<div role="dialog" id="dlg"><button id="save" type="submit"></button>${buttons}</div>`);
    const items: Placed[] = [{ el: root.querySelector('#dlg')!, rect: { left: 0, top: 0, right: 400, bottom: 800 } }];
    items.push({ el: root.querySelector('#save')!, rect: { left: 300, top: 760, right: 400, bottom: 800 } });
    for (let i = 0; i < 60; i++) {
      const col = i % 6;
      const row = Math.floor(i / 6);
      items.push({ el: root.querySelector(`#b${i}`)!, rect: { left: col * 66, top: row * 70, right: col * 66 + 60, bottom: row * 70 + 60 } });
    }
    const boxes = collectReplayBoxes(place(items));
    expect(boxes.length).toBe(32);
    expect(boxes.some((box) => box.role === 'dialog')).toBe(true);
    expect(boxes.some((box) => box.role === 'save')).toBe(true);
  });

  it('survives a page without hit testing', () => {
    expect(collectReplayBoxes({ width: 400, height: 800, hitTest: () => null })).toEqual([]);
    expect(collectReplayBoxes({ width: 0, height: 800, hitTest: () => document.body })).toEqual([]);
  });
});
