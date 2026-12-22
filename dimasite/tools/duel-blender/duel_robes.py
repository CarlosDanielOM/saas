"""Sculpted Mage and Ronin (robes, sleeves, hakama) and their weapons. See duel_bodies.py."""
import math, random
import numpy as np
from mathutils import Matrix, Vector
from duel_geo import *
from duel_fighters import add, drape, katana_loft, star, tomoe_crest
from duel_sculpt import *
import duel_bodies as K


def wave(a, n, p=0.): return math.cos(n*a+1.1*math.sin(2*a+p)+.6*math.sin(3*a+1+p))
def pipe(a, n, p=0.):
    w = wave(a, n, p); return math.copysign(abs(w)**.75, w)


def skirt(y0, y1, r0, r1, n, amp, sz=.85, flare=1.25, p=0., back=0., cx=0., dx=0.):
    """Hanging cloth: folds deepen toward the hem; the hem dips where a fold comes forward."""
    def fn(a, v, o=0.):
        f = pipe(a, n, p); r = r0+(r1-r0)*v**flare+amp*f*v**1.1+o
        return (cx+dx*v+math.sin(a)*r, y0+(y1-y0)*v+.018*f*v*v-back*v*max(0, -math.cos(a)), math.cos(a)*r*sz-back*.6*v)
    return fn


def sub(fn, o, v0, v1): return lambda a, v: fn(a, v0+(v1-v0)*v, o)


def sleeve(sh, y1, r0, r1, n, amp, droop):
    def fn(a, v, o=0.):
        y = 1.70+(y1-1.70)*v; r = r0+(r1-r0)*max(0, (v-.45)/.55)**1.5+amp*pipe(a, n, 2.)*(.35+v)+.004*math.sin(v*34+3*math.sin(a))*(1-v*.5)+o
        cp = min(1, v/.15); r *= math.sqrt(max(0, 1-(1-cp)**2))*.97+.03; y += .035*(1-cp)**1.5
        b = max(0, -math.cos(a)); t = max(0, (v-.4)/.6)**1.4
        return (sh+math.sin(a)*r*.92, y-droop*.55*t*b, math.cos(a)*r-droop*t*b)
    return fn


def vials(rig, m, hp):
    for x, liquid in ((-.2, m['vialA']), (.19, m['vialB'])):
        n = hp.child((x, .02, .13), (0, 0, x*.6))
        add(n, sphere(.036, 18, 12), m['glass']); add(n, cylinder(.012, .016, .045, 14), m['glass'], (0, .045, 0)); add(n, sphere(.029, 14, 10), liquid, (0, -.004, 0)); add(n, cylinder(.012, .012, .018, 10), m['wood'], (0, .072, 0))


def mage(rig, m):
    from duel_bodies import DARK, put, both, anatomy, fist, open_hand, head, hem_w, arm_w, strands, tatter
    sh = .27; gold = 'brass' if DARK else m['trim']; j = rig.j; hp, ch, w = j['hp'], j['ch'], j['wp']
    P = lambda f, lo, hi, mat, wt, h=.006, t=1500: put(rig, mesh(f, lo, hi, h, t), mat, wt)
    B = lambda f, lo, hi, mat, wt, h=.006, t=1500: both(rig, mesh(f, lo, hi, h, t), mat, wt)
    anatomy(rig, sh, m['clothDark'], .88, 'skinPale')
    # Three layers: a pleated under-robe, an open coat with a banded hem, a mantle.
    rag = (lambda s: (lambda f: (lambda a, v, o=0.: (lambda q: (q[0], q[1]+(.11*abs(math.sin(a*7+s)*math.sin(a*17+s*2))*max(0, v-.75)*4 if DARK else 0), q[2]))(f(a, v, o)))))
    under = rag(1)(skirt(1.13, .075, .165, .33, 15, .026, .84)); coat = rag(3)(skirt(1.14, .14, .178, .43, 9, .046, .86, 1.15, 2.))
    hw = lambda v: hem_w(v, 1.1, .1, .62)
    put(rig, sheet(under, 16, 120, .008), m['clothDark'], hw)
    G = .36; a0, a1 = G, TAU-G
    put(rig, sheet(coat, 18, 128, .011, False, a0, a1), m['cloth'], hw)
    if not DARK: put(rig, sheet(sub(coat, .005, .935, 1.004), 2, 128, .021, False, a0-.012, a1+.012), gold, hw)
    for x0, x1 in ((a0-.012, a0+.1), (a1-.1, a1+.012)): put(rig, sheet(sub(coat, .005, 0, 1.004), 18, 5, .02, False, x0, x1), gold, hw)
    band = sheet(sub(coat, .014, .78, .885), 2, 128, 0, False, a0+.12, a1-.12)
    band.uv = [tuple((u, 1-v) for u, v in c) for c in band.uv]; put(rig, band, m['runes'], hw)
    # Bodice with drapery creases, crossing over the chest.
    body = U(ell((0, 1.5, 0), (.2, .22, .142)), ell((0, 1.27, 0), (.158, .2, .122)), cap((-.21, 1.655, 0), (.21, 1.655, 0), .072), k=.07)
    crease = lambda x, y, z: .014+.0045*np.sin(46*y+22*np.abs(x)+4*np.sin(9*x))*np.exp(-((y-1.27)/.13)**2)+.003*np.sin(60*x+8*y)*np.exp(-((y-1.6)/.1)**2)
    P(I(off(body, crease), band_(1.08, 1.735)), (-.33, 1.05, -.2), (.33, 1.76, .22), m['cloth'], K.torso_w, .0065, 3600)
    lap = lambda x, y, z: np.abs(x-.62*(y-1.36))-.021
    for s in (1, -1): P(I(plate(body, lambda x, y, z: crease(x, y, z)+.002+(.006 if s > 0 else 0), .009, lambda x, y, z: lap(s*x, y, z)), band_(1.2, 1.7), lambda x, y, z: -z), (-.26, 1.18, -.01), (.26, 1.74, .22), gold, 'ch', .005, 900)
    sash = cone((0, 0, 0), [(1.0, .19), (1.12, .178), (1.23, .176)], 1, .8)
    P(plate(sash, lambda x, y, z: .003*np.sin(y*150+4*np.sin(7*x)), .016, band_(1.06, 1.2)), (-.24, 1.03, -.2), (.24, 1.22, .2), m['clothDark'], 'hp', .0055, 1700)
    for y in (1.075, 1.185): P(tor((0, y, 0), .195, .0085, 1, .8), (-.23, y-.03, -.18), (.23, y+.03, .18), gold, 'hp', .005, 800)
    P(U(tor((0, 0, 0), .036, .008), k=0), (-.05, -.02, -.05), (.05, .02, .05), gold, 'hp', .004, 1) if False else None
    b = hp.child((0, .11, .165), (PI/2, 0, 0)); add(b, torus(.042, .009, 10, 30), gold, (0, 0, 0), (PI/2, 0, 0)); add(b, octa(.028), m['crystal'], s=(1, .7, 1.2))
    s1 = drape(.1, .62, 4, 11, rest=.06, facing=-1, flutter=.6, seed=3, folds=1.5, fold_amp=.012, thick=.006); s2 = drape(.08, .5, 4, 9, rest=.05, facing=-1, flutter=.6, seed=8, folds=1.5, fold_amp=.012, thick=.006)
    add(hp, s1, gold if not DARK else m['cloth'], (.06, .06, .18)); add(hp, s2, m['clothDark'], (-.05, .06, .185))
    # Mantle: a scalloped capelet that lets the arms move.
    cape = lambda a, v, o=0.: ((.105+.255*v**.8+o)*math.sin(a)*(1+.05*v*pipe(a, 10)), 1.755-.09*v**.7-.24*v**2+.045*v*abs(math.sin(a*(7 if DARK else 5))), (.1+.165*v**.8+o)*math.cos(a)*(1+.05*v*pipe(a, 10))-.01)
    def mw(v): t = .55*smooth01((abs(v.x)-.15)/.2)*smooth01((1.7-v.y)/.12); return {'ch': 1-t, 's'+('L' if v.x > 0 else 'R'): t}
    put(rig, sheet(cape, 9, 110, .01), m['clothDark'], mw); put(rig, sheet(sub(cape, .004, .9, 1.01), 2, 110, .017), gold, mw)
    col = lambda a, v, o=0.: ((.092+.06*v**1.5)*math.sin(a), 1.735+(.155-.09*max(0, math.cos(a)))*v, (.09+.055*v**1.5)*math.cos(a)-.012*v-.006)
    put(rig, sheet(col, 7, 60, .009, False, .55, TAU-.55), m['cloth'], 'ch'); put(rig, sheet(lambda a, v: col(a, .9+.12*v), 2, 60, .014, False, .54, TAU-.54), gold, 'ch')
    add(ch, octa(.032), m['crystal'], (0, .275, .2), s=(1, 1.35, .6)); P(tor((0, 0, 0), .04, .0075), (-.06, -.02, -.06), (.06, .02, .06), gold, 'ch', .004, 500) if False else add(ch, torus(.04, .008, 10, 30), gold, (0, .275, .195))
    if DARK:  # rune-steel shoulders with crystal shards
        dome = rot(ell((sh+.03, 1.685, 0), (.125, .1, .135)), (sh, 1.67, 0), 'z', -.2)
        for i, (lo, hi) in enumerate(((1.672, 1.86), (1.62, 1.692), (1.572, 1.64))): B(plate(dome, .012-.008*i, .011, I(band_(lo, hi), lambda x, y, z: sh-.09-x)), (sh-.13, 1.53, -.18), (sh+.21, 1.84, .18), 'iron', 's*', .0055, 1100); B(plate(dome, .009-.008*i, .019, rim(I(band_(lo, hi), lambda x, y, z: sh-.09-x), .011)), (sh-.13, 1.53, -.18), (sh+.21, 1.84, .18), 'brass', 's*', .0055, 800)
        for (dx, dz, L, r) in ((.05, -.03, .2, .026), (.09, .03, .15, .02), (.02, .05, .12, .017), (.1, -.07, .11, .016)):
            c = taper_tube([Vector((sh+dx, 1.75, dz)), Vector((sh+dx*1.5, 1.75+L*.6, dz*1.2)), Vector((sh+dx*1.75, 1.75+L, dz*1.3))], lambda u, r=r: r*(1-u)**.6+.001, 5, 5); c.flat = True; both(rig, c, m['crystal'], 's*')
    # Hanging sleeves: the long side is under the forearm once the elbow bends.
    sl = sleeve(sh, 1.06, .083, .125, 6, .008, .17); lin_ = sleeve(sh, 1.05, .06, .062, 5, .003, .0)
    aw = lambda v: chain(v.y, [('s*', 0, 0), ('e*', 1.40, 1.27)])
    both(rig, sheet(sl, 22, 46, .009), m['cloth'], aw); both(rig, sheet(sub(sl, .004, .93, 1.01), 2, 46, .016), gold, aw); both(rig, sheet(sub(lin_, 0, .5, 1.), 8, 30, .006), m['clothDark'], arm_w)
    put(rig, mesh(mirror_f(fist(sh, .98, .03)), (-sh-.09, .88, -.07), (-sh+.09, 1.07, .13), .0042, 2400), 'iron' if DARK else 'skinPale', 'wR')
    put(rig, mesh(open_hand(sh, 1.05), (sh-.08, .85, -.08), (sh+.06, 1.06, .12), .0042, 2200), 'iron' if DARK else 'skinPale', 'wL')
    foot = U(ell((.13, .06, -.02), (.05, .06, .06)), cap((.13, .055, .02), (.135, .035, .17), .046, .03), cap((.135, .035, .17), (.137, .07, .235), .028, .008), k=.03)
    B(I(foot, lambda x, y, z: .004-y), (.05, 0, -.12), (.22, .16, .28), m['leather'], 'a*', .006, 900)
    (mage_dark if DARK else mage_classic)(rig, m, P, B, gold); vials(rig, m, hp); staff(rig, m, gold, DARK)
    # Spellbook (own bone).
    rig.joint('root', 'bk', (.62, 1.45, .2)); book = rig.j['bk'].child((0, 0, 0), (-.5, 0, .25))
    pg = lambda s: sheet(lambda a, v: (s*(.012+a*.17), .012+.03*math.sin(a*PI)**.8*(1-a*.3), -.115+.23*v), 2, 14, .018, False, 0, 1)
    for s in (-1, 1):
        add(book, rbox(.19, .012, .27, .005), m['leather'], (s*.1, 0, 0), (0, 0, s*.1)); add(book, pg(s), m['paper'])
        for z in (-.115, .115): add(book, rbox(.036, .018, .036, .005), gold, (s*.178, .009, z), (0, 0, s*.1))
        add(book, circle(.05, 6), m['glow'], (s*.09, .055, 0), (-PI/2, 0, 0))


def band_(a, b): return lambda x, y, z: np.maximum(a-y, y-b)
def mirror_f(f): return lambda x, y, z: f(-x, y, z)


def mage_classic(rig, m, P, B, gold):
    from duel_bodies import put, head, strands
    head(rig, 'skinPale', m['eye'], old=True); r = random.Random(7); L = []
    for i in range(74):  # beard: rooted along the jaw, flowing over the chest
        t = (i % 37)/36*2-1; lay = i//37; a = t*1.25; x, z = math.sin(a)*.068, .03+math.cos(a)*.062; n = lambda k: r.uniform(-k, k); ln = (.42-.2*abs(t)**1.4)*r.uniform(.8, 1.05)
        L.append(([(x, 1.915+.035*abs(t)-.02*lay, z), (x*1.25+n(.006), 1.86, z+.035+.012*lay), (x*1.05+n(.014), 1.86-ln*.45, .165+.02*lay-.03*abs(t)+n(.008)), (x*.5+n(.02), 1.86-ln*.8, .185+n(.012)), (x*.18+n(.024), 1.86-ln, .175+n(.012))], r.uniform(.011, .016)))
    for s in (-1, 1):
        for k in range(7): L.append(([(s*.006, 1.932-.002*k, .108), (s*(.035+.002*k), 1.925-.004*k, .112), (s*(.062+.003*k), 1.885-.008*k, .1+n(.006)), (s*(.072+.004*k), 1.83-.012*k, .105+n(.01))], .0085))
        for k in range(6): L.append(([(s*(.014+.008*k), 2.012+.002*k, .1-.002*k), (s*(.03+.009*k), 2.022, .104-.004*k), (s*(.052+.009*k), 2.012+n(.004), .096-.008*k)], .0062))
        for k in range(14): z = -.09+.011*k; L.append(([(s*.088, 2.04, z), (s*(.1+n(.006)), 1.94, z-.005), (s*(.105+n(.012)), 1.82, z-.02+n(.01)), (s*(.115+n(.02)), 1.70+n(.03), z-.02)], .013))
    strands(rig, L, m['hair'], 'hd', 9, 5)
    brim = lambda a, v, o=0.: ((.1+.265*v+o)*math.sin(a), 2.072+.022*v*math.cos(2*a+.4)-.035*v**2+.012*v*math.sin(5*a)+.03*v*max(0, -math.cos(a)), (.112+.255*v+o)*math.cos(a)-.004)
    put(rig, sheet(brim, 8, 80, .013), m['cloth'], 'hd'); put(rig, sheet(lambda a, v: brim(a, .965+.045*v), 2, 80, .02), gold, 'hd')
    pts = [Vector(p) for p in ((0, 2.055, -.004), (0, 2.2, -.02), (.012, 2.36, -.055), (.03, 2.5, -.13), (.05, 2.57, -.235), (.06, 2.54, -.33))]
    cone_ = taper_tube(pts, lambda u: .134*(1-u)**.85*(1+.055*math.sin(u*42)*(u > .18)*(1-u*.5)+.05*math.sin(u*19+1)*u)+.004, 64, 30)
    put(rig, cone_, m['cloth'], 'hd')
    P(plate(cone((0, 0, -.006), [(2.05, .133), (2.16, .116)], 1, 1.02), .001, .012, band_(2.08, 2.125)), (-.17, 2.05, -.17), (.17, 2.16, .16), m['leather'], 'hd', .005, 900)
    hd = rig.j['hd']; add(hd, torus(.027, .0065, 8, 26), gold, (0, .243, .132), (-.12, 0, 0)); add(hd, octa(.019), m['crystal'], (0, .243, .136))
    strands(rig, [([(.12, 2.1, -.01), (.16, 2.2, -.05), (.17, 2.32, -.12), (.14, 2.4, -.21)], .02), ([(.12, 2.1, -.02), (.165, 2.17, -.07), (.19, 2.27, -.13), (.18, 2.33, -.2)], .014)], m['hair'], 'hd', 12, 5)
    for a, y in ((.35, 2.25), (-.5, 2.32), (.1, 2.4), (-.2, 2.2), (.75, 2.17)): add(hd, octa(.011), m['glow'], (math.sin(a)*(.118-(y-2.1)*.27), y-1.86, math.cos(a)*(.118-(y-2.1)*.27)-.03-(y-2.15)*.16))


def mage_dark(rig, m, P, B, gold):
    from duel_bodies import put
    hood = U(ell((0, 1.99, -.022), (.142, .178, .165)), path([(0, 2.1, -.08), (0, 2.14, -.19), (0, 2.06, -.27)], [.09, .05, .01]), cap((0, 1.86, -.03), (0, 1.76, -.02), .125, .17), k=.07)
    opening = U(ell((0, 1.965, .15), (.088, .142, .16)), k=0)
    wr = lambda x, y, z: .003*np.sin(38*y+16*np.abs(x)+10*z)
    P(cut(plate(hood, wr, .013, band_(1.72, 2.3)), opening, k=.008), (-.22, 1.68, -.31), (.22, 2.24, .2), m['clothDark'], 'hd', .0062, 3800)
    P(I(plate(hood, -.004, .022, lambda x, y, z: np.abs(opening(x, y, z)-.004)-.0085), band_(1.74, 2.3)), (-.2, 1.7, -.1), (.2, 2.2, .2), gold, 'hd', .005, 1500)
    P(ell((0, 1.98, -.01), (.105, .13, .1)), (-.13, 1.8, -.13), (.13, 2.14, .12), m['shadow'], 'hd', .008, 600)
    if K.RAGE: return skull_and_halo(rig, m, P, gold)
    face = U(ell((0, 1.985, .01), (.084, .118, .1)), cap((0, 2.0, .105), (0, 1.94, .122), .006, .012), ell((0, 1.9, .05), (.05, .06, .062)), k=.03)  # faceless rune mask
    eyes = U(*[rot(ell((s*.036, 1.985, .12), (.022, .0085, .06)), (0, 1.985, 0), 'z', s*.28) for s in (-1, 1)])
    cracks = lambda x, y, z: np.maximum(np.abs(x-.004*np.sin(y*90))-.0028, np.abs(y-2.055)-.035)
    P(cut(plate(face, 0, .011, lambda x, y, z: .012-z), eyes, cracks, k=.002), (-.12, 1.82, 0), (.12, 2.12, .15), 'brass', 'hd', .004, 3000)
    P(I(face, U(eyes, off(cracks, .003)), lambda x, y, z: .02-z), (-.1, 1.93, .02), (.1, 2.12, .14), m['eye'], 'hd', .0038, 700)
    # A broken halo of rune-steel turning behind the head.
    hc = (0, 2.06, -.2); H = lambda x, y, z: (x-hc[0], y-hc[1], z-hc[2])
    def ringf(R, w, t):
        def f(x, y, z):
            a, b, c = H(x, y, z); q = np.sqrt(a*a+b*b); return np.maximum(np.maximum(np.abs(q-R)-w, np.abs(c)-t), -(b+.13+.0*a))
        return f
    P(ringf(.27, .013, .008), (-.33, 1.75, -.23), (.33, 2.38, -.17), 'brass', 'hd', .005, 1600); P(ringf(.232, .0045, .006), (-.33, 1.75, -.23), (.33, 2.38, -.17), m['glow'], 'hd', .004, 1300)
    for i in range(9):
        a = (i-4)*.44; L = (.16, .1)[i % 2]*(1.35 if i == 4 else 1); d = Vector((math.sin(a), math.cos(a), 0)); c = Vector(hc)
        g = taper_tube([c+d*.262, c+d*(.262+L*.35), c+d*(.262+L)], lambda u: (.019*(u/.35) if u < .35 else .019*(1-u)/.65)+.0022, 8, 4); g.flat = True; put(rig, g, 'brass', 'hd')


def skull_and_halo(rig, m, P, gold):
    """A bare skull with burning sockets under a full, blazing halo."""
    from duel_bodies import put, flames
    sy = lambda g: U(*[g(s) for s in (-1, 1)])
    f = U(ell((0, 2.01, .0), (.084, .1, .1)), ell((0, 1.95, .062), (.05, .045, .046)), sy(lambda s: ell((s*.052, 1.957, .07), (.022, .014, .03))), cap((-.04, 2.02, .088), (.04, 2.02, .088), .015), k=.026)
    f = U(f, cut(ell((0, 1.89, .05), (.05, .034, .055)), ell((0, 1.912, .03), (.036, .03, .055))), k=.012)
    f = cut(f, sy(lambda s: ell((s*.034, 1.985, .11), (.022, .019, .045))), ell((0, 1.95, .118), (.0095, .017, .03)), box((0, 1.913, .12), (.035, .003, .05), .001), sy(lambda s: ell((s*.058, 1.925, .085), (.013, .02, .03))), k=.007)
    f = cut(f, U(*[box((x*.0098, 1.914, .118), (.0011, .015, .022), .0005) for x in range(-3, 4)]), k=.001)
    P(f, (-.11, 1.84, -.11), (.11, 2.13, .14), 'bandage', 'hd', .0036, 7000)
    for s in (-1, 1): P(sph((s*.034, 1.985, .078), .0125), (s*.034-.02, 1.96, .05), (s*.034+.02, 2.01, .1), m['eye'], 'hd', .0035, 200)
    hc = Vector((0, 2.06, -.2)); R = lambda q, w, t: (lambda x, y, z: np.maximum(np.abs(np.sqrt((x-hc[0])**2+(y-hc[1])**2)-q)-w, np.abs(z-hc[2])-t))
    P(R(.29, .014, .009), (-.33, 1.74, -.23), (.33, 2.38, -.17), 'iron', 'hd', .005, 2200); P(R(.252, .006, .006), (-.33, 1.75, -.23), (.33, 2.38, -.17), 'glowEmber', 'hd', .004, 1600)
    for i in range(16):
        a = i/16*TAU; L = (.2, .11)[i % 2]; d = Vector((math.sin(a), math.cos(a), 0)); g = taper_tube([hc+d*.28, hc+d*(.28+L*.35), hc+d*(.28+L)], lambda u: (.021*(u/.35) if u < .35 else .021*(1-u)/.65)+.0022, 8, 4); g.flat = True; put(rig, g, 'iron', 'hd')
    flames(rig, 54, lambda t, n: ((math.sin(t*2.5)*.285, 2.06+math.cos(t*2.5)*.285, -.2+n(.012)), .13+n(.05), -.03), 'hd')
    r = random.Random(8)
    for i in range(7):  # shards of the broken world circling the shoulders
        a = i/7*TAU+.3; g = octa(.03+.012*r.random()); g.transform(trs((math.sin(a)*.52, 1.62+r.uniform(-.12, .2), math.cos(a)*.4), (r.random()*3, r.random()*3, 0), (.7, 1.9, .7))); put(rig, g, 'iron', 'ch')


def staff(rig, m, gold, dark):
    w = rig.j['wp']; r = random.Random(5)
    if dark:
        add(w, taper_tube([Vector((0, 0, -.95)), Vector((0, 0, 0)), Vector((0, 0, 1.14))], lambda u: .0165+.003*math.cos(u*TAU*9)**8, 90, 10), 'iron')
        for z in (-.92, -.3, .3, .72, 1.1): add(w, mesh(U(tor((0, 0, 0), .017, .011), k=0), (-.04, -.02, -.04), (.04, .02, .04), .004, 260).transform(trs((0, 0, z), (PI/2, 0, 0))), gold)
        cres = lambda x, y, z: smax(np.maximum(np.sqrt(y*y+(z-1.38)**2)-.215, .185-np.sqrt(y*y+(z-1.46)**2)), np.abs(x)-.011*np.clip((.225-np.sqrt(y*y+(z-1.38)**2))/.05, .12, 1), .004)
        add(w, mesh(cres, (-.03, -.24, 1.1), (.03, .24, 1.62), .005, 1500), 'iron'); add(w, taper_tube([Vector((0, 0, -.93)), Vector((0, 0, -1.02)), Vector((0, 0, -1.14))], lambda u: .02*(1-u)+.002, 6, 6), gold)
    else:
        add(w, taper_tube([Vector((0, 0, -.98)), Vector((.018, .012, -.55)), Vector((-.012, -.01, -.1)), Vector((.006, .004, .3)), Vector((-.014, .012, .75)), Vector((0, 0, 1.12))], lambda u: .0185+.007*u+.003*math.sin(u*31)+.0022*math.sin(u*83+1), 110, 12), m['wood'])
        for k in range(3):  # vines climbing the shaft
            add(w, taper_tube([Vector((math.cos(k*2.1+t*1.6)*(.026+.004*t/9), math.sin(k*2.1+t*1.6)*(.026+.004*t/9), .52+t*.066)) for t in range(10)], lambda u: .0062*(1-abs(u-.5)*1.2)+.001, 54, 5), m['wood'])
        for k in range(5):  # roots curling around the crystal
            a = k/5*TAU+.3; c, s = math.cos(a), math.sin(a); R = r.uniform(.095, .115)
            add(w, taper_tube([Vector((c*.014, s*.014, 1.07)), Vector((c*.07, s*.07, 1.17)), Vector((c*R, s*R, 1.31)), Vector((c*R*.85, s*R*.85, 1.46)), Vector((c*.035-s*.03, s*.035+c*.03, 1.545+r.uniform(-.02, .03)))], lambda u: .0165*(1-u)**.7+.0025+.0015*math.sin(u*40), 30, 7), m['wood'])
        for z in (.18, -.18, .98): add(w, torus(.029, .0065, 8, 22), gold, (0, 0, z)); 
    g = Geo(True)  # a cut crystal: hexagonal prism with long points
    rs = [(-.125, .004), (-.055, .046), (.045, .052), (.15, .004)]
    for z, q in rs:
        for i in range(6): g.vert(math.cos(i/6*TAU)*q, math.sin(i/6*TAU)*q, z)
    for k in range(3):
        for i in range(6): g.face((k*6+i, k*6+(i+1) % 6, k*6+6+(i+1) % 6, k*6+6+i))
    g.face(tuple(range(5, -1, -1))); g.face(tuple(range(18, 24))); add(w, g, m['crystal'], (0, 0, 1.36))
    for k in range(3):
        a = k/3*TAU+.4; orb = rig.joint('wp', f'o{k}', (math.cos(a)*.22, math.sin(a)*.22, 1.4+math.sin(a*2)*.05)); add(orb, ico(.02, 1), m['glow'])


def ronin(rig, m):
    from duel_bodies import DARK, put, both, anatomy, fist, head, arm_w, leg_w, strands
    sh = .29; j = rig.j; hp, ch, hd, nk = j['hp'], j['ch'], j['hd'], j['nk']; gold = 'brass' if DARK else m['gold']; lac = 'lacquerRed' if DARK else m['lacquer']
    P = lambda f, lo, hi, mat, wt, h=.006, t=1500: put(rig, mesh(f, lo, hi, h, t), mat, wt)
    B = lambda f, lo, hi, mat, wt, h=.006, t=1500: both(rig, mesh(f, lo, hi, h, t), mat, wt)
    anatomy(rig, sh, m['skin'], .97, m['skin'])
    body = U(ell((0, 1.5, 0), (.205, .22, .145)), ell((0, 1.28, 0), (.16, .2, .125)), cap((-.23, 1.655, 0), (.23, 1.655, 0), .074), k=.07)
    crease = lambda x, y, z: .014+.005*np.sin(52*y+26*x+4*np.sin(8*x))*np.exp(-((y-1.26)/.12)**2)+.003*np.sin(48*x+20*y)*np.exp(-((y-1.55)/.13)**2)
    # Kimono, crossed left over right, open on a scarred, bandaged chest.
    vee = lambda x, y, z: np.where(z > 0, np.maximum(np.abs(x+.0)-.46*(y-1.375)-.0, 1.36-y), 1.)
    P(I(cut(plate(body, crease, .013, band_(1.08, 1.725)), vee, k=.006), lambda x, y, z: y-(1.72+0*x)), (-.33, 1.05, -.21), (.33, 1.76, .22), m['cloth'], K.torso_w, .0062, 4200)
    P(I(plate(body, lambda x, y, z: .004+.0025*np.abs(np.sin(y*95+x*9)), .008, band_(1.3, 1.475)), lambda x, y, z: -z), (-.2, 1.28, -.0), (.2, 1.5, .2), 'bandage', 'ch', .005, 1100)
    for s in (1, -1):
        ln = lambda x, y, z, s=s: np.abs(s*x-.46*(y-1.375)-.012)-.019
        P(I(plate(body, lambda x, y, z, s=s: crease(x, y, z)+(.009 if s > 0 else .002), .011, ln), band_(1.14 if s > 0 else 1.33, 1.725), lambda x, y, z: .0-z), (-.28, 1.1, -.01), (.28, 1.76, .23), m['clothDark'], 'ch', .005, 1000)
    P(U(tor((0, 1.715, -.012), .098, .021, 1.05, .98)), (-.15, 1.66, -.15), (.15, 1.77, .12), m['clothDark'], 'ch', .0055, 900)
    # Obi with cord and a flat bow behind; kimono skirts split at the front.
    ob = cone((0, 0, 0), [(1.0, .2), (1.12, .182), (1.24, .18)], 1, .8)
    P(plate(ob, lambda x, y, z: .003*np.sin(y*120+3*np.sin(6*x)), .018, band_(1.045, 1.195)), (-.25, 1.02, -.21), (.25, 1.22, .21), m['cloth'], 'hp', .0055, 1700)
    P(tor((0, 1.12, 0), .206, .009, 1, .81), (-.24, 1.09, -.19), (.24, 1.15, .19), m['trim'], 'hp', .005, 800)
    P(U(rot(box((.07, 1.12, -.2), (.075, .045, .016), .014), (0, 1.12, -.2), 'z', .22), rot(box((-.07, 1.12, -.2), (.075, .045, .016), .014), (0, 1.12, -.2), 'z', -.22), box((0, 1.12, -.206), (.026, .04, .024), .015), k=.012), (-.17, 1.04, -.24), (.17, 1.2, -.16), m['cloth'], 'hp', .005, 1000)
    sk = skirt(1.07, .74, .19, .275, 9, .012, .84, 1., 1.); put(rig, sheet(sk, 8, 90, .009, False, .42, TAU-.42), m['cloth'], lambda v: K.hem_w(v, 1.05, .74, .55))
    # Hakama: one pleated sheet per leg from waist to shin, skinned across the knee.
    def hk(a, v, o=0.):
        f = pipe(a, 9, 1.); r = .112+.105*v**1.15+.019*f*(.25+v)+o; c = .098+.052*v
        return (max(.006*v-.03*(1-v), c+math.sin(a)*r), 1.08+(.135-1.08)*v+.012*f*v*v-.03*v*max(0, -math.cos(a)), math.cos(a)*r*1.02)
    hkw = lambda v: chain(v.y, [('hp', 0, 0), ('t*', 1.06, .88), ('k*', .62, .43)])
    def hkm(a, v): 
        x, y, z = hk(a, v)
        return (x, y+(.07*abs(math.sin(a*8+1)*math.sin(a*19))*max(0, v-.8)*5 if DARK else 0), z)
    both(rig, sheet(hkm, 24, 76, .01), m['clothDark'], hkw)
    # Sleeves, wrapped forearms, laced kote and bare fingers.
    sl = sleeve(sh, 1.2, .092, .14, 6, .008, .12); both(rig, sheet(sl, 18, 46, .01), m['cloth'], arm_w); both(rig, sheet(sub(sl, .003, .93, 1.01), 2, 46, .015), m['clothDark'], arm_w)
    B(plate(cap((sh, 1.32, 0), (sh, 1.03, 0), .046, .032), lambda x, y, z: .001+.004*np.abs(np.sin(y*62+np.arctan2(x-sh, z)*.5)), .007, band_(1.0, 1.29)), (sh-.08, .98, -.08), (sh+.08, 1.33, .08), 'bandage', 'e*', .005, 1300)
    for i in range(3): B(plate(cap((sh, 1.32, 0), (sh, 1.03, 0), .054, .04), .004, .008, I(band_(1.075+i*.062, 1.13+i*.062), lambda x, y, z: sh+.012-x)), (sh-.02, 1.05, -.08), (sh+.09, 1.28, .08), lac, 'e*', .0045, 450)
    B(fist(sh, 1.0, .023), (sh-.09, .88, -.07), (sh+.09, 1.07, .13), m['skin'], 'w*', .0042, 2400)
    B(plate(ell((sh, .99, .02), (.037, .044, .05)), .001, .006, band_(.975, 1.03)), (sh-.07, .95, -.05), (sh+.07, 1.05, .09), 'bandage', 'w*', .0045, 500)
    # Sode: lacquered shoulder lames laced with cord (both sides in the dark design).
    def sode(fn):
        for i in range(5):
            y = 1.685-i*.052; o = .045+.010*i; r_ = I(band_(y-.05, y+.012), lambda x, y_, z: np.abs(z)-.105-.0*x, lambda x, y_, z: sh+.02-x)
            fn(plate(cone((sh, 0, 0), [(1.4, .115), (1.75, .085)]), o, .0085, r_), (sh, 1.4, -.16), (sh+.22, 1.72, .16), lac, 's*', .005, 520)
            fn(plate(cone((sh, 0, 0), [(1.4, .115), (1.75, .085)]), o-.0015, .0115, I(r_, lambda x, y_, z, y=y: np.minimum(np.abs(y_-(y-.046))-.0045, np.abs(np.abs(z)-.052)-.005))), (sh, 1.4, -.16), (sh+.22, 1.72, .16), m['cloth'] if not DARK else gold, 's*', .0045, 500)
    if DARK: sode(B)
    else: sode(lambda f, lo, hi, mat, w, h, t: put(rig, mirror(mesh(f, lo, hi, h, t)), mat, 'sR'))
    # Tabi with a split toe on straw sandals.
    foot = cut(U(ell((.13, .075, -.03), (.044, .062, .052)), cap((.13, .066, 0), (.134, .05, .13), .044, .034), ell((.112, .044, .165), (.018, .02, .034)), ell((.146, .043, .155), (.028, .019, .036)), k=.02), box((.128, .05, .19), (.0022, .04, .042), .001), k=.004)
    B(I(foot, lambda x, y, z: .024-y), (.05, .01, -.11), (.22, .17, .24), m['tabi'], 'a*', .005, 1300)
    B(lambda x, y, z: smax(np.sqrt(((x-.132)/.058)**2+((z-.045)/.158)**2)*.058-.058, np.abs(y-.013+.0)-.0115, .004), (.05, -.01, -.13), (.21, .04, .22), m['straw'], 'a*', .005, 600)
    B(U(cap((.095, .03, .06), (.13, .09, .1), .0065), cap((.168, .03, .06), (.13, .09, .1), .0065), cap((.13, .09, .1), (.127, .045, .185), .0065), tor((.13, .115, -.015), .044, .0065, 1, 1.05), k=.004), (.05, .01, -.09), (.21, .15, .21), m['leather'], 'a*', .0042, 700)
    if DARK: 
        for i in range(3): B(plate(cap((.13, .45, .0), (.13, .12, 0), .062, .046), .004, .009, I(band_(.12+i*.1, .215+i*.1), lambda x, y, z: .0-z)), (.03, .1, -.02), (.23, .45, .12), lac, 'k*', .0055, 400)
    ronin_head(rig, m, P, B, gold, DARK, lac)
    # Scarf: wrapped at the neck, streaming behind.
    P(U(tor((0, 1.765, .004), .088, .031, 1.05, 1.05), rot(tor((0, 1.735, .01), .098, .027, 1.05, 1.1), (0, 1.74, 0), 'x', .22), sph((.05, 1.755, -.105), .034), k=.012), (-.17, 1.65, -.18), (.17, 1.83, .17), m['scarf'], 'nk', .0062, 1800)
    s1 = drape(.19, 1.45, 5, 18, rest=.7, taper=.15, flutter=1.4, stiff=.7, wind=.25, folds=2, fold_amp=.022, thick=.006); s2 = drape(.13, 1.05, 4, 14, rest=.55, taper=.2, flutter=1.5, stiff=.8, seed=2.4, wind=.2, folds=1.5, fold_amp=.018, thick=.006)
    if DARK: K.tatter(s1, 9, .3); K.tatter(s2, 12, .35)
    add(nk, s1, m['scarf'], (.05, .0, -.12)); add(nk, s2, m['scarf'], (.02, -.01, -.115))
    # Prayer beads and the crest on the back.
    for i in range(26):
        a = i/26*TAU; x, z = math.sin(a)*.135, math.cos(a); v = Vector((x, 1.70-.15*max(0, z)**1.3, .118*z+.055*max(0, z)-.008)); add(ch, sphere(.0135 if i % 13 else .02, 10, 7), m['wood'] if i % 13 else m['trim'], (v.x, v.y-1.4, v.z))
    add(ch, tomoe_crest(), m['mon'], (0, .12, -.176), (.0, PI, 0), (.95, .95, 1))
    blades(rig, m, gold, DARK, lac)
    for x in (-.13, -.085): add(hp, drape(.04, .36, 2, 7, rest=.0, facing=-1, flutter=.9, seed=x*40, folds=1, fold_amp=.006, thick=.005), m['cloth'], (x, .07, .175))


def ronin_head(rig, m, P, B, gold, dark, lac):
    from duel_bodies import put, head, strands
    head(rig, m['skin'], m['eye']); r = random.Random(11); n = lambda k: r.uniform(-k, k); L = []; hd = rig.j['hd']
    hair = 'hair' if dark else 'hairDark'
    P(cut(off(ell((0, 2.0, -.016), (.093, .112, .114)), .006), ell((0, 1.95, .11), (.085, .095, .1)), lambda x, y, z: y-1.93, k=.01), (-.13, 1.9, -.16), (.13, 2.16, .13), hair, 'hd', .0055, 1500)
    for i in range(34):  # loose hair and a long tail
        t = i/33*2-1; a = PI+t*1.35; x, z = math.sin(a)*.094, math.cos(a)*.108-.012; ln = r.uniform(.16, .3)*(1.5 if dark else 1)
        L.append(([(x, 2.02, z), (x*1.15+n(.01), 1.93, z*1.1), (x*1.3+n(.02), 1.93-ln*.5, z*1.35-.02), (x*1.35+n(.04), 1.93-ln, z*1.5-.05+n(.02))], r.uniform(.011, .016)))
    for s in (() if K.RAGE else (-1, 1)):
        for k in range(5): L.append(([(s*(.02+.014*k), 2.075, .085-.006*k), (s*(.035+.015*k), 2.03, .105-.01*k), (s*(.052+.012*k), 1.97+n(.015), .1-.012*k), (s*(.06+.012*k), 1.9+n(.03), .092-.012*k)], .008))
    strands(rig, L, hair, 'hd', 8, 5)
    if K.RAGE: return oni(rig, m, P)
    if dark:  # oni half-mask: snarl, fangs, horns
        jaw = U(ell((0, 1.925, .024), (.072, .08, .082)), ell((0, 1.955, .098), (.03, .02, .024)), *[ell((s*.05, 1.945, .066), (.03, .022, .03)) for s in (-1, 1)], ell((0, 1.868, .078), (.03, .024, .024)), k=.03)
        mouth = ell((0, 1.908, .11), (.042, .0135, .05)); reg = lambda x, y, z: np.maximum(y-(1.963-.2*np.abs(x)+.03*np.exp(-(x/.014)**2)), .0-z)
        P(cut(plate(jaw, lambda x, y, z: .003+.0025*np.sin(np.sqrt(x*x+(y-1.908)**2)*260), .012, reg), mouth, k=.004), (-.12, 1.82, -.02), (.12, 2.0, .16), 'oni', 'hd', .0038, 3400)
        P(plate(jaw, .001, .017, rim(reg, .008)), (-.12, 1.82, -.02), (.12, 2.0, .16), 'brass', 'hd', .0042, 900); P(I(jaw, off(mouth, .004)), (-.06, 1.88, .04), (.06, 1.94, .13), m['shadow'], 'hd', .005, 200)
        for s in (-1, 1):
            for x, y0, y1, q in ((.03, 1.897, 1.94, .0075), (.016, 1.92, 1.9, .005), (.005, 1.92, 1.903, .0042)): put(rig, taper_tube([Vector((s*x, y0, .105)), Vector((s*(x+.002), (y0+y1)/2, .114)), Vector((s*(x+.003), y1, .108))], lambda u, q=q: q*(1-u)+.0006, 6, 6), 'bandage', 'hd')
            put(rig, taper_tube([Vector(p) for p in ((s*.05, 2.055, .075), (s*.066, 2.1, .115), (s*.072, 2.165, .14), (s*.06, 2.235, .135))], lambda u: .0165*(1-u)**.8*(1+.06*math.cos(u*60))+.001, 26, 10), 'horn', 'hd')
    # Kasa: ribbed straw, bound rim; torn in the dark design.
    rr = random.Random(3); gaps = [(rr.uniform(0, TAU), rr.uniform(.05, .16), rr.uniform(.1, .34)) for _ in range(9)]
    R, y0, y1 = (.5, 2.3, 2.055) if dark else (.47, 2.3, 2.05)
    def kasa(a, v, o=0.):
        k = v
        if dark:
            for g, wd, dp in gaps: d = abs((a-g+PI) % TAU-PI); k = min(k, 1-dp*max(0, 1-d/wd)**.6) if d < wd else k
        q = .004+k*R; rib = .0035*abs(math.cos(a*26))**6*(k > .06)+.0028*math.sin(k*95); return (math.sin(a)*q, y0+(y1-y0)*k**1.12+rib+o, math.cos(a)*q-.01)
    put(rig, sheet(kasa, 16, 140, .011), m['straw'], 'hd')
    if not dark: put(rig, sheet(lambda a, v: kasa(a, .972+.034*v, .003), 2, 120, .018), m['leather'], 'hd')
    P(ell((0, 2.3, -.01), (.032, .024, .032)), (-.05, 2.26, -.06), (.05, 2.34, .04), m['leather'], 'hd', .005, 250)
    for s in (-1, 1): put(rig, taper_tube([Vector((s*.13, 2.2, -.0)), Vector((s*.102, 2.05, .01)), Vector((s*.084, 1.9, .04)), Vector((0, 1.838, .066))], lambda u: .0052, 16, 6), m['cloth'], 'hd')


def oni(rig, m, P):
    """The full demon: glaring brow, snarling jaw, great horns, a mane standing on end."""
    from duel_bodies import put, both, strands, flames
    sy = lambda g: U(*[g(s) for s in (-1, 1)])
    f = U(ell((0, 2.0, .004), (.096, .112, .108)), ell((0, 1.905, .036), (.076, .062, .082)), k=.04)
    f = U(f, sy(lambda s: cap((s*.012, 2.004, .112), (s*.074, 2.052, .078), .019, .014)), ell((0, 1.965, .118), (.022, .017, .026)), sy(lambda s: sph((s*.024, 1.96, .108), .014)), sy(lambda s: ell((s*.055, 1.955, .08), (.028, .024, .028))), ell((0, 1.862, .088), (.03, .02, .024)), k=.018)
    f = cut(f, sy(lambda s: rot(ell((s*.038, 1.996, .122), (.024, .0125, .04)), (s*.038, 1.996, 0), 'z', s*.35)), k=.008); mouth = ell((0, 1.908, .125), (.05, .019, .05)); f = cut(f, mouth, k=.006)
    lines = lambda x, y, z: f(x, y, z)-.0028*np.sin(np.sqrt((np.abs(x)-.03)**2+(y-1.96)**2)*230)*(z > .04)
    P(I(lines, lambda x, y, z: -.02-z), (-.13, 1.82, -.03), (.13, 2.13, .17), 'oni', 'hd', .0036, 8000); P(off(mouth, -.002), (-.06, 1.88, .06), (.06, 1.94, .12), m['shadow'], 'hd', .005, 200)
    for s in (-1, 1):
        P(sph((s*.037, 1.995, .088), .0135), (s*.037-.02, 1.97, .06), (s*.037+.02, 2.02, .11), m['eye'], 'hd', .0035, 200)
        for x, y0, y1, q in ((.036, 1.89, 1.945, .0095), (.021, 1.927, 1.897, .0062), (.0075, 1.927, 1.903, .0052), (.018, 1.89, 1.912, .005)): put(rig, taper_tube([Vector((s*x, y0, .112)), Vector((s*(x+.003), (y0+y1)/2, .126)), Vector((s*(x+.005), y1, .118))], lambda u, q=q: q*(1-u)+.0006, 7, 7), 'bandage', 'hd')
        put(rig, taper_tube([Vector(q) for q in ((s*.055, 2.075, .06), (s*.1, 2.14, .1), (s*.15, 2.25, .11), (s*.155, 2.38, .06), (s*.12, 2.47, -.01))], lambda u: .029*(1-u)**.8*(1+.06*math.cos(u*70))+.001, 44, 12), 'horn', 'hd')
    r = random.Random(21); n = lambda k: r.uniform(-k, k); L = []
    for i in range(190):
        a = r.uniform(.35, 1.)*PI*r.choice((-1, 1)); e = r.uniform(-.1, 1.25); d = Vector((math.sin(a)*math.cos(e), math.sin(e), math.cos(a)*math.cos(e))); p = Vector((d.x*.088, 2.0+d.y*.104, d.z*.104-.012)); ln = r.uniform(.2, .42)
        L.append(([p, p+d*ln*.35+Vector((n(.02), .03, 0)), p+d*ln*.65+Vector((n(.04), .06, -.07)), p+d*ln*.8+Vector((n(.06), .1-.12*(e < .3), -.2))], r.uniform(.007, .0125)))
    strands(rig, L, 'hair', 'hd', 8, 4)


def blades(rig, m, gold, dark, lac):
    hp, w = rig.j['hp'], rig.j['wp']
    def tsuka(n, up):
        """Handle: ray skin under diamond wrap; up = axis sign along +Z (weapon) after rotation."""
        add(n, mesh(lambda x, y, z: np.maximum(np.sqrt((x/.8)**2+y*y)-.0215-.0028*np.abs(np.cos(z*88+2*np.arctan2(y, x)))*np.abs(np.cos(z*88-2*np.arctan2(y, x))), np.abs(z+.055)-.135)*.8, (-.03, -.03, -.2), (.03, .03, .1), .0042, 900), m['leather'])
        g = mesh(cut(lambda x, y, z: np.maximum(np.sqrt(x*x+y*y)-.056-.005*np.cos(4*np.arctan2(y, x)), np.abs(z-.092)-.006), *[ell((s*.034*(k == 0), s*.034*(k == 1), .092), (.011, .011, .03)) for s in (-1, 1) for k in (0, 1)]), (-.07, -.07, .07), (.07, .07, .11), .004, 900); add(n, g, gold)
        add(n, mesh(U(ell((0, 0, -.192), (.019, .024, .014)), ell((0, 0, .078), (.02, .026, .012))), (-.03, -.035, -.21), (.03, .035, .1), .004, 400), gold)
    add(w, katana_loft(1.04, .062, .085), m['steel'], (0, 0, .12)); tsuka(w, 1)
    pts = [Vector((0, .085*(i/18)**2-.2*.062*(1-.22*i/18)+.0022*math.sin(i*2.3), .12+.99*i/18)) for i in range(19)]
    h = taper_tube(pts, lambda u: .003, 60, 6)
    for v in h.v: v.x *= 2.3*(1-.3*max(0, min(1, v.z-.12)))
    add(w, h, m['glow'])
    saya = hp.child((.23, .09, .06), (-1.95, .12, .1)); add(saya, taper_tube([Vector((0, 0, 0)), Vector((0, .5, .012)), Vector((0, 1.02, .06))], lambda u: .0255-.004*u, 30, 14), lac, s=(.72, 1, 1))
    for y in (.02, .2, .24): add(saya, torus(.0235, .0055, 8, 20), gold if y < .1 else m['cloth'], (0, y, .003), (PI/2, 0, 0), (.8, 1, 1))
    sh = rig.joint('hp', 'sh', (.25, .06, .05)); sheath = sh.child((-.02, .03, .01), (-1.95, .12, .1)).child((0, 0, 0), (PI/2, 0, 0)); tsuka(sheath.child((0, 0, -.1)), 1)
    wk = hp.child((.215, .045, .1), (-1.72, .25, .18)); add(wk, taper_tube([Vector((0, 0, 0)), Vector((0, .3, .008)), Vector((0, .58, .03))], lambda u: .022-.003*u, 20, 12), lac, s=(.72, 1, 1)); add(wk, cylinder(.034, .034, .009, 24), gold, (0, -.012, 0)); add(wk, cylinder(.0175, .02, .17, 14), m['leather'], (0, -.1, 0)); add(wk, cylinder(.021, .021, .014, 14), gold, (0, -.19, 0))
    gd = mesh(U(sph((0, -.07, 0), .06), sph((0, .018, 0), .038), cap((0, .04, 0), (0, .075, 0), .014, .012), k=.035), (-.07, -.14, -.07), (.07, .1, .07), .005, 900)
    def gourd(n): add(n, gd, m['wood']); add(n, torus(.03, .007, 8, 20), m['cloth'], (0, -.018, 0), (PI/2, 0, 0)); add(n, cylinder(.013, .015, .028, 12), m['cloth'], (0, .088, 0))
    gourd(rig.joint('hp', 'gb', (-.24, .02, .06))); gourd(rig.joint('wL', 'gh', (0, -.08, .07)).child((0, 0, 0), (1.5, 0, 0)))
