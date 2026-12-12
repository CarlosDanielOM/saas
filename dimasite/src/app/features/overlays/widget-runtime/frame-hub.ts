/** A custom widget layer as the hub sees it: its mounted frame, what to do with its messages, its watchdog. */
export interface FrameHost {
  readonly frame: HTMLIFrameElement;
  receive(data: unknown): void;
  check(): void;
}

/**
 * One window `message` listener and one 2 s watchdog for all custom widget layers on the page, instead of one of each
 * per layer. A message goes to at most one host: the registered one whose current frame's window sent it. Senders are
 * matched by window identity and remembered; a moved frame can have a new window, found again on its first
 * message, and the old window's messages reach no one. The listener and the timer exist only while hosts are registered.
 */
export class FrameHub {
  private readonly hosts = new Set<FrameHost>();
  private senders = new WeakMap<object, FrameHost>();
  private timer: ReturnType<typeof setInterval> | null = null;
  private readonly onMessage = (event: MessageEvent) => {
    const source = event.source;
    if (!source) return;
    const known = this.senders.get(source);
    if (known && known.frame.contentWindow === source) return known.receive(event.data);
    this.discover(source, event);
  };

  private discover(source: MessageEventSource, event: MessageEvent): void {
    for (const host of this.hosts) {
      if (host.frame.contentWindow !== source) continue;
      this.senders.set(source, host);
      host.receive(event.data);
      return;
    }
  }

  add(host: FrameHost): () => void {
    if (!this.hosts.size) {
      window.addEventListener('message', this.onMessage);
      this.timer = setInterval(() => { for (const each of this.hosts) each.check(); }, 2000);
    }
    this.hosts.add(host);
    const source = host.frame.contentWindow;
    if (source) this.senders.set(source, host);
    return () => {
      if (!this.hosts.delete(host)) return;
      // Retire all old windows for this host at once, including windows it navigated away from.
      this.senders = new WeakMap();
      if (this.hosts.size) return;
      window.removeEventListener('message', this.onMessage);
      if (this.timer !== null) clearInterval(this.timer);
      this.timer = null;
    };
  }
  get size(): number { return this.hosts.size; }
}

/** The page's hub (every custom widget layer registers here). */
export const widgetFrames = new FrameHub();
