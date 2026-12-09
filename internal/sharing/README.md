# Browser public-link integration

`core.Store.Sharing()` provides the owner catalog and the visitor-aware transfer
catalog. Register `postgres/sharing.Schema` from `001_public_links.sql` in the
next shared schema version after the archive, team and operation tables.
Keep the public capability disabled until the schema and all routes below are
installed. Drive policy writes take the exclusive `oxi_go.policy_fence` used
by team and tree changes. The schema preserves independent count and limit
columns. A legacy importer must retain both values and verify password hashes
and migrated-link behavior before enabling public traffic.

## Browser routing

- `Browser.RegisterOwner` serves the existing `/api/shares` list, create,
  read, update and revoke endpoints with the ordinary cookie auth and CSRF
  callback. Creation requires a current editor or owner grant. A link remains
  subject to its issuer's current eligibility, the original drive and that
  drive's current public-link policy. The issuer may revoke an unusable link.
- `Browser.RegisterPublic` serves token redemption, password verification and
  intent minting. Use a stable, deployment-specific 32-byte signing key and
  secure cookies outside loopback HTTP. Attach the existing public HTTP rate
  limits. Scope mutations to same-origin browser requests. Set a
  `Referrer-Policy: no-referrer` on the public SPA and on delivery responses.
- The `oxi_shares` cookie holds a signed ring of up to ten link entries. The
  per-browser link session ages independently of other entries. On ordinary
  resource requests `?share=<link UUID>` selects an unlocked entry. Unscoped
  visitors with one live ring entry can use older resource URLs. With multiple
  entries the SPA must send the selection on metadata, listing, preview, each
  thumbnail, original and every archive request. Signed-in routes outside a
  link keep ordinary user authority. A failed explicit share selection must
  not fall back to user authority.
- Use `SharingCatalog.PublicMetadata` and `PublicListing` for the public
  metadata and folder resources branches. Use R3P's
  `RepresentationHandler(browser.Visitor, pgdownload.Originals(pool, core.SharePreviewCatalog{SharingCatalog: catalog}))`
  for preview and thumbnail branches. The same live tree and issuer policy
  gate precedes the immutable version pin. Preview-only links permit supported
  media representations and deny attachment and archive delivery. Inline
  previews still expose the bytes needed to render the representation.
- Use `catalog.Archives()` for the single archive queue and worker. It enables
  current source checks in status, replay and delivery, including ready
  products. Configure `pgdownload.Originals(pool, catalog)` and
  `ShareDelivery{Catalog: catalog, Jobs: jobs}.Admit` on the download service.
  Allow `sharing.VisitorKind` only on the explicitly admitted routes. The
  visitor's `UserID` is a per-link session ID used as the queue namespace.
  It is never a user account and must never reach account or upload handlers.
- Carry `?share=` on archive status and returned content URLs. Preserve the
  stock visitor's `/api/files/{id}?share=…` attachment URL by directing the
  public non-metadata branch to the original handler. Connect the folder ZIP
  affordance to archive create, poll and native download using the selected
  link. If serving the existing direct folder download route, resolve it
  through the same queue and current policy guard.
- Invoke `sharing.BindIntent` on native delivery requests and
  `ShareDelivery.CheckIntent` with the selected visitor and requested target
  before calling the transfer handlers. Schedule `Links.PruneExpired` alongside background
  cleanup. The maintenance batch removes expired retry state while retaining
  link counters and operation history.

## Logical download admission

`POST /api/s/{token}/downloads` accepts exactly one of `file_id` and
`archive_id`, with a UUID in `idempotency_key` or `Idempotency-Key`. The
credential is the matching unlocked ring entry. The response
`{id, url, expires_at}` contains a server-generated intent ID in the
same-origin native URL. Minting or replaying this request uses no download
allowance. A client key reused for a different target or representation fails.

The transfer handler opens the pinned bytes, verifies the request's
preconditions, and calls admission only for a selected GET 200 or 206. The
admission transaction rechecks the exact live visit, link, target and
current original permission, including every archive source. It binds a file
to its immutable version and an archive to the job and artifact digest.
The first admission under that intent increments the applicable count and
appends one download operation. A retry of the same binding reuses that
admission, including after the cap is reached. A request with a stale or
mismatched binding cannot start a new delivery. Without an intent every
qualifying visitor GET is an independent delivery, including a valid Range.
HEAD, a matching 304, preview, an unsatisfiable range and denied admission
do not consume a slot.

For the private A0 handoff, use the same native URL mechanism with a separate
signed-in mint route. Resolve ordinary cookie auth and CSRF at minting, then
persist a server-generated UUID keyed for replay by the exact account,
session and client UUID. Bind it to file plus version or job plus artifact
digest. The download admission callback must lock the live private session,
rerun the ordinary file or archive source gates, and record
`download_started` with the server-generated UUID exactly once. Private
URLs without an intent continue through the existing admission behavior.
