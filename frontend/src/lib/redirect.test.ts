import { describe, expect, it } from 'vitest';
import { loginRedirect, safeNextPath } from './redirect';

// Regression pin: the public share page sends an anonymous visitor to
// `/login?next=/s/<token>` so a sign-in lands back on the share. The login
// must only ever return to a path on this site, never to a URL a crafted
// link names.
describe('safeNextPath', () => {
  it('keeps a site-relative path with its query and hash', () => {
    expect(safeNextPath('/s/abc123')).toBe('/s/abc123');
    expect(safeNextPath('/files?drive=d1&folder=f1#top')).toBe('/files?drive=d1&folder=f1#top');
    expect(safeNextPath('/')).toBe('/');
  });

  it('reads anything that could leave the site as no next at all', () => {
    for (const value of ['//evil.example/x', '/\\evil.example', '///evil.example', 'https://evil.example', 'evil.example', 'javascript:alert(1)', '/\t/evil.example', '/\n/evil.example', '', null, undefined]) {
      expect(safeNextPath(value)).toBeUndefined();
    }
  });

  it('encodes the return path into the login URL', () => {
    expect(loginRedirect('/s/abc?x=1')).toBe('/login?next=%2Fs%2Fabc%3Fx%3D1');
  });
});
