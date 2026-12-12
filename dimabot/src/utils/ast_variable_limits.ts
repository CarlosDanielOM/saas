/** A viewer name is shared by the channel, regardless of how many viewers have a value. */
export function canSaveAstVariable(names: Iterable<string>, name: string, viewer: boolean): boolean {
    const active = new Set(names);
    active.add(name);
    return active.size <= (viewer ? 1 : 3);
}
