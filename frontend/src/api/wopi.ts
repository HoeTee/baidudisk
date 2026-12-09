import { apiGet } from './client';

/**
 * WOPI is strictly gated: every function takes the boot config and refuses with
 * `wopi_disabled` before touching the network, so a deployment with WOPI off
 * never sees a single `/api/wopi/*` request (the Go server does not register
 * the route at all when the capability is off — a stray call would 404).
 */
export interface WopiGate {
  features: Record<string, unknown>;
}

export class WopiDisabledError extends Error {
  constructor() {
    super('WOPI is disabled on this server');
    this.name = 'WopiDisabledError';
  }
}

export function wopiEnabled(config: WopiGate | undefined): boolean {
  return config?.features.wopi === true;
}

export interface EditorUrl {
  editor_url: string;
  access_token: string;
  access_token_ttl: number;
}

function gate(config: WopiGate | undefined) {
  if (!wopiEnabled(config)) throw new WopiDisabledError();
}

/** GET /api/wopi/editor-url?file_id=&action=edit|view — async so a disabled server yields a rejected promise. */
export async function getEditorUrl(config: WopiGate, fileId: string, action: 'edit' | 'view' = 'edit') {
  gate(config);
  return apiGet<EditorUrl>('/wopi/editor-url', { file_id: fileId, action });
}

/** Which office extensions the configured Collabora/OnlyOffice host can edit. */
export async function supportedExtensions(config: WopiGate) {
  gate(config);
  const response = await fetch('/wopi/supported-extensions', { credentials: 'include' });
  if (!response.ok) throw new Error('WOPI discovery unavailable');
  return (await response.json()) as string[];
}

/** The host page that frames the office editor. Requires the token minted by `getEditorUrl`. */
export function hostPageUrl(config: WopiGate, fileId: string, accessToken?: string) {
  gate(config);
  const base = `/wopi/edit/${encodeURIComponent(fileId)}`;
  return accessToken ? `${base}?access_token=${encodeURIComponent(accessToken)}` : base;
}
