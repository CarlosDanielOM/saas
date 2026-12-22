"""The fighters' shared parts: joint tree, cloth strips, blades, crests and stance poses.
The skeleton and stances mirror the web version (duel-claude-3d-rig.ts, duel-claude-3d-motion.ts);
the bodies are sculpted in duel_bodies.py and duel_robes.py."""
import math
from mathutils import Matrix, Vector
from duel_geo import (PI, TAU, Geo, Shape, trs, euler, lathe, sphere, torus, cylinder, cone, capsule, rbox, octa, ico,
                      circle, plane, taper_tube, extrude, ring_extrude, solidify, grid)

HIP, THIGH, SHIN = 1.02, .46, .44
JOINT_AXIS = {'root': 'up', 'hp': 'up', 'sp': 'up', 'ch': 'up', 'nk': 'up', 'hd': 'up', 'bk': 'up',
              'sR': 'down', 'eR': 'down', 'wR': 'down', 'sL': 'down', 'eL': 'down', 'wL': 'down',
              'tR': 'down', 'kR': 'down', 'aR': 'down', 'tL': 'down', 'kL': 'down', 'aL': 'down', 'wp': 'fwd',
              # Parts the runtime moves or hides on their own (scaled to zero when hidden).
              'gb': 'up', 'gh': 'up', 'sh': 'up', 'o0': 'up', 'o1': 'up', 'o2': 'up'}
JOINT_LEN = {'root': .2, 'hp': .08, 'sp': .3, 'ch': .36, 'nk': .1, 'hd': .26, 'bk': .12, 'sR': .34, 'eR': .3, 'wR': .1,
             'sL': .34, 'eL': .3, 'wL': .1, 'tR': THIGH, 'kR': SHIN, 'aR': .08, 'tL': THIGH, 'kL': SHIN, 'aL': .08, 'wp': .5,
             'gb': .12, 'gh': .12, 'sh': .2, 'o0': .04, 'o1': .04, 'o2': .04}

PALETTE = {  # tint, cloth, clothDark  (left = violet, right = amber, enraged = crimson)
    'L': ('#b49cff', '#3b2a7a', '#1b1638'),
    'R': ('#ffc06b', '#8a4220', '#3b1b10'),
    'E': ('#ff3a55', '#6b1424', '#2d0710'),
}


class Node:
    def __init__(self, joint=None, p=(0, 0, 0), r=(0, 0, 0), s=(1, 1, 1), order='XYZ'):
        self.joint, self.p, self.r, self.s, self.order = joint, p, r, s, order
        self.children, self.parts, self.parent = [], [], None

    def child(self, p=(0, 0, 0), r=(0, 0, 0), s=(1, 1, 1), joint=None, order='XYZ'):
        n = Node(joint, p, r, s, order)
        n.parent = self
        self.children.append(n)
        return n

    def local(self):
        return trs(self.p, self.r, self.s, self.order)


def add(node, geo, mat, p=(0, 0, 0), r=(0, 0, 0), s=(1, 1, 1), weights=None):
    node.parts.append((geo, mat, trs(p, r, s), weights))
    return geo


# ---------------------------------------------------------------- cloth

def drape(width, length, cols, rows, rest=.12, taper=0., facing=1, flutter=1., stiff=1., seed=0., t=0., wind=.1,
          folds=0, fold_amp=0., thick=.006):
    """Static frame of the web version's chain cloth, at higher resolution with folds."""
    cols, rows = max(2, cols * 2), rows * 2
    seg = length / rows
    lift = max(-.5, min(1.45, wind))
    g = Geo()
    for r in range(rows + 1):
        g.v += [None] * (cols + 1)
    for c in range(cols + 1):
        u = c / cols - .5
        x, y, z = u * width, 0., 0.
        for r in range(rows + 1):
            v = r / rows
            if r > 0:
                wave = math.sin(t * (2.3 + wind * 3) - v * 5.5 + u * 2.4 + seed) * (.05 + wind * .16 + abs(lift) * .05) * flutter
                theta = (rest + lift * v ** (.7 * stiff) + wave * v) * facing
                phi = math.sin(t * 1.7 - v * 3.8 + u * 3 + seed) * .06 * v * flutter
                x += math.sin(phi) * seg - u * width * taper / rows
                y -= math.cos(theta) * math.cos(phi) * seg
                z -= math.sin(theta) * seg
            fz = math.sin(u * folds * TAU + seed * 3) * fold_amp * (.25 + v) if folds else 0
            g.v[r * (cols + 1) + c] = Vector((x, y, z + fz))
    grid(g, rows, cols, 0, lambda r, c: (c / cols, 1 - r / rows))
    # Everything a runtime needs to re-drape this strip with bone chains (cloth.json).
    g.cloth = dict(rows=rows, cols=cols, n=len(g.v), width=width, length=length, rest=rest, taper=taper, facing=facing,
                   flutter=flutter, stiff=stiff, seed=seed, wind=wind)
    return solidify(g, thick) if thick else g


# ---------------------------------------------------------------- blades

def blade_loft(length, width, tip, thick=.016, stations=34, fuller=.72):
    """Double-edged longsword: diamond section with a fuller, length +Z, edges ±Y, faces ±X."""
    g = Geo()
    ring = None
    for k in range(stations + 1):
        z = length * k / stations
        if z <= length - tip:
            w = width / 2 + (width * .42 - width / 2) * (z / (length - tip))
        else:
            q = (z - (length - tip)) / tip
            w = width * .42 * max(0., 1 - min(1., q) ** 1.6) ** .75
        t = thick * (1 - .55 * z / length) * (1 if z < length - tip else max(.08, 1 - min(1., (z - (length - tip)) / tip) ** 1.2))
        groove = fuller > 0 and z / length < fuller
        depth = t * (.5 if groove else 1.0) if z / length < fuller - .04 else t
        sec = [(0, w), (t * .62, w * .55), (t, w * .24), (depth, 0), (t, -w * .24), (t * .62, -w * .55), (0, -w),
               (-t * .62, -w * .55), (-t, -w * .24), (-depth, 0), (-t, w * .24), (-t * .62, w * .55)]
        ring = [g.vert(x, y, z) for x, y in sec]
    n = 12
    for k in range(stations):
        for i in range(n):
            a = k * n + i
            b = k * n + (i + 1) % n
            g.face((a, b, b + n, a + n), ((i / n, k / stations), ((i + 1) / n, k / stations), ((i + 1) / n, (k + 1) / stations), (i / n, (k + 1) / stations)))
    g.face(tuple(reversed(range(n))))
    return g.weld(1e-7)


def katana_loft(length, width, sori, thick=.0115, stations=36):
    """Curved single-edged blade: shinogi ridge, mune spine and a swept kissaki."""
    g = Geo()
    n = 8
    body = int(stations * .9)
    rows = []
    for k in range(stations + 1):
        if k <= body:
            q = k / body
            z = length * q
            c = sori * q * q
            w = width * (1 - .22 * q)
            edge, spine, t = c - w * .5, c + w * .5, thick * (1 - .3 * q)
        else:
            q = (k - body) / (stations - body)
            z = length + width * .55 * q
            c = sori
            w = width * .78 * (1 - q)
            spine = sori + width * .39 + (w * .5 - width * .39 * (1 - q)) * 0
            spine = sori + width * .39
            edge = spine - max(.0005, (width * .78) * (1 - q) ** 1.5)
            t = thick * .7 * (1 - q) + .0006
        span = spine - edge
        sec = [(0, edge), (t * .55, edge + span * .3), (t, edge + span * .7), (t * .7, spine - span * .04), (0, spine),
               (-t * .7, spine - span * .04), (-t, edge + span * .7), (-t * .55, edge + span * .3)]
        rows.append([g.vert(x, y, z) for x, y in sec])
    for k in range(stations):
        for i in range(n):
            a, b = rows[k][i], rows[k][(i + 1) % n]
            c, d = rows[k + 1][(i + 1) % n], rows[k + 1][i]
            g.face((a, b, c, d))
    g.face(tuple(reversed(rows[0])))
    tip = g.vert(0, sori + width * .39, length + width * .58)
    last = rows[-1]
    for i in range(n):
        g.face((last[i], last[(i + 1) % n], tip))
    return g.weld(1e-7).planar_uv(4)


# ---------------------------------------------------------------- rig

class Rig:
    def __init__(self, character, palette):
        self.character, self.palette = character, palette
        self.root = Node('root')
        self.j = {'root': self.root}

    def joint(self, parent, name, p, order='XYZ'):
        n = self.j[parent].child(p, joint=name, order=order)
        self.j[name] = n
        return n


def mats(palette):
    P = palette
    return {k: k for k in ('steel', 'dark', 'gold', 'leather', 'trim', 'skin', 'wood', 'lacquer', 'straw', 'tabi', 'hair',
                           'glass', 'shadow', 'paper', 'vialA', 'vialB', 'mon', 'mail')} | {
        'cloth': f'cloth_{P}', 'clothDark': f'clothDark_{P}', 'glow': f'glow_{P}', 'eye': f'eye_{P}',
        'crystal': f'crystal_{P}', 'scarf': f'scarf_{P}', 'runes': f'runes_{P}', 'aura': 'aura', 'plume': f'cloth_{P}'}


def star(points=16, r0=.075, r1=.035):
    return [((r1 if i % 2 else r0) * math.cos(i / points * TAU), (r1 if i % 2 else r0) * math.sin(i / points * TAU)) for i in range(points)]


def tomoe_crest():
    """The ronin's mon (crescent ring over three commas) as flat geometry, radius ~.1."""
    k = .11 / 128
    g = Geo()
    g.extend(ring_extrude([(math.cos(a / 64 * TAU) * 117 * k, math.sin(a / 64 * TAU) * 117 * k) for a in range(64)],
                          [(math.cos(a / 64 * TAU) * 107 * k, math.sin(a / 64 * TAU) * 107 * k) for a in range(64)], .003, 0.0005, .0005, 1, 64))
    for i in range(3):
        rot = Matrix.Rotation(-i * TAU / 3, 4, 'Z')
        head = [(math.cos(a / 24 * TAU) * 26 * k, (40 + math.sin(a / 24 * TAU) * 26) * k) for a in range(24)]
        tail = Shape().move(26 * k, 40 * k).quad(40 * k, -10 * k, -10 * k, -30 * k).quad(14 * k, 6 * k, -26 * k, 40 * k).closed()
        for pts in (head, tail):
            g.extend(extrude(pts, .003, 0, 0).transform(rot))
    return g


# ---------------------------------------------------------------- poses

STANCE = {
    'knight': dict(h=(0, -.05, 0), hp=(0, .15, 0), sp=(.04, 0, 0), ch=(.06, -.15, 0), nk=(0, 0, 0), hd=(-.04, 0, 0), sR=(-.45, 0, -.25), eR=(-1.0, 0, 0), wR=(.55, 0, 0),
                   sL=(-.7, 0, .2), eL=(-1.1, 0, 0), wL=(1.75, 0, 0), fR=(-.18, .08, -.26), fL=(.16, .08, .28)),
    'ronin': dict(h=(0, -.14, -.02), hp=(0, .35, 0), sp=(.1, 0, 0), ch=(.08, -.25, 0), nk=(0, 0, 0), hd=(-.08, .15, 0), sR=(-.5, 0, -.18), eR=(-.45, 0, 0), wR=(1.25, 0, 0),
                  sL=(-.35, 0, .15), eL=(-1.3, 0, 0), wL=(0, 0, 0), fR=(-.2, .08, -.36), fL=(.18, .08, .36)),
    'mage': dict(h=(0, 0, 0), hp=(0, .1, 0), sp=(0, 0, 0), ch=(0, -.1, 0), nk=(0, 0, 0), hd=(0, .05, 0), sR=(-.3, 0, -.3), eR=(-1.25, 0, 0), wR=(0, 0, 0),
                 sL=(-.2, 0, .25), eL=(-.7, 0, 0), wL=(0, 0, 0), fR=(-.14, .08, -.08), fL=(.14, .08, .12)),
}
ARM = ('hp', 'sp', 'ch', 'nk', 'hd', 'sR', 'eR', 'wR', 'sL', 'eL', 'wL')


def pose(character, t=0.0, seed=0.0):
    """Stance + idle breathing (motion.ts fighterPose before the battle starts).
    Returns {joint: (translation, rotation, order)} in each joint's parent frame."""
    st = STANCE[character]
    w = TAU / 3  # loopable 3 s breath cycle (web: 2.1 rad/s)
    b = math.sin(t * w + seed)
    h = Vector(st['h'])
    h.y += b * .012
    J = {k: list(st[k]) for k in ARM}
    J['ch'][0] += b * .025
    J['hd'][0] -= b * .02
    J['sR'][0] += math.sin(t * w + seed + .6) * .03
    J['sL'][0] += math.sin(t * w + seed + 1.6) * .03
    root_y = .06 + math.sin(t * w + seed) * .04 if character == 'mage' else 0.0
    out = {'root': (Vector((0, root_y, 0)), Matrix.Identity(4))}
    for k in ARM:
        out[k] = (h.copy() if k == 'hp' else Vector((0, 0, 0)), euler(J[k]))
    # Leg IK (scene.ts apply): feet are planted in root space.
    hpM = Matrix.Translation(Vector((0, HIP, 0)) + h) @ euler(J['hp'])
    inv = hpM.inverted()
    for s, x in (('R', -.13), ('L', .13)):
        d = inv @ Vector(st['f' + s]) - Vector((x, -.04, 0))
        phi = math.atan2(d.x, -d.y)
        dy, dz = -math.hypot(d.x, d.y), d.z
        ln = max(.15, min(THIGH + SHIN - .002, math.hypot(dy, dz)))
        knee = PI - math.acos(max(-1, min(1, (THIGH ** 2 + SHIN ** 2 - ln ** 2) / (2 * THIGH * SHIN))))
        alpha = math.atan2(dz, -dy)
        beta = math.acos(max(-1, min(1, (THIGH ** 2 + ln ** 2 - SHIN ** 2) / (2 * THIGH * ln))))
        out['t' + s] = (Vector((0, 0, 0)), euler((-(alpha + beta), 0, phi), 'ZYX'))
        out['k' + s] = (Vector((0, 0, 0)), euler((knee, 0, 0)))
        out['a' + s] = (Vector((0, 0, 0)), euler((alpha + beta - knee - J['hp'][0], -J['hp'][1] * .6, -phi)))
    if character == 'mage':  # the book bobs and turns
        out['bk'] = (Vector((math.sin(t * w) * .05, math.sin(t * w * 2) * .07, 0)), euler((math.sin(t * w) * .08, t * w * .0, 0)))
    return out
