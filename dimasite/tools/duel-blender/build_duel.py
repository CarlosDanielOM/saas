"""Build one look of the 3D duel's fighters (quality-extreme) and the arena in Blender.

    blender -b --factory-startup -P build_duel.py -- --look comic|dark|rage [options]

Options:
    --only knight,mage,ronin   build only these fighters
    --render                   also render stills (front, face, back) to renders/
    --samples N                Cycles samples for the stills (default 24)

Outputs: duel_<look>.blend (git-ignored) and this look's entries in public/assets/duel3d/cloth.json.
Then run bake_web.py for the browser assets (baked textures, GLBs).
"""
import json
import math
import os
import sys
import time

import bpy
import bmesh
from mathutils import Matrix, Vector

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
argv = sys.argv[sys.argv.index('--') + 1:] if '--' in sys.argv else []


def opt(name, default=None):
    return argv[argv.index(name) + 1] if name in argv else default


LOOK = opt('--look')
if LOOK not in ('comic', 'dark', 'rage'):
    sys.exit('--look comic|dark|rage is required')
os.environ['DUEL_LOOK'] = LOOK
PALETTE = {'comic': 'L', 'dark': 'R', 'rage': 'E'}[LOOK]  # violet left, amber right, crimson enraged
SAMPLES = int(opt('--samples', 24))
RENDER = '--render' in argv

import duel_geo as G  # noqa: E402
import duel_bodies as F  # noqa: E402
import duel_looks as L  # noqa: E402
import duel_materials as M  # noqa: E402
import duel_arena as A  # noqa: E402

OUT_R = os.path.join(HERE, 'renders')

t0 = time.time()


def log(*a):
    print(f'[duel {time.time() - t0:6.1f}s]', *a, flush=True)


def bl(x, y, z):
    """three.js point -> blender point."""
    return Vector((x, -z, y))


# ---------------------------------------------------------------- scene reset

bpy.ops.wm.read_factory_settings(use_empty=True)
scene = bpy.context.scene
scene.name = 'Duel'


def collection(name, parent=None):
    c = bpy.data.collections.new(name)
    (parent or scene.collection).children.link(c)
    return c


# ---------------------------------------------------------------- mesh baking

def make_mesh(name, parts, coll, smooth_angle=50):
    """parts: (geo, material, three-space matrix, weights) -> one multi-material mesh object.
    weights: bone name, per-vertex [{bone: w}], or None."""
    verts, faces, uvs, mi, smooth, shade, mats = [], [], [], [], [], [], []
    groups, attrs = {}, {}
    for geo, mat, Mx, wts in parts:
        W = G.C @ Mx
        base = len(verts)
        verts.extend(W @ v for v in geo.v)
        if mat not in mats:
            mats.append(mat)
        k = mats.index(mat)
        for f, uv in zip(geo.f, geo.uv):
            faces.append([i + base for i in f])
            uvs.extend(uv)
            mi.append(k)
            smooth.append(not geo.flat)
        shade.extend([getattr(geo, 'shade', .5)] * len(geo.v))
        for an, vals in getattr(geo, 'attrs', {}).items():
            attrs.setdefault(an, [0.0] * base).extend(vals)
        for an in attrs:
            attrs[an].extend([0.0] * (len(verts) - len(attrs[an])))
        if isinstance(wts, str):
            groups.setdefault(wts, {}).setdefault(1.0, []).extend(range(base, base + len(geo.v)))
        elif wts is not None:
            for i, d in enumerate(wts):
                for b, w in d.items():
                    if w > 1e-4:
                        groups.setdefault(b, {}).setdefault(round(w, 3), []).append(base + i)
    me = bpy.data.meshes.new(name)
    me.from_pydata([tuple(v) for v in verts], [], faces)
    uvl = me.uv_layers.new(name='UVMap')
    uvl.data.foreach_set('uv', [c for uv in uvs for c in uv])
    me.polygons.foreach_set('material_index', mi)
    for m in mats:
        me.materials.append(bpy.data.materials[m])
    if any(s != .5 for s in shade):
        me.attributes.new('shade', 'FLOAT', 'POINT').data.foreach_set('value', shade)
    for an, vals in attrs.items():
        me.attributes.new(an, 'FLOAT', 'POINT').data.foreach_set('value', vals)
    bm = bmesh.new()
    bm.from_mesh(me)
    bmesh.ops.recalc_face_normals(bm, faces=bm.faces)
    bm.to_mesh(me)
    bm.free()
    me.polygons.foreach_set('use_smooth', smooth)
    me.set_sharp_from_angle(angle=math.radians(smooth_angle))
    me.update()
    ob = bpy.data.objects.new(name, me)
    coll.objects.link(ob)
    for b, by_w in groups.items():
        vg = ob.vertex_groups.get(b) or ob.vertex_groups.new(name=b)
        for w, idx in by_w.items():
            vg.add(idx, w, 'REPLACE')
    return ob


AXIS = {'up': Matrix.Identity(4), 'down': Matrix.Rotation(math.pi, 4, 'Z'), 'fwd': Matrix.Rotation(math.pi / 2, 4, 'X')}


def collect_parts(rig):
    parts, rest = [], {}

    def walk(node, Mw, bone):
        Mw = Mw @ node.local()
        b = node.joint or bone
        if node.joint:
            rest[node.joint] = (Mw.copy(), node.parent.joint if node.parent and node.parent.joint else _joint_parent(node))
        for geo, mat, L, w in node.parts:
            parts.append((geo, mat, Mw @ L, w if w is not None else b))
        for c in node.children:
            walk(c, Mw, b)
    walk(rig.root, Matrix(), 'root')
    return parts, rest


def _joint_parent(node):
    p = node.parent
    while p is not None and not p.joint:
        p = p.parent
    return p.joint if p else None


def cloth_rig(geo, Mw, parent, tag):
    """Bone chains along a draped strip (1 chain, or 3 side by side for wide cloth) and smooth
    skin weights: the attachment row stays on the parent, each row blends between bone centers."""
    cl = geo.cloth
    rows, cols, n = cl['rows'], cl['cols'], cl['n']
    nch = 3 if cl['width'] > .4 else 1
    K = max(3, min(7, round(cl['length'] / .2)))
    centers = [(ci + .5) / nch for ci in range(nch)]
    chains = []
    xaxis = (Mw.to_3x3() @ Vector((1, 0, 0))).normalized()
    for ci, cu in enumerate(centers):
        c = min(cols, max(0, round(cu * cols)))
        pts = [Mw @ geo.v[round(k / K * rows) * (cols + 1) + c] for k in range(K + 1)]
        chains.append(dict(names=[f'{tag}{ci}_{k}' for k in range(K)], pts=pts, xaxis=xaxis, u=c / cols - .5, parent=parent))
    weights = []
    for i in range(len(geo.v)):
        r, c = divmod(i % n, cols + 1)
        uu, s = c / cols, r / rows * K
        if nch == 1 or uu <= centers[0]:
            cw = [1.0] + [0.0] * (nch - 1)
        elif uu >= centers[-1]:
            cw = [0.0] * (nch - 1) + [1.0]
        else:
            j = int((uu - centers[0]) * nch)
            t = (uu - centers[j]) * nch
            cw = [0.0] * nch
            cw[j], cw[j + 1] = 1 - t, t
        d = {}
        for ci, w in enumerate(cw):
            if w <= 0:
                continue
            nm = chains[ci]['names']
            if s < .5:
                d[parent] = d.get(parent, 0) + w * (1 - 2 * s)
                d[nm[0]] = d.get(nm[0], 0) + w * 2 * s
            elif s >= K - .5:
                d[nm[-1]] = d.get(nm[-1], 0) + w
            else:
                k = int(s - .5)
                t = s - .5 - k
                d[nm[k]] = d.get(nm[k], 0) + w * (1 - t)
                d[nm[k + 1]] = d.get(nm[k + 1], 0) + w * t
        weights.append(d)
    spec = {k: cl[k] for k in ('rest', 'taper', 'facing', 'flutter', 'stiff', 'seed', 'width', 'length', 'wind')}
    return chains, weights, spec


def build_fighter(character, palette):
    name = f'{character}_{palette}'
    coll = collection(f'Fighter_{name}', fighters_coll)
    rig = F.build(character, palette)
    parts, rest = collect_parts(rig)
    chains, manifest = [], []
    for pi, (geo, mat, Mw, w) in enumerate(parts):
        if getattr(geo, 'cloth', None) and isinstance(w, str):
            ch, weights, spec = cloth_rig(geo, Mw, w, f'cl{len(manifest)}_')
            parts[pi] = (geo, mat, Mw, weights)
            chains += ch
            manifest.append(dict(spec, parent=w, parent_axis=F.JOINT_AXIS[w],
                                 chains=[dict(bones=c['names'], u=c['u']) for c in ch]))
    arm = bpy.data.armatures.new(f'{name}_rig')
    ao = bpy.data.objects.new(f'{name}_rig', arm)
    coll.objects.link(ao)
    ao.show_in_front = True
    arm.display_type = 'STICK'
    bpy.context.view_layer.objects.active = ao
    bpy.ops.object.mode_set(mode='EDIT')
    for jn, (Mw, parent) in rest.items():
        eb = arm.edit_bones.new(jn)
        eb.head, eb.tail = (0, 0, 0), (0, F.JOINT_LEN[jn], 0)
        eb.matrix = G.C @ Matrix.Translation(Mw.to_translation()) @ AXIS[F.JOINT_AXIS[jn]]
        if parent:
            eb.parent = arm.edit_bones[parent]
    for c in chains:
        prev = c['parent']
        for k, nm in enumerate(c['names']):
            h, t = G.C @ c['pts'][k], G.C @ c['pts'][k + 1]
            Y = (t - h).normalized()
            X = (G.C.to_3x3() @ c['xaxis'])
            X = (X - Y * X.dot(Y)).normalized()
            Z = X.cross(Y)
            eb = arm.edit_bones.new(nm)
            eb.head, eb.tail = (0, 0, 0), (0, max(.02, (t - h).length), 0)
            mx = Matrix((X, Y, Z)).transposed().to_4x4()
            mx.translation = h
            eb.matrix = mx
            eb.parent = arm.edit_bones[prev]
            prev = nm
    bpy.ops.object.mode_set(mode='OBJECT')
    CLOTH[name] = manifest
    me = make_mesh(name, parts, coll)
    me.parent = ao
    mod = me.modifiers.new('Armature', 'ARMATURE')
    mod.object = ao
    for pb in ao.pose.bones:
        pb.rotation_mode = 'QUATERNION'
    # Idle loop: stance + breathing (90 frames @ 30 fps), sampled with the leg IK solved per key.
    seed = 0 if palette == 'L' else 1.7
    ao.animation_data_create()
    act = bpy.data.actions.new(f'{name}_Idle')
    ao.animation_data.action = act
    for f in range(0, 91, 6):
        apply_pose(ao, F.pose(character, f / 30, seed))
        for pb in ao.pose.bones:
            pb.keyframe_insert('location', frame=f)
            pb.keyframe_insert('rotation_quaternion', frame=f)
    apply_pose(ao, F.pose(character, 0, seed))
    tris = sum(len(p.vertices) - 2 for p in me.data.polygons)
    log(f'{name}: {len(me.data.vertices)} verts, {tris} tris, {len(me.data.materials)} materials, {len(arm.bones)} bones ({len(chains)} cloth chains)')
    return ao, me


def apply_pose(ao, P):
    for jn, (t, R) in P.items():
        pb = ao.pose.bones.get(jn)
        if pb is None:
            continue
        Ax = AXIS[F.JOINT_AXIS[jn]]
        pb.matrix_basis = Ax.inverted() @ Matrix.Translation(t) @ R @ Ax


# ---------------------------------------------------------------- build

log('materials')
M.build_fighter_materials()
L.extra()
if LOOK == 'rage':
    L.rage()
L.enrich()
M.build_arena_materials()
scene.world = M.build_world()
for _m in bpy.data.materials:
    _m.use_fake_user = True  # Blender drops unused materials on save

fighters_coll = collection('Fighters')
CLOTH = {}
rigs = {}
for character in (opt('--only') or 'knight,mage,ronin').split(','):
    ao, me = build_fighter(character, PALETTE)
    rigs[ao.name.replace('_rig', '')] = (ao, me)

log('arena')
arena_coll = collection('Arena')
fx_coll = collection('Arena_FX', arena_coll)
arena = {}
FX = {'Arena_Corona', 'Arena_Flames', 'Arena_Mist', 'Arena_MistFront', 'Arena_Shafts', 'Arena_Motes'}
for name, parts in A.build().items():
    ob = make_mesh(name, parts, fx_coll if name in FX else arena_coll, smooth_angle=40)
    arena[name] = ob
    if name in FX:  # light-free FX: no shadows, not seen by bounce light
        ob.visible_shadow = False
        ob.visible_diffuse = name in ('Arena_Flames',)
        ob.visible_glossy = name in ('Arena_Flames', 'Arena_Corona', 'Arena_Motes')
        ob.visible_transmission = False
        ob.visible_volume_scatter = False
for nm in ('Arena_Runes',):
    arena[nm].visible_shadow = False
tris = sum(sum(len(p.vertices) - 2 for p in o.data.polygons) for o in arena.values())
log(f'arena: {len(arena)} objects, {tris} tris')

for ao, _ in rigs.values():
    ao.matrix_world = Matrix.Identity(4)
bpy.ops.wm.save_as_mainfile(filepath=os.path.join(HERE, f'duel_{LOOK}.blend'), compress=True)
log(f'saved duel_{LOOK}.blend')

# ---------------------------------------------------------------- cloth manifest

PATH = os.path.join(HERE, '..', '..', 'public', 'assets', 'duel3d', 'cloth.json')
manifest = json.load(open(PATH)) if os.path.exists(PATH) else {}
manifest.update({f'{LOOK}_{name.split("_")[0]}': spec for name, spec in CLOTH.items()})
with open(PATH, 'w') as fh:
    json.dump(dict(sorted(manifest.items())), fh, separators=(',', ':'))
log('updated cloth.json')

# ---------------------------------------------------------------- stills (Cycles, neutral studio light)

if not RENDER:
    log('done')
    sys.exit(0)
studio = collection('Studio')


def bl_look(ob, target):
    ob.rotation_euler = (bl(*target) - ob.location).to_track_quat('-Z', 'Y').to_euler()


for pos, color, power, size in (((-2.5, 3.6, 4), '#ffffff', 260, 2.5), ((3, 2, 3.5), '#9fb0ff', 90, 3), ((1.5, 3, -3.5), '#c9b4ff', 260, 1.5)):
    ld = bpy.data.lights.new('Studio', 'AREA')
    ld.color, ld.energy, ld.size = M.lin(color)[:3], power, size
    ob = bpy.data.objects.new('Studio', ld)
    studio.objects.link(ob)
    ob.location = bl(*pos)
    bl_look(ob, (0, 1.2, 0))
cam = bpy.data.objects.new('Camera', bpy.data.cameras.new('Camera'))
studio.objects.link(cam)
scene.camera = cam
cam.data.sensor_fit = 'VERTICAL'
scene.render.engine = 'CYCLES'
scene.cycles.samples, scene.cycles.max_bounces, scene.cycles.use_denoising = SAMPLES, 3, True
scene.render.resolution_x, scene.render.resolution_y = 640, 860
os.makedirs(OUT_R, exist_ok=True)
for ob in arena.values():
    ob.hide_render = True
for name in rigs:
    for other, (ao, me) in rigs.items():
        me.hide_render = other != name
    for view, yaw, pos, look, fov in (('front', .55, (0, 1.35, 5.4), (0, 1.17, 0), 27), ('face', -.35, (0, 1.95, 2.0), (0, 1.78, 0), 30), ('back', 2.6, (0, 1.4, 5.4), (0, 1.17, 0), 27)):
        rigs[name][0].matrix_world = G.C @ G.trs((0, 0, 0), (0, yaw, 0)) @ G.C.inverted()
        cam.location = bl(*pos)
        bl_look(cam, look)
        cam.data.angle_y = math.radians(fov)
        scene.render.filepath = os.path.join(OUT_R, f'{LOOK}_{name.split("_")[0]}_{view}.png')
        bpy.ops.render.render(write_still=True)
log('done')
