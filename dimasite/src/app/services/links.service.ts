import { Injectable } from '@angular/core';

import { environment } from '../../environments/environment';
import { getTwitchAuthUrl } from './login-intent';

@Injectable({
  providedIn: 'root'
})
export class LinksService {
  getApiUrl(): string {
    return environment.DIMA_API;
  }

  getTwitchAuthUrl(state?: string): string {
    return getTwitchAuthUrl(state);
  }

  getDiscordUrl(): string {
    return environment.DISCORD_URL;
  }
}
