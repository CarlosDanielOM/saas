import { randomUUID } from 'node:crypto';

// Dashboard writes and viewer status checks run on the same API process.
// A cache miss (including restart or eviction) safely causes one new catalog read.
const revisions = new Map<string, string>();

export function dimafxItemsRevision(channelID: string): string {
    const revision = revisions.get(channelID) ?? randomUUID();
    revisions.delete(channelID);
    if (revisions.size >= 20_000) revisions.delete(revisions.keys().next().value!);
    revisions.set(channelID, revision);
    return revision;
}

export function invalidateDimafxItems(channelID: string): void {
    revisions.delete(channelID);
}
