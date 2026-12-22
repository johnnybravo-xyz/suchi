<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { getAbortSignal, untrack } from 'svelte'
  import { savedViewCoverage } from './api.js'
  import { formatDate, formatNumber, plural } from './format.js'
  import { t } from './i18n.svelte.js'
  import { scopedHash } from './systems.svelte.js'
  import Icon from './Icon.svelte'

  let { id, year, start, basis, data, strip, initialMonth } = $props()
  const matches = $derived(data.active.filter(m => m.count))
  let month = $state(untrack(() => data.active.find(m => m.number === initialMonth && (m.gap || m.count))?.number))
  let page = $state(1)
  let retry = $state(0)
  let unknownButton = $state()
  const documents = $derived.by(() => {
    retry
    if (!month || (month !== 'unknown' && !matches.some(m => m.number === month))) return
    return savedViewCoverage(id, { year, start_month: start, basis, month, page }, getAbortSignal())
  })

  function select(value) {
    month = month === value ? null : value
    page = 1
  }

  function reviewUnknown() {
    unknownButton.focus()
    select('unknown')
  }

  function monthName(m) {
    return formatDate(new Date(m.year, m.number - 1, 1), { month: 'long', year: 'numeric' })
  }
</script>

{#snippet results()}
  <div class="results" aria-live="polite">
    {#await documents}
      <p>{t('common.loading')}</p>
    {:then result}
      {#each result.results as doc (doc.id)}
        <a href={scopedHash(`#/doc/${doc.id}`)}>
          <Icon name="docs" size={16} /> <bdi>{doc.title || t('views.coverageDocument', { id: doc.id })}</bdi>
        </a>
      {:else}
        <p>{t('views.coverageEmpty')}</p>
      {/each}
      {#if page > 1 || result.has_more}
        <div class="pager">
          <button class="btn sm" disabled={page === 1} onclick={() => page--}>{t('views.coveragePrevious')}</button>
          <button class="btn sm" disabled={!result.has_more} onclick={() => page++}>{t('views.coverageNext')}</button>
        </div>
      {/if}
    {:catch}
      <p role="alert">{t('views.coverageError')} <button class="btn sm" onclick={() => retry++}>{t('common.retry')}</button></p>
    {/await}
  </div>
{/snippet}

<div class="summary" aria-live="polite">
  <h3>{data.status}</h3>
  {#if data.finished}
    <p>{plural('views.finished', data.finished, { matched: data.finished - data.gaps.length })}</p>
  {/if}
  {@render strip(data.active)}
</div>
{#each data.gaps as m}
  <button class="month gap" aria-expanded={month === m.number} onclick={() => select(m.number)}>
    {monthName(m)} <span>{t('views.noMatch')} <Icon name="chev" size={15} /></span>
  </button>
  {#if month === m.number}
    <div class="guidance">
      {t('views.coverageGap')}
      {#if data.unknown}<button class="review" onclick={reviewUnknown}>{t('views.reviewUnknown')}</button>{/if}
    </div>
  {/if}
{/each}
{#if matches.length}
  <details open={!data.gaps.length || matches.some(m => m.number === initialMonth)}>
    <summary>{t('views.matched', { count: formatNumber(matches.length) })}</summary>
    {#each matches as m}
      <button class="month" aria-expanded={month === m.number} onclick={() => select(m.number)}>
        {monthName(m)} <span>{plural('documents.documentCount', m.count)} <Icon name="chev" size={15} /></span>
      </button>
      {#if month === m.number}{@render results()}{/if}
    {/each}
  </details>
{/if}
{#if data.unknown}
  <button class="month unknown" bind:this={unknownButton} aria-expanded={month === 'unknown'} onclick={() => select('unknown')}>
    {t('views.coverageUnknown', { count: formatNumber(data.unknown) })} <Icon name="chev" size={15} />
  </button>
  {#if month === 'unknown'}{@render results()}{/if}
{/if}

<style>
  .summary { padding: 16px 0; border-top: 1px solid var(--line); }
  h3 { font-size: 1.1rem; letter-spacing: -.02em; }
  p, .guidance { margin: 3px 0 0; color: var(--muted); font-size: .82rem; }
  .summary :global(.strip) { margin-top: 14px; }
  .month, .results a, summary, .review {
    display: flex; align-items: center; gap: 8px; width: 100%; min-height: 46px; padding: 10px 13px;
    background: none; border: 0; color: var(--accent); font-size: .88rem; text-align: start; font-weight: 550;
  }
  .month { justify-content: space-between; background: var(--bg); color: var(--ink); border-radius: 9px; }
  .month + .month, .guidance + .month { margin-top: 7px; }
  .month span { display: inline-flex; align-items: center; gap: 4px; color: var(--muted); font-size: .8rem; font-weight: 480; }
  .month[aria-expanded=true] :global(svg) { transform: rotate(90deg); }
  .gap { background: color-mix(in srgb, var(--manila) 80%, var(--surface)); color: color-mix(in srgb, var(--warn) 70%, var(--ink)); }
  .gap span { color: inherit; }
  .guidance, .results { padding: 8px 13px 12px; }
  .results a, .review { padding-inline: 0; font-size: .84rem; overflow-wrap: anywhere; text-decoration: none; }
  .results a + a { border-top: 1px solid var(--line); }
  details { margin-top: 6px; }
  summary { cursor: pointer; display: list-item; padding-inline: 2px; line-height: 26px; touch-action: manipulation; }
  .unknown { margin-top: 14px; background: var(--tint); color: var(--accent); }
  @media (hover:hover) and (pointer:fine) {
    .month:hover { box-shadow: inset 0 0 0 1px var(--line-strong); }
    summary:hover, a:hover, .review:hover { text-decoration: underline; text-underline-offset: 3px; }
  }
  @media (pointer: coarse) { .btn { min-height: 44px; } }
</style>
