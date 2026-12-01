export interface TurnstileAPI {
  render(container: HTMLElement, options: Record<string, unknown>): string;
  reset(id: string): void;
  remove(id: string): void;
}

declare global { interface Window { turnstile?: TurnstileAPI } }

let pending: Promise<TurnstileAPI> | undefined;

export function loadTurnstile(): Promise<TurnstileAPI> {
  if (window.turnstile) return Promise.resolve(window.turnstile);
  if (pending) return pending;
  pending = new Promise((resolve, reject) => {
    const script = document.createElement('script');
    let settled = false;
    const finish = (api?: TurnstileAPI) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      script.onload = script.onerror = null;
      if (api) resolve(api);
      else { pending = undefined; script.remove(); reject(new Error('Turnstile unavailable')); }
    };
    const timer = setTimeout(() => finish(), 15_000);
    script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit';
    script.async = true;
    script.defer = true;
    script.onload = () => finish(window.turnstile);
    script.onerror = () => finish();
    document.head.appendChild(script);
  });
  return pending;
}
