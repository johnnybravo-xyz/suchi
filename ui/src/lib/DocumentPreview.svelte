<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t } from './i18n.svelte.js'
  import { downloadPath, previewPath } from './api.js'
  import { formatLabel, isHighSensitivity, sensitivityLabel } from './format.js'
  import Icon from './Icon.svelte'

  let { doc, revealed = $bindable(false) } = $props()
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
  <iframe src={previewPath(doc.id, sensitive)} title={t('documentDetail.documentPreview')}></iframe>
{:else}
  <div class="reveal">
    <span class="pill" title={doc.mime_type}>{formatLabel(doc.mime_type) || t('documentDetail.unknownFormat')}</span>
    <b style="font-size:.95rem">{t('documentDetail.noInlinePreviewForThisFormat')}</b>
    <span class="sub" style="max-width:32ch;text-align:center">{t('documentDetail.browsersCanTRenderThisFileInline')}</span>
    <a class="btn" href={downloadPath(doc.id)} download><Icon name="download" size={13} /> {t('documentDetail.downloadOriginal')}</a>
  </div>
{/if}
