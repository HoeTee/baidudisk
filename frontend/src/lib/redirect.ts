/**
 * The one `?next=` a sign-in may return to: a path on this site. Anything
 * absolute, protocol-relative (`//host`, `/\host`) or carrying whitespace and
 * control characters, which a URL parser strips before reading the authority,
 * would leave the site, so it reads as no next at all.
 */
export function safeNextPath(value: string | null | undefined): string | undefined {
  if (!value || !value.startsWith('/') || /^[/\\]{2}/.test(value) || /[\s\u0000-\u001f]/.test(value)) return undefined;
  return value;
}

/** `/login?next=<path>` for a page that sends an anonymous visitor to sign in and come back. */
export function loginRedirect(next: string): string {
  return `/login?next=${encodeURIComponent(next)}`;
}
