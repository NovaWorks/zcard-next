// Authentication may return to a channel entry served outside the shop's router.
export function authRedirect(value: unknown): string {
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//') || /[\\\x00-\x20]/.test(value)) {
    return '/member';
  }
  const url = new URL(value, 'https://storefront.invalid');
  const path = url.pathname.replace(/\/+$/, '');
  if (url.pathname.startsWith('//') || ['/login', '/register', '/forgot-password'].includes(path) || path.startsWith('/service-page/')) {
    return '/member';
  }
  return url.pathname + url.search + url.hash;
}
