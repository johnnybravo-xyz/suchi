# Changelog

Notable user-visible changes to Suchi are recorded here.

## [Unreleased]

**Upgrade:** This release upgrades schema 7 to 8. Before starting it, back up
the database, blobs, `.decrypt-key` and configuration together. To roll back,
restore that backup with the previous binary. Do not point an older binary at
the upgraded database.

### Added

- Choose **Vision OCR** during Rescan for difficult scans and photos. It
  stays off by default and requires image consent even for local models.
  In **Processing > OCR**, allow sending page images to the shared AI model.
  Compare proposed replacements before accepting. Optionally try Vision on
  new imports when local OCR finds no text.
  Setup identifies hosted providers and explains automatic uploads from
  watched folders and mail attachments.
- Pair Companion with a self-signed or private-CA HTTPS server using
  `MOBILE_PAIRING_CERT_SHA256`. Requires a Companion build that supports
  pinned pairing links.
- Choose which recurring views to compare and bookmark the selection.
  Start the year in any month for a checklist or comparison.
- Give slow local models more time with `LLM_TIMEOUT` (default `60s`).

### Changed

- **Browse** beside **Index** is available to everyone. It shows only documents
  you can already read. Remove `browse_folders` from user-management API requests.
- **Breaking (MCP):** Use `get_recurring_view` instead of `get_view_coverage`
  and `recurring` instead of `coverage` in MCP View parameters. `start_month`
  defaults to January. The REST API is unchanged for recurring Views.
- Recurring checklists open the current saved cycle by default. Comparison
  filters preserve the selection. Links from MCP use the requested months.
- Pinned mobile pairing links show the certificate fingerprint to verify.
- Failed Vision transcriptions no longer retry automatically. Ineligible
  selections stay selected, and failed settings reads no longer silently
  start ordinary OCR. Vision OCR is unavailable in demo mode.
- **Classification** comes first under **Processing**. Manage the shared
  model there. New archives start with **AI filing suggestions** off;
  upgrades retain the previous setting. Enable filing separately from chat,
  automation questions or Vision OCR. Find **Backups**
  under **Advanced** and **Automations** in the main sidebar.
- In Views, **New recurring view** is at the top right of Recurring Documents.
  **Compare all** is below the list.

### Fixed

- Approving one suggested tag no longer cancels the other tag suggestions on
  the same document.
- **Extract dates** explains when AI filing suggestions are off instead of
  starting a rescan. Open documents show newly accepted dates as processing
  finishes without interrupting edits.
- Recurring document trackers keep showing completed months across New Year
  instead of starting over in January.
- First-time setup and sign-in over HTTP on a LAN no longer fail with
  “cross-site request refused” when opened at the server's own address.
- The profile language picker lists all bundled languages by their own names
  alongside translated names. Missing messages fall back to English, and a
  failed language download no longer interrupts sign-in. Common account errors
  use the selected language without hiding specific permission requirements.

## [0.8.0] - 2026-12-21

**Before upgrading:** [Back up the whole archive and test a restore](https://docs.suchi.page/backup-restore#upgrade-and-rollback).
No database migration is needed from v0.7.0. Both releases use schema 7.
If you use MCP, script `suchi rescan` or have bookmarked recurring Views,
review the **Breaking** changes below.

### Added

- Create and verify full offline backups with `suchi backup`. Restore into a
  new directory, resume interrupted transfers, or run a private clone drill.
  `suchi doctor --verify-restore` checks the result before startup. Preview
  age-based retention with `suchi backup prune --older-than 7d`.
- API clients can look up a single approval (`include=approvals&task_id=…`)
  or one of their own share links (`link_id=…`) without paging through history.
- `suchi doctor --check-rendered` reports dangling filing links.
  Stop the server and use `--repair-rendered` to repair verified links.
  Links without a proven owner are left for review.
- **Connect an AI assistant** in **Settings → API tokens** creates a
  ready-to-copy MCP configuration. It starts with read-only access and
  shows which filing system the assistant can use.
- `suchi mcp --check` shows the filing system and available tools without
  reading documents. Query errors point to the filter and byte position
  when known, without repeating search terms.
- MCP clients can page through search results, open signed-in links to
  documents and Views, and check accepted Calendar dates with `list_document_dates`.
  The assistant reports how many dates it skipped because their source changed.
- With **Read & write**, an assistant can use `edit_document_metadata` to
  rename or file a document, set its primary sender, or add or remove a tag.
  You confirm one change at a time.
- In **Automations**, use **Test rule** to see which recent documents match
  before saving. No actions run and no documents change.
- MCP clients can inspect rules and, after confirmation, save a disabled
  automation. The review link opens the new rule or its existing equivalent.
  **Automation drafts** tokens don't grant document access unless you opt
  into document reads to test rules.
- In **Documents**, choose **Small**, **Medium** or **Large** beside **Grid**
  to change the thumbnail size. Your browser remembers the choice.
- Click a thumbnail or press **Space** in Documents or Inbox to preview a
  document. Use the left and right arrows to browse without leaving the page.
  In Quick Look and document details, a bar above the thumbnail fills when
  the full preview opens. Confidential and restricted documents stay hidden
  until revealed.
- Build Suchi without Bun using `suchi-v0.8.0-ui.tar.gz` and
  `make build-prebuilt`. The archive is included in the signed `SHA256SUMS`.

### Changed

- **Breaking:** Outside loopback, `suchi mcp --http` requires a separate
  `SUCHI_MCP_LISTEN_TOKEN`. Use a random secret of at least 32 bytes and
  send it as a bearer token. Local stdio clients need no change.
- **Breaking:** MCP clients need form support and **Read & write** to resolve
  approvals, change custom fields or create or revoke links. Each confirmation
  works once, for five minutes. `list_share_links` omits recipient URLs.
- **Breaking:** MCP search omits excerpts unless `include_snippets` is true.
  `get_document` returns metadata by default; request `preview` or `full`
  for text. Replace `list_inbox` with `list_approvals` or `list_jobs`.
  For the document Inbox, search for `is:inbox`.
- **Breaking:** Replace `?coverage=` with `?recurring=` in bookmarks for
  recurring checklists and comparisons.
- **Breaking:** `suchi rescan` requires a filter or `--all`. The preview and
  queued jobs use the same random sample. `suchi refile` rejects negative
  owner IDs and stray arguments, and exits nonzero on partial failure.
- Long documents open without downloading all their extracted text. Search
  still opens the matching passage. **Versions** and **Linked documents** show
  counts before you open their lists.
- **Undo** appears as soon as a move to Trash succeeds, even if you've
  already changed screens in the same filing system.
- Once a filing is confirmed, you can work on the next Inbox document without
  waiting for the list to reload. Filing suggestions on the current page no
  longer disappear behind unrelated decisions in a busy Approvals queue.
- You can review suggestions while dates and processing issues load. Quick Look
  opens immediately, and adding a file no longer rechecks every earlier upload.
- Paired apps can show the name of the filing tree for their system, such as
  Household, separately from the archive name.
- **Views** shows recurring documents above saved searches. Each strip marks
  matches in blue and finished months to check in amber. Choose **Show all**
  to see every tracker or **Compare all** to compare monthly counts. The
  calendar beside a saved search checks it without changing the view.
- Open the stacked layers beside **Upload** to see the document queue, even
  when it's idle. The button shows **Processing** in blue and **Paused** or
  **Mail error** in amber. Mailbox failures are highlighted inside the queue.

### Fixed

- **Settings** keeps profile edits when you upload a photo and model drafts
  when saving fails. Language changes work without a display name. Names
  in any script have the same 120-character limit.
- The standard image can read Outlook MSG files even when built from a
  checkout with owner-only permissions.
- Watched folders now skip other filesystems on illumos and the BSDs.
  On Unix, a sidecar on another device also keeps its document out of intake.
- **Watched folders** follows the selected filing system. Saving a model
  no longer overwrites independently edited matching thresholds.
- **Trash** lets you browse and restore documents beyond the first 50.
  If it can't load, you can retry instead of seeing an empty list.
- **Recent** updates when you rename an open document or make it confidential.
  API responses now default to `no-store` without disabling thumbnail revalidation.
- Dashboard and Inbox totals match Documents, even when a file has several
  versions. Older versions still appear in the queue while processing.
  The Trash badge counts the documents listed in your Trash.
- **Coming up** counts deadlines even when many unrelated dates come first.
  Calendar and Views can open shared views beyond the first page. Dates
  without a known day no longer highlight an exact day on the same document.
- Search returns to the last available page when results shrink. Excluding
  an archive serial number no longer hides documents without a number.
  The **Created** date filters now say which date they use.
- Long uploads keep archive counts up to date. Dismissed processing issues
  stay dismissed when a refresh is in progress.
- **Copy text** and **Create & copy** start copying on the click in browsers
  that require it, even when the text or link is still loading.
- Automation reviews show actions in execution order and flag empty tag
  selections. Large rule lists no longer link to duplicate pages.
- Exact tag and sender names come first in filter suggestions. MCP edits
  stay bound to the field you confirmed and show the linked document's title.
- Full backups verify connected ChatGPT accounts as well as model API keys.
  Restore checks each blob as it copies it, without requiring hard links.
- On Windows, Suchi and `suchi doctor` open archives on drive-letter paths.
  Snapshots and database adoption no longer try to flush directories.
  Building from a Windows checkout preserves the database schema fingerprint.
- Backup retention and backup-age checks ignore symlinks and other files
  that aren't regular snapshots.
- Stopping the server no longer costs an interrupted job a retry. A later
  handler cannot turn a permanent failure into a retry. Administrators can
  open processing issues even when the queue breakdown fails to load.

## [0.7.0] - 2026-12-14

**Before upgrading:** Back up the complete data directory. On first startup,
Suchi migrates the database to schema 7 for paired folders and processing
pauses. To roll back, restore the pre-upgrade data directory before starting
the previous version. See [Backup and restore](https://docs.suchi.page/backup-restore).

### Added

- MCP clients can check for missing months without saving anything, look
  up senders and tags, and reuse existing Views. Saving a new private View
  requires a write token and confirmation in the client.
- **Browse** beside **Index** opens the numbered filing tree as folders.
  It starts off for everyone, including administrators. Enabling it for a
  person does not change which documents they can read.
- A walkthrough in **People** helps administrators share individual documents
  with family or a team using signed-in accounts.
- Open **Processing** beside the search box to see progress by source, review
  suggestions together or find locked documents. Administrators can pause
  reading and classification in one filing system without stopping uploads.
  Mailbox failures and document issues share one **Needs attention** button.
  Choose the mailbox warning to see the provider error.
- **Rescan** starts immediately with one OCR language. When several are
  configured and available, choose languages for this run without changing
  the archive's settings.
- Open a passage from Search in context or find text inside a document. Step
  through the matches without leaving the document.
- **Views > Create a missing-document view** saves a monthly check by document
  type, sender and date range. Administrators can create tags and correspondents
  in the View before any documents arrive. See undated matches separately.
  Use `sender:` in Search to exclude documents where the person was only a recipient.
- In **Add to calendar**, choose a reminder on the day, up to 90 days
  beforehand, or none. Calendar and document details use the same options.
- **OCR and backups** lists local language packs, flags missing selections and
  lets administrators choose languages by name. It also accepts model codes
  such as `chi_sim` and shows which preferences the server controls.
- Suchi Companion can import a whole folder from the phone. The server's
  handshake now advertises the formats it ingests, and the new
  `POST /api/documents/hash-lookup` route reports which files you already have,
  so rescans upload only new files and never restore trashed ones.
- **Settings > My account > Watched folders** shows the server's watched
  folder and every folder your paired apps import from in one list.
  Disconnecting an app, or signing out in it, removes its folders.

### Changed

- Dialog buttons now align at the end of the row, with **Cancel** before
  the main action on both desktop and phones.
- **Refile** and **File under** open a searchable picker beside the document
  or at the bottom of the screen on phones.
- Disabling an account now ends its sessions and revokes API tokens, mobile
  pairings and share links across filing systems. Re-enabling does not restore
  them. Role, status, membership and document access changes now require an
  audit record.
- Hosted model endpoints require HTTPS as well as consent. Startup and
  `suchi doctor` distinguish configured destinations from on-demand sign-in
  and catalog requests.
- The example Compose deployment limits memory, processes and temporary
  storage. See [Docker Compose](docs/getting-started.mdx#docker-compose) for sizing.
- Choose document languages by name or code. Search can now show all documents
  in a language without search terms, including older records with equivalent
  codes such as `hi` and `hin`.
- Search waits for text composition to finish. Document titles, filenames,
  notes and excerpts follow their own reading direction. Tag pills show names
  instead of slugs, and dates and numbers use your browser's regional formats.
- Opening the web app or following a bookmark takes fewer round trips before
  the first screen appears.
- Archive configuration loads editors only when opened. Status badges and
  connected apps no longer wait for unrelated settings. Applying a first
  filing tree leaves the confirmation in view when the setup reminder clears.
  Administrators can jump to a settings section by name from the top search box.
- Document previews start sooner. History and links load as their tabs come
  into view, and the access list loads only when opened. Documents and Inbox
  skip image requests for files without thumbnails.
- Documents and Search keep the previous rows visible but inactive when you
  change filters. Back reuses filter choices. Tag and filing changes appear
  while saving and revert if refused.
- Find filing categories by name or code in Inbox and Documents. Refreshing
  a list keeps rows in place, and document previews start before related tabs.
- Navigation starts loading screen code on hover or focus. Late search
  results no longer move the keyboard selection to another command or document.
- Press **F** to file the highlighted document. Step through results from
  detail, then return to the same page and selection. Filing confirmations,
  keyboard focus and mobile settings are easier to see.
- The built-in web server sends compressed scripts and styles to browsers
  that accept gzip, without requiring a reverse proxy.

### Fixed

- Failed sign-out hides the archive and offers a retry instead of showing the
  sign-in form while a session may still be active.
- Startup no longer generates a replacement key when sealed credentials exist.
  `suchi doctor` checks key permissions and warns when audit pruning is paused.
- PDF previews no longer appear blank in Safari on macOS because of the
  preview sandbox ([#12](https://github.com/johnnybravo-xyz/suchi/issues/12)).
- The MCP approval tool now confirms a recorded decision instead of reporting
  an error when the API returns `204 No Content`
  ([#13](https://github.com/johnnybravo-xyz/suchi/pull/13)).
- Invalid rescan proposals no longer prevent Approvals or dashboard counts
  from loading. Only Suchi can start a rescan proposal. Thanks to
  [David Licea (@darklabs9)](https://github.com/darklabs9) for finding the
  issue and proposing a fix.

## [0.6.0] - 2026-11-27

### Added

- Mailboxes can now leave unwanted messages untouched with one optional
  **Never import** gate over sender, recipient, subject, or attachment name.
  Exclusions always win over import rules, and **Preview** reports accepted,
  excluded, and unmatched messages separately before saving.

### Changed

- The pre-v1 mailbox preview response now names import decisions explicitly:
  `accepted` and `accepted_samples` replace `matched` and `samples`, while
  `excluded` and `excluded_samples` report messages rejected by **Never
  import**.

### Fixed

- Mailbox policy previews now choose the 25 highest unchecked UIDs even when an
  IMAP server returns search results out of order.

- High-resolution ASN feeder scans now give the optional QR fallback 30 seconds
  per page instead of 5, avoid its unused D-Bus connection, and report
  privacy-safe timeout or exit diagnostics.

## [0.5.0] - 2026-11-20

### Added

- Document Detail now groups a retained email with its attachment documents
  under a read-only **Email attachments** section in **Linked documents**.
  Opening an attachment shows its parent email and visible siblings without
  creating or exposing editable custom-field links. The public demo's Northstar
  tour points visitors from the reminder email to this family.

- OCR engines can be listed in fallback order, including an optional fixed-contract
  HTTP service compatible with Docling's synchronous response. Stock `auto`
  remains local; remote endpoints require HTTPS and explicit extraction-egress
  acknowledgement. Suchi keeps later successful text, preserves retryable job
  failures when no engine succeeds, and delays OCRmyPDF archive storage until
  the chain chooses its final result.

- Document Detail shows **No text was extracted** when processing stored no
  text, with the missing or failing tool and its error under **Technical
  details**. Previously such documents matched only by title with no sign why.
  Existing documents show it after a rescan.
- Document Detail now has a **Rescan** action that re-runs processing for the
  open document and remains disabled while that document is already processing.
  It is hidden while the document still needs its password.

### Changed

- Trash lists documents by deletion deadline, soonest first, so the next
  ones to be permanently deleted are at the top. It previously listed the most
  recently trashed first.
- Calendar links its month grid and agenda like Approvals: hovering or
  focusing a date tints its partner in the other pane, and the agenda scrolls
  to a hovered chip's entry.
- OCR skips configured languages whose Tesseract data is not installed and
  logs `post-ingest.ocr.languages_missing`, instead of failing the whole run.
  `OCR_LANGUAGES=fra,eng` without the French pack previously left scanned
  documents with no text at all.
- Content and OCR processing revisions advance to 3 for ordered extraction
  fallback and missing-language recovery. Existing documents are selected by
  `suchi rescan --stale content` or `--stale ocr`, but Suchi does not show a
  blanket reminder because successfully processed archives need no rescan.
- The Solo and Household filing trees add **Travel** (17) under their
  administration lane for tickets, boarding passes, itineraries, bookings and
  trip receipts. Existing archives get it when an administrator applies the
  tree again.
- Manual release runs now default to validating the signed tag without
  publishing. Suchi's release key signs the v0.5.0 checksums and image digests.
- Reviewed release dependency pins advance to Bun 1.4.4, AnyDoc 0.2.4,
  Playwright 1.65.0, Svelte 5.57.3, and Vite 8.3.7.
- Document Detail keeps the first three dates of a longer schedule on the card
  and lists the rest under **Later dates** in **More**, whose label counts them.
- Startup and `suchi doctor` warn when accounts other than `DATA_DIR`'s owner
  and group can reach it. Container images create `/data` as 0750, and the
  systemd template has systemd create `/var/lib/suchi` as 0750.
- **Breaking:** TOML is now the default taxonomy format in the web app, API,
  CLI export and format-omitting parser calls. API and CLI callers that relied
  on an omitted format meaning HuML must now pass it: `"format": "huml"` on
  import, `?format=huml` on export, or `suchi taxonomy export --format huml`.
  HuML remains a first-class option everywhere a taxonomy format can be
  selected or supplied.
- The Dashboard's **Recently added** list shows seven documents and omits the
  year for dates in the current year. **Coming up** shows the next three dates
  and counts every date due in the next 30 days in its heading, and says
  **Nothing in the next 30 days.** instead of disappearing when none are due.

### Fixed

- Mailbox failures now remain visible in the top bar outside configuration and
  show their full provider error in the mailbox list. A successful connection
  test clears its stale connection or login error immediately without changing
  the last successful sync or hiding newer polling failures.
- `suchi doctor` runs beside a live server. When another process holds the
  archive lock, it reads the database read-only instead of failing with
  `archive_in_use`; `--quarantine-corrupt` still requires the server stopped.
- `PDF_MAX_CONTENT_BYTES` now also caps text from the `ocrmypdf` OCR engine,
  which previously always used 8 MiB.
- Filing tree setup no longer marks **Solo** or another ready-made tree as
  selected after a custom import, including imports that reuse a built-in ID.
  The live custom tree remains visible in **Current tree**.

- Enabling two-factor authentication now closes every password-only path to a
  new credential. Sign-in, the `/login` form, and token exchange recheck
  enrollment when they commit, so an exchange in flight during enablement
  cannot create a session or API token. Enablement also invalidates the user's
  pending mobile pairing code, and token or pairing creation from a browser
  session that enablement revoked now fails with 401.

- Watched files skipped for exceeding `BODY_LIMIT` are now reconsidered after
  Suchi restarts with a raised or disabled limit. Unchanged files recover
  without touching the source, while still-oversized and already ingested files
  remain checkpointed.

- Metadata edits now keep update automations and rendered folders aligned. Bulk
  correspondent, folder-layout, filing-category, sensitivity, and tag edits run
  `document_updated` rules once per authorized document after commit.
  Path-affecting API, automation, taxonomy, and filing-tree changes queue the
  rendered-folder move with the state change. Duplicate IDs do not rerun rules,
  failures do not stop later documents, and disconnects do not skip committed
  work. Unchanged replays and Trash edits add no render job; restoring a
  document re-renders it.

- Undoing a refile from Document Detail now restores the document that was
  originally changed, even after navigating away during the Undo window, and
  shows the restored category when that document is open again. A failed label
  refresh no longer reports a successful refile as failed, and late
  access-dialog results no longer land on the next document.

- Completed background handlers no longer leave jobs stuck in `running` when
  SQLite briefly rejects the final done, retry, or dead-letter update. The
  dispatcher retries that write for a short time without running the handler
  again, and saves results from handlers that finish during shutdown. If the
  write keeps failing, the queue moves on and the job runs again after the next
  restart.

- Numeric date evidence now preserves unambiguous component order. A quote
  that starts with a four-digit year (such as `2026-03-04`, `2026–03–04`, or
  `2026 03 04`), or a year-first date with Chinese, Japanese, or Korean markers
  (such as `2026年3月4日`), can no longer ground a normalized date with its
  month and day swapped.
  Ambiguous locale dates such as `02/01/2006` remain accepted either way.

- Rendered folder paths now belong to the document that holds them, not to
  whoever shares the same bytes. A colliding custom layout is refused without
  blocking the owner. Paths that differ only by letter case or accent encoding
  count as the same path, a trashed document keeps its path until it is
  purged, and purging never removes another document's link.

- Title rules containing `{{title}}` apply once to an automatic title, then use
  title ownership to prevent retry, Refile, rescan, or later edits from stacking
  the generated text. **Unpin** makes the retained title eligible again.
  Placeholders expand in one pass, so placeholder-like text in a substituted
  value stays literal. Fixed and metadata-only rules can still refresh
  rule-owned titles.

- Opening a trashed document after a live document now clears the prior
  document's accepted dates before the read-only Trash view renders, including
  its calendar export action. Moving to another document also clears a person
  or access level picked but not added in the access dialog.

- The Dashboard's **Recently added** list sorts and dates documents by when
  Suchi added them. An emailed attachment or imported file with an older
  upstream date no longer sinks below newer uploads. Document lists accept
  `ordering=added_at` and `-added_at`, and each row carries `added_at`.
- Pasting a TOML or HuML taxonomy now selects the matching parser from its
  required `format` header. The file picker is now an explicit upload button,
  and **File format** stays on one line.
- Watched-folder reload failures now log their underlying runtime error and tell
  administrators when the Suchi process cannot read the selected server
  directory. Failed changes still restore the previous settings.
- Deterministic watched-folder sidecar errors now retry hourly instead of
  retrying and logging every five minutes. Sidecar changes and custom-field
  definition changes retry affected intake at once, without partially applying
  or silently dropping metadata. Transient failures keep the five-minute retry.

## [0.4.1] - 2026-10-24

### Fixed

- Demo corpus compatibility now follows `manifest.schema_version`, independent
  of the corpus content release. `suchi demo` requires one explicit local
  archive, extracted directory, or URL and no longer embeds a private release
  URL or checksum.

## [0.4.0] - 2026-10-23

### Added

- Two-factor sign-in for local-password accounts: authenticator codes with
  one-time recovery codes, which can be regenerated or turned off. Browser
  sign-in, API-token exchange and sign-in email changes ask for the second
  factor. Wrong codes back off from 30 seconds to an hour and lock after 100 in
  a row, six-digit codes submit on their own, and Security warns when recovery
  codes run low. Administrators can reset another user's factor after
  reauthenticating; host operators can run `suchi auth reset-two-factor` with
  the server stopped.
- Native archive serial numbers. Suchi can assign them from QR labels, split a
  feeder scan into one document per label, and keep the number across
  replacement versions, filesystem sidecars and manifest-v3 takeouts. Edit it on
  Document Detail and search it with `asn:`. Administrators set ASN mode, QR
  prefix and scan-analysis DPI live under **Advanced > Scan processing**;
  deployment-managed values are read-only. A rejected scan is explained on its
  Upload row with the page and number, naming the document that already holds
  the number when the uploader can open it. Demo corpus manifests can set
  `archive_serial_number`.
- Document dates you can act on. The Dashboard's **Coming up** card lists
  accepted due, expiry and renewal dates for the next 30 days. Document Detail
  lists a document's accepted dates with how far away they are and **Add to
  calendar**. Exported `.ics` events remind a day before a due date and a week
  before an expiry or renewal.
- Faster everyday work:
  - Inbox rows offer a pending filing suggestion as a one-click button beside
    **File under…**, applying the same decision as Approvals.
  - Filing, refiling and moving to Trash can be undone from a notice in the top
    bar, or with **⌘ Z** / **Ctrl Z**. Notices replace the dark toast at the
    bottom of the screen and no longer cover the page.
  - The **⌘ K** / **Ctrl K** menu finds documents and saved views as you type,
    lists recently opened documents, and adds **New view**, **Pair a phone**,
    **Add a mailbox** and **Keyboard shortcuts** commands. **?** shows the
    shortcuts anywhere outside a text field.
  - Search offers two example rich queries before the first search, and the
    empty archive's getting-started card links to watched folders, mailboxes
    and phone pairing.
- Processing you can follow. A **Processing N of M** marker in the top bar shows
  how far the current run has got; selecting it lists those documents with the
  new `is:processing` query term, and the list refreshes as each one finishes.
  An open document that is still processing says so and refreshes when it
  finishes. Upload re-checks its rows only when that status reports finished
  work, replacing its own 2.5-second polling and "checks paused" state.
  Processing issues name their documents, offer **Retry all**, and open
  directly from the Dashboard's **Failed jobs** card.
- The MCP adapter can list custom fields and set or clear a document's values,
  so an agent can record an odometer reading or link a service invoice to its
  purchase invoice. Writes use the existing checks for type, permission, Trash,
  self-links and version history.
- API additions: `/api/stats/` returns `processing_reading` and
  `processing_classifying`; document details report `processing`; job rows in
  `/api/tasks/` carry `doc_title`; filing, correspondent and tag suggestions
  carry `proposed_id`; search hits carry `jd_category_code`; and
  `sources[].client` reports `companion_app` for Suchi Companion uploads.

### Changed

- **Breaking:** filing addresses now identify categories with exactly two
  components. Introduced filing systems use `SYS.AC` (for example `S01.21`)
  instead of `SYS.AC.documentID`; the original single archive has no address
  and shows the category code (`21`). The resolver rejects former
  three-component values and returns `jd_category_id`; Search and the ⌘ K menu
  open the filtered Documents view, or search the text when no such category
  exists. `jd_address` and native-export values can repeat across documents,
  while numeric IDs and URLs remain exact identity and default filenames keep an
  independent `__<documentID>` suffix. API version 1, Companion v1, takeout
  manifest 3, sidecar format 1 and private `suchi-taxonomy/v1` are unchanged.
  This clean cutover provides no parser alias, schema, cached-receipt or
  template rewrite, rendered-output sweep, fallback or maintenance command for
  prior multi-system projections.
- Filing chips: Dashboard, Documents, Search and Trash rows show the address (or
  category code) and ASN as aligned blue chips that deepen on row hover or
  keyboard focus. Document cards pair it with the category name, a
  single-category Documents view or the Inbox leaves it out, and Document Detail
  shows it beside the title instead of a read-only toolbar field with a copy
  button.
- Approvals use the shared workspace card, with tabs for **All**, **Tags**,
  **Filing**, **Fields**, **Dates**, **Decisions** and, for administrators, a
  right-aligned **Processing issues**. The open tab is kept in the address. Each
  document is one block with its suggestions under the title; added tags read
  **+ _tag_**, and **Approve all** / **Dismiss all** appear only when a document
  has several suggestions. **By suggestion** opens a synchronized sidecar:
  hovering or focusing one side highlights the matching items on the other,
  decided items fade out of both, and each side shows at most 100 entries and
  reports the rest.
- Trash uses the shared workspace card, with the retention note and a counted
  **Empty trash** in its header. Like Documents rows, each row opens its
  document anywhere outside its controls, leads with the prior filing chip and
  ends its metadata with the prior category name. A day countdown turns into an
  amber pill in the final week; **Restore** comes first and permanent deletion
  is a plain action. An empty Trash shows only **Trash is empty.**
- Document Detail:
  - a human-owned title shows **Title pinned** with **Unpin**, replacing the
    lock icon, which now means only password status;
  - one **Original** row groups the file's name, plain format name (PDF, Word,
    Email; the exact type on hover), size and file date, with other names it
    arrived under folded beneath;
  - **Added from** shows one line per source, folding older mailbox folders, and
    labels Suchi Companion uploads **Suchi Companion · name**, recognised by
    the pairing token. Manually created tokens still read as API uploads.
- Email attachments keep their own file name, which consumption-automation
  filename filters match, and use the message's `Date` as their created date so
  filing paths sort by message date. The ingestion time stays the added date
  and is the fallback when `Date` is missing or invalid.
- Saved decryption passwords show their label, last-used date and most recently
  unlocked document in labeled columns; labels open for editing from the pencil
  action.
- Search is faster:
  - common-word searches return about a quarter faster with unchanged results,
    order and scores;
  - one- and two-character Chinese, Japanese, Korean and Thai terms check only
    the documents left by the selected system, filters and permissions;
  - text search counts its matches in the query that ranks them;
  - writing back an unchanged title and text no longer rewrites both search
    indexes, while revision counters still advance.

### Fixed

- Versioned filesystem sidecars validate and restore document sensitivity,
  including sensitivity from native exports. Invalid sensitivity or a later
  metadata failure leaves no partial intake; unversioned sidecars still ignore
  fields outside their original flat shape.
- Files that previously got no text now do:
  - phone HEIC/HEIF photos are wrapped in JPEG-compressed PDF pages before OCR,
    so a 24-megapixel iPhone photo no longer exceeds the 32 MiB conversion cap;
  - PDFs whose header follows a short prefix within the first 1024 bytes, such
    as income-tax e-filing downloads and invoices beginning with a newline, are
    processed as PDFs;
  - select affected photos and PDFs stored earlier and choose **Rescan** to
    extract their text.
- Watched-folder files with a known document extension keep that format even
  when their first lines look like email headers. Bank `.xls` exports beginning
  `Date : ...` were stored as email and indexed nothing; extensionless Maildir
  handoff names are still detected as email.
- One format registry now drives MIME aliases, filename refinement, ingestion
  routing and rendered or downloaded extensions. BMP, DjVu, Outlook, EPUB and
  macro-enabled Office files keep the right extension, and DjVu reaches
  `djvutxt`. Rendered files use the linked file's own extension (`.pdf` for the
  searchable copy, otherwise the original's), so a plain-text upload no longer
  appears as `name__1.pdf`; folder-layout templates that include an extension
  are rejected.
- A second Suchi process against the same archive fails immediately with
  `archive_in_use` instead of running independent writers against one SQLite
  database.
- Document-link writes with a fractional, negative or zero document ID are
  rejected. A fractional ID previously rounded down to a different document, and
  zero removed the link.
- Deleting a folder layout that an automation still assigns is refused, naming
  the rules to change, instead of leaving rules that fail on every new match.
- `suchi gc` removes empty folders left in `rendered/` after documents move. The
  dry run reports them; `--apply` removes only empty folders.
- `suchi export` sidecars carry custom-field values, so a reingested takeout
  keeps typed values such as amounts and dates. Document-link values and
  extraction-managed `invoice_*` fields are left out; the latter are read again
  from the original.
- Query examples filter by imported document type with `tag:"type:invoice"`;
  bare `type:` is not a query filter.

### Security

- Build with Go 1.27.4 to include the standard-library `net/http` fix for a
  `MaxBytesReader` header race that could crash an HTTP/1 server
  (GO-2026-6859), and retain the `crypto/x509` fix that distrusts compromised
  intermediate certificates (GO-2026-6809), which mailbox TLS relies on.

## [0.3.0] - 2026-10-14

### Changed

- Document Detail's metadata card keeps core fields visible and moves custom
  fields and an unset archive serial number behind **More**, which shows how
  many custom fields have values. The Notes tab drops its repeated heading and
  long hints.
- The demo corpus now opens with Japanese, Korean and German documents in the
  dashboard's recent-document pile, with native-script metadata, curated source
  dates, and local Japanese and Korean font fallbacks.
- Extraction-managed e-invoice fields now use readable labels in Document
  Detail, Settings, Views, and Automations while their stable `invoice_*` API
  and storage names remain unchanged. Document Detail keeps its ordinary
  custom-field selector behind **Edit** in the final metadata row and does not
  offer extraction-managed definitions there.
- Document Detail and Documents selection can now assign or clear primary
  correspondents. Documents also filters items with no correspondent relation,
  and **Ask your documents** keeps that scope.
- Document Detail correspondent editing now uses the same searchable
  type-to-select control as tags.
- Model classification now receives bounded existing correspondent and tag names
  and reuses unambiguous catalog entries instead of creating near-duplicates.
  Automation actions also accept correspondent and tag IDs decoded from JSON
  numbers.
- Money values written in local formats (`1.234,56 €`, `€1,234.56`,
  `1'234.50`, `EUR1234.56`) are read as amounts in custom-field writes,
  `field:` queries and imports. Imported money values are now stored as
  numbers instead of text.
- Similar documents and local automatic filing now find neighbours in Chinese,
  Japanese, Korean and Thai documents, which have no spaces between words.
- Suggested dates written in other languages and scripts are no longer
  discarded: month names in 17 languages, CJK and Korean date markers, Japanese
  era years, Buddhist-era years and non-Latin digits now match the extracted
  date.
- Search, Documents, Calendar and Ask your documents also match text inside
  words: German compounds (`Versicherung` finds `Krankenversicherung`) and
  Chinese, Japanese, Korean and Thai text written without spaces. English
  stemming is unchanged. The upgrade builds a second search index, which adds
  storage and some write time; see the search guide.
- Add account-level language preference, locale negotiation, validated deferred
  browser catalogs, localized server-rendered pages, locale-aware formatting and
  plural rules, with English fallback and automatic text direction.
- Upload is now one full-page queue. All selected files appear immediately in
  order with aggregate progress, plain processing states, safe retries and
  persistent completion actions; global drops navigate to the same surface
  instead of opening a second modal.
- Titles renamed or approved by a person are now protected from classifier and
  rule overwrites. A lock explains the protection, and **Let Suchi rename this**
  returns naming to automatic handling without changing the current title.
- Local archive matching now ignores more low-information question and email
  words. Category and correspondent suggestions require broad support, automatic
  application requires three supporting documents, and successful automatic
  applications log their bounded supporter IDs for diagnosis.
- Optional Public links now use a separate share-only listener and required
  expiry, while Network links stay on the normal Suchi address. Link creation
  names that distinction, recommends passwords for sensitive documents, and
  separates active-link controls from paged expired/revoked history. Public
  ingress exposes no application, API, asset, health or metrics routes;
  recipient reads no longer write an unused view counter.
- Document list and grid controls are no longer nested inside document links.
  Filters have accessible names; phones collapse them behind **Filters (n)**
  while keeping active chips and **Clear all** visible. Transient confirmations
  are now announced politely by assistive technology.
- The document-question feature is now **Ask your documents**. Its interface
  names document context, matching text, links, and model confidence directly.
  Failed processing appears as **Processing issues**, with raw job kinds and
  errors kept under **Technical details**.
- Dashboard now advances first-run guidance from filing-tree setup through the
  first upload and filing, review, or processing recovery using live archive
  state while keeping the usual counters and lists visible.
- Dashboard View shortcuts no longer display or request per-view document
  counts. Saved View lists also defer filter choices until editing begins and
  offer three prefilled starters drawn from the active filing tree.
- The top search now shows its platform-appropriate **⌘ K** or **Ctrl K**
  shortcut.
- Calendar now defaults to the current month, offers rolling **30 Days** and
  **2 Weeks** ranges, and keeps its controls, grid, and date feed in one wider
  workspace. Day selection scrolls the feed; automatic dates omit a redundant
  status label. Views and Automations now match Calendar's workspace width.
- Document Detail now shows custom fields only when they have values. Unset
  definitions remain available through one **Add custom field** selector instead
  of filling every document with **Not set** rows.
- Factur-X, ZUGFeRD, and XRechnung invoice fields are now marked as
  extraction-managed definitions, so they cannot be renamed or deleted. Destructive
  actions now use Suchi confirmation dialogs instead of browser popups.
- Watched folders are now strictly read-only and include subfolders by default.
  A bounded polling reconciler avoids per-directory watch descriptors, event
  overflows, symlink escapes and unreliable network-mount notifications.
  `INGEST_FS_RECURSIVE=off` restores top-level-only discovery; durable
  observations skip unchanged files, and failures remain at their source path.

### Removed

- Filing trees no longer install automations, and taxonomy files no longer
  carry category keywords or starter rules. Upgrading deletes the rules earlier
  presets installed; built-in rules you edited were already saved as your own
  copies and stay. Older taxonomy files still import their tree. The
  `--skip-seeds` flag and `skip_seeds`/`include_seeds` request fields are gone.

## [0.2.1] - 2026-10-10

Source tag only: no binaries, images or GitHub release are published for this
version. Installations keep using the v0.2.0 artifacts.

### Changed

- The demo seeds corpus v0.2.1, and its tour adds a third step that traces the
  Northstar agreement's linked documents and its revised quote's version
  history. Demo corpus manifests can declare `previous_version` and named
  `links` by fixture filename.

## [0.2.0] - 2026-10-09

### Upgrade notes

- Document types become ordinary `type:<name>` tags. The schema upgrade
  migrates assignments, ACLs, saved-view filters, automation filters and
  actions, and title/storage templates. Automations whose tag-and-type AND
  predicate cannot be represented are suspended, and pending type-change
  reviews are cancelled.
- The ready-made filing trees are now version 2. Existing archives keep their
  categories until an administrator applies the tree again in
  **Settings > Filing tree**; the preview renames in place and leaves removed
  categories with their documents.
- Production builds generate and embed the web application; compiled frontend
  bundles are no longer stored in the source tree.

### Added

- **Ask the classifier** branches in Automations: up to five Yes/No or
  multiple-choice questions share the existing classifier call and map
  evidence-grounded answers to fixed tags, correspondents, categories or
  custom-field values under the automatic/review-first policy.
- Document versions: linear replacement history with exact historical URLs,
  idempotent uploads and explicit metadata inheritance.
- Typed custom fields end to end: select choices, protected in-use definitions,
  type-aware Document Detail and automation controls, sidecar ingestion, and
  **Linked documents** for exact named links with incoming links listed
  separately.
- Query qualifiers `version:`, `has-field:`, typed `field:` and read-only
  `asn:` across Documents, Search, saved Views, Calendar and Ask your documents.
- Attributed, editable notes on Document Detail.
- **Folder layouts** under Archive configuration > Advanced, with validated
  previews and transactional rerenders.
- Account subscription mode for Classification, starting with OpenAI ChatGPT
  (Codex) via device login, encrypted credentials and an account-backed model
  list. Document egress still requires explicit consent. Experimental.

### Changed

- The ready-made filing trees give each common document one obvious home. Solo
  and Household add **Bank & card statements**, **Education** and
  **Employment**, rename **Loans & credit** to **Loans**, **Taxes** to
  **Income tax** and 14 to **Memberships & associations**, fold **Warranties**
  into **Purchases & warranties**, and widen **Housing** to ownership, leases,
  rent, mortgage agreements, property tax and association charges. Freelance
  and Small business add **Bank & card statements**, rename collections to
  **Client payments** / **Customer payments**, fold Freelance project costs
  into **Expenses**, rename the vendor lane to **Suppliers**, and name the
  compliance and portfolio lanes explicitly. Every category has a one-line
  description, and keywords and starter rules each point to one category.
- The document model sees each category's area, name and description and picks
  the most specific fit.
- Automations and Views share a compact rule list and a sentence-style builder
  with starter patterns, live counts and keyboard reordering.
- Documents gains a **Shared by me** toggle in place of the combined type/share
  selector; approvals and Classification settings are more compact.
- `suchi demo` applies the Household tree before seeding, with demo corpus
  v0.2.0.
- Refresh Go, browser and release-tool dependencies, including HuML 0.3.1.

### Fixed

- `suchi import --auto-jd` no longer files into a retired starter tree's codes
  (tax under Investments, insurance under Taxes). It targets the Solo and
  Household trees and refuses any other tree before writing; imports never
  create a filing tree.
- Account subscriptions: finalized text is read from stream events, active
  destinations appear in egress reports, and model choices and local matching
  options survive disconnects and refreshes.
- Stable-v1 refile repairs rendered links left by pre-v0.1.0 releases.
- Dead-job details and recovery controls stay out of member Approvals.
- Document Detail and settings layout fixes: aligned actions, hidden zero
  badges, a stable preview column and distinct icons.

### Security

- Build with Go 1.27.2 to include the standard-library fixes for HTTP/2 encoder
  races and HTTP/1 connection desynchronization.

## [0.1.0] - 2026-09-28

### Added

- Add a Documents filter for files currently available through an active share
  link created by the signed-in user.
- Add a standalone Filing tree workspace with canonical Solo, Household,
  Freelance, and Small business trees; a five-lane set composer; reviewed
  category mappings with document counts; and in-place preset transitions that
  preserve filing IDs and local rule forks. Solo and Household use four focused
  lanes; all four trees call their money-management lane Money and omit generic
  Banking and broad “records” catch-alls. Purpose-specific names distinguish
  Collections & aging, Briefs & plans, Approvals & sign-off, and Medical billing.
- Add self-service sign-in email changes under **My account**: local users
  reauthenticate with their password, while OIDC users force a provider
  reauthentication. Changes are immediate without confirmation/recovery mail,
  preserve the account's documents and permissions, revoke old browser sessions,
  and rotate the current browser.

### Changed

- Start the stable database epoch from one declarative schema-1 baseline.
  Canonical fingerprints admit beta.1, beta.2, beta.3, and pre-identity schema
  4; each beta archive is snapshotted mode 0600 and adopted atomically through
  compatibility migration 0005. The migration preserves numeric user IDs,
  extension DDL, correspondent revisions and all dependent references while
  adding stable OIDC identity, a development-account marker and retained
  security-audit metadata. It resolves watched-folder ownership to a user ID,
  moves legacy singular correspondents into role-bearing relations, removes
  empty obsolete schema, and prunes successful jobs older than seven days.
  Unknown, partial, prior untagged-0005 and already-adopted old stable
  fingerprints fail before mutation. Operators with an already-adopted
  pre-identity archive must follow the reviewed
  quiescent-backup/manual-0005 path. Existing unbound OIDC accounts require a
  preserved live session for explicit provider binding.
- Keep watched-folder ownership attached to a durable user ID across account
  email changes. Identity changes no longer rewrite or reload watcher settings;
  owner-based folder layouts rerender in the identity transaction.
- Treat all correspondent reads and writes as ordered, role-bearing relations.
  Singular sender edits promote or clear only the sender role, while explicit
  multi-party edits retain recipients, CCs and other relations.
- Hide successful background jobs from default task lists and counts, retain
  explicit completed results for seven days, and prune them in the existing
  dispatcher loop.
- Limit API-token last-use telemetry to one database write per token per hour.

### Fixed

- Bring a completed filing-tree review into view with focus and a brief visual
  cue, and remove the internal preview hash from the review header.
- Preview filing-tree transitions against the categories actually present, so
  archives created with older preset revisions do not submit invalid
  replacement codes.
- Upgrade existing beta.3 archives before querying filing-rule suspension, so
  opening the Filing tree no longer fails with a missing `suspended` column.
- Adopt historical schema-3 archives left by pre-beta mutable baselines, while
  refusing to discard any configured obsolete agent webhooks.
- Keep full-width Documents search above one options row, combine added-date
  bounds behind **Any date**, and separate left-side filters from right-side
  display, refresh and sorting controls. Remove duplicate Trash and tag-catalog
  controls from the list toolbar.
- Display every date picker with stable ISO `yyyy-mm-dd` input, including the
  date portion of mailbox sync timestamps.
- Cancel superseded document-change approvals when metadata changes and during
  the existing approval sweep, so obsolete suggestions leave the review queue.
- Remove repetitive review guidance and score disclaimers from approval cards.
- Return success for every CLI help request, bypass runtime configuration while
  printing help, and enumerate all taxonomy child commands.
- Treat a matching blob installed by a concurrent writer as successful
  deduplication when Windows refuses to replace the destination.
- Support HTTP byte ranges for authenticated and public-share document
  downloads without bypassing their authorization checks.
- Make the restore and AnyDoc ingestion drills run on macOS as well as Linux
  by using the system temporary directory and portable shell utilities.
- Make benchmark threshold mode Linux-only and fail when its required idle RSS
  measurement is missing instead of silently skipping the guardrail.
- Correct container build documentation: pinned base images and verified sources
  bound major inputs, while live distro package repositories prevent a source
  tag from guaranteeing a byte-identical rebuild.
- Report configured, available, and missing Tesseract language packs in
  `suchi doctor`, with operator steps for installing and verifying extra packs.

### Security

- Give every built-in SQLite snapshot an exclusive mode-0600 filename and a
  manifest SHA-256. Guarded restore requires manifest membership, rejects
  traversal and corruption, fsyncs a temporary copy, atomically replaces the
  database, and removes stale WAL sidecars.
- Bind OIDC accounts by verified issuer/subject instead of mutable email.
  Browser callbacks alone can provision an unused verified email; Bearer
  authentication is resolution-only and collisions never merge accounts.
  Purpose-bound signed transactions use PKCE and nonce verification, identity
  changes require a retained audit row, and all browser sessions rotate while
  API/mobile tokens remain valid.
- Reject reserved development/demo identities at every public account boundary,
  durably mark development-seeded administrators, and refuse normal startup
  while an enabled marked or legacy public-credential administrator remains.
- Make capability audit insertion part of the user-update transaction, so an
  audit failure rolls back the capability change and dependent revocations.
- Publish native takeouts atomically with mode-0600 permissions, preserve
  existing destinations unless `--force` is explicit, reject outputs inside
  `DATA_DIR`, require unambiguous owner scope, and fail on missing originals
  unless recovery uses `--allow-incomplete`.
- Upgrade `golang.org/x/crypto` to 0.56.0, which fixes the SSH channel
  deadlock advisories. Record the sole remaining module-only advisory for the
  unimported, unmaintained `openpgp` package.

## [0.1.0-beta.3] - 2026-09-24

### Added

- Add HuML/TOML filing-tree preview, import, merge, and tree-only export. The first
  prefixed import creates permanent A00–Z99 filing systems, memberships,
  `SYS.AC.documentID` addresses, and a recoverable `00.00 archive.huml` index.
- Add the pre-release Companion contract: five-minute single-use pairing, bound
  filing-system identity, compatibility/scopes discovery, idempotent document
  and version uploads, device OCR provenance, split-origin lookup, metadata reads,
  bounded thumbnails, and device revocation.
- Add type-to-select existing tags in document detail and bulk assignment on
  Documents. Admin **Manage tags** links open one searchable Settings catalog,
  with confirmed multi-tag deletion; saved-view editing and password-unlocked
  state also appear in document lists and detail.
- Add explicit application assembly through `distro/app.Run`, independently
  checksummed extension migrations, and an instance-owned automation-action
  registry. Compiled distributions can register native routes and durable
  subscribers before workers or the listener start; unlisted routes remain
  session-only.

### Changed

- Resolve classifier-created `needs-review` when a person edits document
  metadata through PATCH or bulk metadata/tag actions. The removal commits
  with the edit; manual review tags and explicit reassertions remain, while
  Trash, restore and rescan alone do not clear review.
- Upgrade beta.2 archives directly to beta.3/schema 3 after taking a complete
  backup of SQLite, blobs, the credential key, and configuration. Stable v1 will
  accept both beta.2 and beta.3 archives directly; retain the backup and beta.3
  release artifacts until that upgrade is verified.
- Apply high-confidence inferred dates, model metadata, and local archive matches
  by default, with review-first mode available. Suggestions remain bound to
  source and field generations; review and queued application recheck the current
  session, permissions, supporting documents, human edits, and explicit clears.
- Make Archive Configuration the sole administration surface. Selecting a preset,
  importing a tree, or explicitly choosing Blank is the only required archive
  setup step; the Filing tree reminder persists across navigation and reloads,
  while every ordinary setting remains available beforehand.
- Ship all unreleased database work in migration 0003 without changing published
  beta.2 migrations 0001/0002. Fresh and populated schema-2 archives advance to
  schema 3 with preserved IDs, history, credentials, and a one-row
  `final-beta-schema-3` marker. Stable v1 uses a squashed fresh-install baseline
  and guarded compatibility paths so users can upgrade directly from beta.2 or
  beta.3 without installing an intermediate release.
- Define strict offline `suchi-taxonomy/v1`; reject YAML and unsupported fields,
  merge later presets/imports additively, keep refile explicit, and place rendered
  projections under immutable per-system roots. Native takeout v2 remains a
  selected-system export rather than a complete backup.
- Publish versioned images without moving aliases, then promote stable/beta/RC
  aliases only after signing, SBOM collection, and the GitHub release succeed.
  Release runs are serialized, and dispatch verifies that the GitHub annotated
  tag peels to the local commit.
- Make automatic **Processing update** approval reminders a checked-in,
  per-pipeline release policy. New proposal revisions are default-off and fully
  determined by the release tag; existing reminders and explicit rescans remain
  available.
- Reuse verified AnyDoc artifacts and avoid unnecessary thumbnail decoding and
  document-detail reloads.

### Fixed

- Preserve literal SQLite filenames, archive isolation, taxonomy descriptions,
  disabled or forked rules, symbolic filters, filing identity, and existing
  Trash timestamps. Conflicts fail before partial taxonomy or seed changes.
- Recover owned rendered links after archive changes and restarts without
  overwriting unrelated files or letting purged links reappear.
- Preserve sensitivity in new versions and current parent metadata in split
  scans; stop extraction-created children after Trash; enforce restore limits and
  reject custom-field edits on trashed documents.
- Bind approval decisions and retries to their originating review, prevent
  duplicate effects and reopened expired reviews, recover only provable beta.2
  work, release the writer after callback panics, and expose only bounded producer
  provenance with the same owner-level source checks used at application.
- Keep upload, download, pairing, document-save, and Trash operations bound to
  their original actor and filing system. Fix demo startup, streamed refile
  options, account-tool visibility, avatar refresh, settings scrollbar clearance,
  email-rule resizing, and QR alignment.
- Keep child tags when deleting their parent (including on already-applied
  schema-3 archives), and make selected-system multi-tag deletion atomic.

### Security

- Enforce filing-system selection, token binding, membership, scopes, and document
  ACLs across reads, counts, search, tasks, research, blobs, versions, uploads,
  and Trash. Administrator privilege never bypasses an explicit token boundary.
- Bind OAuth and mobile pairing to the actor and filing system. Membership removal
  atomically revokes shares, tokens, and pairings; pairing validates public origins
  and consumes each code with token issuance.
- Prevent self-disable and last-administrator removal, recheck authority after
  password hashing, normalize role capabilities, and commit dependent revocations
  with account changes.
- Rate-limit every credential alias and cap all concurrent Argon2 hashing and
  verification across account creation, shares, login, and token checks.
  Cross-site anonymous session creation, including headerless form posts and
  decoded API slash aliases, is refused before routing.
- Revalidate authenticated blobs and thumbnails on every browser reuse so logout,
  account changes, ACL revocation, document state, and sensitivity gates take
  effect before a cached response is reused. Public share metadata, unlock
  responses, and downloads are `no-store` so revocation, expiry, and password
  changes cannot be bypassed by a browser or intermediary cache.
- Pin the built-in demo corpus to its compiled SHA-256, resolve custom sidecars
  before reuse, and never retain a verified marker across unverified replacements.
  Confine manifest fixtures to already-opened regular files under `fixtures/`,
  rejecting path traversal and non-regular files.
- Keep extension migrations in separate checksummed ledgers and reject steps that
  change core `PRAGMA user_version`.
- Separate browser sessions from headless token exchange, constrain development
  credentials to explicitly safe listeners, and retain request IDs and security
  headers on rejections.

## [0.1.0-beta.2] - 2026-09-05

### Added

- Screenshot paste previews with explicit upload confirmation and file-picker
  fallback, using the same upload path as drag-and-drop.
- Full extracted-text reading and copying, including manual copy fallback and
  the existing sensitive-document reveal gate.
- Local `.ics` downloads for reviewed exact-day Calendar entries, with explicit
  export disclosure and private source-document links.
- Browser-local QR codes for opening private documents on a phone and for
  existing document or selection share links, with ordinary copy fallbacks.
- One bounded rich query language across ranked search, Documents, the
  omnibox, and new saved views, with text prefixes, phrases, negation,
  filing metadata, dates, document state, qualifier suggestions, and
  apply-time validation.
- **Ask your documents**: a scoped question drawer with reauthorized follow-ups,
  structured document-link validation, Views made from exact document sets,
  bounded model traffic, and explicit consent for sensitive document text.
- A generic extracted-fact ledger with single-call date extraction,
  user-controlled confidence-based Calendar entry, optional bulk review, and
  rich-query date filters.
- A first-visit public-demo guide for rich queries and source-backed Calendar
  dates, plus a persistent help launcher. Ask your documents is clearly marked
  private-installation-only; public model access remains denied.
- A fixed 30-day Trash recovery window with automatic expiry, confirmed
  permanent deletion and Empty Trash actions, share-link revocation, minimal
  purge auditing. Original and derived blobs remain until offline GC; online
  cleanup cannot safely identify in-flight uploads reusing those bytes.

### Changed

- Small document controls share one deferred bundle, reducing document-screen
  requests without loading administration or QR encoding on the initial page.
  Production-browser tests now exercise generated assets through local preview.
- Upload receipts distinguish new, duplicate, restored and failed files, and
  retain honest processing state when automatic status checks pause.
- Settings displays the release version in production. Development builds
  identify the source version line and revision, or explicitly unavailable metadata.
- OCR language documentation now covers installing packs in both Docker variants
  and bare-metal deployments, verifying model discovery, configuration precedence
  and rescanning existing documents.
- The web app imports screens directly and defers archive/mailbox configuration,
  removing six route wrappers. At the same dependency pins, Documents loads 48%
  less route JavaScript, Upload 83% less, and My account without mailbox access
  86% less. Finer chunks increase the all-routes compressed total by 8.3%.
- `doctor` drops a misleading shard-capacity sample whose threshold cannot
  occur in the hash-prefix layout. Explicit CAS integrity checks are unchanged.
- Reviewed tool and dependency pins advance to compatible previous-stable
  releases, including Go 1.27.0, Bun 1.4.1, AnyDoc 0.2.3, and SQLite 1.57.
  CI actions use immutable commits, and AnyDoc builds honor its Cargo lockfile.
- Release preflight now includes fresh code/UI checks and advisory scans.
  Artifacts-only branch builds use legal snapshot names and skip signing;
  image publication waits for the binary builds.
- Ready jobs and follow-up pipeline stages drain without a polling delay
  between batches. Document lists load correspondent names in one query.
- The web app reuses its date formatter and removes redundant search state
  updates and request wrappers.
- Beta.2 schema changes now ship as one migration, so beta.1 archives advance
  in a single transactional step.
- Rich-query lists now start from matching FTS rows, ranked Search bounds
  recency snippet work to its result page, and newest document pages use a
  stable partial index.
- Bulk document authorization is batched, and concurrent date reviewers now
  report and audit only the decision that actually changed each candidate.
- The web app cancels superseded list, search, Calendar, and completion reads;
  caches Calendar date formatters; loads route CSS lazily; and retains at most
  20 Ask your documents turns.
- Sampled rescans keep memory proportional to the requested sample, idle
  research rate entries expire, and date extraction holds SQLite's writer for
  less time.

### Fixed

- Dismissed processing-update approvals no longer reappear after restart for
  the same pipeline revision. Startup closes already-recreated duplicates while
  preserving explicitly approved work and prompts for newer revisions.
- Public demo Calendar now exposes read-only, source-backed example dates
  across months and years. The tour links to usable Search and Calendar screens
  and clearly identifies Ask your documents as private-installation-only; demo
  model calls, date mutations, and non-demo facts remain denied.
- Demo navigation and first-visit tour detection now use the server's actual
  session identity field, including after upgrade to a scratch session.
- Documents and Inbox preserve pagination through browser Back, Forward, and
  reload, with numbered page links and URL-backed date filters. Invalid or
  vanished pages return to an available page without adding a history entry.
- Touchscreen document links no longer shift under taps when hover-only quick
  actions appear; filing and Trash remain available in document detail.
- Preset filing keywords match whole words and phrases: `lease` no longer
  matches `please`. Existing unchanged preset rules receive the same correction.
- Filing approvals close as superseded when a document has already been filed
  elsewhere, preserving its current category and recording the dismissal.
- Email backfills fetch small, checkpointed batches instead of one oversized
  IMAP command, preserving completed progress when a later batch fails.
- Successful mailbox connection tests no longer hide ingestion errors or
  overwrite the last successful sync timestamp.
- Successful confident classification clears only its own obsolete review tags.
  Existing, manually assigned and rule-maintained tags remain untouched.
- Photo OCR keeps its normal text and supplements it with confident lines from
  one bounded sparse-text pass, recovering isolated headings without replacing
  invoice text or changing ordinary PDF OCR. Low-confidence and short background
  noise is filtered; curved labels and perspective can still limit recognition.
- Difficult photographed QR codes now get a bounded local ZBar fallback when
  the Go reader cannot decode them; both runtime images include the tool.
- Lightweight OCR retries empty pages once using sparse-text segmentation for
  isolated labels. Rasterization, pages and retries share one real timeout, and
  cancellation/output-limit failures cannot be recorded as successful empty OCR.
  OCR revision 2 offers the existing controlled rescan path for older results.
- Camera photos retain their EXIF orientation in generated PDFs. Raster images
  use 300-DPI page density without changing pixel resolution, preventing the
  OCR stage from enlarging ordinary phone photos into hundreds of megapixels.
  Content remains at revision 2; selected rescans repair older results from
  immutable originals. Rescan prompts omit internal revision numbers.
- Approval cards omit internal workflow names, assignee IDs and step metadata.
  Decisions retain confidence, evidence and deadlines; rescan proposals list
  their affected documents under an explicit label.
- Created share links remain visible and selectable when clipboard access is
  unavailable. Copy can be retried without creating another link; delayed
  creation responses cannot copy links after account or document navigation.
- Startup rejects duplicate or invalid migration versions before changing any
  schema, identifying the conflicting migrations for developers.
- Dropping files onto the upload dialog submits each file once. Uploads dropped
  elsewhere refresh the visible document list immediately.
- Trash documents open in the existing viewer with read-only metadata and
  owner/admin preview, download, restore, and confirmed permanent deletion.
  Mobile rows keep document titles above their actions; sensitive reveal gates
  and public-share exclusions remain in place.
- Ask your documents opens the matching documents' Calendar dates in an
  all-dates agenda across months and years, with an explicit document set and
  pagination. New date links clear stale Calendar filters; the ordinary Calendar
  stays month-based. Partial dates no longer display invented days in Calendar
  or Approvals; Calendar keeps labeled model confidence behind
  Automatic/Reviewed details.
- Calendar day links open paginated exact-day agendas, retain the month, View,
  and role in the URL, and return to the originating month. Server-side precision
  filtering excludes month/year placeholders before counting or pagination.
- Ask your documents allows a bounded 4,096-token generation budget so reasoning
  models can finish their JSON answer. Truncation has a distinct error; document
  link validation and the 6,000-character answer limit remain unchanged. Failure
  logs omit the question, document text, and provider response.
- Settings identifies the running server version and source revision for bug
  reports. JSON API errors retain their codes even with mislabeled response
  headers, so Ask your documents can show the relevant failure message.
- Mail attachments with invalid or generic MIME headers are identified from
  their bytes. Explicit rescans repair existing PDFs labeled as binary files
  and restore preview and password handling without changing originals.
- Both container variants now produce real PDFs from images, including HEIC:
  standard includes the missing ImageMagick PDF encoder, and full permits PDF
  writing while keeping decoding restricted. The duplicate HEIC conversion
  path is gone; non-PDF converter output is rejected. Explicitly rescan affected
  images to repair older results; pipeline revisions and originals stay intact.
- Mail smoke checks wait for ingestion, verify OCR text and parse the downloaded
  HEIC archive instead of accepting any non-null blob or a fragile log match.
- Demo visitor expiry also leaves CAS bytes for offline reclamation, preventing
  it from removing an in-flight upload or another document version's original.
  The existing stopped demo-volume reset remains the disk-reclamation path.
- Setup, egress, and filing-recovery logs preserve their structured event name
  instead of emitting duplicate JSON `msg` fields.
- Demo dashboard counts now include the visible corpus. Visitor uploads preview
  and download through the same bounded session after navigation or reload.
- Destructive confirmation dialogs use native modal focus, Escape handling,
  and an inert background, restoring focus when cancelled.
- Permanent deletion no longer removes an in-flight upload's original bytes.
  GC now explicitly requires stopped archive writers, and the restore drill
  verifies a real document's bytes, extracted content, and search after restart.
- Clearing Search cancels its pending request and resets loading/error state.
- Replaying a demo manifest skips existing documents without adding tags or
  jobs to an unrelated document.
- Approvals bound to trashed documents now disappear from REST and MCP inboxes;
  restoring the document makes them available again only if the task and its
  run are still active.
- Calendar collapses same-document same-day roles into one month-grid card,
  keeps origin badges inside compact cards, and mobile document rows prioritize
  titles over tags.
- Dashboard recent documents load once per navigation instead of retriggering
  from their own response state.
- Calendar resolves an owned or shared saved View by ID on the server, applies
  its complete filter, and then reapplies document ACLs.
- Ask your documents requests provider JSON mode, turns structured source
  numbers into clickable document markers, tolerates numeric strings, includes
  receipt totals in bounded document text, and logs only the reading mode,
  matching-section and document counts, and bounded text size—never the
  question or document text.
- Date review uses a responsive document grid, keeps the selected-date actions
  visible, explains the decision, and renders section labels in sentence case.
- Title-only ranked matches return an empty body snippet instead of failing,
  Calendar identifies months that exceed its 500-row display limit, and
  oversized facet lists fail before reaching SQLite.
- HTTP request metrics now record the matched route pattern, including
  normalized API paths, without using document IDs as labels.

### Security

- MCP refuses redirects, malformed or oversized responses, and unexpected
  content types. Tool errors omit document queries, response bodies and raw
  transport diagnostics.
- Browser demo credentials no longer live in JavaScript storage. Scratch
  sessions retain their restricted identity, expire at the visitor TTL, and
  enforce same-origin mutation checks; concurrent writes share one upgrade.
- Both OIDC sign-in paths now require signed verified-email claims before
  binding local accounts. Providers without truthful `email_verified: true`
  claims are no longer supported. Suchi Bearer tokens work with OIDC enabled,
  and unknown credentials cannot fall back to a browser session.
- Share-link bearers are no longer copied into creation audit events or HTTP
  access logs. Logs and metrics retain matched routes across authentication.
- Signing out clears retained archive data; delayed reads, profile refreshes,
  demo upgrades, and queued uploads cannot carry work into another account.
- Mail and AnyDoc smoke checks now own isolated temporary data and containers,
  bind loopback, and retain scratch data if teardown fails.
- API tokens now enforce a fail-closed route policy. Narrow document/event
  tokens cannot inherit account/settings administration from an admin owner;
  profiling and raw-original downloads require a session. Token management is
  session-only, removing token delegation and cross-user credential revocation
  through narrow admin tokens. Admin-token metrics remain supported.
- Model-provider logs retain only the endpoint host, never URL paths or query
  strings that may contain tenant or credential material.

## [0.1.0-beta.1] - 2026-08-29

### Added

- A local-first document archive in one Go binary, with an embedded web app,
  SQLite storage, full-text search, metadata, versions, and filing trees.
- Browser, API, watched-folder, and rules-based IMAP intake, including Microsoft
  sign-in, app-password providers, and Paperless-ngx bundle import.
- Ready-made filing trees, deterministic automations, optional local or hosted
  classification, approvals, and permanent Archive configuration.
- Source history, saved and shared views, secure email previews, document
  sharing, API tokens, MCP access, and multi-user permissions.

### Changed

- Fresh installations start with only System/Inbox and require an explicit
  filing-tree or Blank choice; setup controls remain available afterward.
- Account and archive configuration have separate workspaces, with one home for
  mailbox, automation, taxonomy, and saved-view actions.
- Duplicate content records each distinct source, explicit configuration stays
  authoritative, and inactive interface work is deferred for faster navigation.

### Fixed

- Mail intake advances ignored messages correctly, filters only ingestible
  attachments, and no longer leaves attachment-only source emails in Trash.
- Setup reminders retire after engagement, filing-tree selection, completion,
  or 48 hours instead of blocking Archive configuration indefinitely.
- Access checks now cover every document action; Confidential and Restricted
  thumbnails, previews, and extracted text share the same reveal protection.
- Filing-tree replacement, classification, polling, ingest jobs, taxonomy
  import, and configuration reloads preserve state and recover cleanly.
- Saved-view links, missing thumbnails, fast route changes, pipeline rescans,
  and password-protected documents no longer produce misleading interface state.

### Security

- Session and token secrets are digested; provider keys, mailbox credentials,
  and saved document passwords are sealed at rest.
- Setup, demo isolation, error responses, and capability removal fail closed.

[Unreleased]: https://github.com/johnnybravo-xyz/suchi/compare/v0.8.0...HEAD
[0.8.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/johnnybravo-xyz/suchi/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/johnnybravo-xyz/suchi/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/johnnybravo-xyz/suchi/compare/v0.1.0-beta.3...v0.1.0
[0.1.0-beta.3]: https://github.com/johnnybravo-xyz/suchi/compare/v0.1.0-beta.2...v0.1.0-beta.3
[0.1.0-beta.2]: https://github.com/johnnybravo-xyz/suchi/compare/v0.1.0-beta.1...v0.1.0-beta.2
[0.1.0-beta.1]: https://github.com/johnnybravo-xyz/suchi/releases/tag/v0.1.0-beta.1
