import { randomUUID } from 'node:crypto';
import type { FilterQuery } from 'mongoose';
import TwitchStreamers from '../classes/twitch_streamers.class.js';
import type { ITwitchEventData } from '../interfaces/twitch/eventsub.interface.js';
import { AstVariablesSchema, type IAstVariables } from '../schemas/ast_variables.schema.js';
import type { IEventsub } from '../schemas/eventsub.schema.js';
import { createExecutionContext, renderAstWithSourceReference } from '../utils/ast_parser/index.js';
import { unescapeRenderedText } from '../utils/ast_parser/render.js';
import { registerAllFunctions } from '../utils/ast_parser/functions/index.js';
import type { ExecutionContext, CommandReferenceState, CommandReferenceRequest } from '../utils/ast_parser/types.js';
import { saveFreeVariable } from './ast_variable_quota.js';
import { resolveAuthoredAstUserLevel } from './special_parser.userlevel.js';
import type { AstEffectContext } from '../utils/ast_parser/effects.js';

export interface ISpecialParserContext {
    effectContext?: AstEffectContext;
    commandReferenceState?: CommandReferenceState;
    channelID: string;
    scopeType?: string;
    scopeName?: string;
    scopeAliases?: string[];
    eventData?: ITwitchEventData | Record<string, unknown>;
    eventsubData?: IEventsub | Record<string, unknown>;
    argument?: string;
    /** Keep command arguments literal, including when nested inside AST functions. */
    literalArguments?: boolean;
    count?: number;
    variables?: Record<string, string>;
    userPlan?: 'free' | 'premium' | 'pro';
    userLevel?: number;
    extraContext?: Record<string, unknown>;
}

export interface ISpecialParserResult {
    commandReferences?: CommandReferenceRequest[];
    parsedText: string;
    count: number;
    countModified: boolean;
}

interface IExtractedUserInfo {
    userName?: string;
    userLogin?: string;
    userID?: string;
}

interface IExtractedBroadcasterInfo {
    broadcasterName?: string;
    broadcasterLogin?: string;
    broadcasterID?: string;
}

interface IExtractedNumericInfo {
    bits?: number;
    viewers?: number;
}

interface IPlaceholderResolution {
    text: string;
    variables?: Record<string, string>;
    error?: string;
}

function extractUserInfo(eventData: Record<string, unknown>): IExtractedUserInfo {
    return {
        userName: String(
            eventData.chatter_user_name
            || eventData.user_name
            || eventData.from_broadcaster_user_name
            || eventData.moderator_user_name
            || ''
        ) || undefined,
        userLogin: String(
            eventData.chatter_user_login
            || eventData.user_login
            || eventData.from_broadcaster_user_login
            || eventData.moderator_user_login
            || ''
        ) || undefined,
        userID: String(
            eventData.chatter_user_id
            || eventData.user_id
            || eventData.from_broadcaster_user_id
            || eventData.moderator_user_id
            || ''
        ) || undefined
    };
}

function extractBroadcasterInfo(eventData: Record<string, unknown>): IExtractedBroadcasterInfo {
    return {
        broadcasterName: String(eventData.broadcaster_user_name || eventData.to_broadcaster_user_name || '') || undefined,
        broadcasterLogin: String(eventData.broadcaster_user_login || eventData.to_broadcaster_user_login || '') || undefined,
        broadcasterID: String(eventData.broadcaster_user_id || eventData.to_broadcaster_user_id || '') || undefined
    };
}

function extractNumericFields(eventData: Record<string, unknown>): IExtractedNumericInfo {
    const cheer = eventData.cheer as Record<string, unknown> | undefined;
    const bits = eventData.bits || cheer?.bits;
    const viewers = eventData.viewers;

    return {
        bits: bits !== undefined ? Number(bits) : undefined,
        viewers: viewers !== undefined ? Number(viewers) : undefined
    };
}

export function resolveArgumentPlaceholders(template: string, argument: string, literal = false): IPlaceholderResolution {
    const input = String(template || '');

    if (!input.includes('&p') && !input.includes('&t')) {
        return { text: input };
    }

    const variables: Record<string, string> = {};
    const prefix = `cmd_arg_${randomUUID().replace(/-/g, '')}`;
    const bind = (value: string): string => {
        if (!literal) return value;
        const name = `${prefix}_${Object.keys(variables).length}`;
        variables[name] = value;
        return `%(${name})`;
    };
    const argumentText = String(argument || '').trim();
    const argTokens = argumentText.length > 0 ? argumentText.split(/\s+/).filter(Boolean) : [];
    const createdPositions = new Set<number>();
    let maxCreatedPosition = 0;
    let textModeStarted = false;
    let textTail = '';
    let hasInvalidOrder = false;

    const text = input.replace(/&p(\d+)|&t\b/g, (match, pIndexRaw: string) => {
        if (match === '&t') {
            if (!textModeStarted) {
                textModeStarted = true;
                textTail = argTokens.slice(maxCreatedPosition).join(' ');
            }
            return bind(textTail);
        }

        const position = Number.parseInt(String(pIndexRaw || ''), 10);
        if (!Number.isFinite(position) || position < 1) {
            return '';
        }

        const alreadyCreated = createdPositions.has(position);
        if (textModeStarted && !alreadyCreated) {
            hasInvalidOrder = true;
            return '';
        }

        if (!alreadyCreated) {
            createdPositions.add(position);
            if (position > maxCreatedPosition) {
                maxCreatedPosition = position;
            }
        }

        return bind(argTokens[position - 1] ?? '');
    });

    if (hasInvalidOrder) {
        return {
            text,
            error: 'cannot create new &pN after &t'
        };
    }

    return { text, variables };
}

function normalizeScopeName(scopeName: string): string {
    const normalized = String(scopeName || '').trim().replace(/\s+/g, '_');
    return normalized || 'default';
}

function normalizeScopeNames(scopeNames: string[]): string[] {
    if (!scopeNames || scopeNames.length === 0) {
        return [];
    }

    const normalized = scopeNames
        .map((name) => normalizeScopeName(name))
        .filter((name) => name !== 'default');

    return [...new Set(normalized)];
}

// Persistent AST variables belong to a channel (and optionally a user),
// regardless of which command, event, redemption, or timer executes the AST.
const VARIABLE_SCOPE_TYPE = 'global';
const VARIABLE_SCOPE_NAME = 'global';

async function loadScopedVariable(
    channelID: string,
    scopeType: string,
    scopeName: string,
    variableName: string,
    userId: string = ''
): Promise<string> {
    try {
        const query: FilterQuery<IAstVariables> = { channelID, scopeType, scopeName, userId };
        const doc = await AstVariablesSchema.findOne(query).select({ variables: 1 }).exec();
        if (doc?.variables?.has(variableName)) {
            return doc.variables.get(variableName) ?? '';
        }

        // Until legacy documents are copied, read the most recently updated
        // trigger-local value. A global empty value is a deletion tombstone.
        if (scopeType === VARIABLE_SCOPE_TYPE && scopeName === VARIABLE_SCOPE_NAME) {
            const legacyQuery: FilterQuery<IAstVariables> = {
                ...query,
                scopeType: { $ne: VARIABLE_SCOPE_TYPE },
                scopeName: { $exists: true },
                [`variables.${variableName}`]: { $exists: true }
            };
            const legacy = await AstVariablesSchema.findOne(legacyQuery)
                .sort({ updatedAt: -1, _id: -1 })
                .select({ variables: 1 })
                .exec();
            return legacy?.variables?.get(variableName) ?? '';
        }

        return '';
    } catch (error) {
        console.error('Error loading AST scoped variable:', {
            channelID,
            scopeType,
            scopeName,
            userId,
            variableName,
            error: error instanceof Error ? error.message : String(error),
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });
        return '';
    }
}

async function saveScopedVariable(
    channelID: string,
    plan: ExecutionContext['userPlan'],
    variableName: string,
    value: string,
    userId: string
): Promise<boolean> {
    if (!channelID || !variableName || /[.\0]/.test(variableName) || variableName.startsWith('$')
        || ['__proto__', 'constructor', 'prototype'].includes(variableName)) return false;
    const baseQuery = { channelID, scopeType: VARIABLE_SCOPE_TYPE, scopeName: VARIABLE_SCOPE_NAME, userId };
    const field = `variables.${variableName}`;
    const paid = plan === 'premium' || plan === 'pro';
    const write = async () => {
        const update = {
            $set: { [field]: value },
            // The unique login index must not reserve reusable Twitch logins.
            $setOnInsert: { ...baseQuery, userLogin: userId ? `id:${userId}` : '' }
        };
        const options = paid ? {} : { maxTimeMS: 1500 };
        try {
            await AstVariablesSchema.findOneAndUpdate(baseQuery, update, { ...options, upsert: true }).exec();
        } catch (error) {
            // A concurrent first write may have inserted this ID. Never retry by login.
            if (!(error && typeof error === 'object' && 'code' in error && error.code === 11000)) throw error;
            if (!await AstVariablesSchema.findOneAndUpdate(baseQuery, update, options).exec()) throw error;
        }
        return true;
    };
    try {
        if (value === '') {
            // Retain a tombstone only when removing the field would revive a legacy value.
            const legacy = await AstVariablesSchema.exists({
                channelID, userId, scopeType: { $ne: VARIABLE_SCOPE_TYPE }, [field]: { $exists: true }
            });
            if (legacy) return await write();
            await AstVariablesSchema.updateOne(baseQuery, { $unset: { [field]: 1 } }).exec();
            return true;
        }
        if (paid) return await write();
        return await saveFreeVariable(channelID, Boolean(userId), variableName, write);
    } catch (error) {
        console.error('Error saving AST scoped variable:', {
            channelID, userId, variableName, error: error instanceof Error ? error.message : String(error)
        });
        return false;
    }
}

export async function createSpecialExecutionContext(
    context: ISpecialParserContext,
    literalVariables: Record<string, string> = {}
): Promise<ExecutionContext> {
    registerAllFunctions();
    const streamer = await TwitchStreamers.getTwitchAccountById(context.channelID);

    const eventData = (context.eventData || {}) as Record<string, unknown>;
    const eventsubData = (context.eventsubData || {}) as Record<string, unknown>;

    const extracted = {
        ...extractUserInfo(eventData),
        ...extractBroadcasterInfo(eventData),
        ...extractNumericFields(eventData)
    };

    const mergedExtraContext = {
        ...extracted,
        ...context.extraContext
    };

    const variables = new Map<string, unknown>();
    if (context.variables) {
        for (const [key, value] of Object.entries(context.variables)) {
            variables.set(key, value);
        }
    }

    for (const [key, value] of Object.entries(literalVariables)) {
        variables.set(key, value);
    }

    const effectiveUserLevel = resolveAuthoredAstUserLevel(eventData, context.userLevel);

    const resolvedScopeType = context.scopeType || 'command';
    const resolvedScopeName = normalizeScopeName(
        context.scopeName
        || String(eventsubData.name || '')
        || String((eventData.reward as Record<string, unknown> | undefined)?.title || '')
        || ''
    );
    const resolvedScopeAliases = normalizeScopeNames(context.scopeAliases || [])
        .filter((name) => name !== resolvedScopeName);

    const userPlan = context.userPlan || (streamer?.plan_tier as 'free' | 'premium' | 'pro' | undefined) || 'free';
    return createExecutionContext({
        broadcasterId: context.channelID,
        ...(context.commandReferenceState ?? {}),
        effectContext: context.effectContext,
        userId: extracted.userID || '',
        userLogin: extracted.userLogin || '',
        userDisplayName: extracted.userName || '',
        userPlan,
        userLevel: effectiveUserLevel,
        enforceFunctionPermissions: false,
        // Streamer-authored AST executes with an explicit authorization
        // identity — broadcaster-level programs, never inferred from
        // synthetic badges (TAG_PERMISSION_SYSTEM.md §2.4).
        authorization: {
            origin: 'authored',
            identity: {
                level: effectiveUserLevel,
                tags: effectiveUserLevel >= 10 ? ['broadcaster'] : []
            }
        },
        argument: context.argument,
        count: context.count || 0,
        eventData,
        eventsubData,
        extraContext: mergedExtraContext,
        streamer: streamer ? { id: streamer.id, name: streamer.name } : null,
        scopeType: resolvedScopeType,
        scopeName: resolvedScopeName,
        scopeAliases: resolvedScopeAliases,
        commandName: resolvedScopeName,
        variables,
        saveChannelVariable: (name, value) => saveScopedVariable(context.channelID, userPlan, name, value, ''),
        loadChannelVariable: name => loadScopedVariable(context.channelID, VARIABLE_SCOPE_TYPE, VARIABLE_SCOPE_NAME, name),
        deleteChannelVariable: name => saveScopedVariable(context.channelID, userPlan, name, '', ''),
        saveUserVariable: (name, value, userId) =>
            saveScopedVariable(context.channelID, userPlan, name, value, userId),
        deleteUserVariable: (name, userId) =>
            saveScopedVariable(context.channelID, userPlan, name, '', userId),
        loadUserVariable: (name, userId) =>
            loadScopedVariable(context.channelID, VARIABLE_SCOPE_TYPE, VARIABLE_SCOPE_NAME, name, userId)
    });
}

export async function parseSpecialCommands(
    text: string,
    context: ISpecialParserContext
): Promise<ISpecialParserResult> {
    const placeholderResolution = resolveArgumentPlaceholders(text, context.argument || '', context.literalArguments);
    if (placeholderResolution.error) {
        return {
            parsedText: `[Parser error: ${placeholderResolution.error}]`,
            count: context.count || 0,
            countModified: false
        };
    }

    const astContext = await createSpecialExecutionContext(context, placeholderResolution.variables);

    const { parsedText: renderedText, context: resultContext } = await renderAstWithSourceReference(
        placeholderResolution.text,
        astContext
    );

    const parsedText = unescapeRenderedText(String(renderedText || ''));

    return {
        parsedText,
        count: resultContext.count,
        countModified: resultContext.countModified ?? false,
        ...(resultContext.commandReferences.length ? { commandReferences: resultContext.commandReferences } : {})
    };
}

export { parseSpecialCommands as specialCommands };
