import * as T from 'three';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { GLTF } from 'three/addons/loaders/GLTFLoader.js';
import { GLTFLoader } from 'three/addons/loaders/GLTFLoader.js';
import { celShade, fighterKey, inkMaterial, lookOf } from './duel-claude-3d-looks';

describe('duel looks', () => {
  it('challenger comic, challenged dark, the enraged streamer burning on either side', () => {
    const fighters = { left: 'mage', right: 'ronin' } as const;
    expect([fighterKey({ fighters, enraged: null }, 'left'), fighterKey({ fighters, enraged: null }, 'right')]).toEqual(['comic_mage', 'dark_ronin']);
    expect([lookOf({ enraged: 'right' }, 'left'), lookOf({ enraged: 'right' }, 'right')]).toEqual(['comic', 'rage']);
    expect([lookOf({ enraged: 'left' }, 'left'), lookOf({ enraged: 'left' }, 'right')]).toEqual(['rage', 'dark']);
    expect(lookOf({}, 'left')).toBe('comic');
  });

  it('patches the shader chunks three.js really has (an upgrade that renames one fails here)', () => {
    const cel = { fragmentShader: T.ShaderLib.standard.fragmentShader }; celShade(cel);
    expect(cel.fragmentShader).toContain('float celMetal'); expect(cel.fragmentShader).toContain('outgoingLight=c+totalEmissiveRadiance');
    const ink = { vertexShader: T.ShaderLib.basic.vertexShader } as T.WebGLProgramParametersWithUniforms;
    inkMaterial().onBeforeCompile(ink, null as unknown as T.WebGLRenderer);
    expect(ink.vertexShader).toContain('float l=length(objectNormal)');
  });
});

describe('duel fighter downloads', () => {
  afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.resetModules(); });
  const load = async () => { vi.resetModules(); return import('./duel-claude-3d-library'); };

  it('keeps only the latest fighters parsed and forgets a failed download', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => ({ ok: true, json: async () => ({ dark_mage: [{ parent: 'hp' }] }) })));
    const parse = vi.spyOn(GLTFLoader.prototype, 'loadAsync').mockImplementation(async url => ({ url }) as unknown as GLTF);
    const { fighterAsset } = await load();
    expect((await fighterAsset('dark_mage')).cloth).toHaveLength(1);
    for (const key of ['comic_knight', 'dark_ronin', 'comic_mage'] as const) await fighterAsset(key);
    await fighterAsset('dark_mage'); expect(parse).toHaveBeenCalledTimes(4); // still parsed, now the most recent
    await fighterAsset('rage_knight'); await fighterAsset('dark_mage'); expect(parse).toHaveBeenCalledTimes(5);
    await fighterAsset('comic_knight'); expect(parse).toHaveBeenCalledTimes(6); // the oldest was dropped
    parse.mockRejectedValueOnce(new Error('offline'));
    await expect(fighterAsset('rage_mage')).rejects.toThrow('offline');
    await expect(fighterAsset('rage_mage')).resolves.toBeDefined();
  });

  it('warms the cache one file at a time, survives a failure and never parses', async () => {
    let open = 0, most = 0; const urls: string[] = [];
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('.json')) return { ok: true, json: async () => ({}) };
      urls.push(url); most = Math.max(most, ++open); await Promise.resolve(); if (url.includes('dark_mage')) { open--; throw new Error('offline'); }
      return { ok: true, arrayBuffer: async () => { open--; return new ArrayBuffer(0); } };
    }));
    const parse = vi.spyOn(GLTFLoader.prototype, 'loadAsync');
    const { preloadDuel3d } = await load();
    await Promise.all([preloadDuel3d(), preloadDuel3d()]);
    expect(new Set(urls).size).toBe(9); expect(urls).toHaveLength(9); expect(most).toBe(1); expect(parse).not.toHaveBeenCalled();
  });
});
