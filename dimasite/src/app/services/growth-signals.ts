// Angular entry. The static landing loads only the framework-free acquisition
// module, so its inline login code never has to wait on a shared dependency.
import { environment } from '../../environments/environment';
import { readStoredSession } from './stored-session';
import * as growth from './growth-acquisition';

export * from './growth-acquisition';

export function sendLandingVisit(): void {
  if (environment.production && !readStoredSession()) growth.sendLandingVisit(environment.DIMA_API);
}

export function sendRegistrationStarted(): void {
  if (environment.production && !readStoredSession()) growth.sendRegistrationStarted(environment.DIMA_API);
}

export function pendingGrowthVisitor(): string | undefined {
  return environment.production ? growth.pendingGrowthVisitor() : undefined;
}
