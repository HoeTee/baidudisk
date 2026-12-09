export type Locale = 'zh' | 'en';
export type ResourceType = 'file' | 'folder';

export interface ServerConfig {
  version: string;
  initialized: boolean;
  features: Record<string, boolean | string> & {
    web_transfers: 'resumable-v1';
    wopi?: boolean;
    file_sharing?: boolean;
    search?: boolean;
    trash?: boolean;
    download_intents?: boolean;
    team_drives?: boolean;
    operation_records?: boolean;
    operations_admin?: boolean;
    browser_identity?: boolean;
    dpop?: boolean;
    magic_link?: boolean;
  };
  auth: {
    min_password_length: number;
    opaque_mode: string;
    registration: { enabled: boolean };
    password: { enabled: boolean };
    magic_link: { enabled: boolean };
    oidc: { enabled: boolean; providers: string[]; provider_name?: string; authorize_endpoint?: string };
  };
}

export interface BasicUser {
  id: string;
  username: string;
  email: string;
  role: string;
  is_external?: boolean;
}

export interface FullUser {
  user: {
    id: string;
    username: string | null;
    email: string;
    role: string;
    is_external: boolean;
    given_name?: string | null;
    family_name?: string | null;
    image?: string | null;
  };
  active: boolean;
  has_password: boolean;
  storage_used_bytes: number;
  storage_quota_bytes: number;
  preferred_locale?: string | null;
  created_at: string;
  updated_at: string;
  opaque_registered: boolean;
  opaque_migrated: boolean;
}

export interface SelfUser {
  full: FullUser;
  force_password_change: boolean;
  ui_preferences: unknown;
  notify_on_share: boolean;
  can_edit_image: boolean;
  is_dpop_bound: boolean;
  is_upgradable: boolean;
  browser_scopes?: string[];
}

/** GET /api/auth/me — the "basic" shape when identity is off, SelfUser when on. */
export type Me = BasicUser | SelfUser;

export function isSelfUser(me: Me): me is SelfUser {
  return 'full' in me && me.full !== undefined;
}

export function meId(me: Me): string {
  return isSelfUser(me) ? me.full.user.id : me.id;
}

export function meName(me: Me): string {
  if (isSelfUser(me)) return me.full.user.username ?? me.full.user.email;
  return me.username;
}

export function meEmail(me: Me): string {
  return isSelfUser(me) ? me.full.user.email : me.email;
}

export function meRole(me: Me): string {
  return isSelfUser(me) ? me.full.user.role : me.role;
}

export function meQuota(me: Me): { used: number; quota: number } | undefined {
  if (!isSelfUser(me)) return undefined;
  return { used: me.full.storage_used_bytes, quota: me.full.storage_quota_bytes };
}

export function isAdmin(me: Me): boolean {
  const role = meRole(me).toLowerCase();
  return role === 'owner' || role === 'admin';
}

export function isExternal(me: Me): boolean {
  return isSelfUser(me) ? me.full.user.is_external : me.is_external === true;
}

export function meAvatar(me: Me): string | undefined {
  return isSelfUser(me) ? (me.full.user.image ?? undefined) : undefined;
}

export function meLocale(me: Me): string | undefined {
  return isSelfUser(me) ? (me.full.preferred_locale ?? undefined) : undefined;
}

export interface AuthResponse {
  user: Me;
  access_token: string;
  refresh_token: string;
  token_type: string;
  expires_in: number;
  force_password_change: boolean;
}

export interface SessionSummary {
  id: string;
  user_id: string;
  created_at: string;
  expires_at: string;
  last_seen_at: string;
  created_ip?: string | null;
  last_seen_ip?: string | null;
  user_agent?: string | null;
  is_bound: boolean;
  dpop_jkt_prefix?: string | null;
  is_revoked: boolean;
  is_active: boolean;
  is_online: boolean;
  origin: string;
  is_current: boolean;
}

export interface SessionsPage {
  sessions: SessionSummary[];
  limit: number;
  offset: number;
}

export type DriveKind = 'personal' | 'shared';
export type CallerRole = 'owner' | 'editor' | 'viewer';

export interface Drive {
  id: string;
  kind: DriveKind;
  name: string;
  root_folder_id: string;
  default_for_user: string | null;
  used_bytes: number;
  quota_bytes: number | null;
  policies: PolicyBag;
  caller_role: CallerRole;
  created_at: string;
  updated_at: string;
}

export interface DriveInput {
  kind: 'shared';
  name: string;
  owner: Subject;
  quota_bytes?: number | null;
}

export interface PreflightResult {
  supported: boolean;
  existing_folders: { id: string; relative_path: string }[];
  existing_files: (Item & { relative_path: string; can_update: boolean })[];
  kind_conflicts: { relative_path: string; existing_kind: string; existing_id: string }[];
}

export type ItemCategory =
  | 'Folder'
  | 'Image'
  | 'Video'
  | 'Audio'
  | 'PDF'
  | 'Archive'
  | 'Markdown'
  | 'Text'
  | 'Unknown';

export interface Item {
  id: string;
  drive_id: string;
  owner_id: string;
  created_by?: string;
  name: string;
  created_at: string;
  modified_at: string;
  parent_id?: string;
  folder_id?: string;
  mime_type?: string;
  size: number;
  version_id?: string;
  sha256?: string;
  type: ResourceType;
  category: ItemCategory;
  etag: string;
  is_shared: boolean;
  is_favorite: boolean;
}

export interface Page<T> {
  items: T[];
  next_cursor: string | null;
}

export interface Ancestor {
  id: string;
  name: string;
  drive_id?: string;
  parent_id?: string;
}

export interface TrashItem extends Item {
  trashed_at: string;
  expires_at: string;
  original_parent_id?: string;
  /** If-Match tag for restore / purge; mirrored onto `etag` when the server sends one. */
  trash_etag?: string;
}

export interface ListingOptions {
  limit?: number;
  cursor?: string;
  order_by?: string;
  reverse?: boolean;
  resource_types?: string;
  category?: string;
}

export interface BatchResult<T = unknown> {
  successful: T[];
  failed: { id: string; error: string; error_type: string }[];
  stats: { total: number; successful: number; failed: number; execution_time_ms: number };
}

export interface Subject {
  type: 'user' | 'group';
  id: string;
}

export interface TeamResource {
  type: 'drive' | 'folder' | 'file';
  id: string;
}

export interface Grant {
  id: string;
  subject: Subject;
  resource: TeamResource;
  role: string;
  expires_at?: string | null;
  granted_at: string;
  granted_by: string;
}

export interface GrantInput {
  subject: Subject;
  resource: TeamResource;
  role: string;
  expires_at?: number | string | null;
}

export interface TeamPage<T> {
  items: T[];
  next?: string | null;
}

export interface Team {
  id: string;
  name: string;
  description?: string | null;
  member_count?: number;
  /** The built-in virtual group (every internal member): read-only, no row. */
  is_virtual?: boolean;
  can_manage?: boolean;
  created_at?: string;
}

export interface TeamMember {
  id: string;
  type: 'user' | 'group';
  name?: string;
  email?: string;
  role?: string;
}

export interface AdminUser {
  id: string;
  username: string | null;
  email: string;
  role: string;
  is_external: boolean;
  is_online?: boolean;
  active?: boolean;
  quota_bytes?: number | null;
  used_bytes?: number;
  given_name?: string;
  family_name?: string;
}

export interface QuotaPatch {
  quota_bytes: number | null;
}

export interface HandoffInput {
  target_user_id?: string;
  idempotency_key?: string;
  transfer_sole_owner_drives?: boolean;
  batch_size?: number;
}

export interface HandoffPreview {
  [key: string]: unknown;
}

/** One `GET /api/admin/operations` row: actor and target are nested objects, not flattened columns. */
export interface OperationRecord {
  event_id: string;
  operation_id?: string;
  occurred_at: string;
  actor?: { kind: string; id: string; name?: string | null };
  action: string;
  drive_id?: string;
  target?: { kind: string; id: string; name?: string | null };
  file_id?: string | null;
  version_id?: string | null;
  [key: string]: unknown;
}

export interface PolicyBag {
  [knob: string]: boolean | number | string | null;
}

export interface PolicyDrift {
  id: string;
  name: string;
  drift: string[];
}

export interface Version {
  id: string;
  file_id: string;
  size_bytes: number;
  mime_type: string;
  created_at?: string;
  [key: string]: unknown;
}

export interface VersionPage {
  items: Version[];
  next_cursor: string | null;
}

export type ShareMode = 'download' | 'upload_only';

export interface ShareLink {
  id: string;
  item_id: string;
  item_type: ResourceType;
  item_name: string;
  token?: string;
  url?: string;
  has_password: boolean;
  expires_at?: string | null;
  created_at: string;
  created_by?: string;
  access_count: number;
  max_downloads?: number | null;
  download_count: number;
  preview_only: boolean;
  mode?: ShareMode;
}

export interface ShareSettings {
  password?: string | null;
  expires_at?: number | string | null;
  max_downloads?: number | null;
  preview_only?: boolean;
  mode?: ShareMode;
}

export interface ShareIntent {
  id: string;
  url: string;
  expires_at: string;
}

export interface WopiEditorUrl {
  url: string;
  access_token: string;
  [key: string]: unknown;
}

export interface RtTicket {
  ticket: string;
  expires_in_seconds: number;
  subprotocol: string;
}
