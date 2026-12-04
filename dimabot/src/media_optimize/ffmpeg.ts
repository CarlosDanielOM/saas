import { spawn } from 'node:child_process';
import { stat } from 'node:fs/promises';
import { mediaChildEnvironment } from './child_env.js';

export const MAX_OUTPUT_BYTES = 500_000_000;
const STDERR_BYTES = 64 * 1024;

export function encodeTimeoutMs(durationSec?: number): number {
    return Math.min(20 * 60_000, Math.max(120_000, 8000 * (durationSec ?? 0)));
}

/** No shell, no input from a terminal, and cancellation waits for the encoder to actually exit. */
export async function runFfmpeg(args: string[], options: {
    timeoutMs: number;
    signal: AbortSignal;
    output?: string;
    maxOutputBytes?: number;
    readStdout?: (chunk: Buffer) => void;
}): Promise<void> {
    const { signal, output, timeoutMs, maxOutputBytes = MAX_OUTPUT_BYTES, readStdout } = options;
    signal.throwIfAborted();
    await new Promise<void>((resolve, reject) => {
        const child = spawn('nice', ['-n', '10', 'ffmpeg', '-nostdin', '-hide_banner', '-v', 'error',
            '-filter_threads', '2', '-filter_complex_threads', '2', ...args], {
            env: mediaChildEnvironment(), stdio: ['ignore', readStdout ? 'pipe' : 'ignore', 'pipe'],
        });
        let error: unknown;
        let stderr: Buffer = Buffer.alloc(0);
        let closed = false;
        let checking = false;
        const kill = (reason: unknown) => {
            if (closed || error) return;
            error = reason;
            child.kill('SIGKILL');
        };
        const abort = () => kill(signal.reason);
        signal.addEventListener('abort', abort, { once: true });
        if (signal.aborted) abort();
        const timeout = setTimeout(() => kill(new Error(`ffmpeg timed out after ${timeoutMs} ms`)), timeoutMs);
        const sizeCheck = output && setInterval(() => {
            if (checking) return;
            checking = true;
            void stat(output).then(info => {
                if (info.size > maxOutputBytes) kill(new Error('ffmpeg output exceeded its byte limit'));
            }).catch((failure: NodeJS.ErrnoException) => {
                if (failure.code !== 'ENOENT') kill(failure);
            }).finally(() => { checking = false; });
        }, 500);
        child.stderr?.on('data', (chunk: Buffer) => {
            stderr = chunk.length >= STDERR_BYTES ? chunk.subarray(-STDERR_BYTES) : Buffer.concat([stderr, chunk]).subarray(-STDERR_BYTES);
        });
        child.stdout?.on('data', (chunk: Buffer) => {
            try { readStdout?.(chunk); } catch (failure) { kill(failure); }
        });
        child.on('error', failure => { error ??= failure; });
        child.on('close', (code, exitSignal) => {
            closed = true;
            clearTimeout(timeout);
            if (sizeCheck) clearInterval(sizeCheck);
            signal.removeEventListener('abort', abort);
            if (error) reject(error);
            else if (code !== 0) reject(new Error(`ffmpeg exited (${code ?? exitSignal}): ${stderr.toString().trim()}`));
            else resolve();
        });
    });
    if (output && (await stat(output)).size > maxOutputBytes) throw new Error('ffmpeg output exceeded its byte limit');
}
