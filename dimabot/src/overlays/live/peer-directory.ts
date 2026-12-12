/** A reconnect replaces a source by key. Keep channel membership in step with the lease map. */
export class PeerDirectory<T extends { readonly channel: string }> extends Map<string, T> {
  private readonly groups = new Map<string, Set<T>>();

  constructor() { super(); }

  forChannel(channel: string): ReadonlySet<T> {
    return this.groups.get(channel) ?? EMPTY;
  }

  override set(key: string, peer: T): this {
    const previous = this.get(key);
    if (previous === peer) return this;
    if (previous) this.unlink(previous);
    let group = this.groups.get(peer.channel);
    if (!group) this.groups.set(peer.channel, group = new Set());
    group.add(peer);
    return super.set(key, peer);
  }

  override delete(key: string): boolean {
    const peer = this.get(key);
    if (peer) this.unlink(peer);
    return super.delete(key);
  }

  override clear(): void {
    this.groups.clear();
    super.clear();
  }

  private unlink(peer: T): void {
    const group = this.groups.get(peer.channel)!;
    group.delete(peer);
    if (!group.size) this.groups.delete(peer.channel);
  }
}
const EMPTY: ReadonlySet<never> = new Set<never>();
