import { HttpErrorResponse, HttpInterceptorFn } from '@angular/common/http';
import { inject } from '@angular/core';
import { tap } from 'rxjs';

import { environment } from '../../environments/environment';
import { ReplayErrorSignal, countsAsReplayError, replayErrorPathIgnored } from '../services/replay/replay-error-signal';

/**
 * While an opted-in replay recorder is listening, a failed API request on a dashboard page becomes
 * one generic `error` frame. No URL, status, body or message is passed on.
 */
export const replayErrorInterceptor: HttpInterceptorFn = (req, next) => {
  const signal = inject(ReplayErrorSignal);
  const api = environment.DIMA_API;
  if (!signal.listening || !req.url.startsWith(`${api}/`) || replayErrorPathIgnored(req.url.slice(api.length))) {
    return next(req);
  }
  return next(req).pipe(
    tap({
      error: (error: unknown) => {
        if (error instanceof HttpErrorResponse && countsAsReplayError(error.status)) signal.report();
      }
    })
  );
};
