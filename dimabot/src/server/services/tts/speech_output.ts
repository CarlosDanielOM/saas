import fs from 'fs/promises';
import path from 'path';

import { getDirname } from '../../../utils/pollyfills.js';

/**
 * Where normal TTS audio is written and how speech pages fetch it (`GET /speech/audio/:channel/:speech`).
 * Shared by every voice provider; private callers (pets, desktop AI, previews) write their own paths.
 */
const __dirname = getDirname(import.meta.url);
export const PUBLIC_SPEECH_DIR = path.resolve(__dirname, '../../routes/public/speech');

function getPublicApiUrl(): string {
    const configured = process.env.PUBLIC_API_URL;
    if (configured && configured.trim() !== '') {
        return configured.replace(/\/+$/, '');
    }

    return process.env.NODE_ENV === 'production'
        ? 'https://api.domdimabot.com'
        : 'http://localhost:3000';
}

export function buildPublicPath(channelID: string, speechID: string): string {
    return `${getPublicApiUrl()}/speech/audio/${encodeURIComponent(channelID)}/${encodeURIComponent(speechID)}`;
}

export async function ensureSpeechOutputDir(channelID: string): Promise<string> {
    const outputDir = path.join(PUBLIC_SPEECH_DIR, channelID);
    await fs.mkdir(outputDir, { recursive: true });
    return outputDir;
}
