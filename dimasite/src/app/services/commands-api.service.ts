import { HttpClient, HttpErrorResponse } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable, catchError, map, of, tap } from 'rxjs';

import { Command, CreateCommandRequest, UpdateCommandRequest } from '../models/command.model';
import type { RootNode } from '../features/commands/blocks/blocks.model';
import { CommandListCache, commandListPath, type CommandListOptions } from './command-list-cache.service';
import { LanguageService } from './language.service';
import { LinksService } from './links.service';
import { PrimaryRouteReads } from './primary-route-reads.service';

interface ApiEnvelope<T> {
  error: boolean;
  message?: string;
  status?: number;
  data?: T;
}

interface CommandsListResponse {
  commands: Command[];
}

interface LegacyCommandsResponse {
  commands?: Command[];
  command?: Command;
}

/** Why a save failed, so the block editor can point at the block or offer an upgrade. */
export interface CommandSaveError {
  status: number;
  code: string | null;
  message: string;
  blockId: string | null;
}

export type CommandSaveResult = { command: Command; error: null } | { command: null; error: CommandSaveError };

export interface BlocksImportResult {
  root: RootNode;
  advancedCount: number;
}

/** One default from the bot's catalog (`GET /config/commands/reserved`). */
export interface ReservedCatalogCommand {
  name: string;
  cmd: string;
  func: string;
  type?: string;
  reserved: boolean;
  /** Localized when the request names a language. */
  description?: string | null;
  enabled?: boolean;
  cooldown?: number;
  userLevel?: number;
  userLevelName?: string;
  message?: string;
  /** Needs the streamer's full Twitch approval; locked until then. */
  requiresFullAccess?: boolean;
}

@Injectable({
  providedIn: 'root'
})
export class CommandsApiService {
  private readonly http = inject(HttpClient);
  private readonly linksService = inject(LinksService);
  private readonly languageService = inject(LanguageService);
  private readonly cache = inject(CommandListCache);
  private readonly routeReads = inject(PrimaryRouteReads);

  private readonly reservedCatalog = new Map<string, ReservedCatalogCommand[]>();

  readonly listLoading = this.routeReads.forLogin(() => false);
  readonly listError = this.routeReads.forLogin<string | null>(() => null);

  private extractCommands(response: ApiEnvelope<CommandsListResponse> & LegacyCommandsResponse): Command[] {
    if (response.error) {
      throw new Error(response.message || this.languageService.translate('commands.serviceErrors.load'));
    }

    if (Array.isArray(response.data?.commands)) {
      return response.data.commands;
    }

    if (Array.isArray(response.commands)) {
      return response.commands;
    }

    return [];
  }

  private extractCommand(response: ApiEnvelope<{ command: Command }> & LegacyCommandsResponse, fallbackMessage: string): Command {
    if (response.error) {
      throw new Error(response.message || fallbackMessage);
    }

    const command = response.data?.command ?? response.command;

    if (!command) {
      throw new Error(response.message || fallbackMessage);
    }

    return command;
  }

  /**
   * Whether each loaded channel gave the bot full access (from GET /commands). Without it the
   * API only adds the defaults that need no Twitch approval; the rest are shown locked.
   */
  readonly fullAccessByChannel = this.routeReads.forLogin<Record<string, boolean>>(() => ({}));

  getCommands(channelID: string, options: CommandListOptions = {}) {
    const language = this.languageService.getCurrentLanguage();
    const path = commandListPath(channelID, language, options);

    if (!options.skipCache) {
      const cached = this.cache.get(path);
      if (cached) {
        return of(cached);
      }
    }

    this.listLoading.set(true);
    this.listError.set(null);

    return this.routeReads
      .get<ApiEnvelope<CommandsListResponse> & LegacyCommandsResponse>(path, options.skipCache)
      .pipe(
        tap((response) => {
          const fullAccess = (response as { fullAccess?: unknown }).fullAccess;
          if (typeof fullAccess === 'boolean' && this.fullAccessByChannel()[channelID] !== fullAccess) {
            this.fullAccessByChannel.update((current) => ({ ...current, [channelID]: fullAccess }));
          }
        }),
        map((response) => this.extractCommands(response)),
        tap((commands) => {
          this.cache.set(path, commands);
          this.listLoading.set(false);
        }),
        catchError((err) => {
          this.listLoading.set(false);
          this.listError.set(err.message || this.languageService.translate('commands.serviceErrors.load'));
          return of([]);
        })
      );
  }

  createCommand(channelID: string, command: CreateCommandRequest) {
    return this.http
      .post<ApiEnvelope<{ command: Command }> & LegacyCommandsResponse>(
        `${this.linksService.getApiUrl()}/commands/${channelID}`,
        command
      )
      .pipe(
        map((response) => this.extractCommand(response, this.languageService.translate('commands.serviceErrors.create'))),
        tap((createdCommand) => {
          // A new keyword must not enter cached public !command lists.
          this.clearAllCache();
        }),
        catchError(() => of(null))
      );
  }

  updateCommand(channelID: string, commandID: string, updates: UpdateCommandRequest) {
    const language = this.languageService.getCurrentLanguage();

    return this.http
      .put<ApiEnvelope<{ command: Command }> & LegacyCommandsResponse>(
        `${this.linksService.getApiUrl()}/commands/${channelID}/${commandID}?language=${encodeURIComponent(language)}`,
        updates
      )
      .pipe(
        map((response) => this.extractCommand(response, this.languageService.translate('commands.serviceErrors.update'))),
        tap((updatedCommand) => {
          this.cache.update(channelID, (commands) =>
            commands.map((command) =>
              command.id === commandID || command._id === commandID ? updatedCommand : command
            )
          );
        }),
        catchError(() => of(null))
      );
  }

  deleteCommand(channelID: string, commandID: string) {
    return this.http
      .delete<ApiEnvelope<{ success: boolean }>>(
        `${this.linksService.getApiUrl()}/commands/${channelID}/${commandID}`
      )
      .pipe(
        map((response) => {
          if (response.error) {
            throw new Error(response.message || this.languageService.translate('commands.serviceErrors.delete'));
          }
          return true;
        }),
        tap(() => {
          this.cache.update(channelID, (commands) =>
            commands.filter((command) => command.id !== commandID && command._id !== commandID)
          );
        }),
        catchError(() => of(false))
      );
  }

  /** Create with error details (block saves keep the dialog open on failure). */
  createCommandDetailed(channelID: string, command: CreateCommandRequest): Observable<CommandSaveResult> {
    return this.http
      .post<ApiEnvelope<{ command: Command }> & LegacyCommandsResponse>(`${this.linksService.getApiUrl()}/commands/${channelID}`, command)
      .pipe(
        map((response): CommandSaveResult => ({ command: this.extractCommand(response, this.languageService.translate('commands.serviceErrors.create')), error: null })),
        tap(() => this.clearAllCache()),
        catchError((err: unknown) => of<CommandSaveResult>({ command: null, error: this.saveError(err) }))
      );
  }

  /** Update with error details (block saves keep the dialog open on failure). */
  updateCommandDetailed(channelID: string, commandID: string, updates: UpdateCommandRequest): Observable<CommandSaveResult> {
    const language = this.languageService.getCurrentLanguage();
    return this.http
      .put<ApiEnvelope<{ command: Command }> & LegacyCommandsResponse>(
        `${this.linksService.getApiUrl()}/commands/${channelID}/${commandID}?language=${encodeURIComponent(language)}`,
        updates
      )
      .pipe(
        map((response): CommandSaveResult => ({ command: this.extractCommand(response, this.languageService.translate('commands.serviceErrors.update')), error: null })),
        tap((result) => {
          if (!result.command) return;
          this.cache.update(channelID, (commands) =>
            commands.map((command) => (command.id === commandID || command._id === commandID ? result.command! : command)));
        }),
        catchError((err: unknown) => of<CommandSaveResult>({ command: null, error: this.saveError(err) }))
      );
  }

  /** Command text → blocks for the editor's import box (never saves anything). */
  importBlocks(channelID: string, text: string): Observable<{ result: BlocksImportResult | null; error: CommandSaveError | null }> {
    return this.http
      .post<{ error: boolean; root?: RootNode; advancedCount?: number; message?: string }>(
        `${this.linksService.getApiUrl()}/commands/${channelID}/blocks/import`,
        { text }
      )
      .pipe(
        map((response) => response.root
          ? { result: { root: response.root, advancedCount: response.advancedCount ?? 0 }, error: null }
          : { result: null, error: { status: 400, code: null, message: response.message ?? '', blockId: null } }),
        catchError((err: unknown) => of({ result: null, error: this.saveError(err) }))
      );
  }

  private saveError(err: unknown): CommandSaveError {
    const body = err instanceof HttpErrorResponse ? (err.error as Record<string, unknown> | null) : null;
    return {
      status: err instanceof HttpErrorResponse ? err.status : 0,
      code: typeof body?.['code'] === 'string' ? body['code'] : null,
      message: typeof body?.['message'] === 'string' ? body['message'] : '',
      blockId: typeof body?.['blockId'] === 'string' ? body['blockId'] : null
    };
  }

  enableCommand(channelID: string, commandID: string) {
    return this.updateCommand(channelID, commandID, { enabled: true });
  }

  disableCommand(channelID: string, commandID: string) {
    return this.updateCommand(channelID, commandID, { enabled: false });
  }

  refreshCommands(channelID: string) {
    return this.getCommands(channelID, { skipCache: true });
  }

  getRandomUserBlacklist(channelID: string): Observable<string[] | null> {
    return this.http.get<{ error: boolean; blacklist?: string[] }>(
      `${this.linksService.getApiUrl()}/commands/${channelID}/randomuser-settings`
    ).pipe(
      map((response) => !response.error && Array.isArray(response.blacklist) ? response.blacklist : null),
      catchError(() => of(null))
    );
  }

  saveRandomUserBlacklist(channelID: string, blacklist: string[]): Observable<string[] | null> {
    return this.http.put<{ error: boolean; blacklist?: string[] }>(
      `${this.linksService.getApiUrl()}/commands/${channelID}/randomuser-settings`,
      { blacklist }
    ).pipe(
      map((response) => !response.error && Array.isArray(response.blacklist) ? response.blacklist : null),
      catchError(() => of(null))
    );
  }

  /** Every default command the bot can set up (public; kept in memory per language). Errors give an empty list. */
  getReservedCatalog(language: string): Observable<ReservedCatalogCommand[]> {
    const lang = language === 'es' ? 'es' : 'en';
    const cached = this.reservedCatalog.get(lang);
    if (cached) return of(cached);
    return this.http
      .get<ApiEnvelope<{ commands?: ReservedCatalogCommand[] }>>(`${this.linksService.getApiUrl()}/config/commands/reserved?language=${lang}`)
      .pipe(
        map((response) => (!response.error && Array.isArray(response.data?.commands) ? response.data.commands : [])),
        tap((commands) => {
          if (commands.length) this.reservedCatalog.set(lang, commands);
        }),
        catchError(() => of<ReservedCatalogCommand[]>([]))
      );
  }

  clearAllCache(): void {
    this.cache.clear();
  }
}
