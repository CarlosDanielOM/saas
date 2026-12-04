import { mkdir, readFile, readdir, rm } from 'node:fs/promises';
import { basename, join } from 'node:path';
import { MEDIA_CHILD_MARKER } from './child_env.js';
import { ENCODE_MARKER } from './recipe.js';

const MIB = 1024 * 1024;
export interface HostPressure { load: number; availableMiB: number }

export async function readHostPressure(): Promise<HostPressure> {
    const [loadavg, meminfo] = await Promise.all([readFile('/proc/loadavg', 'utf8'), readFile('/proc/meminfo', 'utf8')]);
    const load = Number.parseFloat(loadavg);
    const availableMiB = Number(/^MemAvailable:\s+(\d+)\s+kB$/m.exec(meminfo)?.[1]) * 1024 / MIB;
    if (!Number.isFinite(load) || !Number.isFinite(availableMiB)) throw new Error('Could not read host pressure');
    return { load, availableMiB };
}

export function canStartEncode(pressure: HostPressure): boolean {
    return pressure.load <= 8 && pressure.availableMiB >= 8 * 1024;
}

export function shouldStopEncode(pressure: HostPressure): boolean {
    return pressure.load > 16 || pressure.availableMiB < 4 * 1024;
}

/** Run inside cron's PID namespace. API upload probes have no worker marker. */
export async function stopOrphanMediaProcesses(): Promise<void> {
    const uid = process.geteuid?.();
    if (uid === undefined) return;
    for (const pid of await readdir('/proc')) {
        if (!/^\d+$/.test(pid)) continue;
        try {
            const directory = `/proc/${pid}`;
            const args = (await readFile(`${directory}/cmdline`, 'utf8')).split('\0');
            const command = basename(args[0]);
            if (command !== 'ffmpeg' && command !== 'ffprobe' && command !== 'nice') continue;
            const effectiveUid = /^Uid:\s+\d+\s+(\d+)/m.exec(await readFile(`${directory}/status`, 'utf8'))?.[1];
            if (effectiveUid === undefined || Number(effectiveUid) !== uid) continue;
            // Keep recognizing the argv marker for ffmpeg children started before the environment marker existed.
            const legacyEncoder = command === 'ffmpeg' && args.some((arg, index) => arg === '-metadata' && args[index + 1] === ENCODE_MARKER);
            if (legacyEncoder || (await readFile(`${directory}/environ`, 'utf8')).split('\0').includes(MEDIA_CHILD_MARKER)) {
                process.kill(Number(pid), 'SIGKILL');
            }
        } catch (error) {
            const { code } = error as NodeJS.ErrnoException;
            if (code !== 'ENOENT' && code !== 'ESRCH' && code !== 'EACCES' && code !== 'EPERM') throw error;
        }
    }
}

export async function prepareWorkDirectory(directory: string): Promise<void> {
    await mkdir(directory, { mode: 0o700, recursive: true });
    const entries = await readdir(directory, { withFileTypes: true });
    for (const entry of entries) {
        if (entry.isDirectory() && /^job-[A-Za-z0-9]{6}$/.test(entry.name)) {
            await rm(join(directory, entry.name), { recursive: true });
        }
    }
}
