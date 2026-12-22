"""Extra materials, then a painterly pass on every fighter material: cavities darken, exposed
edges wear, cloth fades toward the hem. All of it bakes into the color and roughness maps."""
import bpy
from duel_materials import MB, metal, lin

FLAT = ('glow', 'eye', 'crystal', 'vial', 'glass', 'runes', 'aura', 'shadow')

def extra():
    metal('steel', '#98a2b8', .40, .1); metal('iron', '#69718a', .42, .05); metal('dark', '#2c3040', .42, .15)
    metal('gold', '#cf9d4e', .36, .2, .7); metal('brass', '#c08a48', .38, .1)
    b = MB('fur'); n = b.noise(b.coord('Object'), 60, 6); b.principled(color=b.mixcol(n, lin('#17131a'), lin('#4a3f47')), rough=.95, normal=b.bump(n, .4, .004))
    b = MB('horn'); g = b.coord('Object'); w = b.wave(g, 30, 'Z', dist=3, detail=3)
    b.principled(color=b.mixcol(b.maprange(w, 0, 1, .2, .9), lin('#1c1512'), lin('#6b5a48')), rough=.5, coat=.2, normal=b.bump(w, .3, .003))
    b = MB('skinPale'); b.principled(color=lin('#c9a28c'), rough=.55)
    b = MB('hairDark'); s = b.noise(b.coord('Object'), 90, 5); b.principled(color=b.mixcol(s, lin('#0f0d12'), lin('#33303c')), rough=.45, normal=b.bump(s, .3, .003))
    b = MB('bandage'); g = b.coord('Object'); s = b.wave(g, 22, 'Z', dist=1.2, detail=3, profile='SAW'); b.principled(color=b.mixcol(s, lin('#a89a80'), lin('#d9ceb4')), rough=.9, normal=b.bump(s, .5, .004))
    b = MB('oni'); g = b.noise(b.coord('Object'), 40, 6); b.principled(color=b.mixcol(g, lin('#4c0d12'), lin('#8f1f22')), rough=.32, coat=.6, normal=b.bump(g, .08, .002))
    b = MB('trim'); n = b.noise(b.coord('Object'), 120, 5); b.principled(color=b.mixcol(n, lin('#a97a35'), lin('#d9ad5f')), metal=.15, rough=.6, sheen=.4, sheen_tint=lin('#ffe2a8'), normal=b.bump(n, .2, .002)); b.m.use_backface_culling = False
    b = MB('lacquerRed'); b.principled(color=lin('#5a1518'), rough=.3, coat=.6)

def rage():
    """Charred steel split by molten cracks, cloth burning from the hem."""
    b = MB('glowEmber'); g = b.node('ShaderNodeSeparateXYZ'); b.link(b.node('ShaderNodeUVMap', uv_map='UVMap').outputs[0], g.inputs[0])
    b.principled(color=lin('#ff7a2a'), rough=.6, emit=b.ramp(g.outputs[0], [(0, lin('#ffd070')), (.4, lin('#ff6a18')), (1, lin('#d01208'))]), estr=3.2)
    def burn(name, scale, width, hem=None, strength=5.):
        mat = bpy.data.materials[name]; nt = mat.node_tree; p = next(n for n in nt.nodes if n.type == 'BSDF_PRINCIPLED')
        b = MB.__new__(MB); b.m, b.t, b.n, b.x = mat, nt, nt.nodes, -1600; o = b.coord('Object'); n = b.noise(o, 5, 6, .65)
        wob = b.node('ShaderNodeVectorMath', operation='ADD'); b.link(o, wob.inputs[0]); nn = b.node('ShaderNodeTexNoise', Scale=9., Detail=4.); b.link(o, nn.inputs['Vector']); sc = b.node('ShaderNodeVectorMath', operation='SCALE'); b.link(nn.outputs['Color'], sc.inputs[0]); sc.inputs['Scale'].default_value = .09; b.link(sc.outputs[0], wob.inputs[1])
        if hem is None:
            d = b.voronoi(wob.outputs[0], scale, 'DISTANCE_TO_EDGE'); k = b.math('MULTIPLY', b.maprange(d, width, 0.), b.maprange(n, .46, .6))
        else:
            z = b.node('ShaderNodeSeparateXYZ'); b.link(o, z.inputs[0]); h = b.maprange(b.math('ADD', z.outputs[2], b.math('MULTIPLY', b.math('SUBTRACT', n, .5), .55)), hem[1], hem[0]); k = b.math('POWER', h, 2.2)
        b.set(p.inputs['Emission Color'], b.ramp(k, [(0, lin('#7a0a04')), (.5, lin('#ff3c0c')), (1, lin('#ffb450'))])); b.set(p.inputs['Emission Strength'], b.math('MULTIPLY', k, strength))
    metal('iron', '#3d3a44', .46, .05); metal('brass', '#7d4a30', .42, .1); metal('dark', '#2a262d', .5, .05)
    for n in ('iron', 'steel', 'oni', 'lacquerRed', 'horn'): burn(n, 8.5 if n != 'oni' else 13., .05)
    burn('cloth_E', 0, 0, (.10, .50), 3.2); burn('clothDark_E', 0, 0, (.02, .40), 2.4)
    sk = MB('skin'); g = sk.noise(sk.coord('Object'), 30, 6); sk.principled(color=sk.mixcol(g, lin('#4a3d42'), lin('#8d7a78')), rough=.6)

def enrich():
    for mat in list(bpy.data.materials):
        if mat.name.startswith(FLAT) or not mat.node_tree or mat.get('_rich'): continue
        nt = mat.node_tree; p = next((n for n in nt.nodes if n.type == 'BSDF_PRINCIPLED'), None)
        if p is None: continue
        mat['_rich'] = 1; b = MB.__new__(MB); b.m, b.t, b.n, b.x = mat, nt, nt.nodes, -900
        s = p.inputs['Base Color']; base = s.links[0].from_socket if s.is_linked else tuple(s.default_value)
        met = p.inputs['Metallic'].default_value > .5
        ao = b.node('ShaderNodeAmbientOcclusion', samples=8, Distance=.055); cav = b.maprange(ao.outputs['AO'], .25, .95)
        point = b.node('ShaderNodeNewGeometry').outputs['Pointiness']; grime = b.noise(b.coord('Object'), 14, 6, .62)
        wear = b.math('MULTIPLY', b.maprange(point, .53, .60), b.maprange(grime, .35, .6))
        k = lambda c: b.mixcol(1.0, base, (c, c, c, 1), 'MULTIPLY')
        darkc = b.mixcol(1.0, base, (.24, .22, .32, 1), 'MULTIPLY')
        col = b.mixcol(cav, darkc, base); col = b.mixcol(b.math('MULTIPLY', b.maprange(grime, .55, .3), .38), col, darkc)
        col = b.mixcol(b.math('MULTIPLY', wear, .75 if met else .3), col, b.mixcol(1.0 if not met else .6, base, (.85, .87, .93, 1), 'SCREEN' if not met else 'MIX') if met else b.mixcol(.35, base, (1, 1, 1, 1)))
        b.set(s, col)
        r = p.inputs['Roughness']; rv = r.links[0].from_socket if r.is_linked else r.default_value
        if met: b.set(r, b.math('ADD', rv, b.math('SUBTRACT', b.math('MULTIPLY', b.math('SUBTRACT', 1.0, cav), .28), b.math('MULTIPLY', wear, .12)), True))
