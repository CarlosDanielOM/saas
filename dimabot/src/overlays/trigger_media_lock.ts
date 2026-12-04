/**
 * Per-channel media lock. The API is a single process: look saves, trigger create/media changes, DimaFX item creates,
 * library item deletes and scope changes, and channel media cleanup of a channel run one at a time, so a delete that
 * saw no reference and a save that validated the same (still active) item cannot both succeed. Not reentrant: never
 * take it inside an operation that already holds it. Re-exported by trigger-look.ts.
 */
const locks = new Map<string, Promise<unknown>>();
export async function withTriggerMediaLock<T>(channel: string, operation: () => Promise<T>): Promise<T> {
  const previous = locks.get(channel) ?? Promise.resolve();
  const current = previous.catch(() => {}).then(operation);
  locks.set(channel, current);
  try { return await current; } finally { if (locks.get(channel) === current) locks.delete(channel); }
}
