import { Schema, model, Types } from 'mongoose';
import type { PetMoods } from '../pets/moods.js';

export interface PetSettings {
    moods?: PetMoods;
    appearance: { kind: 'png' | 'vts'; idleAssetId: string | null; talkingAssetId: string | null };
    playback: { target: 'browser' | 'desktop'; desktopSessionId: string | null; vtsSessionId: string | null };
    sources: { independent: boolean; readTts: boolean };
    ttsAudio: 'pet' | 'overlay';
    enabled: boolean;
    name: string;
    /** `kokoro` = Standard voice, `minimax` = Quality voice, `fish` = AI Voices. Stored `piper` is read as `kokoro`. */
    tts: { enabled: boolean; provider: 'kokoro' | 'minimax' | 'fish'; language: 'en' | 'es'; voice: string };
    personality: { source: 'custom' | 'profile'; profileId: string; prompt: string };
    rules: string[];
    behavior: { respondToChat: boolean; respondToEvents: boolean; cooldownSeconds: number; maxReplyLength: number; queueSize: number; askLane: 'independent' | 'tts' };
}

export interface PetSettingsRecord {
    userId: Types.ObjectId;
    settings: PetSettings;
    revision: number;
    updatedAt: Date;
}

const settingsSchema = new Schema<PetSettings>({
    moods: { type: Schema.Types.Mixed, default: undefined },
    appearance: { kind: { type: String, enum: ['png', 'vts'] }, idleAssetId: { type: String, default: null }, talkingAssetId: { type: String, default: null } },
    playback: { target: { type: String, enum: ['browser', 'desktop'] }, desktopSessionId: { type: String, default: null }, vtsSessionId: { type: String, default: null } },
    sources: { independent: { type: Boolean, default: true }, readTts: { type: Boolean, default: false } },
    ttsAudio: { type: String, enum: ['pet', 'overlay'], default: 'pet' },
    enabled: { type: Boolean, required: true },
    name: { type: String, required: true, maxlength: 40 },
    tts: {
        enabled: { type: Boolean, required: true },
        // 'piper' only so older documents stay valid; it is read (and saved again) as 'kokoro'.
        provider: { type: String, enum: ['kokoro', 'minimax', 'fish', 'piper'], required: true },
        language: { type: String, enum: ['en', 'es'], required: true },
        voice: { type: String, required: true, maxlength: 100 }
    },
    personality: {
        source: { type: String, enum: ['custom', 'profile'], required: true },
        profileId: { type: String, default: '' },
        prompt: { type: String, default: '', maxlength: 4000 }
    },
    rules: { type: [String], default: [] },
    behavior: {
        respondToChat: { type: Boolean, required: true },
        respondToEvents: { type: Boolean, required: true },
        cooldownSeconds: { type: Number, min: 0, max: 3600, required: true },
        maxReplyLength: { type: Number, min: 30, max: 500, required: true },
        queueSize: { type: Number, min: 1, max: 10, default: 5 },
        askLane: { type: String, enum: ['independent', 'tts'], default: 'independent' }
    }
}, { _id: false });

export const PetSettingsSchema = model<PetSettingsRecord>('pet_settings', new Schema<PetSettingsRecord>({
    userId: { type: Schema.Types.ObjectId, required: true, unique: true, ref: 'users' },
    settings: { type: settingsSchema, required: true },
    revision: { type: Number, required: true, min: 1 },
    updatedAt: { type: Date, required: true }
}, { versionKey: false }));
