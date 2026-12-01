export interface GeetestProof {
  lot_number: string;
  captcha_output: string;
  pass_token: string;
  gen_time: string;
}

export interface GeetestWidget {
  onReady(callback: () => void): GeetestWidget;
  onSuccess(callback: () => void): GeetestWidget;
  onFail(callback: () => void): GeetestWidget;
  onError(callback: () => void): GeetestWidget;
  onClose(callback: () => void): GeetestWidget;
  showCaptcha(): void;
  getValidate(): GeetestProof | false;
  destroy(): void;
}

type GeetestInit = (options: Record<string, unknown>, callback: (widget: GeetestWidget) => void) => void;
declare global { interface Window { initGeetest4?: GeetestInit } }

let pending: Promise<GeetestInit> | undefined;

export function loadGeetest(): Promise<GeetestInit> {
  if (window.initGeetest4) return Promise.resolve(window.initGeetest4);
  if (pending) return pending;
  pending = new Promise((resolve, reject) => {
    const script = document.createElement('script');
    let settled = false;
    const finish = (init?: GeetestInit) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      script.onload = script.onerror = null;
      if (init) resolve(init);
      else { pending = undefined; script.remove(); reject(new Error('GeeTest unavailable')); }
    };
    const timer = setTimeout(() => finish(), 15_000);
    script.src = 'https://static.geetest.com/v4/gt4.js';
    script.async = true;
    script.onload = () => finish(window.initGeetest4);
    script.onerror = () => finish();
    document.head.appendChild(script);
  });
  return pending;
}
