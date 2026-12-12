/**
 * Whether two JSON-shaped values (plain objects, arrays, primitives) would serialize to the same JSON, whatever order
 * their object keys were written in. Object keys holding `undefined` count as absent, as `JSON.stringify` drops them.
 * Shared branches (the editor's signals keep unchanged objects) compare by reference, so a drag step costs as much as
 * what it changed, not the size of the whole document.
 */
export function sameJson(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (typeof a !== 'object' || typeof b !== 'object' || a === null || b === null) return false;
  if (Array.isArray(a) || Array.isArray(b)) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false;
    return a.every((value, i) => sameJson(value, b[i]));
  }
  const left = a as Record<string, unknown>, right = b as Record<string, unknown>;
  const keys = Object.keys(left).filter(key => left[key] !== undefined);
  if (keys.length !== Object.keys(right).filter(key => right[key] !== undefined).length) return false;
  return keys.every(key => Object.hasOwn(right, key) && sameJson(left[key], right[key]));
}
