"""Signed-distance sculpting for the duel fighters: smooth organic forms, armour that conforms
to the body it covers, folded cloth. Authored in three space (Y up, +Z front), rest pose."""
import math
import bpy
import numpy as np
import openvdb as vdb
from mathutils import Vector
from duel_geo import Geo, TAU, PI, solidify, grid as quad_grid

f32 = np.float32
# ---- primitives: every sdf is f(x, y, z) -> distance
def sph(c, r): return lambda x, y, z: np.sqrt((x-c[0])**2+(y-c[1])**2+(z-c[2])**2)-r
def ell(c, r):
    m = min(r)
    def f(x, y, z):
        a, b, d = (x-c[0])/r[0], (y-c[1])/r[1], (z-c[2])/r[2]
        k0 = np.sqrt(a*a+b*b+d*d); k1 = np.sqrt((a/r[0])**2+(b/r[1])**2+(d/r[2])**2)+1e-6
        return np.where(k0 < .05, -m, k0*(k0-1)/k1)
    return f
def cap(a, b, ra, rb=None):
    rb = ra if rb is None else rb
    a, b = np.array(a, f32), np.array(b, f32); d = b-a; L = float(d@d)
    def f(x, y, z):
        px, py, pz = x-a[0], y-a[1], z-a[2]
        t = np.clip((px*d[0]+py*d[1]+pz*d[2])/L, 0, 1)
        return np.sqrt((px-d[0]*t)**2+(py-d[1]*t)**2+(pz-d[2]*t)**2)-(ra+(rb-ra)*t)
    return f
def path(pts, rs):
    n = len(pts)-1
    return U(*[cap(pts[i], pts[i+1], rs[i], rs[i+1]) for i in range(n)], k=.006)
def box(c, h, r=.004):
    def f(x, y, z):
        q = [np.abs(v-c[i])-(h[i]-r) for i, v in enumerate((x, y, z))]
        o = np.sqrt(sum(np.maximum(v, 0)**2 for v in q))
        return o+np.minimum(np.maximum(np.maximum(q[0], q[1]), q[2]), 0)-r
    return f
def tor(c, R, r, sx=1, sz=1):
    return lambda x, y, z: np.sqrt((np.sqrt(((x-c[0])/sx)**2+((z-c[2])/sz)**2)-R)**2+(y-c[1])**2)-r
def smin(a, b, k):
    if k <= 0: return np.minimum(a, b)
    h = np.maximum(k-np.abs(a-b), 0)/k
    return np.minimum(a, b)-h*h*k*.25
def smax(a, b, k): return -smin(-a, -b, k)
def U(*fs, k=0.):
    def f(x, y, z):
        d = fs[0](x, y, z)
        for g in fs[1:]: d = smin(d, g(x, y, z), k)
        return d
    return f
def I(*fs, k=.003):
    def f(x, y, z):
        d = fs[0](x, y, z)
        for g in fs[1:]: d = smax(d, g(x, y, z), k)
        return d
    return f
def neg(g): return lambda x, y, z: -g(x, y, z)
def cut(a, *bs, k=.003): return I(a, *[neg(b) for b in bs], k=k)
def off(g, o): return lambda x, y, z: g(x, y, z)-(o(x, y, z) if callable(o) else o)
def rot(g, c, ax, ang):
    s, co = math.sin(-ang), math.cos(-ang)
    def f(x, y, z):
        p = [x-c[0], y-c[1], z-c[2]]; i, j = {'x': (1, 2), 'y': (2, 0), 'z': (0, 1)}[ax]
        p[i], p[j] = p[i]*co-p[j]*s, p[i]*s+p[j]*co
        return g(p[0]+c[0], p[1]+c[1], p[2]+c[2])
    return f
def ylo(v): return lambda x, y, z: v-y      # keep above v
def yhi(v): return lambda x, y, z: y-v      # keep below v
def band(a, b): return lambda x, y, z: np.maximum(a-y, y-b)
def bell(v, c, w): return np.exp(-((v-c)/w)**2)
def cone(c, prof, sx=1., sz=1.):
    """Elliptic surface of revolution: prof = [(y, r)...]."""
    ys, rs = zip(*sorted(prof))
    def f(x, y, z):
        R = np.interp(y, ys, rs).astype(f32); q = np.sqrt(((x-c[0])/sx)**2+((z-c[2])/sz)**2)
        return (q-R)*min(sx, sz)*.92
    return f
def plate(body, o, th, region, k=.004):
    """A sheet of thickness th floating o above the body, cut to a region."""
    return lambda x, y, z: smax(np.abs(body(x, y, z)-(o(x, y, z) if callable(o) else o)-th/2)-th/2, region(x, y, z), k)
def rim(region, w): return lambda x, y, z: np.abs(region(x, y, z)+w/2)-w/2
def poly2(pts):
    P = np.array(pts, f32)
    def f(u, v):
        d = np.full(u.shape, 1e9, f32); s = np.ones(u.shape, f32); j = len(P)-1
        for i in range(len(P)):
            ex, ey = P[j]-P[i]; wx, wy = u-P[i][0], v-P[i][1]
            t = np.clip((wx*ex+wy*ey)/(ex*ex+ey*ey+1e-12), 0, 1)
            d = np.minimum(d, (wx-ex*t)**2+(wy-ey*t)**2)
            a, b, c = v >= P[i][1], v < P[j][1], ex*wy > ey*wx
            s = np.where((a & b & c) | (~a & ~b & ~c), -s, s); j = i
        return s*np.sqrt(d)
    return f

# ---- meshing
def mesh(f, lo, hi, h=.006, tris=3000, uv=1.0, smooth=1):
    ax = [np.arange(lo[i]-2*h, hi[i]+3*h, h, dtype=f32) for i in range(3)]
    d = f(*np.meshgrid(*ax, indexing='ij', copy=False))
    d = np.clip(d, -3*h, 3*h).astype(f32)
    for i in range(3):  # keep the surface closed at the box
        s = [slice(None)]*3
        for e in (0, -1): s[i] = e; d[tuple(s)] = np.maximum(d[tuple(s)], h*.5)
    g = vdb.FloatGrid(3*h); g.copyFromArray(d); g.transform = vdb.createLinearTransform(h)
    pts, tr, qu = g.convertToPolygons(0.0, 0.0)
    pts = np.asarray(pts)+np.array([a[0] for a in ax])
    faces = [tuple(int(i) for i in q) for q in qu]+[tuple(int(i) for i in t) for t in tr]
    if not faces: raise ValueError('empty sculpt')
    me = bpy.data.meshes.new('_s'); me.from_pydata([tuple(p) for p in pts], [], faces)
    ob = bpy.data.objects.new('_s', me); bpy.context.scene.collection.objects.link(ob)
    n = len(qu)*2+len(tr)
    if smooth: m = ob.modifiers.new('s', 'SMOOTH'); m.factor = .5; m.iterations = smooth
    tris = max(60, tris*.55)
    if n > tris: m = ob.modifiers.new('d', 'DECIMATE'); m.ratio = tris/n
    ev = ob.evaluated_get(bpy.context.evaluated_depsgraph_get()); em = ev.to_mesh()
    G = Geo(); G.v = [v.co.copy() for v in em.vertices]
    G.f = [tuple(p.vertices) for p in em.polygons]
    ev.to_mesh_clear(); bpy.data.objects.remove(ob); bpy.data.meshes.remove(me)
    return G.planar_uv(uv)

def mirror(g):
    m = Geo(g.flat); m.v = [Vector((-v.x, v.y, v.z)) for v in g.v]
    m.f = [tuple(reversed(f)) for f in g.f]; m.uv = [tuple(reversed(u)) for u in g.uv]; m.attrs = getattr(g, 'attrs', {})
    return m

CLOTH = .66  # grid density of folded cloth: about five columns per fold
def sheet(fn, rows, cols, thick=.008, closed=True, a0=0., a1=TAU, uv=(1., 1.)):
    """Parametric cloth: fn(angle, v) -> (x, y, z)."""
    g = Geo(); rows, cols = [n if n < 6 else max(5, round(n*CLOTH)) for n in (rows, cols)]
    for r in range(rows+1):
        for c in range(cols+1): g.vert(*fn(a0+(a1-a0)*c/cols, r/rows))
    quad_grid(g, rows, cols, 0, lambda r, c: (c/cols*uv[0], 1-r/rows*uv[1]))
    if closed: g.weld(1e-6)
    return solidify(g, thick) if thick else g

def smooth01(x): x = max(0., min(1., x)); return x*x*(3-2*x)
def chain(y, stops):
    """stops: [(joint, y_top_of_blend, y_bottom_of_blend)...] walking down a limb."""
    w, rest = {}, 1.
    cur = stops[0][0]
    for name, hi, lo in stops[1:]:
        t = smooth01((hi-y)/(hi-lo)); w[cur] = w.get(cur, 0)+rest*(1-t); rest *= t; cur = name
    w[cur] = w.get(cur, 0)+rest
    return w
