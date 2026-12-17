(async () => {
  'use strict';
  const status = document.getElementById('status');
  const es = navigator.language.toLowerCase().startsWith('es');
  if (es) {
    document.documentElement.lang = 'es-MX';
    status.textContent = 'Verificando tu invitación…';
  }
  try {
    // Drop the fragment before starting any request. Never persist the invite.
    const key = location.hash.slice(1);
    history.replaceState(null, '', '/review/');
    if (key) {
      if (!/^[a-f0-9]{64}$/.test(key)) throw new Error();
      const exchange = await fetch('/review/exchange', { method: 'POST', body: key, redirect: 'error' });
      if (exchange.status !== 204) throw new Error();
      try { sessionStorage.removeItem('dimafx-review-demo-v1'); } catch { /* storage disabled */ }
    }
    const session = await fetch('/review/session', { redirect: 'error', cache: 'no-store' });
    if (session.status !== 204) throw new Error();
    location.replace('/review/portal');
  } catch {
    document.body.dataset.state = 'failed';
    status.textContent = es
      ? 'No se pudo verificar el acceso. Abre el enlace original o solicita una nueva invitación.'
      : 'Could not verify access. Open the original link or request a new invitation.';
  }
})();
