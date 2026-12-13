import Commands from "../classes/command.class.js";
import { getDragonflyClient } from "../utils/databases/dragonfly.database.js";
import TwitchStreamers from "../classes/twitch_streamers.class.js";
import { getMinimumCommandCooldown } from "../utils/command_cooldown.js";
import { inspectExpression } from "../utils/permissions/index.js";
import { CommandsSchema } from "../schemas/commands.schema.js";
import { recordCommandCreated } from "../utils/growth_producers.js";

interface CommandManagerResponse {
  error: boolean;
  message: string;
  where?: string;
  command?: any;
  status?: number;
  channelID?: string;
}

const commandPermissionsLevels: Record<number, string> = {
  1: "everyone",
  2: "tier1",
  3: "tier2",
  4: "tier3",
  5: "vip",
  6: "founder",
  7: "mod",
  8: "editor",
  9: "admin",
  10: "broadcaster",
};

const commandPermissions: Record<string, number> = {
  everyone: 1,
  tier1: 2,
  tier2: 3,
  tier3: 4,
  vip: 5,
  founder: 6,
  mod: 7,
  editor: 8,
  admin: 9,
  broadcaster: 10,
};

/** Names that mean an existing level. The stored name stays the canonical one. */
const commandPermissionAliases: Record<string, string> = {
  streamer: "broadcaster",
};

/** `-ul=` accepts a level name, the `streamer` alias, or an integer from 1 to 10. Digits win, so `10` is broadcaster. */
export function resolveChatUserLevel(
  value: unknown
): { userLevel: number; userLevelName: string } | null {
  const raw = String(value ?? "").trim();
  if (!raw) return null;

  if (/^\d{1,2}$/.test(raw)) {
    const userLevel = Number(raw);
    const userLevelName = commandPermissionsLevels[userLevel];
    if (!userLevelName) return null;
    return { userLevel, userLevelName };
  }

  const userLevelName = commandPermissionAliases[raw] ?? raw;
  const userLevel = commandPermissions[userLevelName];
  if (!userLevel) return null;
  return { userLevel, userLevelName };
}

const cmdOptionsExistsRegex = new RegExp(
  /^\-([a-z]+\=[a-zA-Z0-9]+)(?:\W)?(.*)?$/,
);
const firstCmdOptionsRegex = new RegExp(/([a-z]+\=[a-zA-Z0-9]+)(?:\W)?(.*)?$/);
const cmdOptionValueRegex = new RegExp(/([a-z]+)\=([a-zA-Z0-9]+)?$/);

const maxFuncLength = 450;

/** Checks the database, not the cached copy, so a fresh block command is never overwritten from chat. */
async function isBlockCommand(channelID: string, command: { _id?: unknown; authoring?: string }): Promise<boolean> {
  if (command.authoring === "blocks") return true;
  if (!command._id) return false;
  return Boolean(await CommandsSchema.exists({ channelID, _id: command._id, authoring: "blocks" }));
}

/**
 * Management gate for tag-restricted commands (TAG_PERMISSION_SYSTEM.md
 * §4.3): a non-null stored expression — including an invalid one, so it can
 * be repaired or deleted — requires caller level >= 7. Level-mode commands
 * keep the legacy `userLevel < command.userLevel` behavior.
 */
function checkCommandManagementPermission(
  command: { permissionExpression?: unknown; userLevel?: number },
  userLevel: number,
  action: 'delete' | 'edit',
): { allowed: boolean; message: string } {
  const state = inspectExpression(command.permissionExpression);

  if (state.mode !== 'level') {
    if (userLevel < 7) {
      return {
        allowed: false,
        message: 'You need moderator permissions to manage a tag-restricted command',
      };
    }
    return { allowed: true, message: '' };
  }

  if (userLevel < (command.userLevel ?? 0)) {
    return {
      allowed: false,
      message: `You do not have enough permissions to ${action} this command`,
    };
  }

  return { allowed: true, message: '' };
}

interface CmdOptions {
  name: string | undefined;
  cmd: string | undefined;
  type: string | undefined;
  cooldown: number;
  channel: string | undefined;
  channelID: string | undefined;
  userLevel: number;
  userLevelName: string;
  func: string | undefined;
  message: string | undefined;
}

const defaultCmdOptions: CmdOptions = {
  name: undefined,
  cmd: undefined,
  type: undefined,
  cooldown: 10,
  channel: undefined,
  channelID: undefined,
  userLevel: 1,
  userLevelName: "everyone",
  func: undefined,
  message: undefined,
};

function getCmdOptions(text: string) {
  let options: any[] = [];
  let stop = false;

  const firstRaw = text.match(firstCmdOptionsRegex) || [];

  if (firstRaw.length === 0) {
    return { options, text };
  }

  let newText = firstRaw[2] || "";

  const firstRawOption = firstRaw[1];
  const firstOptionMatch = firstRawOption.match(cmdOptionValueRegex) || [];

  const firstOptionName = firstOptionMatch[1];
  const firstOptionValue = firstOptionMatch[2];

  options.push({ name: firstOptionName, value: firstOptionValue });

  while (!stop) {
    const raw = newText.match(cmdOptionsExistsRegex) || [];

    if (raw.length === 0) {
      stop = true;
      continue;
    }

    newText = raw[2] || "";

    const rawOption = raw[1];
    const optionMatch = rawOption.match(cmdOptionValueRegex) || [];

    const optionName = optionMatch[1];
    const optionValue = optionMatch[2];

    options.push({ name: optionName, value: optionValue });
  }

  return { options, text: newText };
}

export async function createCommand(
  channelID: string,
  argument: string,
  type: string | null = null,
): Promise<CommandManagerResponse> {
  try {
    const cacheClient = await getDragonflyClient("createCommand");
    const streamers = await TwitchStreamers.getTwitchAccountById(channelID);

    if (!streamers) {
      return {
        error: true,
        message: "Streamer not found",
      };
    }

    const cmdOptions: CmdOptions = { ...defaultCmdOptions };
    const minCooldown = getMinimumCommandCooldown(streamers.plan_tier);
    cmdOptions.channel = streamers.name ?? "";
    cmdOptions.channelID = channelID ?? "";

    const { options, text } = getCmdOptions(argument);

    for (const option of options) {
      switch (option.name) {
        case "cd":
          if (Number.isFinite(Number(option.value)) && (Number(option.value) === 0 || Number(option.value) >= minCooldown)) {
            cmdOptions.cooldown = Number(option.value);
          } else {
            return { error: true, status: 400, message: `Command cooldown must be 0 or at least ${minCooldown} seconds` };
          }
          break;
        case "ul": {
          const resolved = resolveChatUserLevel(option.value);
          if (!resolved) {
            return {
              error: true,
              message: `User level ${option.value} is invalid`,
            };
          }
          cmdOptions.userLevel = resolved.userLevel;
          cmdOptions.userLevelName = resolved.userLevelName;
          break;
        }
        default:
          break;
      }
    }

    const opts = text.split(" ");
    const commandName = opts.shift();
    const func = opts.join(" ");

    if (!func) {
      return {
        error: true,
        message: "Command function is empty",
      };
    }

    if (func.length > maxFuncLength) {
      return {
        error: true,
        message: "Command function is too long",
      };
    }

    cmdOptions.name = commandName ?? "";
    cmdOptions.cmd = commandName ?? "";
    cmdOptions.func = commandName ?? "";
    cmdOptions.message = func;
    cmdOptions.type = type ? type : "command";

    const command = await Commands.createCommand(channelID, cmdOptions);

    if (command.error) {
      return {
        error: true,
        message: command.message,
        status: command.status ?? 500,
      };
    }
    recordCommandCreated(channelID, command.command?._id);

    const cacheKey = `${channelID}:commands:${command.command?.cmd ?? "undefined"}`;
    await cacheClient.del(cacheKey);

    // The class caches commands under the legacy (non-twitch:) namespace;
    // clear the stale legacy-prefixed variant as well.
    await cacheClient.del(`twitch:${channelID}:commands:${command.command?.cmd ?? "undefined"}`);

    return {
      error: false,
      message: `Command ${command.command?.name ?? "undefined"} created`,
      command: command.command ?? undefined,
      status: command.status ?? 500,
    };
  } catch (error) {
    console.error(`Error in createCommand:`, {
      channelID,
      argument,
      type,
      error: error instanceof Error ? error.message : String(error),
      stack: error instanceof Error ? error.stack : undefined,
      timestamp: new Date().toISOString(),
    });

    return {
      error: true,
      message: "Error creating command",
    };
  }
}

export async function deleteCommand(
  channelID: string,
  commandCMD: string,
  userLevel: number = 1,
): Promise<CommandManagerResponse> {
  try {
    const exists = await Commands.getCommandFromDB(channelID, commandCMD);
    const cacheClient = await getDragonflyClient("deleteCommand");
    const cacheKey = `${channelID}:commands:${commandCMD ?? "undefined"}`;

    if (exists.error || !exists.command) {
      return {
        error: true,
        message: exists.message,
        status: exists.status ?? 500,
      };
    }

    const command = exists.command;

    if (command.reserved) {
      return {
        error: true,
        message: "You cannot delete a reserved command",
      };
    }

    const managementPermission = checkCommandManagementPermission(command, userLevel, 'delete');
    if (!managementPermission.allowed) {
      return {
        error: true,
        message: managementPermission.message,
        where: "userLevel",
        channelID,
        status: 403,
      };
    }

    // const timers = await commandTimerSchema.find({ channelID, command: command.cmd });

    // if (timers && timers.length > 0) {
    //     return {
    //         error: true,
    //         message: 'You cannot delete a command with active timers'
    //     };
    // }

    const deleted = await Commands.deleteCommand(channelID, commandCMD);
    await cacheClient.del(cacheKey);
    await cacheClient.del(`twitch:${channelID}:commands:${commandCMD ?? "undefined"}`);

    if (deleted.error) {
      return {
        error: true,
        message: deleted.message,
      };
    }

    return {
      error: false,
      message: `Command ${command.cmd} deleted`,
    };
  } catch (error) {
    console.error(`Error in deleteCommand:`, {
      channelID,
      commandCMD,
      userLevel,
      error: error instanceof Error ? error.message : String(error),
      stack: error instanceof Error ? error.stack : undefined,
      timestamp: new Date().toISOString(),
    });

    return {
      error: true,
      message: "Error deleting command",
    };
  }
}

export async function editCommand(
  channelID: string,
  argument: string,
  userLevel: number = 1,
): Promise<CommandManagerResponse> {
  try {
    const { options, text } = getCmdOptions(argument);
    const opts = text.split(" ");
    const commandName = opts.shift();

    const oldCommand = await Commands.getCommandFromDB(channelID, commandName!);

    if (oldCommand.error || !oldCommand.command) {
      const oldCommandResult = await Commands.getReservedCommandFromDB(
        channelID,
        commandName!,
      );
      if (oldCommandResult.error || !oldCommandResult.command) {
        return {
          error: true,
          message: oldCommandResult.message,
        };
      }
      return {
        error: true,
        message: oldCommandResult.message,
      };
    }

    const streamer = await TwitchStreamers.getTwitchAccountById(channelID);
    if (!streamer) return { error: true, message: "Streamer not found" };
    const minCooldown = getMinimumCommandCooldown(streamer.plan_tier);
    const command = oldCommand.command;

    const commandIsTagMode = inspectExpression(command.permissionExpression).mode !== "level";

    const managementPermission = checkCommandManagementPermission(command, userLevel, 'edit');
    if (!managementPermission.allowed) {
      return {
        error: true,
        message: managementPermission.message,
        where: "userLevel",
        channelID,
        status: 403,
      };
    }

    // `-ul=` is a level-mode operation: reject the entire edit for a
    // tag-restricted command before applying any changes. Switching modes is
    // a dashboard operation that sends `permissionExpression: null` together
    // with the selected level.
    if (commandIsTagMode && options.some((option) => option.name === "ul")) {
      return {
        error: true,
        message:
          "This command uses tag-based permissions. Use the dashboard permission editor to change its access rules.",
        where: "permissionMode",
        channelID,
        status: 400,
      };
    }

    for (const option of options) {
      switch (option.name) {
        case "cd":
          if (Number.isFinite(Number(option.value)) && (Number(option.value) === 0 || Number(option.value) >= minCooldown)) {
            command.cooldown = Number(option.value);
          } else {
            return { error: true, status: 400, message: `Command cooldown must be 0 or at least ${minCooldown} seconds` };
          }
          break;
        case "ul": {
          const resolved = resolveChatUserLevel(option.value);
          if (!resolved) {
            return {
              error: true,
              message: `User level ${option.value} is invalid`,
            };
          }
          command.userLevel = resolved.userLevel;
          command.userLevelName = resolved.userLevelName;
          break;
        }
        default:
          break;
      }
    }

    const func = opts.join(" ");

    // Block commands are edited in the dashboard; chat can still change -cd/-ul.
    if (func.length > 0 && !command.reserved && await isBlockCommand(channelID, command)) {
      return {
        error: true,
        message: `!${commandName} is built with blocks. Edit its reply on the dashboard; !ec can still change -cd and -ul.`,
        where: "blocks",
        channelID,
        status: 400,
      };
    }

    if (func.length > maxFuncLength) {
      return {
        error: true,
        message: "Command function is too long",
      };
    }

    if (!command.reserved) {
      if (func.length > 0) {
        command.message = func;
      }
    }

    const updated = await Commands.updateCommandInDB(
      channelID,
      commandName!,
      command,
    );

    if (updated.error) {
      return {
        error: true,
        message: updated.message,
        status: updated.status ?? 500,
      };
    }

    return {
      error: false,
      message: `Command ${commandName ?? "undefined"} updated`,
      command: command ?? undefined,
      status: updated.status ?? 500,
    };
  } catch (error) {
    console.error(`Error in editCommand:`, {
      channelID,
      argument,
      userLevel,
      error: error instanceof Error ? error.message : String(error),
      stack: error instanceof Error ? error.stack : undefined,
      timestamp: new Date().toISOString(),
    });

    return {
      error: true,
      message: "Error updating command",
    };
  }
}
