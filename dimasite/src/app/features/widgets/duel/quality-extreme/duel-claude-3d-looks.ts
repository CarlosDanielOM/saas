import * as T from 'three';
import type { DuelBattle, DuelCharacter, DuelSide } from '../duel-battle';
import { Particles, type ClaudeAssets } from './duel-claude-3d-assets';

/**
 * Who a fighter is on stage: the challenger (left, violet) fights in the comic look, the
 * challenged (right, amber) in the dark one, and the enraged streamer, on either side, in the
 * burning one. Every look has its own models; a thin ink outline ties them together.
 */
export type Look = 'comic' | 'dark' | 'rage';
export const LOOKS: readonly Look[] = ['comic', 'dark', 'rage'];
export type FighterKey = `${Look}_${DuelCharacter}`;

export function lookOf(battle: Pick<DuelBattle, 'enraged'>, side: DuelSide): Look {
  return battle.enraged === side ? 'rage' : side === 'left' ? 'comic' : 'dark';
}
export function fighterKey(battle: Pick<DuelBattle, 'enraged' | 'fighters'>, side: DuelSide): FighterKey {
  return `${lookOf(battle, side)}_${battle.fighters[side]}`;
}

/** Outline width in metres (about 1.5 px at 1080p from the fight camera). */
const INK_WIDTH = .0065;

/** Flat comic shading: the lit result is quantized into shadow, base and light bands. Metal keeps two hard glints. */
export function celShade(shader: { fragmentShader: string }): void {
  shader.fragmentShader = shader.fragmentShader
    .replace('#include <metalnessmap_fragment>', '#include <metalnessmap_fragment>\nfloat celMetal=metalnessFactor;metalnessFactor=0.;')
    .replace('#include <opaque_fragment>', `{vec3 albedo=diffuseColor.rgb;albedo=mix(vec3(dot(albedo,vec3(.3,.59,.11))),albedo,1.35);
      float lit=dot(reflectedLight.directDiffuse+reflectedLight.indirectDiffuse,vec3(.333))/max(dot(diffuseColor.rgb,vec3(.333)),.004);
      float base=smoothstep(.40,.44,lit),light=smoothstep(1.05,1.12,lit);
      vec3 c=mix(albedo*mix(vec3(.34,.30,.55),vec3(.95),base),albedo*1.35+.02,light);
      float glint=dot(normal,normalize(vec3(-.45,.62,.64))),side=dot(normal,normalize(vec3(.7,.1,.5)));
      c+=celMetal*(smoothstep(.93,.945,glint)*vec3(.75)+smoothstep(.80,.81,side)*(1.-smoothstep(.86,.87,side))*vec3(.22));
      c+=smoothstep(.72,.75,1.-max(dot(normal,normalize(vViewPosition)),0.))*base*vec3(.30,.26,.42);
      outgoingLight=c+totalEmissiveRadiance;}
      #include <opaque_fragment>`);
}

/**
 * The outline: the fighter's light shell pushed out along its normals, back faces only. The
 * width is added after skinning (mesh quantization scales the raw positions); a hidden prop's
 * bone is collapsed to a point, so its shell gets no width either.
 */
export function inkMaterial(): T.MeshBasicMaterial {
  const material = new T.MeshBasicMaterial({ color: '#0b0814', side: T.BackSide, fog: false });
  material.onBeforeCompile = shader => {
    shader.vertexShader = shader.vertexShader.replace('#include <skinning_vertex>', `#include <skinning_vertex>
      {float l=length(objectNormal);transformed+=objectNormal/max(l,1e-5)*step(.01,l)*${INK_WIDTH};}`);
  };
  material.customProgramCacheKey = () => 'duel-ink';
  return material;
}

/** The enraged fighter's heat: a soft glow standing behind them (always facing the camera, so it has no edge) and rising embers. */
export class Heat {
  readonly mesh: T.Mesh<T.PlaneGeometry, T.ShaderMaterial>;
  readonly embers: Particles;
  private static readonly A = new T.Color(2.2, .7, .2);
  private static readonly B = new T.Color(1.6, .25, .12);
  constructor(assets: ClaudeAssets) {
    this.mesh = new T.Mesh(new T.PlaneGeometry(3, 3.9), new T.ShaderMaterial({
      transparent: true, depthWrite: false, blending: T.AdditiveBlending, side: T.DoubleSide, toneMapped: false,
      uniforms: { uTime: { value: 0 }, uColor: { value: new T.Color('#ff2a30') } },
      vertexShader: 'varying vec2 vUv;void main(){vUv=uv;vec4 c=modelViewMatrix*vec4(0.,0.,0.,1.);c.xy+=position.xy;c.z-=.6;gl_Position=projectionMatrix*c;}',
      fragmentShader: `varying vec2 vUv;uniform float uTime;uniform vec3 uColor;float h(vec2 p){return fract(sin(dot(p,vec2(12.9898,78.233)))*43758.5453);}
        float n(vec2 p){vec2 i=floor(p),f=fract(p);f=f*f*(3.-2.*f);return mix(mix(h(i),h(i+vec2(1,0)),f.x),mix(h(i+vec2(0,1)),h(i+vec2(1,1)),f.x),f.y);}
        void main(){vec2 p=vUv*2.-1.;float y=vUv.y,f=n(vec2(p.x*3.4+9.,y*3.4-uTime*1.7))*.65+n(vec2(p.x*6.+3.,y*6.-uTime*2.6))*.35;
          float a=max(0.,1.-dot(p,p));a*=a*a*(.25+f*1.1);gl_FragColor=vec4(uColor*a*.2,1.);}`,
    }));
    this.mesh.position.y = 1.3; this.mesh.frustumCulled = false;
    this.embers = new Particles(60, assets.radial, 17);
  }
  update(clock: number): void {
    this.mesh.material.uniforms['uTime'].value = clock;
    this.embers.set(4, { x: 0, y: .05, z: 0 }, clock, { life: 3.2, speed: 2.5, radius: .75, size: 3, a: Heat.A, b: Heat.B });
  }
  get owned(): (T.Material | T.BufferGeometry)[] { return [this.mesh.geometry, this.mesh.material, this.embers.points.geometry, this.embers.material]; }
}
