# AGENTS.md — Frontend (React 19 + Vite)

Complements the repo-root `AGENTS.md`. Not shipped — Vite copies only `public/`.

## What this is

A React 19 + TypeScript SPA (Vite 6, React Router 7) that Vite builds to
`../static-dist/`, which the Go server (`internal/server/spa.go`) serves. It
replaces the retired SvelteKit app. Stack: `@astryxdesign/core` components,
`motion` for spring transitions, `lucide-react` icons, plain CSS (BEM).

```bash
npm ci                 # install (lockfile is what the Dockerfile uses)
npm run dev            # Vite on :5173, proxies /api /wopi /ready /themes to :8086
npm run typecheck      # tsc --noEmit
npm run test           # vitest run
npm run build          # -> ../static-dist (index.html, assets/, locales/)
```

## Layout

- `src/api/` — the only place that talks to the Go 1.26 backend. `client.ts`
  (`request`, `ApiError`, CSRF), one module per area (`auth`, `drives`,
  `folders`, `files`, `library`, `uploads`, `archives`, `sharing`, `history`,
  `team`, `wopi`, `realtime`). `types.ts` mirrors the Go JSON contracts.
- `src/i18n/` — zh/en only. Strings live in `public/locales/{zh,en}.json`
  (served verbatim; `LocaleCodes()` in Go reads that directory). Bundled copies
  are imported so the first paint never shows a missing key.
- `src/state/` — tiny `useSyncExternalStore` stores (`session`, `drives`, `theme`).
- `src/shell/` — the Baidu dual-rail shell (68px icon rail + 204px category rail).
- `src/pages/` — route pages. `src/components/` — shared widgets.
- `src/lib/` — pure helpers (`ui.ts` motion springs + formatting, `forms.ts`).

## Rules that keep this codebase honest

- **Only two locales.** Never add a third `public/locales/*.json`; the Go
  server publishes whatever is in that directory and the product is zh/en.
- **CSRF is automatic.** `request()` reads `oxicloud_csrf` and attaches
  `X-CSRF-Token` on POST/PUT/PATCH/DELETE. Do not hand-roll `fetch('/api…')`;
  add a function to the relevant `src/api/*` module instead.
- **WOPI is gated.** Every `src/api/wopi.ts` call takes the boot config and
  refuses before touching the network when `features.wopi !== true`.
- **Upload parts go through `memoryBackedPart`.** WebKit's XHR backend sends
  the wrong bytes for disk-backed `File.slice()` blobs at index ≥ 1. Never
  pass a raw `file.slice()` to a part PUT.
- **`POST …/complete` has no body.** The Go handler rejects `Content-Length > 0`.
- **SPA routes are an allowlist in Go.** `spaRoute()` in `internal/server/spa.go`
  decides which paths fall back to `index.html`; a new top-level route needs a
  matching entry there or a hard reload 404s.
- **`data-testid` contracts** (`login-username-input`, `login-password-input`,
  `login-submit-btn`, …) are consumed by `tests/compat/`. Rename none of them.
- **CSS**: BEM classes, every colour through a `var(--*)` token (defined in
  `src/styles/globals.css`), respect `prefers-reduced-motion` and
  `prefers-reduced-transparency`.
- **No `any`**, no stray `console.log`, no raw colours, no new runtime deps
  without discussion.
- **Regression pins**: a fix ships with the test that would have caught it, in
  the same PR, at the lowest layer that would have failed (see root `AGENTS.md`).

## Astryx usage

Import per component (`@astryxdesign/core/Button`) to keep the bundle split.
`Button` requires `label`; `TextInput` is controlled with
`onChange(value, event)`; `data-*` props reach the DOM element.
