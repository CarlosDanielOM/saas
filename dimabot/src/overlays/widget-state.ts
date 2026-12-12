import { getWidgetDefinition, validWidgetModuleConfig, type WidgetStateEntry, type WidgetStateSnapshot } from './widget-contract.js';

export interface StateWidget { id?: string; kind: string; visible: boolean; configVersion?: unknown; config?: Readonly<Record<string, unknown>> }
type SourceState = Record<string, WidgetStateEntry | undefined>;
/** Providers return public aggregate state only, never credentials or raw provider responses. */
export interface WidgetStateSource {
  source: string;
  /** Optional module access gate; rejection excludes this source before its shared read. */
  authorize?(channel: string, widgets: readonly StateWidget[]): Promise<boolean>;
  snapshot(channel: string): Promise<SourceState>;
  /** Resource-bound modules can restrict a shared read to the selected, complete widget configs. */
  project?(snapshot: SourceState, widgets: readonly StateWidget[]): SourceState;
}
export type WidgetStateReadScope = Map<string, Promise<SourceState>>;
export interface WidgetStateResult extends WidgetStateSnapshot { failedSources: string[] }

/** Snapshot providers need no subscriptions: bounded read scopes own their complete lifecycle. */
export class WidgetStateRegistry {
  private readonly sources = new Map<string, WidgetStateSource>();
  private readonly pending = new Map<string, Promise<SourceState>>();
  constructor(sources: readonly WidgetStateSource[], private readonly definitionFor = getWidgetDefinition) {
    for (const source of sources) {
      if (this.sources.has(source.source)) throw new Error(`Duplicate widget state source: ${source.source}`);
      this.sources.set(source.source, source);
    }
  }
  createReadScope(): WidgetStateReadScope { return new Map(); }
  /** One source's shared read (custom widgets read whole sources by their widget.json `uses`). */
  readSource(channel: string, name: string, scope = this.createReadScope()): Promise<SourceState> | null {
    const source = this.sources.get(name);
    return source ? this.read(channel, source, scope) : null;
  }
  private read(channel: string, source: WidgetStateSource, scope: WidgetStateReadScope): Promise<SourceState> {
    const key = `${channel.length}:${channel}${source.source}`;
    const cached = scope.get(key) ?? this.pending.get(key);
    if (cached) { scope.set(key, cached); return cached; }
    let promise: Promise<SourceState>;
    try { promise = source.snapshot(channel); } catch (error) { promise = Promise.reject(error); }
    this.pending.set(key, promise); scope.set(key, promise);
    const release = () => { if (this.pending.get(key) === promise) this.pending.delete(key); };
    void promise.then(release, release);
    return promise;
  }
  async snapshot(channel: string, widgets: readonly StateWidget[], scope = this.createReadScope()): Promise<WidgetStateResult> {
    type Selection = { keys: Set<string>; widgets: StateWidget[] };
    const selected = new Map<string, Selection>();
    for (const widget of widgets) {
      if (!widget.visible) continue;
      const definition = this.definitionFor(widget.kind);
      if (definition?.delivery !== 'state' || !definition.state) continue;
      if (!validWidgetModuleConfig(widget as unknown as Record<string, unknown>, 'scene')) continue;
      const { source, stateKey } = definition.state;
      let selection = selected.get(source);
      if (!selection) {
        selection = { keys: new Set(), widgets: [] };
        selected.set(source, selection);
      }
      selection.keys.add(stateKey);
      selection.widgets.push(widget);
    }
    let widgetStates: WidgetStateResult['widgetStates'] = {};
    const failedSources: string[] = [];
    const collect = async (selection: Selection, name: string) => {
      const source = this.sources.get(name);
      if (!source) { failedSources.push(name); return; }
      try {
        if (source.authorize && !await source.authorize(channel, selection.widgets)) {
          // Definitive access removal clears old client state; thrown access failures remain retryable.
          for (const key of selection.keys) widgetStates[key] = { revision: 0, state: null };
          return;
        }
        const shared = await this.read(channel, source, scope);
        const states = source.project ? source.project(shared, selection.widgets) : shared;
        // Stage the whole source before publishing; invalid output cannot leak partial state.
        const projected: typeof widgetStates = {};
        for (const key of selection.keys) {
          const entry = Object.hasOwn(states, key) ? states[key] : undefined;
          if (entry && (!Number.isSafeInteger(entry.revision) || entry.revision < 0 || !Object.hasOwn(entry, 'state') || entry.state === undefined)) throw new Error('Invalid widget state entry');
          projected[key] = entry ?? { revision: 0, state: null };
        }
        if (selected.size === 1) widgetStates = projected;
        else Object.assign(widgetStates, projected);
      } catch { failedSources.push(name); }
    };
    if (selected.size === 1) {
      for (const [name, selection] of selected) await collect(selection, name);
    } else if (selected.size) {
      await Promise.all(Array.from(selected, ([name, selection]) => collect(selection, name)));
    }
    return { widgetStates, serverTime: Date.now(), failedSources };
  }
}
