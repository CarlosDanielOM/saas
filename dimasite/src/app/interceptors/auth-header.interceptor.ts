import { HttpInterceptorFn } from '@angular/common/http';
import { inject, untracked } from '@angular/core';

import { SessionAuthService } from '../services/session-auth.service';

export const authHeaderInterceptor: HttpInterceptorFn = (req, next) => {
  const sessionAuth = inject(SessionAuthService);
  // Attaching credentials must not subscribe the caller's effect to session metadata.
  const token = untracked(() => sessionAuth.getSessionSnapshot()?.token);

  // A request that brings its own token keeps it: login sends the token Twitch just issued while
  // an older session (maybe another account's) can still be stored.
  if (!token || req.headers.has('Authorization')) {
    return next(req);
  }

  const clone = req.clone({
    setHeaders: {
      Authorization: `Bearer ${token}`
    }
  });

  return next(clone);
};
