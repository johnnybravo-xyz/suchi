<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t as translate } from './i18n.svelte.js'
  import { scopedHash as filingHref } from './systems.svelte.js'
  import { formatNumber, plural } from './format.js'
  import { go } from './router.svelte.js'

  let { page, pages, count, pageHash, loading = false } = $props()
  const pageNumbers = $derived.by(() => {
    if (pages <= 5) return Array.from({ length: pages }, (_, index) => index + 1)
    const start = Math.max(1, Math.min(page - 1, pages - 2))
    return [...new Set([1, start, start + 1, start + 2, pages])]
  })
</script>

{#if pages > 1}
  <nav class="pager document-pagination" inert={loading} aria-label={translate("documents.documentPages")}>
    <span>{translate("documents.pageSummary", { page, pages, documents: plural("documents.documentCount", count) })}</span>
    <div class="page-links">
      <button class="btn sm page-direction" disabled={page <= 1} onclick={() => go(pageHash(page - 1))} aria-label={translate("documents.previousPage")}>
        <span aria-hidden="true">‹</span><span class="direction-label">{translate("documents.prev")}</span>
      </button>
      {#each pageNumbers as number, index (number)}
        {#if index > 0 && number > pageNumbers[index - 1] + 1}<span class="page-gap" aria-hidden="true">…</span>{/if}
        <a class="btn sm page-number" class:primary={number === page} href={filingHref(pageHash(number))}
           aria-label={translate("documents.pageValue", { number })} aria-current={number === page ? 'page' : undefined}>{formatNumber(number)}</a>
      {/each}
      <button class="btn sm page-direction" disabled={page >= pages} onclick={() => go(pageHash(page + 1))} aria-label={translate("documents.nextPage")}>
        <span class="direction-label">{translate("documents.next")}</span><span aria-hidden="true">›</span>
      </button>
    </div>
  </nav>
{/if}
