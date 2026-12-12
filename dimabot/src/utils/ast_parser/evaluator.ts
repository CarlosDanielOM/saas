import { getDragonflyClient } from '../../utils/databases/dragonfly.database.js';
import {
    createBroadcasterIdentity,
    createUserIdentity,
    parseUserIdentity,
    type UserIdentity
} from '../permissions/roles.js';
import { parse } from './parser.js';
import { forkAstEffectContext } from './effects.js';
import type {
    ArrayLiteralNode,
    AstNode,
    BinaryExpressionNode,
    CommandRefNode,
    CustomNode,
    EvaluateResult,
    ExecutionContext,
    ExistsNode,
    ForLoopNode,
    FunctionNode,
    GetVarNode,
    LiteralNode,
    LoopAssignNode,
    LoopVarNode,
    RootNode,
    SetVarNode,
    TemplateNode,
    TernaryExpressionNode,
    UnaryExpressionNode,
    VariableStorage,
    DeleteVarNode,
    ArrayAccessor,
    FunctionMetadata
} from './types.js';

type InternalComparisonOperator = '==' | '=' | '!=' | '<>' | '>' | '<' | '>=' | '<=' | '~=';

/**
 * Resolves the explicit authorization context for a nested command reference
 * (TAG_PERMISSION_SYSTEM.md §2.4):
 *
 * - Streamer-authored AST (enforceFunctionPermissions === false) references
 *   run trusted with the broadcaster identity — the outer command/event gate
 *   already passed.
 * - LLM-generated AST references retain the requesting chatter's authority.
 *   The identity is rehydrated from context.authorization; when absent it
 *   degrades to the (level-clamped) context user level with no extra tags —
 *   never fabricated from synthetic badges.
 */
export function resolveCommandRefAuthorization(
    context: ExecutionContext
): { origin: 'llm' | 'authored'; identity: UserIdentity } {
    if (context.enforceFunctionPermissions === false) {
        return { origin: 'authored', identity: createBroadcasterIdentity() };
    }

    const fallbackLevel = typeof context.userLevel === 'number' && Number.isFinite(context.userLevel)
        ? Math.max(1, Math.min(10, Math.trunc(context.userLevel)))
        : 1;
    const identity = context.authorization?.identity
        ? parseUserIdentity(context.authorization.identity, fallbackLevel)
        : createUserIdentity(fallbackLevel);

    return { origin: 'llm', identity };
}

function toNumberSafe(value: unknown): number {
    if (typeof value === 'number' && !isNaN(value) && isFinite(value)) {
        return value;
    }
    const str = String(value ?? '').trim();
    if (str === '' || str === 'null' || str === 'undefined') {
        return 0;
    }
    const num = parseFloat(str);
    return isNaN(num) || !isFinite(num) ? 0 : num;
}

function isTruthy(value: unknown): boolean {
    if (value === true || value === 1) return true;
    if (value === false || value === 0 || value === null || value === undefined) return false;
    const str = String(value).toLowerCase().trim();
    if (str === 'true' || str === '1') return true;
    if (str === 'false' || str === '0' || str === '') return false;
    return true;
}

function stripVarPrefix(name: string, storage: VariableStorage): string {
    switch (storage) {
        case 'dbUser':
            return name.startsWith('**') ? name.slice(2) : name;
        case 'db':
            return name.startsWith('*') && !name.startsWith('**') ? name.slice(1) : name;
        case 'cacheUser':
            return name.startsWith('##') ? name.slice(2) : name;
        case 'cache':
            return name.startsWith('#') && !name.startsWith('##') ? name.slice(1) : name;
        default:
            return name;
    }
}

function safeCompare(left: string, operator: InternalComparisonOperator, right: string): boolean {
    const trimmedLeft = String(left).trim();
    const trimmedRight = String(right).trim();

    // Full-string numeric check: parseFloat would treat "5abc" as 5
    const NUMERIC_REGEX = /^-?\d+(\.\d+)?$/;
    const bothNumeric = NUMERIC_REGEX.test(trimmedLeft) && NUMERIC_REGEX.test(trimmedRight);
    const leftNum = bothNumeric ? Number(trimmedLeft) : NaN;
    const rightNum = bothNumeric ? Number(trimmedRight) : NaN;

    switch (operator) {
        case '==':
        case '=':
            return bothNumeric ? leftNum === rightNum : trimmedLeft.toLowerCase() === trimmedRight.toLowerCase();
        case '!=':
        case '<>':
            return bothNumeric ? leftNum !== rightNum : trimmedLeft.toLowerCase() !== trimmedRight.toLowerCase();
        case '>':
            return bothNumeric ? leftNum > rightNum : trimmedLeft > trimmedRight;
        case '<':
            return bothNumeric ? leftNum < rightNum : trimmedLeft < trimmedRight;
        case '>=':
            return bothNumeric ? leftNum >= rightNum : trimmedLeft >= trimmedRight;
        case '<=':
            return bothNumeric ? leftNum <= rightNum : trimmedLeft <= trimmedRight;
        case '~=':
            return trimmedLeft.toLowerCase().includes(trimmedRight.toLowerCase());
        default:
            return false;
    }
}

function buildCacheKey(context: ExecutionContext, name: string, userId: string): string {
    const key = `${context.platform}:${context.broadcasterId}:variable:${name}`;
    return userId ? `${key}:id:${userId}` : key;
}

// Resolves an array index expression value against an array length.
// Supports negative indexes (`-1` = last element). Returns -1 when invalid/out of range.
function resolveArrayIndex(value: unknown, length: number): number {
    let idx = typeof value === 'number' ? Math.trunc(value) : parseInt(String(value).trim(), 10);
    if (!Number.isFinite(idx)) return -1;
    if (idx < 0) idx = length + idx;
    return idx >= 0 && idx < length ? idx : -1;
}

type DragonflyClient = Awaited<ReturnType<typeof getDragonflyClient>>;

/** Cache-variable storage: Dragonfly, or the in-memory store during a test run. */
async function cacheFor(context: ExecutionContext): Promise<DragonflyClient> {
    return context.simulation ? context.simulation.cache as unknown as DragonflyClient : getDragonflyClient();
}

async function lookupViewerId(login: string): Promise<string | null> {
    const { getTwitchUserByLogin } = await import('../../functions/users/get_user_by_login.users.js');
    const signal = AbortSignal.timeout(2500);
    // Also bound the wait for app credentials, which precedes the abortable fetch.
    const result = await Promise.race([
        getTwitchUserByLogin(login, true, signal),
        new Promise<null>(resolve => signal.addEventListener('abort', () => resolve(null), { once: true }))
    ]);
    const user = result?.data;
    if (!result || result.error || !user || user.login?.toLowerCase() !== login) return null;
    return typeof user.id === 'string' && /^[1-9]\d{0,29}$/.test(user.id) ? user.id : null;
}

// Resolve once per operation, before any array access or storage call. An empty ID
// is reserved for channel variables. A missing viewer must never use that scope.
async function resolveVariableTarget(
    context: ExecutionContext, storage: VariableStorage, selector?: AstNode
): Promise<{ context: ExecutionContext; userId: string | null }> {
    if (storage !== 'cacheUser' && storage !== 'dbUser') return { context, userId: '' };
    const selected = selector ? await evaluate(selector, context) : undefined;
    context = selected?.context ?? context;
    const raw = String(selected?.value ?? '').trim();
    const login = raw.replace(/^@/, '').toLowerCase();
    // An omitted argument in e.g. ##rank(&p1) has always meant the caller.
    const emptyArgument = !raw && (selector?.type === 'literal' && selector.value === ''
        || selector?.type === 'getVar' && selector.name.startsWith('cmd_arg_') && context.variables.has(selector.name));
    // $(user) may be a localized display name that cannot be another account's login.
    const localizedSelf = /[^\x00-\x7f]/.test(raw) && raw === context.userDisplayName;
    if (!context.broadcasterId || (selector && !emptyArgument && !localizedSelf && !/^@?[a-zA-Z0-9_]{1,25}$/.test(raw))) {
        return { context, userId: null };
    }
    if (!selector || emptyArgument || localizedSelf || login === context.userLogin.trim().replace(/^@/, '').toLowerCase()) {
        const id = context.userId;
        return { context, userId: id && !/^(?:unknown|0)$|[:\s]/i.test(id) ? id : null };
    }
    if (context.simulation) return { context, userId: context.simulation.resolveViewerId(login) };

    // Context copies share this map. Memoize failures too, but never reuse a
    // login-to-ID mapping across executions (Twitch can reassign the login).
    const reads = context.sharedReads ??= new Map();
    const key = `variableViewer:${login}`;
    let lookup = reads.get(key) as Promise<string | null> | undefined;
    if (!lookup) {
        // Nested loops must not turn a single command into unbounded Helix traffic.
        if (reads.size >= 25 && [...reads.keys()].filter(k => k.startsWith('variableViewer:')).length >= 25) {
            return { context, userId: null };
        }
        lookup = lookupViewerId(login).catch(() => null);
        reads.set(key, lookup);
    }
    return { context, userId: await lookup };
}

function getMaxLoopDepth(plan: 'free' | 'premium' | 'pro'): number {
    switch (plan) {
        case 'free':
            return 2;
        case 'premium':
            return 3;
        case 'pro':
            return 4;
        default:
            return 2;
    }
}

function getMaxLoopIterations(plan: 'free' | 'premium' | 'pro'): number {
    switch (plan) {
        case 'free':
            return 25;
        case 'premium':
            return 50;
        case 'pro':
            return 100;
        default:
            return 25;
    }
}

function parseIterableValue(value: unknown): string[] {
    if (Array.isArray(value)) {
        return value.map((item) => String(item ?? ''));
    }

    if (typeof value === 'string') {
        try {
            const parsed = JSON.parse(value);
            if (Array.isArray(parsed)) {
                return parsed.map((item) => String(item ?? ''));
            }
        } catch {
            return value === '' ? [] : [value];
        }
    }

    return value === undefined || value === null ? [] : [String(value)];
}

function getLoopVarValue(context: ExecutionContext, name: string): string | undefined {
    return context.loopVars?.get(name);
}

function setLoopVarValue(context: ExecutionContext, name: string, value: string): void {
    if (!context.loopVars) {
        context.loopVars = new Map<string, string>();
    }

    context.loopVars.set(name, value);
}

function applyLoopAssignment(currentValue: string | undefined, operator: LoopAssignNode['operator'], value?: unknown): string {
    if (operator === '++') {
        return String(toNumberSafe(currentValue) + 1);
    }

    if (operator === '--') {
        return String(toNumberSafe(currentValue) - 1);
    }

    const nextValue = String(value ?? '');
    if (operator === '=') {
        return nextValue;
    }

    if (operator === '+=') {
        const leftNum = Number(String(currentValue ?? '').trim());
        const rightNum = Number(String(nextValue).trim());
        const bothNumeric = Number.isFinite(leftNum) && Number.isFinite(rightNum);
        return bothNumeric ? String(leftNum + rightNum) : `${currentValue ?? ''}${nextValue}`;
    }

    const leftNum = toNumberSafe(currentValue);
    const rightNum = toNumberSafe(nextValue);

    switch (operator) {
        case '-=':
            return String(leftNum - rightNum);
        case '*=':
            return String(leftNum * rightNum);
        case '/=':
            return String(rightNum === 0 ? 0 : leftNum / rightNum);
        case '%=':
            return String(rightNum === 0 ? 0 : leftNum % rightNum);
        default:
            return nextValue;
    }
}

async function getValueFromStorage(
    name: string,
    storage: VariableStorage,
    context: ExecutionContext,
    targetUserId: string
): Promise<string> {
    const strippedName = stripVarPrefix(name, storage);

    switch (storage) {
        case 'memory': {
            const val = context.variables.get(strippedName);
            if (val !== undefined) return String(val);
            const arr = context.arrays.get(strippedName);
            if (arr) return JSON.stringify(arr);
            return '';
        }

        case 'cache':
        case 'cacheUser': {
            const key = buildCacheKey(context, strippedName, targetUserId);
            const redis = await cacheFor(context);
            return await redis.get(key) ?? '';
        }

        case 'db': {
            if (context.commandVariables.has(strippedName)) {
                return context.commandVariables.get(strippedName) ?? '';
            }
            const loadedValue = await context.loadChannelVariable(strippedName);
            if (loadedValue !== undefined && loadedValue !== null && loadedValue !== '') {
                context.commandVariables.set(strippedName, loadedValue);
                return loadedValue;
            }
            return '';
        }

        case 'dbUser': {
            const cacheKey = buildCacheKey(context, strippedName, targetUserId);
            if (context.userCommandVariables.has(cacheKey)) {
                return context.userCommandVariables.get(cacheKey) ?? '';
            }
            const loadedValue = await context.loadUserVariable(strippedName, targetUserId);
            if (loadedValue !== undefined && loadedValue !== null && loadedValue !== '') {
                context.userCommandVariables.set(cacheKey, loadedValue);
                return loadedValue;
            }
            return '';
        }

        default:
            return '';
    }
}

async function getArrayFromStorage(
    name: string,
    storage: VariableStorage,
    context: ExecutionContext,
    targetUserId: string
): Promise<string[]> {
    if (name === 'responses' && storage === 'memory') {
        return context.commandResponses;
    }

    const value = await getValueFromStorage(name, storage, context, targetUserId);
    if (!value) return [];

    try {
        const parsed = JSON.parse(value);
        return Array.isArray(parsed) ? parsed : [String(parsed)];
    } catch {
        return [];
    }
}

async function checkKeyExists(
    name: string,
    storage: VariableStorage,
    context: ExecutionContext,
    targetUserId: string
): Promise<boolean> {
    const strippedName = stripVarPrefix(name, storage);

    switch (storage) {
        case 'memory': {
            if (context.variables.has(strippedName)) return true;
            if (context.arrays.has(strippedName)) return true;
            return false;
        }

        case 'cache':
        case 'cacheUser': {
            const key = buildCacheKey(context, strippedName, targetUserId);
            const redis = await cacheFor(context);
            return await redis.exists(key) === 1;
        }

        case 'db': {
            if (context.commandVariables.has(strippedName)) {
                return true;
            }
            const loadedValue = await context.loadChannelVariable(strippedName);
            if (loadedValue !== undefined && loadedValue !== null && loadedValue !== '') {
                context.commandVariables.set(strippedName, loadedValue);
                return true;
            }
            return false;
        }

        case 'dbUser': {
            const cacheKey = buildCacheKey(context, strippedName, targetUserId);
            if (context.userCommandVariables.has(cacheKey)) {
                return true;
            }
            const loadedValue = await context.loadUserVariable(strippedName, targetUserId);
            if (loadedValue !== undefined && loadedValue !== null && loadedValue !== '') {
                context.userCommandVariables.set(cacheKey, loadedValue);
                return true;
            }
            return false;
        }

        default:
            return false;
    }
}

async function checkArrayKeyExists(
    name: string,
    storage: VariableStorage,
    context: ExecutionContext,
    targetUserId: string
): Promise<boolean> {
    if (name === 'responses' && storage === 'memory') {
        return context.commandResponses.length > 0;
    }

    return checkKeyExists(name, storage, context, targetUserId);
}

// Only the store knows the channel-wide quota. A refused write must leave
// reads and existence checks in this execution seeing the previous value.
async function writePersistentVariable(
    context: ExecutionContext,
    storage: 'db' | 'dbUser',
    name: string,
    targetUserId: string,
    value?: string
): Promise<void> {
    let accepted: boolean | void;
    if (storage === 'db') {
        accepted = value === undefined
            ? await context.deleteChannelVariable?.(name)
            : await context.saveChannelVariable?.(name, value);
    } else {
        accepted = value === undefined
            ? await context.deleteUserVariable?.(name, targetUserId)
            : await context.saveUserVariable?.(name, value, targetUserId);
    }
    if (accepted === false || (context.userPlan === 'free' && accepted !== true)) return;

    const cache = storage === 'db' ? context.commandVariables : context.userCommandVariables;
    const key = storage === 'db' ? name : buildCacheKey(context, name, targetUserId);
    if (value) cache.set(key, value);
    else cache.delete(key); // Explicit deletion or an empty-string tombstone.
}

async function saveValueToStorage(
    name: string,
    storage: VariableStorage,
    value: string,
    context: ExecutionContext,
    targetUserId: string
): Promise<void> {
    const strippedName = stripVarPrefix(name, storage);

    switch (storage) {
        case 'memory': {
            context.variables.set(strippedName, value);
            break;
        }

        case 'cache':
        case 'cacheUser': {
            const key = buildCacheKey(context, strippedName, targetUserId);
            const redis = await cacheFor(context);
            await redis.set(key, value, { EX: 86400 });
            break;
        }

        case 'db':
        case 'dbUser':
            await writePersistentVariable(context, storage, strippedName, targetUserId, value);
            break;
    }
}

async function deleteValueFromStorage(
    name: string,
    storage: VariableStorage,
    context: ExecutionContext,
    accessor: ArrayAccessor | undefined,
    targetUserId: string
): Promise<void> {
    const strippedName = stripVarPrefix(name, storage);

    switch (storage) {
        case 'memory': {
            if (!accessor) {
                context.variables.delete(strippedName);
                context.arrays.delete(strippedName);
            } else if (accessor.type === 'clear') {
                context.variables.delete(strippedName);
                context.arrays.delete(strippedName);
            } else if (accessor.type === 'remove') {
                const arrStr = context.variables.get(strippedName) as string | undefined;
                let arr: string[] = [];
                if (arrStr) {
                    try {
                        arr = JSON.parse(arrStr);
                        if (!Array.isArray(arr)) arr = [];
                    } catch {
                        arr = [];
                    }
                }
                const idxResult = await evaluate(accessor.index, context);
                const idx = resolveArrayIndex(idxResult.value, arr.length);
                if (idx >= 0) {
                    arr.splice(idx, 1);
                    context.variables.set(strippedName, JSON.stringify(arr));
                }
            }
            break;
        }

        case 'cache':
        case 'cacheUser': {
            const key = buildCacheKey(context, strippedName, targetUserId);
            const redis = await cacheFor(context);
            if (!accessor || accessor.type === 'clear') {
                await redis.del(key);
            } else if (accessor.type === 'remove') {
                const idxResult = await evaluate(accessor.index, context);
                const value = await redis.get(key);
                if (!value) return;
                let arr: unknown;
                try {
                    arr = JSON.parse(value);
                } catch {
                    return;
                }
                if (!Array.isArray(arr)) return;
                const idx = resolveArrayIndex(idxResult.value, arr.length);
                if (idx >= 0) {
                    arr.splice(idx, 1);
                    await redis.set(key, JSON.stringify(arr), { EX: 86400 });
                }
            }
            break;
        }

        case 'db':
        case 'dbUser': {
            if (!accessor) {
                await writePersistentVariable(context, storage, strippedName, targetUserId);
            } else if (accessor.type === 'clear' || accessor.type === 'remove') {
                const currentValue = await getValueFromStorage(name, storage, context, targetUserId);

                if (currentValue) {
                    try {
                        let arr = JSON.parse(currentValue);
                        if (Array.isArray(arr)) {
                            if (accessor.type === 'clear') {
                                arr = [];
                            } else {
                                const idxResult = await evaluate(accessor.index, context);
                                const idx = resolveArrayIndex(idxResult.value, arr.length);
                                if (idx >= 0) {
                                    arr.splice(idx, 1);
                                }
                            }
                            const newValue = JSON.stringify(arr);
                            await saveValueToStorage(name, storage, newValue, context, targetUserId);
                        }
                    } catch {
                        // Not a JSON array, ignore
                    }
                }
            }
            break;
        }
    }
}

export type FunctionHandler = (args: unknown[], context: ExecutionContext) => Promise<unknown>;

const functionRegistry = new Map<string, FunctionHandler>();
const functionMetadataRegistry = new Map<string, FunctionMetadata>();

export function registerFunction(name: string, handler: FunctionHandler, metadata?: FunctionMetadata): void {
    functionRegistry.set(name, handler);
    if (metadata) {
        functionMetadataRegistry.set(name, metadata);
    }
}

export function getFunctionHandler(name: string): FunctionHandler | undefined {
    return functionRegistry.get(name);
}

/**
 * Builds the permission-denied message returned when a chatter's verified
 * userLevel is below a function's required minUserLevel. Starts with "Error:"
 * so the AI tool harness classifies it as a failure (looksLikeAstFailure) and
 * surfaces it to the model instead of reporting a silent success.
 */
export function buildPermissionDeniedMessage(name: string, requiredLevel: number, actualLevel: number): string {
    const levelNames: Record<number, string> = {
        7: 'moderator',
        8: 'editor',
        9: 'admin',
        10: 'broadcaster'
    };
    const requiredName = levelNames[requiredLevel] || `level ${requiredLevel}`;
    return `Error: permission denied - '${name}' requires ${requiredName} permissions (userlevel ${requiredLevel}), but the requesting user only has userlevel ${actualLevel}. Do not retry this action; explain to the user that someone with the required role has to do it.`;
}

export function getFunctionMetadata(name: string): FunctionMetadata | undefined {
    return functionMetadataRegistry.get(name);
}

export interface RegisteredFunctionEntry {
    name: string;
    handler: FunctionHandler;
    metadata?: FunctionMetadata;
}

export function getAllRegisteredFunctions(): RegisteredFunctionEntry[] {
    return [...functionRegistry.keys()].map((name) => ({
        name,
        handler: functionRegistry.get(name) as FunctionHandler,
        metadata: functionMetadataRegistry.get(name)
    }));
}

export async function evaluate(node: AstNode, context: ExecutionContext): Promise<EvaluateResult> {
    switch (node.type) {
        case 'literal': {
            const literalNode = node as LiteralNode;
            return { value: literalNode.value, context };
        }

        case 'loopVar': {
            const loopVarNode = node as LoopVarNode;
            const loopValue = getLoopVarValue(context, loopVarNode.name);
            return { value: loopValue ?? `#${loopVarNode.name}`, context };
        }

        case 'loopAssign': {
            const loopAssignNode = node as LoopAssignNode;
            let nextValue: unknown;
            let currentContext = context;

            if (loopAssignNode.value) {
                const valueResult = await evaluate(loopAssignNode.value, context);
                nextValue = valueResult.value;
                currentContext = valueResult.context;
            }

            const currentValue = getLoopVarValue(currentContext, loopAssignNode.name);
            const resolvedValue = applyLoopAssignment(currentValue, loopAssignNode.operator, nextValue);
            setLoopVarValue(currentContext, loopAssignNode.name, resolvedValue);
            return { value: resolvedValue, context: currentContext };
        }

        case 'getVar': {
            const getNode = node as GetVarNode;
            const { name, storage, accessor, userSelector } = getNode;
            const { context: workingContext, userId: targetUserId } = await resolveVariableTarget(context, storage, userSelector);
            if (targetUserId === null) return { value: '', context: workingContext };

            if (name === 'responses' && storage === 'memory') {
                if (!accessor) {
                    return { value: JSON.stringify(context.commandResponses), context };
                }

                switch (accessor.type) {
                    case 'array': {
                        return { value: JSON.stringify(context.commandResponses), context };
                    }

                    case 'index': {
                        const indexResult = await evaluate(accessor.index, context);
                        const index = resolveArrayIndex(indexResult.value, context.commandResponses.length);
                        if (index < 0) {
                            return { value: '', context };
                        }
                        return { value: context.commandResponses[index], context };
                    }

                    case 'random': {
                        if (context.commandResponses.length === 0) return { value: '', context };
                        const idx = Math.floor(Math.random() * context.commandResponses.length);
                        return { value: context.commandResponses[idx], context };
                    }

                    case 'length': {
                        return { value: String(context.commandResponses.length), context };
                    }
                }
                return { value: '', context };
            }

            if (!accessor) {
                const value = await getValueFromStorage(name, storage, workingContext, targetUserId);
                return { value, context: workingContext };
            }

            const arrayData = await getArrayFromStorage(name, storage, workingContext, targetUserId);

            switch (accessor.type) {
                case 'array': {
                    return { value: JSON.stringify(arrayData), context: workingContext };
                }

                case 'index': {
                    const indexResult = await evaluate(accessor.index, workingContext);
                    const index = resolveArrayIndex(indexResult.value, arrayData.length);
                    if (index < 0) {
                        return { value: '', context: workingContext };
                    }
                    return { value: arrayData[index], context: workingContext };
                }

                case 'random': {
                    if (arrayData.length === 0) return { value: '', context: workingContext };
                    const idx = Math.floor(Math.random() * arrayData.length);
                    return { value: arrayData[idx], context: workingContext };
                }

                case 'length': {
                    return { value: String(arrayData.length), context: workingContext };
                }
            }
            return { value: '', context: workingContext };
        }

        case 'setVar': {
            const setNode = node as SetVarNode;
            const { name, storage, value, accessor, userSelector } = setNode;
            const { context: workingContext, userId: targetUserId } = await resolveVariableTarget(context, storage, userSelector);
            if (targetUserId === null) return { value: '', context: workingContext };

            const valueResult = await evaluate(value, workingContext);
            const valueStr = String(valueResult.value);
            const currentContext = valueResult.context;
            const appendValues = Array.isArray(valueResult.value)
                ? valueResult.value.map((item) => String(item))
                : [valueStr];

            if (name === 'responses' && storage === 'memory') {
                if (accessor?.type === 'append') {
                    context.commandResponses.push(...appendValues);
                    await context.saveResponses();
                    return { value: '', context: currentContext };
                }

                if (accessor?.type === 'setIndex') {
                    const indexResult = await evaluate(accessor.index, currentContext);
                    const index = resolveArrayIndex(indexResult.value, context.commandResponses.length);
                    if (index >= 0) {
                        context.commandResponses[index] = valueStr;
                        await context.saveResponses();
                    }
                    return { value: '', context: indexResult.context };
                }
                return { value: '', context: currentContext };
            }

            if (!accessor) {
                await saveValueToStorage(name, storage, valueStr, currentContext, targetUserId);
                return { value: '', context: currentContext };
            }

            const arrayData = await getArrayFromStorage(name, storage, currentContext, targetUserId);

            switch (accessor.type) {
                case 'append': {
                    arrayData.push(...appendValues);
                    await saveValueToStorage(name, storage, JSON.stringify(arrayData), currentContext, targetUserId);
                    return { value: '', context: currentContext };
                }

                case 'setIndex': {
                    const indexResult = await evaluate(accessor.index, currentContext);
                    const index = resolveArrayIndex(indexResult.value, arrayData.length);
                    if (index >= 0) {
                        arrayData[index] = valueStr;
                        await saveValueToStorage(name, storage, JSON.stringify(arrayData), indexResult.context, targetUserId);
                    }
                    return { value: '', context: indexResult.context };
                }
            }
            return { value: '', context: currentContext };
        }

        case 'function': {
            const funcNode = node as FunctionNode;
            // Timer bodies are programs to execute later, never eager arguments.
            if (funcNode.name === 'timer') {
                if (context.simulation) {
                    const simulated = await context.simulation.callFunction('timer', [], context);
                    return { value: simulated?.value ?? '', context };
                }
                const { evaluateTimer } = await import('./timer.js');
                return evaluateTimer(funcNode, context);
            }
            // Evaluate args sequentially, threading context, so side effects
            // (e.g. `$(fn %(a 1) %(a 2))`) apply in deterministic left-to-right order.
            const args: unknown[] = [];
            let currentContext = context;

            for (const arg of funcNode.args) {
                const argResult = await evaluate(arg, currentContext);
                currentContext = argResult.context;
                args.push(argResult.value);
            }

            const handler = functionRegistry.get(funcNode.name);
            if (!handler) {
                return { value: `[Unknown function: ${funcNode.name}]`, context: currentContext };
            }

            // LLM AST_PARSER only. Streamer-authored templates (commands,
            // events, timers, redemptions) set enforceFunctionPermissions
            // false so command userLevel / event ownership is the gate.
            const metadata = functionMetadataRegistry.get(funcNode.name);
            const requiredLevel = metadata?.minUserLevel ?? 1;
            const actualLevel = currentContext.userLevel ?? 1;
            if (currentContext.enforceFunctionPermissions !== false && actualLevel < requiredLevel) {
                return {
                    value: buildPermissionDeniedMessage(funcNode.name, requiredLevel, actualLevel),
                    context: currentContext
                };
            }

            if (currentContext.simulation) {
                const simulated = await currentContext.simulation.callFunction(funcNode.name, args, currentContext);
                if (simulated) return { value: simulated.value, context: currentContext };
            }

            const result = await handler(args, currentContext);
            return { value: result, context: currentContext };
        }

        case 'exists': {
            const existsNode = node as ExistsNode;
            const { name, storage, accessor, userSelector } = existsNode;
            const { context: workingContext, userId: targetUserId } = await resolveVariableTarget(context, storage, userSelector);
            if (targetUserId === null) return { value: 'false', context: workingContext };

            if (name === 'responses' && storage === 'memory') {
                if (!accessor) {
                    return { value: context.commandResponses.length > 0 ? 'true' : 'false', context };
                }

                switch (accessor.type) {
                    case 'array': {
                        return { value: context.commandResponses.length > 0 ? 'true' : 'false', context };
                    }

                    case 'index': {
                        const indexResult = await evaluate(accessor.index, context);
                        const exists = resolveArrayIndex(indexResult.value, context.commandResponses.length) >= 0;
                        return { value: exists ? 'true' : 'false', context: indexResult.context };
                    }

                    case 'random': {
                        return { value: context.commandResponses.length > 0 ? 'true' : 'false', context };
                    }

                    case 'length': {
                        return { value: 'true', context };
                    }
                }
                return { value: 'false', context };
            }

            if (!accessor) {
                const exists = await checkKeyExists(name, storage, workingContext, targetUserId);
                return { value: exists ? 'true' : 'false', context: workingContext };
            }

            const arrayExists = await checkArrayKeyExists(name, storage, workingContext, targetUserId);

            switch (accessor.type) {
                case 'array': {
                    return { value: arrayExists ? 'true' : 'false', context: workingContext };
                }

                case 'index': {
                    if (!arrayExists) {
                        return { value: 'false', context: workingContext };
                    }
                    const arrayData = await getArrayFromStorage(name, storage, workingContext, targetUserId);
                    const indexResult = await evaluate(accessor.index, workingContext);
                    const exists = resolveArrayIndex(indexResult.value, arrayData.length) >= 0;
                    return { value: exists ? 'true' : 'false', context: indexResult.context };
                }

                case 'random': {
                    if (!arrayExists) {
                        return { value: 'false', context: workingContext };
                    }
                    const arrayData = await getArrayFromStorage(name, storage, workingContext, targetUserId);
                    return { value: arrayData.length > 0 ? 'true' : 'false', context: workingContext };
                }

                case 'length': {
                    return { value: arrayExists ? 'true' : 'false', context: workingContext };
                }
            }
            return { value: 'false', context: workingContext };
        }

        case 'deleteVar': {
            const delNode = node as DeleteVarNode;
            const { name, storage, accessor, userSelector } = delNode;
            const { context: workingContext, userId: targetUserId } = await resolveVariableTarget(context, storage, userSelector);
            if (targetUserId === null) return { value: '', context: workingContext };

            await deleteValueFromStorage(name, storage, workingContext, accessor, targetUserId);
            return { value: '', context: workingContext };
        }

        case 'binary': {
            const binaryNode = node as BinaryExpressionNode;
            const { operator, left, right } = binaryNode;

            const leftResult = await evaluate(left, context);
            const rightResult = await evaluate(right, leftResult.context);
            const evalContext = rightResult.context;

            const arithmeticOps = ['+', '-', '*', '/', '%'];
            const comparisonOps = ['==', '!=', '>=', '<=', '>', '<', '=', '~=', '<>'];

            if (arithmeticOps.includes(operator)) {
                const leftNum = toNumberSafe(leftResult.value);
                const rightNum = toNumberSafe(rightResult.value);

                let result: number;
                switch (operator) {
                    case '+': result = leftNum + rightNum; break;
                    case '-': result = leftNum - rightNum; break;
                    case '*': result = leftNum * rightNum; break;
                    case '/':
                        result = rightNum === 0 ? 0 : leftNum / rightNum;
                        break;
                    case '%':
                        result = rightNum === 0 ? 0 : leftNum % rightNum;
                        break;
                    default: result = 0;
                }

                const intResult = Number.isInteger(result) ? result : Math.round(result * 1000000) / 1000000;
                return { value: String(intResult), context: evalContext };
            }

            if (comparisonOps.includes(operator)) {
                const leftValue = String(leftResult.value);
                const rightValue = String(rightResult.value);
                const result = safeCompare(leftValue, operator as InternalComparisonOperator, rightValue);
                return { value: result ? 'true' : 'false', context: evalContext };
            }

            return { value: '', context: evalContext };
        }

        case 'unary': {
            const unaryNode = node as UnaryExpressionNode;
            const { operator, argument } = unaryNode;

            const argResult = await evaluate(argument, context);
            const numValue = toNumberSafe(argResult.value);

            let result: number;
            switch (operator) {
                case '+': result = numValue; break;
                case '-': result = -numValue; break;
                default: result = numValue;
            }

            return { value: String(result), context: argResult.context };
        }

        case 'ternary': {
            const ternaryNode = node as TernaryExpressionNode;
            const { test, consequent, alternate } = ternaryNode;

            const testResult = await evaluate(test, context);
            const isTrue = isTruthy(testResult.value);

            const branchResult = await evaluate(
                isTrue ? consequent : alternate,
                testResult.context
            );

            return { value: branchResult.value, context: branchResult.context };
        }

        case 'template': {
            const templateNode = node as TemplateNode;
            const { segments } = templateNode;

            const parts: string[] = [];
            let currentContext = context;

            for (const segment of segments) {
                if (segment.type === 'text') {
                    parts.push(segment.value);
                } else {
                    const segmentResult = await evaluate(segment.node, currentContext);
                    currentContext = segmentResult.context;
                    parts.push(String(segmentResult.value ?? ''));
                }
            }

            return { value: parts.join(''), context: currentContext };
        }

        case 'arrayLiteral': {
            const arrayNode = node as ArrayLiteralNode;
            const values: string[] = [];
            let currentContext = context;

            for (const item of arrayNode.items) {
                const result = await evaluate(item, currentContext);
                currentContext = result.context;
                values.push(String(result.value ?? ''));
            }

            // Trailing accessor: %[1,2,3][random] / %[1,2,3][0] / %[1,2,3][].length
            if (arrayNode.accessor) {
                switch (arrayNode.accessor.type) {
                    case 'index': {
                        const indexResult = await evaluate(arrayNode.accessor.index, currentContext);
                        const index = resolveArrayIndex(indexResult.value, values.length);
                        return { value: index >= 0 ? values[index] : '', context: indexResult.context };
                    }

                    case 'random': {
                        if (values.length === 0) return { value: '', context: currentContext };
                        const idx = Math.floor(Math.random() * values.length);
                        return { value: values[idx], context: currentContext };
                    }

                    case 'length': {
                        return { value: String(values.length), context: currentContext };
                    }
                }
            }

            return { value: values, context: currentContext };
        }

        case 'forLoop': {
            const forLoopNode = node as ForLoopNode;
            const currentDepth = context.loopDepth ?? 0;
            if (currentDepth >= getMaxLoopDepth(context.userPlan)) {
                return { value: '', context };
            }

            const maxIterations = getMaxLoopIterations(context.userPlan);
            const baseLoopVars = new Map(context.loopVars ?? []);
            const loopContext: ExecutionContext = {
                ...context,
                loopDepth: currentDepth + 1,
                loopVars: baseLoopVars,
                loopExit: undefined
            };

            let activeContext = loopContext;
            let iterations = 0;

            const runBody = async (): Promise<'break' | 'continue' | 'normal'> => {
                const iterationLoopVars = new Map(activeContext.loopVars ?? []);
                const bodyContext: ExecutionContext = {
                    ...activeContext,
                    loopVars: iterationLoopVars,
                    loopExit: undefined
                };

                for (const bodyNode of forLoopNode.body) {
                    const bodyResult = await evaluate(bodyNode, bodyContext);
                    bodyContext.loopVars = new Map(bodyResult.context.loopVars ?? bodyContext.loopVars ?? []);
                    bodyContext.loopExit = bodyResult.context.loopExit;
                    activeContext = {
                        ...bodyResult.context,
                        loopDepth: loopContext.loopDepth,
                        loopVars: new Map(bodyContext.loopVars ?? []),
                        loopExit: bodyContext.loopExit
                    };

                    if (bodyContext.loopExit === 'break') {
                        activeContext.loopExit = undefined;
                        return 'break';
                    }

                    if (bodyContext.loopExit === 'continue') {
                        activeContext.loopExit = undefined;
                        return 'continue';
                    }
                }

                activeContext.loopExit = undefined;
                return 'normal';
            };

            if (forLoopNode.mode === 'foreach') {
                const iterableResult = await evaluate(forLoopNode.iterable ?? { type: 'literal', value: '' }, loopContext);
                activeContext = { ...iterableResult.context, loopDepth: loopContext.loopDepth, loopVars: new Map(iterableResult.context.loopVars ?? baseLoopVars), loopExit: undefined };
                const iterableValues = parseIterableValue(iterableResult.value);

                for (const item of iterableValues) {
                    if (iterations >= maxIterations) {
                        break;
                    }

                    setLoopVarValue(activeContext, forLoopNode.loopVar, item);
                    const loopResult = await runBody();
                    iterations++;

                    if (loopResult === 'break') {
                        break;
                    }
                }

                return { value: '', context: { ...activeContext, loopDepth: context.loopDepth, loopExit: undefined, loopVars: context.loopVars } };
            }

            if (forLoopNode.init) {
                const initResult = await evaluate(forLoopNode.init, loopContext);
                activeContext = { ...initResult.context, loopDepth: loopContext.loopDepth, loopVars: new Map(initResult.context.loopVars ?? baseLoopVars), loopExit: undefined };
            }

            while (iterations < maxIterations) {
                if (forLoopNode.condition) {
                    const conditionResult = await evaluate(forLoopNode.condition, activeContext);
                    activeContext = { ...conditionResult.context, loopDepth: loopContext.loopDepth, loopVars: new Map(conditionResult.context.loopVars ?? activeContext.loopVars ?? []), loopExit: undefined };
                    if (!isTruthy(conditionResult.value)) {
                        break;
                    }
                }

                const bodyResult = await runBody();
                iterations++;

                if (bodyResult === 'break') {
                    break;
                }

                if (forLoopNode.update) {
                    const updateResult = await evaluate(forLoopNode.update, activeContext);
                    activeContext = { ...updateResult.context, loopDepth: loopContext.loopDepth, loopVars: new Map(updateResult.context.loopVars ?? activeContext.loopVars ?? []), loopExit: undefined };
                }
            }

            return { value: '', context: { ...activeContext, loopDepth: context.loopDepth, loopExit: undefined, loopVars: context.loopVars } };
        }

        case 'custom': {
            const customNode = node as CustomNode;
            return { value: `[Custom node not implemented: ${customNode.customType}]`, context };
        }

        case 'commandRef': {
            const { commandName, args } = node as CommandRefNode;
            const name = commandName.trim().toLowerCase();
            const depth = context.commandRefDepth ?? 0;
            const visited = context.visitedCommands ?? new Set<string>();
            const key = `${context.broadcasterId}:${name}`;
            if (depth >= 5 || visited.has(key) || context.commandRefBudget.remaining <= 0) {
                return { value: '', context };
            }

            const values: string[] = [];
            let currentContext = context;
            for (const arg of args) {
                const result = await evaluate(arg, currentContext);
                currentContext = result.context;
                values.push(String(result.value ?? ''));
            }
            if (currentContext.commandRefBudget.remaining <= 0) return { value: '', context: currentContext };
            currentContext.commandRefBudget.remaining--;
            // A reference is a deferred invocation, never a text substitution.
            // Delivery executes it only after the surrounding message is sent.
            currentContext.commandReferences.push({
                effectContext: currentContext.enforceFunctionPermissions === false && currentContext.authorization?.origin === 'authored'
                    ? forkAstEffectContext(currentContext.effectContext) : undefined,
                channelID: currentContext.broadcasterId,
                commandName: name,
                argument: values.join(' '),
                eventData: {
                    ...currentContext.eventData,
                    chatter_user_id: currentContext.userId || currentContext.broadcasterId,
                    chatter_user_login: currentContext.userLogin || currentContext.broadcasterId,
                    chatter_user_name: currentContext.userDisplayName || currentContext.userLogin || currentContext.broadcasterId
                },
                authorization: resolveCommandRefAuthorization(currentContext),
                state: {
                    visitedCommands: new Set([...visited, key]),
                    commandRefDepth: depth + 1,
                    commandRefBudget: currentContext.commandRefBudget,
                    timerDepth: currentContext.timerDepth
                }
            });
            return { value: '', context: currentContext };
        }

        case 'root': {
            const rootNode = node as RootNode;
            const results: string[] = [];
            let currentContext = context;

            for (const child of rootNode.children) {
                const result = await evaluate(child, currentContext);
                currentContext = result.context;
                if (result.value !== undefined && result.value !== '') {
                    results.push(String(result.value));
                }
            }

            return { value: results.join(' '), context: currentContext };
        }

        default:
            return { value: '', context };
    }
}

export function createExecutionContext(overrides: Partial<ExecutionContext> = {}): ExecutionContext {
    return {
        randomUserState: { selected: new Set<string>() },
        sharedReads: new Map<string, Promise<unknown>>(),
        variables: new Map<string, unknown>(),
        arrays: new Map<string, string[]>(),
        broadcasterId: '',
        userId: '',
        userLogin: '',
        userDisplayName: '',
        userPlan: 'free',
        userLevel: 1,
        enforceFunctionPermissions: true,
        count: 0,
        countModified: false,
        commandReferences: [],
        commandRefBudget: { remaining: 50 },
        streamer: null,
        platform: 'twitch',
        scopeType: 'command',
        scopeName: '',
        scopeAliases: [],
        commandName: '',
        commandId: '',
        loopExit: undefined,
        loopVars: new Map<string, string>(),
        loopDepth: 0,
        commandResponses: [],
        commandVariables: new Map<string, string>(),
        userCommandVariables: new Map<string, string>(),
        saveResponses: async () => {},
        saveChannelVariable: async () => {},
        loadChannelVariable: async () => '',
        deleteChannelVariable: async () => {},
        saveUserVariable: async () => {},
        loadUserVariable: async () => '',
        deleteUserVariable: async () => {},
        ...overrides
    };
}
