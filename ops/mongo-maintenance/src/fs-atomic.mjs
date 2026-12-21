// Small durable-file helpers. Every write goes to a temporary file in the same directory, is fsynced,
// then renamed (or hard-linked when overwriting must be refused) and the directory is fsynced, so a crash
// leaves either the old file or the complete new one, never a torn file.
import * as nodeFs from 'node:fs/promises';
import path from 'node:path';
import crypto from 'node:crypto';

export const defaultIo = nodeFs;

export async function fsyncDir(io, dir) {
    const handle = await io.open(dir, 'r');
    try { await handle.sync(); } finally { await handle.close(); }
}

async function writeTemp(io, dir, data, mode) {
    const tmp = path.join(dir, `.tmp-${process.pid}-${crypto.randomBytes(8).toString('hex')}`);
    const handle = await io.open(tmp, 'wx', mode);
    try {
        if (mode === 0o644) await handle.chmod(mode); // shared non-secret gate/ack, even under umask 077
        await handle.writeFile(data);
        await handle.sync();
    } catch (error) {
        await handle.close().catch(() => {});
        await io.unlink(tmp).catch(() => {});
        throw error;
    }
    await handle.close();
    return tmp;
}

/** Replace `file` atomically. */
export async function writeFileAtomic(file, data, { io = defaultIo, mode = 0o600 } = {}) {
    const dir = path.dirname(file);
    const tmp = await writeTemp(io, dir, data, mode);
    try {
        await io.rename(tmp, file);
    } catch (error) {
        await io.unlink(tmp).catch(() => {});
        throw error;
    }
    await fsyncDir(io, dir);
}

/**
 * Create `file` atomically and only if it does not exist yet. Returns true when created, false when a file
 * with that name already existed (nothing is changed then). `tmpDir` must be on the same filesystem.
 */
export async function createFileExclusive(file, data, { io = defaultIo, mode = 0o600, tmpDir = path.dirname(file) } = {}) {
    const tmp = await writeTemp(io, tmpDir, data, mode);
    try {
        await io.link(tmp, file);
    } catch (error) {
        if (error && error.code === 'EEXIST') return false;
        throw error;
    } finally {
        await io.unlink(tmp).catch(() => {});
    }
    await fsyncDir(io, path.dirname(file));
    return true;
}

export async function renameDurable(from, to, { io = defaultIo } = {}) {
    await io.rename(from, to);
    await fsyncDir(io, path.dirname(to));
    if (path.dirname(from) !== path.dirname(to)) await fsyncDir(io, path.dirname(from));
}

/** Refuse a directory or file that group or others can read or write, or that is a symlink. */
export async function assertPrivate(target, kind, { io = defaultIo } = {}) {
    const info = await io.lstat(target);
    if (info.isSymbolicLink()) throw new Error(`${kind} must not be a symbolic link`);
    if (kind.endsWith('directory') ? !info.isDirectory() : !info.isFile()) throw new Error(`${kind} has the wrong file type`);
    if ((info.mode & 0o077) !== 0) throw new Error(`${kind} must not be readable or writable by group or others (chmod ${kind.endsWith('directory') ? '700' : '600'})`);
    if (typeof process.getuid === 'function' && info.uid !== process.getuid()) throw new Error(`${kind} must belong to the user running the receiver`);
}

export async function readSecretFile(file, label, { io = defaultIo } = {}) {
    if (!file) throw new Error(`${label} file is not configured`);
    await assertPrivate(file, `${label} file`, { io });
    const value = (await io.readFile(file, 'utf8')).replace(/\r?\n$/, '');
    if (!value) throw new Error(`${label} file is empty`);
    return value;
}

/** fsync an existing file and its directory (used before acknowledging a duplicate). */
export async function syncExisting(file, { io = defaultIo } = {}) {
    const handle = await io.open(file, 'r');
    try { await handle.sync(); } finally { await handle.close(); }
    await fsyncDir(io, path.dirname(file));
}
