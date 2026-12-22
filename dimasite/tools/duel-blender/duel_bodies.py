"""Sculpted Knight, Mage and Ronin. Same joints, props and cloth contract as duel_fighters.py.
DUEL_LOOK (set by build_duel.py --look): 'comic' the challenger, the known characters; 'dark' the challenged,
their dark-fantasy redesign; 'rage' the enraged streamer, charred and burning."""
import math, os, random
import numpy as np
from mathutils import Matrix, Vector
from duel_geo import (PI, TAU, Geo, Shape, trs, octa, ico, rbox, torus, sphere, cylinder, taper_tube, extrude, circle, euler)
import duel_fighters as F
from duel_fighters import (JOINT_AXIS, JOINT_LEN, PALETTE, Node, Rig, add, drape, blade_loft, katana_loft, mats, pose, HIP, THIGH, SHIN,
                           star, tomoe_crest)
from duel_sculpt import *

STYLE = os.environ.get('DUEL_LOOK', 'comic')
RAGE = STYLE == 'rage'          # the enraged streamer: charred, cracked, burning
DARK = STYLE in ('dark', 'rage')


def put(rig, geo, mat, w):
    """A part in absolute rest coordinates. w: bone name or per-vertex function."""
    rig.root.parts.append((geo, mat, Matrix(), w if isinstance(w, str) else [w(v) for v in geo.v]))
    return geo


def both(rig, geo, mat, w):
    """geo is sculpted on the character's left (+X); the right side is its mirror."""
    for s in 'LR':
        g = geo if s == 'L' else mirror(geo)
        put(rig, g, mat, (w.replace('*', s) if isinstance(w, str) else (lambda v, s=s: {k.replace('*', s): x for k, x in w(v).items()})))


def arm_w(v): return chain(v.y, [('s*', 0, 0), ('e*', 1.385, 1.275), ('w*', 1.06, 1.0)])
def leg_w(v): return chain(v.y, [('hp', 0, 0), ('t*', 1.05, .9), ('k*', .585, .465), ('a*', .13, .05)])
def torso_w(v): return chain(-v.y, [('hp', 0, 0), ('sp', -1.06, -1.18), ('ch', -1.32, -1.46), ('nk', -1.75, -1.82), ('hd', -1.86, -1.92)])


def anatomy(rig, sh, mat, bulk=1., neck=None):
    """A continuous body under everything, so no pose opens a gap between pieces."""
    b = bulk
    torso = U(ell((0, 1.0, 0), (.165*b, .13, .125*b)), cap((0, 1.05, 0), (0, 1.32, .005), .12*b, .13*b), ell((0, 1.49, 0), (.19*b, .2, .135*b)),
              cap((-sh*.78, 1.655, 0), (sh*.78, 1.655, 0), .062*b), k=.07)
    put(rig, mesh(torso, (-.4, .82, -.22), (.4, 1.76, .22), .011, 2200), mat, torso_w)
    put(rig, mesh(U(cap((0, 1.66, -.012), (0, 1.9, .012), .06*b), k=.02), (-.1, 1.6, -.1), (.1, 1.96, .1), .009, 500), neck or mat, torso_w)
    leg = U(cap((.125, .97, 0), (.13, .53, .008), .098*b, .062*b), ell((.13, .36, -.02), (.056*b, .14, .06*b)), cap((.13, .53, .005), (.13, .08, -.005), .056*b, .038), k=.05)
    both(rig, mesh(leg, (0, .03, -.13), (.27, 1.08, .13), .01, 1500), mat, leg_w)
    arm = U(ell((sh, 1.645, 0), (.078*b, .085, .078*b)), cap((sh, 1.63, 0), (sh, 1.34, 0), .06*b, .046*b), ell((sh, 1.24, 0), (.05*b, .1, .052*b)), cap((sh, 1.34, 0), (sh, 1.03, 0), .045*b, .03), k=.045)
    both(rig, mesh(arm, (sh-.12, .99, -.12), (sh+.12, 1.76, .12), .009, 1400), mat, arm_w)


def fist(x, r=1., grip=.024):
    """Closed around a handle that runs forward (+Z) through (x, .96, .02); thumb on the inside (-X here)."""
    c = (x, .96, .02); parts = [box((x+.006, .995, .02), (.03*r, .034*r, .046*r), .016), cap((x, 1.04, .008), (x, 1.0, .015), .03*r, .034*r)]
    R = grip+.013*r
    for i in range(4):
        z = .058-i*.026*r; k = (1.0, 1.06, 1.0, .88)[i]
        a = [2.0, 1.1, .1, -.9, -1.9]
        pts = [(x+math.sin(t+PI/2)*0+math.cos(t-PI/2+PI/2)*R*k, .96+math.sin(t)*R*k, z) for t in [.9, .1, -.8, -1.7, -2.6]]
        parts.append(path(pts, [.0145*r, .0145*r, .0135*r, .0125*r, .011*r]))
    parts.append(path([(x-.012, 1.0, .05), (x-.034, .985, .072), (x-.03, .958, .078)], [.016*r, .0145*r, .012*r]))
    return U(*parts, k=.007)


def open_hand(x, r=1.):
    """A relaxed, casting hand: slightly spread, curled fingers."""
    parts = [ell((x, .985, .005), (.02*r, .046*r, .04*r)), cap((x, 1.04, 0), (x, 1.01, 0), .026*r, .026*r)]
    for i in range(4):
        z = .038-i*.024; L = (.075, .084, .078, .06)[i]*r; s = (i-1.4)*-.012
        parts.append(path([(x, .955, z), (x-.004, .955-L*.45, z+s), (x-.02, .955-L*.8, z+s*1.7), (x-.036, .955-L, z+s*2)], [.0125*r, .0115*r, .0105*r, .0085*r]))
    parts.append(path([(x-.004, 1.0, .03), (x-.018, .97, .064), (x-.03, .94, .078)], [.015*r, .0125*r, .010*r]))
    return U(*parts, k=.009)


def head(rig, mat, eye, brow=0., eyes=True, old=False):
    """A real face: brow, sockets, nose, cheekbones, lips, jaw, ears."""
    c = lambda x, y, z: (x, y, z)
    sym = lambda g: U(*[g(s) for s in (-1, 1)])
    f = U(ell((0, 2.0, -.012), (.09, .108, .112)), ell((0, 1.925, .022), (.066, .078, .078)), k=.05)
    f = U(f, cap((-.045, 2.012, .083), (.045, 2.012, .083), .015), sym(lambda s: ell((s*.05, 1.955, .062), (.024, .02, .024))), k=.022)
    f = cut(f, sym(lambda s: ell((s*.034, 1.986, .108), (.023, .015, .022))), k=.014)
    f = U(f, cap((0, 2.005, .094), (0, 1.952, .118), .0085, .0145), sym(lambda s: sph((s*.011, 1.948, .108), .009)), k=.012)
    f = U(f, ell((0, 1.914, .094), (.024, .0085, .012)), ell((0, 1.899, .09), (.021, .009, .012)), ell((0, 1.868, .078), (.024, .02, .02)), k=.009)
    f = U(f, sym(lambda s: ell((s*.09, 1.972, -.008), (.011, .03, .019))), k=.008)
    if old: f = cut(f, sym(lambda s: ell((s*.058, 1.922, .085), (.014, .026, .018))), k=.02)
    put(rig, mesh(f, (-.12, 1.82, -.14), (.12, 2.13, .15), .0042, 5200, smooth=1), mat, 'hd')
    if eyes:
        for s in (-1, 1): put(rig, mesh(ell((s*.034, 1.984, .083), (.0165, .0085, .014)), (s*.034-.03, 1.96, .05), (s*.034+.03, 2.01, .11), .0035, 160), eye, 'hd')


# ================================================================ knight

def knight(rig, m):
    sh, steel, gold = .33, m['steel'], 'brass' if DARK else m['gold']
    if DARK: steel = 'iron'
    anatomy(rig, sh, m['mail'], 1.06)
    P = lambda f, lo, hi, mat, w, h=.006, t=1800: put(rig, mesh(f, lo, hi, h, t), mat, w)
    B = lambda f, lo, hi, mat, w, h=.006, t=1500: both(rig, mesh(f, lo, hi, h, t), mat, w)

    def armour(both_, body, o, th, region, lo, hi, w, h=.006, t=1600, edge=.014, trim=gold):
        """A plate with a rolled, gilded edge."""
        fn = B if both_ else P
        fn(plate(body, o, th, region), lo, hi, steel, w, h, t)
        if trim: fn(plate(body, (lambda x, y, z: (o(x, y, z) if callable(o) else o)-.003), th+.0085, rim(region, edge)), lo, hi, trim, w, h, max(700, t//2))

    # Cuirass: a barrel chest with a keel and a tucked waist.
    chest = U(ell((0, 1.52, .006), (.235, .235, .168)), ell((0, 1.34, .004), (.172, .17, .132)), k=.07)
    keel = lambda x, y, z: .03+np.where(z > 0, .02*np.exp(-(x/.035)**2)*np.exp(-((y-1.47)/.2)**2), 0)
    reg = cut(band(1.265, 1.735), sph((sh*1.03, 1.665, 0), .118), sph((-sh*1.03, 1.665, 0), .118), cone((0, 0, 0), [(1.5, .0), (1.64, .07), (1.74, .125)], 1, .95), k=.012)
    armour(0, chest, keel, .014, reg, (-.34, 1.24, -.27), (.34, 1.77, .27), 'ch', .006, 4200)
    # Pectoral line and engraved collar.
    pec = lambda x, y, z: np.abs(y-(1.43+1.6*x*x))-.0055
    P(I(plate(chest, lambda x, y, z: keel(x, y, z)+.011, .008, pec), lambda x, y, z: .07-z, lambda x, y, z: np.abs(x)-.19), (-.24, 1.4, .02), (.24, 1.52, .26), gold, 'ch', .005, 1100)
    sun = poly2([(p[0], p[1]+1.545) for p in star(16, .062, .027)])
    P(I(plate(chest, lambda x, y, z: keel(x, y, z)+.012, .012, lambda x, y, z: sun(x, y)), lambda x, y, z: -z), (-.08, 1.46, .1), (.08, 1.63, .26), m['glow'], 'ch', .0042, 900)
    gor = cone((0, 0, .004), [(1.66, .148), (1.72, .108), (1.8, .1), (1.845, .118)], 1, .98)
    armour(0, gor, 0, .012, band(1.675, 1.84), (-.2, 1.64, -.2), (.2, 1.87, .2), 'nk', .0055, 1500)
    # Plackart and fauld: overlapping lames that flare over the hips.
    waist = cone((0, 0, 0), [(1.36, .183), (1.24, .166), (1.13, .178)], 1, .76)
    for i in range(3): armour(0, waist, .012+i*.006, .009, band(1.265-i*.052, 1.335-i*.052), (-.27, 1.1, -.2), (.27, 1.37, .2), 'sp', .0055, 1100, .009)
    P(U(tor((0, 1.125, 0), .188, .021, 1, .78)), (-.23, 1.09, -.19), (.23, 1.16, .19), m['leather'], 'hp', .006, 900)
    hips = cone((0, 0, 0), [(1.14, .195), (1.0, .232), (.86, .285)], 1, .8)
    for i in range(3): armour(0, hips, i*.007, .009, lambda x, y, z, i=i: np.maximum(1.04-i*.058+.35*x*x*(z > 0)-y, y-(1.118-i*.058)), (-.34, .88, -.29), (.34, 1.13, .29), 'hp', .006, 1300, .009)
    P(U(box((0, 1.125, .162), (.042, .036, .014), .01), sph((0, 1.125, .176), .02), k=.01), (-.06, 1.08, .13), (.06, 1.17, .21), m['gold'], 'hp', .004, 500)
    # Mail skirt under the lames.
    fold = lambda a, v: 1+.05*v*math.cos(a*13)
    put(rig, sheet(lambda a, v: (math.sin(a)*(.235+.085*v)*fold(a, v), .98-.24*v+.012*math.cos(a*13)*v, math.cos(a)*(.19+.075*v)*fold(a, v)), 8, 104, .007), m['mail'], lambda v: hem_w(v, .98, .74, .42))
    # Tassets hang from the fauld and follow the thigh.
    thigh = cap((.15, .98, 0), (.14, .53, .008), .118, .078)
    tas = lambda x, y, z: smax(np.maximum(.655+.9*np.abs(np.arctan2(x-.14, z)-.45)*.11-y, y-.93), np.abs(np.arctan2(x-.14, z)-.45)-.85, .02)
    armour(1, thigh, lambda x, y, z: .035+.05*np.clip((y-.7)/.2, 0, 1), .011, tas, (.0, .63, -.12), (.36, .95, .24), 't*', .006, 1500)
    # Pauldrons: a domed cap, sliding lames and a standing guard at the neck.
    big = 1.14 if DARK else 1.
    dome = rot(ell((sh+.018, 1.672, 0), (.145*big, .13*big, .152*big)), (sh, 1.67, 0), 'z', -.16)
    for i, (a, b) in enumerate(((1.655, 1.9), (1.605, 1.675), (1.556, 1.624), (1.508, 1.574))):
        armour(1, dome, -.007*i-(.012 if i == 3 else 0), .011, I(band(a, b), lambda x, y, z: (sh-.115)-x+0*y), (sh-.16, 1.47, -.21), (sh+.24, 1.86, .21), 's*', .006, 1900 if i == 0 else 900, .012)
    haute = rot(ell((sh-.045, 1.79, .0), (.045, .1, .125)), (sh, 1.7, 0), 'z', -.28)
    armour(1, haute, 0, .01, lambda x, y, z: np.maximum(1.745-y, x-(sh-.035)), (sh-.17, 1.7, -.16), (sh+.06, 1.94, .16), 's*', .0055, 1100, .011)
    B(U(*[sph((sh+.018+.146*big*math.sin(t)*.72, 1.672+.13*big*.70, .152*big*math.cos(t)*.72), .0105) for t in (.2, .75, 1.3, 1.85, 2.4, 2.95)]), (sh, 1.66, -.17), (sh+.18, 1.83, .17), m['gold'], 's*', .004, 500)
    # Arms: rerebrace, winged couter, fluted vambrace, flared cuff and an articulated gauntlet.
    flute = lambda n, a, cx=sh: lambda x, y, z: a*np.cos(np.arctan2(x-cx, z)*n)
    armour(1, cap((sh, 1.58, 0), (sh, 1.38, 0), .072, .062), .006, .009, band(1.4, 1.56), (sh-.12, 1.36, -.12), (sh+.12, 1.6, .12), 's*', .0055, 900, .01)
    B(U(ell((sh, 1.335, -.004), (.071, .066, .076)), cap((sh, 1.335, -.05), (sh, 1.335, -.105), .03, .005), k=.03), (sh-.1, 1.24, -.13), (sh+.1, 1.43, .1), steel, 'e*', .0055, 1000)
    wing = rot(ell((sh+.075, 1.34, -.012), (.012, .078, .07)), (sh, 1.335, 0), 'z', -.2)
    B(off(wing, 0), (sh+.02, 1.23, -.1), (sh+.13, 1.45, .08), steel, 'e*', .0045, 800); B(plate(wing, -.001, .006, lambda x, y, z: .82-np.sqrt(((y-1.34)/.078)**2+((z+.012)/.07)**2)), (sh+.02, 1.23, -.1), (sh+.13, 1.45, .08), gold, 'e*', .0045, 600)
    armour(1, off(cone((sh, 0, 0), [(1.31, .062), (1.24, .069), (1.1, .05)]), flute(9, .0025)), .004, .009, band(1.115, 1.3), (sh-.11, 1.08, -.11), (sh+.11, 1.33, .11), 'e*', .005, 1300, .011)
    armour(1, cone((sh, 0, 0), [(1.165, .083), (1.1, .058), (1.04, .046)]), .004, .008, lambda x, y, z: np.maximum(1.035-y, y-(1.14+.25*(x-sh))), (sh-.12, 1.02, -.12), (sh+.13, 1.2, .12), 'w*', .005, 1100, .01)
    B(fist(sh, 1.14), (sh-.09, .88, -.07), (sh+.09, 1.06, .13), steel, 'w*', .0042, 2600)
    B(plate(ell((sh+.012, .985, .02), (.036, .05, .055)), .004, .008, lambda x, y, z: np.maximum(sh+.012-x, .965-y)), (sh, .93, -.05), (sh+.08, 1.05, .1), gold if DARK else steel, 'w*', .0045, 500)
    # Legs: cuisse, winged poleyn, keeled greave and a pointed, lamed sabaton.
    ridge = lambda a: lambda x, y, z: np.where(z > 0, a*np.exp(-((x-.13)/.018)**2), 0)
    armour(1, cap((.128, .97, 0), (.13, .53, .008), .1, .068), lambda x, y, z: .01+ridge(.008)(x, y, z), .009, band(.6, .86), (0, .57, -.15), (.28, .89, .15), 't*', .006, 1300, .011)
    B(U(ell((.13, .52, .014), (.076, .074, .076)), cap((.13, .52, .07), (.13, .525, .108), .03, .006), k=.03), (.03, .42, -.08), (.23, .62, .14), steel, 'k*', .0055, 1100)
    fan = rot(ell((.212, .525, -.006), (.011, .068, .072)), (.13, .52, 0), 'z', -.12)
    B(fan, (.17, .43, -.1), (.26, .62, .09), gold, 'k*', .0045, 700)
    shin = U(cap((.13, .5, .008), (.13, .1, 0), .064, .05), ell((.13, .36, -.025), (.066, .14, .072)), k=.05)
    armour(1, shin, lambda x, y, z: .009+ridge(.014)(x, y, z), .009, lambda x, y, z: np.maximum(.115-y, y-(.445+.35*np.maximum(z, 0))), (.02, .09, -.14), (.24, .52, .14), 'k*', .0055, 1900, .012)
    foot = U(ell((.13, .06, -.03), (.052, .062, .062)), cap((.13, .06, .0), (.134, .034, .13), .05, .036), cap((.134, .034, .13), (.137, .024, .225), .036, .01), k=.03)
    lam = lambda x, y, z: .004*((z*22) % 1)*(z > .02)
    B(I(off(foot, lambda x, y, z: .009+lam(x, y, z)), lambda x, y, z: .004-y, k=.006), (.04, 0, -.13), (.23, .15, .28), steel, 'a*', .0048, 2000)
    B(I(plate(off(foot, .012), 0, .007, lambda x, y, z: np.abs(x-.133)-.007), lambda x, y, z: .03-y, lambda x, y, z: .0-z), (.1, .02, -.01), (.17, .15, .27), gold, 'a*', .0045, 400)
    helm_dark(rig, m, steel, P) if DARK else helm_classic(rig, m, steel, P)
    sword(rig, m, steel)
    shield(rig, m, steel)
    # Scabbard, pouch.
    hp = rig.j['hp']; scab = hp.child((.29, .04, -.06), (-.42, 0, .16))
    add(scab, cylinder(.036, .025, .98, 20), m['lacquer'], (0, -.5, 0), s=(1, 1, .45))
    for y, r in ((-.03, .043), (-.3, .038), (-.94, .03)): add(scab, cylinder(r, r*.97, .05, 20), m['gold'], (0, y, 0), s=(1, 1, .5))
    # Cape: gathered at the clasps, deep folds; tattered in the dark design.
    ch = rig.j['ch']
    cape = drape(.6, 1.3, 14, 16, rest=.15, taper=-.62, flutter=1, folds=5, fold_amp=.034, thick=.009)
    if DARK: tatter(cape, 7, .42 if RAGE else .3)
    if RAGE:  # claws of iron on the shoulders and elbows
        for dx, dz, L, r in ((.05, .0, .2, .026), (.1, .07, .15, .02), (.1, -.08, .15, .02)):
            both(rig, taper_tube([Vector((sh+dx, 1.76, dz)), Vector((sh+dx+.075, 1.79+L*.45, dz*1.15)), Vector((sh+dx+.07, 1.78+L, dz*1.2))], lambda u, r=r: r*(1-u)**.8+.001, 14, 8), 'horn', 's*')
        both(rig, taper_tube([Vector((sh, 1.335, -.07)), Vector((sh+.01, 1.35, -.14)), Vector((sh+.01, 1.41, -.2))], lambda u: .022*(1-u)+.001, 10, 7), 'horn', 'e*')
    add(ch, cape, m['cloth'], (0, .33, -.185))
    for x in (-.155, .155):
        add(ch, cylinder(.034, .038, .02, 24), m['gold'], (x, .315, .165), (PI/2-.2, 0, 0)); add(ch, octa(.017), m['glow'], (x, .318, .18))
    if DARK: fur(rig, ch)
    tab = drape(.21, .52, 5, 10, rest=.03, facing=-1, flutter=.5, seed=2, folds=1.5, fold_amp=.01, thick=.007)
    if DARK: tatter(tab, 3, .18)
    add(hp, tab, m['cloth'], (0, .075, .2)); add(hp, drape(.24, .5, 5, 10, rest=.04, facing=1, flutter=.5, seed=5, folds=1.5, fold_amp=.012, thick=.007), m['cloth'], (0, .06, -.185))


def hem_w(v, top, bottom, amount):
    """A skirt around both legs: hips above, following each thigh toward the hem."""
    h = max(0., min(1., (top-v.y)/(top-bottom))); s = smooth01((v.x+.12)/.24); t = amount*h**1.2
    return {'hp': 1-t, 'tL': t*s, 'tR': t*(1-s)}


def tatter(g, seed, depth):
    """Ragged hem: pull columns up by uneven amounts (rows stay ordered, so the bone chains still fit)."""
    r = random.Random(seed); c = g.cloth; cols, rows, n = c['cols'], c['rows'], c['n']
    cutv = [r.random()**1.6*depth for _ in range(cols+1)]
    for col in range(cols+1):
        for row in range(rows+1):
            k = row*(cols+1)+col; v = row/rows; q = v*(1-cutv[col])
            i = q*rows; a = int(min(rows-1, i)); f = i-a
            if row == 0: src = {}
            tatter.tmp[(row, col)] = [g.v[b+a*(cols+1)+col].lerp(g.v[b+(a+1)*(cols+1)+col], f) for b in (0, n)]
    for (row, col), (p, q) in tatter.tmp.items():
        g.v[row*(cols+1)+col] = p; g.v[n+row*(cols+1)+col] = q
    tatter.tmp.clear()
tatter.tmp = {}


def strands(rig, roots, mat, w, tub=10, rad=5):
    """Hair, plumes, fur: many tapered locks. roots: (points, radius, flat)."""
    G = Geo()
    for pts, r in roots:
        G.extend(taper_tube([Vector(p) for p in pts], lambda u, r=r: r*(.35+.65*math.sin(PI*min(1, u*.9+.25)))*(1-u)**.35+.0012, tub, rad))
    put(rig, G, mat, w)


def fur(rig, ch):
    r = random.Random(4); locks = []
    base = lambda a: Vector((math.sin(a)*.235, 1.70+.05*abs(math.sin(a))-.02*math.cos(a), math.cos(a)*.165-.012))
    f = U(*[sph(tuple(base(a)), .052) for a in np.linspace(.75, TAU-.75, 26)], k=.03)
    put(rig, mesh(f, (-.33, 1.6, -.26), (.33, 1.84, .2), .009, 1600), 'fur', 'ch')
    for i in range(230):
        a = .72+r.random()*(TAU-1.44); p = base(a); t = r.uniform(-1.5, 1.4); o = Vector((math.sin(a)*math.cos(t), math.sin(t), math.cos(a)*math.cos(t)))
        s = p+o*.043; d = (o*.6+Vector((math.sin(a)*.25, -.75, math.cos(a)*.35))+Vector((r.uniform(-.25, .25), 0, r.uniform(-.25, .25)))).normalized()
        L = r.uniform(.05, .1); locks.append(([s, s+(o+d)*.5*L*.5, s+d*L], r.uniform(.009, .014)))
    strands(rig, locks, 'fur', 'ch', 4, 4)


def helm_classic(rig, m, steel, P):
    """Crusader great helm: flat-topped barrel, keeled faceplate, brass cross, horsehair crest."""
    barrel = cone((0, 0, .006), [(1.8, .128), (1.86, .134), (1.98, .137), (2.08, .128), (2.12, .112), (2.15, .06), (2.165, .0)], 1, 1.12)
    face = lambda x, y, z: .012+np.where(z > 0, .026*np.exp(-(np.abs(x)/.05)**1.4)*np.clip((2.12-y)/.1, 0, 1), 0)
    chin = lambda x, y, z: np.maximum(1.832-.3*np.maximum(z, 0)-y, y-2.2)
    slit = box((0, 1.99, .2), (.094, .0085, .16), .004)
    holes = U(*[cap((s*(.034+.019*i), 1.925-.022*j, .05), (s*(.034+.019*i), 1.925-.022*j, .3), .0046) for i in range(4) for j in range(3) for s in (-1, 1)])
    P(cut(plate(barrel, face, .013, chin, .006), slit, holes, k=.002), (-.19, 1.74, -.2), (.19, 2.22, .24), steel, 'hd', .0042, 6500)
    P(I(plate(barrel, lambda x, y, z: face(x, y, z)-.001, .02, lambda x, y, z: np.minimum(np.maximum(np.abs(y-1.99)-.022, np.abs(x)-.14), np.maximum(np.abs(x)-.0125, np.abs(y-1.985)-.15))), neg(slit), lambda x, y, z: -z, k=.002), (-.19, 1.76, -.02), (.19, 2.2, .24), m['gold'], 'hd', .0042, 2600)
    P(plate(barrel, .008, .015, rim(chin, .016)), (-.19, 1.74, -.2), (.19, 2.0, .24), m['gold'], 'hd', .0048, 1300)
    P(ell((0, 1.98, .02), (.12, .11, .12)), (-.13, 1.85, -.12), (.13, 2.1, .15), m['shadow'], 'hd', .009, 500)
    for s in (-1, 1): P(ell((s*.042, 1.99, .148), (.026, .007, .01)), (s*.042-.04, 1.97, .13), (s*.042+.04, 2.01, .17), m['eye'], 'hd', .0035, 150)
    P(U(cap((0, 2.15, .06), (0, 2.175, -.06), .016), cap((0, 2.175, -.06), (0, 2.1, -.15), .016), k=.02), (-.03, 2.06, -.19), (.03, 2.22, .1), m['gold'], 'hd', .005, 500)
    r = random.Random(2); L = []
    for i in range(64):
        t = i/63; z = .07-.23*t; y = 2.17+.012*math.sin(t*PI)-max(0, t-.6)*.22; j = lambda k: r.uniform(-k, k); h = .15*math.sin(PI*(.25+t*.6))+.05
        L.append(([(j(.012), y, z), (j(.022), y+h*.75, z-.03-.03*t), (j(.035), y+h*.8-.03, z-.14-.05*t), (j(.045), y+h*.1-.14*t+j(.03), z-.25-.03*t), (j(.055), y-.14-.26*t+j(.04), z-.29+.02*t)], r.uniform(.013, .02)))
    strands(rig, L, m['plume'], 'hd', 10, 5)


def helm_dark(rig, m, steel, P):
    """Horned war helm: hound-snout visor, burning eyes, a crown of blades."""
    skull = U(ell((0, 1.995, -.004), (.122, .15, .142)), cap((0, 1.93, -.01), (0, 1.85, -.02), .112, .105), k=.05)
    snout = lambda x, y, z: .014+np.where(z > 0, .062*np.exp(-(np.abs(x)/.055)**1.25)*np.exp(-((y-1.925)/.085)**2), 0)
    chin = lambda x, y, z: np.maximum(1.815+.18*np.abs(x)-.0*z-y, y-2.3)
    slit = U(*[rot(box((s*.052, 1.99, .2), (.043, .0085, .16), .004), (0, 1.99, 0), 'z', s*.24) for s in (-1, 1)])
    vents = U(*[rot(box((s*(.03+.02*i), 1.9, .2), (.0042, .03, .18), .003), (0, 1.9, 0), 'z', s*.25) for i in range(4) for s in (-1, 1)])
    P(cut(plate(skull, snout, .013, chin, .006), slit, vents, k=.002), (-.18, 1.76, -.2), (.18, 2.2, .26), steel, 'hd', .0042, 7000)
    visor = lambda x, y, z: np.minimum(np.abs(y-(2.045+.42*np.abs(x)))-.011, np.abs(y-(1.965+.42*np.abs(x)))-.004)
    P(I(plate(skull, lambda x, y, z: snout(x, y, z)-.001, .021, visor), lambda x, y, z: .02-z), (-.18, 1.9, .0), (.18, 2.16, .26), 'brass', 'hd', .0042, 1800)
    P(plate(skull, .011, .016, rim(chin, .016)), (-.18, 1.76, -.2), (.18, 2.0, .2), 'brass', 'hd', .0048, 1200)
    P(I(plate(skull, .012, .03, lambda x, y, z: np.abs(x)-.007), lambda x, y, z: 2.03-y), (-.03, 2.0, -.2), (.03, 2.22, .2), 'brass', 'hd', .0045, 700)
    P(ell((0, 1.98, .02), (.108, .11, .115)), (-.13, 1.85, -.12), (.13, 2.1, .15), m['shadow'], 'hd', .009, 500)
    for s in (-1, 1): P(rot(ell((s*.05, 1.99, .142), (.034, .008, .012)), (0, 1.99, 0), 'z', s*.24), (s*.05-.05, 1.96, .11), (s*.05+.05, 2.03, .17), m['eye'], 'hd', .0035, 200)
    horn = [(.115, 2.05, .0), (.19, 2.10, -.01), (.25, 2.19, -.02), (.262, 2.31, .0), (.225, 2.41, .045)]
    if RAGE:
        horn = [(.11, 2.06, .0), (.23, 2.09, -.03), (.34, 2.2, -.05), (.37, 2.38, -.01), (.3, 2.55, .07)]
        both(rig, taper_tube([Vector(q) for q in ((.105, 1.98, -.03), (.17, 1.95, -.03), (.215, 1.97, .03), (.215, 2.02, .1))], lambda u: .024*(1-u)**.8+.001, 24, 10), 'horn', 'hd')
        flames(rig, 40, lambda t, n: ((math.sin(t*2.6)*.09+n(.01), 2.1+.03*math.cos(t*2.6), -.05-.06*abs(t)+n(.02)), .2+n(.07), -.13), 'hd')
    g = taper_tube([Vector(p) for p in horn], lambda u: .034*(1-u)**.8*(1+.05*math.cos(u*70))+.002, 48, 14)
    both(rig, g, 'horn', 'hd'); both(rig, mesh(tor((0, 0, 0), .036, .009), (-.05, -.02, -.05), (.05, .02, .05), .004, 400).transform(trs((.13, 2.062, 0), (0, 0, -1.0))), 'brass', 'hd')
    for i in range(5):
        a = (i-2)*.42; both_ = Vector((math.sin(a)*.128, 2.085, math.cos(a)*.15)); hgt = .1-.016*abs(i-2)
        put(rig, taper_tube([both_, both_+Vector((math.sin(a)*.012, hgt*.6, .008)), both_+Vector((math.sin(a)*.008, hgt, -.006))], lambda u: .0135*(1-u)+.001, 8, 4), 'brass', 'hd')


def flames(rig, n_, root, w, seed=6):
    """Tongues of fire: root(t, noise) -> (point, height, drift back)."""
    r = random.Random(seed); n = lambda k: r.uniform(-k, k); L = []
    for i in range(n_):
        t = i/(n_-1)*2-1; p, h, back = root(t, n)
        L.append(([p, (p[0]*1.05+n(.02), p[1]+h*.4, p[2]+back*.3), (p[0]*1.0+n(.03), p[1]+h*.75, p[2]+back*.8+n(.02)), (p[0]*.9+n(.045), p[1]+h*1.15, p[2]+back*1.2+n(.03))], r.uniform(.013, .022)))
    strands(rig, L, 'glowEmber', w, 9, 4)


def sword(rig, m, steel):
    w = rig.j['wp']; g = 'brass' if DARK else m['gold']
    add(w, blade_loft(1.16, .125 if DARK else .1, .2, .015, 40, .66), steel, (0, 0, .12))
    for x in (.0078, -.0078): add(w, rbox(.003, .011 if DARK else .008, .72, .0015), m['glow'], (x, 0, .47))
    if DARK: guard = U(path([(0, 0, .11), (0, .1, .105), (0, .17, .15), (0, .205, .23)], [.026, .017, .013, .004]), path([(0, 0, .11), (0, -.1, .105), (0, -.17, .15), (0, -.205, .23)], [.026, .017, .013, .004]), ell((0, 0, .125), (.022, .045, .045)), k=.02)
    else: guard = U(path([(0, 0, .105), (0, .1, .108), (0, .19, .09)], [.021, .013, .014]), path([(0, 0, .105), (0, -.1, .108), (0, -.19, .09)], [.021, .013, .014]), sph((0, .2, .087), .022), sph((0, -.2, .087), .022), ell((0, 0, .11), (.022, .04, .028)), k=.012)
    add(w, mesh(guard, (-.04, -.24, .05), (.04, .24, .25), .0042, 1500), g)
    add(w, mesh(lambda x, y, z: (np.sqrt(x*x+y*y)-(.02+.0025*np.abs(np.sin(z*80+np.arctan2(y, x))))+np.maximum(np.abs(z+.02)-.125, 0)), (-.03, -.03, -.15), (.03, .03, .11), .004, 900), m['leather'])
    add(w, mesh(U(ell((0, 0, -.165), (.02, .036, .036)), sph((0, 0, -.2), .012), k=.015), (-.04, -.05, -.22), (.04, .05, -.12), .0042, 600), g); add(w, octa(.016), m['glow'], (.018, 0, -.165)); add(w, octa(.016), m['glow'], (-.018, 0, -.165))


def shield(rig, m, steel):
    """A curved heater with a raised border, bosses and a real emblem in relief."""
    s = rig.j['wL'].child((.035, .02, .115))
    out = Shape().move(-.27, .3).quad(0, .35, .27, .3).line(.262, .0).quad(.2, -.32, 0, -.54).quad(-.2, -.32, -.262, .0).closed()
    if DARK: out = Shape().move(-.27, .36).quad(-.16, .27, 0, .33).quad(.16, .27, .27, .36).quad(.24, .1, .275, -.02).quad(.18, -.3, 0, -.6).quad(-.18, -.3, -.275, -.02).quad(-.24, .1, -.27, .36).closed()
    O = poly2(out); Z = lambda x, y: 1.05*x*x+.16*y*y
    slab = lambda lo, hi, reg: (lambda x, y, z: smax(np.abs(z+Z(x, y)-(lo+hi)/2)-(hi-lo)/2, reg(x, y), .006))
    lo, hi = (-.31, -.63, -.14), (.31, .4, .07)
    add(s, mesh(slab(-.012, .012, O), lo, hi, .0065, 2600), 'iron' if DARK else m['cloth']); add(s, mesh(slab(-.017, .021, lambda x, y: np.maximum(O(x, y), -O(x, y)-.032)), lo, hi, .0055, 3000), 'brass' if DARK else steel)
    cross = lambda x, y: np.maximum(np.minimum(np.abs(x)-.02-.03*np.abs(y-.06)**1.5, np.abs(y-.06)-.02-.05*np.abs(x)**1.5), O(x, y)+.03)
    add(s, mesh(slab(.0, .02, cross), lo, hi, .0055, 1800), 'brass' if DARK else m['gold'])
    ring = lambda x, y: np.abs(np.sqrt(x*x+(y-.06)**2)-.105)-.009
    add(s, mesh(slab(.0, .019, ring), (-.13, -.08, -.05), (.13, .2, .06), .005, 1200), 'brass' if DARK else m['gold'])
    add(s, mesh(ell((0, .06, .018), (.052, .052, .026)), (-.07, -.02, -.02), (.07, .13, .06), .005, 700), steel); st = poly2([(p[0]*.62, p[1]*.62+.06) for p in star()])
    add(s, mesh(lambda x, y, z: smax(np.abs(z-.045)-.006, st(x, y), .003), (-.06, 0, .03), (.06, .12, .06), .0035, 500), m['glow'])
    for k in range(4):  # glowing inlay down each arm of the cross
        a = k*PI/2; L = .16 if k % 2 else (.13 if k == 0 else .3); c = .125+L/2; dx, dy = math.sin(a), math.cos(a)
        if k % 2: continue
        add(s, mesh(slab(.012, .0245, lambda x, y: np.maximum(np.abs(x)-.0055, np.abs(y-.06-dy*c)-L/2)), (-.02, -.45, -.08), (.02, .35, .06), .0042, 400), m['glow'])
    r = [(-.24, .27), (.24, .27), (-.235, .02), (.235, .02), (-.14, -.3), (.14, -.3)]
    add(s, mesh(U(*[sph((x, y, .02-Z(x, y)), .0125) for x, y in r]), lo, hi, .0055, 700), m['gold'])


from duel_robes import mage, ronin  # noqa: E402


def build(character, palette):
    m = mats(palette); rig = Rig(character, palette); J = rig.joint
    J('root', 'hp', (0, HIP, 0)); J('hp', 'sp', (0, .08, 0)); J('sp', 'ch', (0, .3, 0)); J('ch', 'nk', (0, .36, 0)); J('nk', 'hd', (0, .1, 0))
    sh = {'knight': .33, 'ronin': .29, 'mage': .27}[character]
    for side, x in (('R', -sh), ('L', sh)):
        J('ch', 's'+side, (x, .27, 0)); J('s'+side, 'e'+side, (0, -.34, 0)); J('e'+side, 'w'+side, (0, -.3, 0))
    for side, x in (('R', -.13), ('L', .13)):
        J('hp', 't'+side, (x, -.04, 0), order='ZYX'); J('t'+side, 'k'+side, (0, -THIGH, 0)); J('k'+side, 'a'+side, (0, -SHIN, 0))
    J('wR', 'wp', (0, -.07, .02))
    {'knight': knight, 'mage': mage, 'ronin': ronin}[character](rig, m)
    return rig
