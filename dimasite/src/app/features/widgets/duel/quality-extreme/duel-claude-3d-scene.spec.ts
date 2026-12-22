import * as T from 'three';
import { describe, expect, it, vi } from 'vitest';
import { DuelClaude3dScene, type DuelSceneState } from './duel-claude-3d-scene';

describe('duel shader preparation failure recovery', () => {
  it('restores the existing render target if optional preparation fails and does not retry every frame', () => {
    const original = {}, hdr = {}, dataset: Record<string, string> = {};
    let current = original;
    const compile = vi.fn(() => { throw new Error('driver preparation unavailable'); });
    const renderer = { getRenderTarget: () => current, setRenderTarget: (target: object) => { current = target; }, compile };
    // Exercise lifecycle handling without constructing a WebGL context in the unit runner.
    const scene = Object.assign(Object.create(DuelClaude3dScene.prototype), {
      renderer, composer: { renderTarget1: hdr }, canvas: { dataset }, scene: {}, camera: {},
      shadersFor: null, shadersTransparent: false, shaderPreparationCount: 0,
    }) as { prepareShaders(state: DuelSceneState): void };
    const state = { battle: {}, transparent: false } as DuelSceneState;
    expect(() => scene.prepareShaders(state)).not.toThrow();
    expect(current).toBe(original);
    expect(dataset['shaderPrep']).toBe('deferred');
    expect(Number(dataset['shaderPreparationMs'])).toBeGreaterThanOrEqual(0);
    scene.prepareShaders(state);
    expect(compile).toHaveBeenCalledTimes(1);
    expect(dataset['shaderPreparationCount']).toBe('1');
  });
});

describe('duel model lifetime', () => {
  const fighters = (left: string, right: string) => ({ fighters: { left, right }, enraged: null });
  /** A scene without a WebGL context: only its bookkeeping of loaded files. */
  function bookkeeping(state: { battle: unknown }) {
    const failure = vi.fn(), dispose = vi.fn();
    const scene = Object.assign(Object.create(DuelClaude3dScene.prototype), { loaded: new Map(), loading: new Set(), dead: false, dirty: false, canvas: { dataset: {} }, state: () => state, failure, dispose }) as {
      loaded: Map<string, unknown>; need(key: string, load: () => Promise<unknown>): unknown; releaseUnused(battle: unknown): void;
    };
    return { scene, failure, dispose };
  }
  const settle = () => new Promise(resolve => setTimeout(resolve));

  it('ignores a download that belongs to a replaced battle, whether it fails or arrives', async () => {
    const state = { battle: fighters('knight', 'mage') }, { scene, failure, dispose } = bookkeeping(state);
    let arrive = (_: unknown) => {}, fail = (_: Error) => {};
    scene.need('model:comic_knight', () => new Promise(resolve => { arrive = resolve; })); scene.need('model:dark_mage', () => new Promise((_, reject) => { fail = reject; }));
    state.battle = fighters('ronin', 'ronin');
    arrive({}); fail(new Error('offline')); await settle();
    expect(scene.loaded.size).toBe(0); expect(failure).not.toHaveBeenCalled(); expect(dispose).not.toHaveBeenCalled();
    scene.need('model:dark_ronin', () => Promise.reject(new Error('offline'))); await settle();
    expect(failure).toHaveBeenCalledTimes(1);
  });

  it('frees the fighters of earlier battles on the graphics card, and only those', () => {
    const { scene } = bookkeeping({ battle: null }), freed: string[] = [];
    for (const key of ['comic_knight', 'dark_mage', 'dark_ronin']) {
      const map = new T.Texture(), mesh = new T.Mesh(new T.BufferGeometry(), new T.MeshStandardMaterial({ map }));
      map.addEventListener('dispose', () => freed.push(`${key} texture`)); mesh.geometry.addEventListener('dispose', () => freed.push(`${key} geometry`));
      scene.loaded.set(`model:${key}`, { gltf: { scene: new T.Group().add(mesh) }, cloth: [] });
    }
    scene.releaseUnused(fighters('knight', 'ronin'));
    expect(freed.sort()).toEqual(['dark_mage geometry', 'dark_mage texture']);
    expect([...scene.loaded.keys()]).toEqual(['model:comic_knight', 'model:dark_ronin']);
  });
});
