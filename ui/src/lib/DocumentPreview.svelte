<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t } from './i18n.svelte.js'
  import { downloadPath, previewPath, thumbPath } from './api.js'
  import { formatLabel, isHighSensitivity, sensitivityLabel } from './format.js'
  import Icon from './Icon.svelte'

  let { doc, revealed = $bindable(false) } = $props()
  let loaded = $state(false)
  let thumbnailFailed = $state(false)
  const sensitive = $derived(isHighSensitivity(doc.sensitivity))
  // List rows omit archive_blob. A generated first-page thumbnail also indicates a PDF.
  const previewable = $derived(doc.archive_blob || doc.thumb_sha || [
    'application/pdf', 'message/rfc822', 'image/png', 'image/jpeg', 'image/gif', 'image/webp',
    'image/svg+xml', 'image/avif', 'text/plain', 'text/html', 'text/csv', 'text/markdown',
  ].includes(doc.mime_type?.split(';')[0].trim().toLowerCase()))
</script>

{#if sensitive && !revealed}
  <div class="reveal">
    <span class="pill danger">{sensitivityLabel(doc.sensitivity)}</span>
    <button class="btn" onclick={event => {
      // Keep keyboard navigation in Quick Look when this button disappears.
      event.currentTarget.closest('dialog')?.focus()
      revealed = true
    }}><Icon name="eye" size={14} /> {t('documentDetail.revealPreview')}</button>
  </div>
{:else if previewable}
  <iframe src={previewPath(doc.id, sensitive)} title={t('documentDetail.documentPreview')} onload={() => loaded = true}></iframe>
  {#if !sensitive && doc.thumb_sha && !thumbnailFailed}
    {#if !loaded}
      <img src={thumbPath(doc.id)} alt="" onerror={() => thumbnailFailed = true} />
    {/if}
    <span role="progressbar" aria-label={t('documentDetail.loadingDocument')} aria-hidden={loaded}></span>
  {/if}
{:else}
  <div class="reveal">
    <span class="pill" title={doc.mime_type}>{formatLabel(doc.mime_type) || t('documentDetail.unknownFormat')}</span>
    <b style="font-size:.95rem">{t('documentDetail.noInlinePreviewForThisFormat')}</b>
    <span class="sub" style="max-width:32ch;text-align:center">{t('documentDetail.browsersCanTRenderThisFileInline')}</span>
    <a class="btn" href={downloadPath(doc.id)} download><Icon name="download" size={13} /> {t('documentDetail.downloadOriginal')}</a>
  </div>
{/if}

<style>
  img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: contain; background: var(--surface); pointer-events: none; }
  [role="progressbar"] {
    position: absolute; inset: 0 0 auto; height: 3px; background: var(--accent);
    transform: translateX(-67%); pointer-events: none;
  }
  [role="progressbar"][aria-hidden="true"] { opacity: 0; }
  @media (prefers-reduced-motion: no-preference) {
    /* The iframe reports completion, not bytes. Reserve the last stretch for load. */
    [role="progressbar"] {
      transform: translateX(-10%);
      transition: transform 5s cubic-bezier(.23, 1, .32, 1) 150ms, opacity 0s 150ms;
      @starting-style { transform: translateX(-100%); opacity: 0; }
    }
    [role="progressbar"][aria-hidden="true"] {
      transform: translateX(0);
      transition: transform 150ms cubic-bezier(.23, 1, .32, 1), opacity 100ms linear 150ms;
    }
  }
</style>
