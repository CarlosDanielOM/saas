import { GLTFLoader, type GLTF } from 'three/addons/loaders/GLTFLoader.js';
import { MeshoptDecoder } from 'three/addons/libs/meshopt_decoder.module.js';
import type { DuelCharacter } from '../duel-battle';
import { LOOKS, type FighterKey } from './duel-claude-3d-looks';

/**
 * Baked Blender assets for the extreme duel (sources: dimasite/tools/duel-blender): one model
 * per look and fighter, with its own textures. Files come from the HTTP cache after their first
 * download; only the most recently used models stay parsed, so a long stream does not
 * collect all nine in memory.
 */
export const DUEL_ASSETS = '/assets/duel3d/';
export const CHARACTERS: readonly DuelCharacter[] = ['knight', 'mage', 'ronin'];
/** Parsed fighters kept for the next duel (a duel uses two). */
const KEEP_PARSED = 4;

/** One cloth strip skinned to bone chains (written by build_duel.py). */
export interface ClothSpec {
  parent: string; chains: { bones: string[]; u: number }[];
  rest: number; taper: number; facing: number; flutter: number; stiff: number; seed: number; width: number; length: number;
  /** The wind the strip was draped with in Blender (0.1 when absent). */
  wind?: number;
}
export interface FighterAsset { gltf: GLTF; cloth: ClothSpec[] }

let loader: GLTFLoader | null = null;
const models = new Map<string, Promise<GLTF>>();
let cloth: Promise<Partial<Record<FighterKey, ClothSpec[]>>> | null = null;
let warmed = false;
const ARENA = 'duel_arena';

/** A failed download is forgotten, so the next duel can retry it. */
function model(name: string): Promise<GLTF> {
  let promise = models.get(name);
  if (!promise) {
    if (!loader) { loader = new GLTFLoader(); loader.setMeshoptDecoder(MeshoptDecoder); }
    promise = loader.loadAsync(`${DUEL_ASSETS}${name}.glb`); models.set(name, promise);
    const started = promise; started.catch(() => { if (models.get(name) === started) models.delete(name); });
  }
  return promise;
}

function clothSpecs(): Promise<Partial<Record<FighterKey, ClothSpec[]>>> {
  if (!cloth) {
    const promise = fetch(`${DUEL_ASSETS}cloth.json`).then(r => { if (!r.ok) throw new Error(`cloth.json ${r.status}`); return r.json(); });
    promise.catch(() => { if (cloth === promise) cloth = null; });
    cloth = promise;
  }
  return cloth;
}

export async function fighterAsset(key: FighterKey): Promise<FighterAsset> {
  const pending = model(key);
  // Most recently used last; the oldest fighters beyond the limit are parsed again when needed.
  models.delete(key); models.set(key, pending);
  const fighters = [...models.keys()].filter(name => name !== ARENA);
  for (const name of fighters.slice(0, Math.max(0, fighters.length - KEEP_PARSED))) models.delete(name);
  const [gltf, specs] = await Promise.all([pending, clothSpecs()]);
  return { gltf, cloth: specs[key] ?? [] };
}

export function arenaAsset(): Promise<GLTF> { return model(ARENA); }

/**
 * Called when a channel uses the extreme tier, before any duel starts: downloads the fighters
 * into the HTTP cache one at a time, so the stream's connection is never busy with more than
 * one file. Nothing is parsed until a duel needs it, and the arena is not preloaded: OBS
 * overlays are transparent and never draw it.
 */
export async function preloadDuel3d(): Promise<void> {
  if (warmed) return; warmed = true;
  clothSpecs().catch(() => undefined);
  for (const look of LOOKS) for (const character of CHARACTERS) {
    try { await (await fetch(`${DUEL_ASSETS}${look}_${character}.glb`, { priority: 'low' } as RequestInit)).arrayBuffer(); } catch { /* The duel downloads it when it needs it. */ }
  }
}
