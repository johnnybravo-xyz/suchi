<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { getAbortSignal, untrack } from 'svelte'
  import { savedViewCoverage } from './api.js'
  import { formatDate, formatNumber } from './format.js'
  import { t } from './i18n.svelte.js'
  import { DATE_ROLES, intelligenceRoleLabel } from './intelligence.js'
  import { scopedHash } from './systems.svelte.js'
  import { go } from './router.svelte.js'

  let { views, view } = $props()
  const period = $derived(view.filters.coverage)
  const first = $derived(Number(period?.from.slice(0, 4) ?? 1000))
  const last = $derived(Number(period?.to.slice(0, 4) ?? 9999))
  let year = $state(untrack(() => period ? first : new Date().getFullYear()))
  let basis = $state(untrack(() => period?.basis ?? 'issued'))
  let month = $state(null)
  let page = $state(1)
  let retry = $state(0)
  let retryPage = $state(0)
  const validYear = $derived(Number.isInteger(year) && year >= first && year <= last)
  const start = $derived(period && year === first ? Number(period.from.slice(5)) - 1 : 0)
  const end = $derived(period && year === last ? Number(period.to.slice(5)) : 12)
  const months = Array.from({ length: 12 }, (_, i) => formatDate(new Date(2000, i, 1), { month: 'short' }))

  const summary = $derived.by(() => {
    retry
    return validYear && savedViewCoverage(view.id, { year, basis }, getAbortSignal())
  })
  const documents = $derived.by(() => {
    retryPage
    return month && savedViewCoverage(view.id, { year, basis, month, page }, getAbortSignal())
  })

  function selectMonth(value) {
    month = month === value ? null : value
    page = 1
  }
</script>

<section aria-label={t('views.coverage')}>
  <div class="filters">
    <label>{t('views.coverageView')}
      <select class="input" value={view.id} onchange={event => go(`#/views?coverage=${event.currentTarget.value}`)}>
        {#each views as item (item.id)}
          <option value={item.id}>{item.name}</option>
        {/each}
      </select>
    </label>
    <label>{t('views.coverageYear')}
      <input class="input" type="number" inputmode="numeric" min={first} max={last} readonly={first === last} required bind:value={year} oninput={() => selectMonth(null)} />
    </label>
    <label>{t('views.coverageBasis')}
      <select class="input" bind:value={basis} onchange={() => selectMonth(null)}>
        <option value="document">{t('views.documentDate')}</option>
        {#each DATE_ROLES as role}<option value={role}>{intelligenceRoleLabel(role)}</option>{/each}
        <option value="any">{t('views.coverageAny')}</option>
      </select>
    </label>
  </div>
  {#if period}
    <div class="legend">
      <strong>{t('views.coverageRange', period)}</strong>
      {#if first !== last}
        <button class="btn sm" disabled={year <= first} onclick={() => { selectMonth(null); year-- }}>{t('views.previousYear')}</button>
        <button class="btn sm" disabled={year >= last} onclick={() => { selectMonth(null); year++ }}>{t('views.nextYear')}</button>
      {/if}
    </div>
  {/if}
  <p>{basis === 'document' ? t('views.coverageSource') : t('views.coverageAccepted')}</p>
  {#if !validYear}
    <p role="status">{t('views.coverageYearHint', { first, last })}</p>
  {:else}
    {#await summary}
      <p role="status">{t('common.loading')}</p>
    {:then counts}
      <div class="months">
        {#each counts.months.slice(start, end) as count, i}
          {@const index = start + i}
          <button class="month" disabled={!count} aria-pressed={month === index + 1} onclick={() => selectMonth(index + 1)}>
            {months[index]} <strong>{formatNumber(count)}</strong>
          </button>
        {/each}
      </div>
      <div class="legend">
        <button class="btn sm" disabled={!counts.unknown} aria-pressed={month === 'unknown'} onclick={() => selectMonth('unknown')}>
          {t('views.coverageUnknown', { count: formatNumber(counts.unknown) })}
        </button>
        <span>{t('views.coverageGap')}</span>
      </div>
      {#if month}
        <div class="matches" aria-live="polite">
          {#await documents}
            <p>{t('common.loading')}</p>
          {:then result}
            {#each result.results as doc (doc.id)}
              <a dir="auto" href={scopedHash(`#/doc/${doc.id}`)}>{doc.title || t('views.coverageDocument', { id: doc.id })}</a>
            {:else}
              <p>{t('views.coverageEmpty')}</p>
            {/each}
            {#if page > 1 || result.has_more}
              <div class="legend">
                <button class="btn sm" disabled={page === 1} onclick={() => page--}>{t('views.coveragePrevious')}</button>
                <button class="btn sm" disabled={!result.has_more} onclick={() => page++}>{t('views.coverageNext')}</button>
              </div>
            {/if}
          {:catch}
            {@render failed()}
          {/await}
        </div>
      {/if}
    {:catch}
      {@render failed()}
    {/await}
  {/if}
</section>

{#snippet failed()}
  <div role="alert" class="legend">
    {t('views.coverageError')}
    <button class="btn sm" onclick={() => month ? retryPage++ : retry++}>{t('common.retry')}</button>
  </div>
{/snippet}

<style>
  section { padding: 16px 20px; border-bottom: 1px solid var(--line); font-size: .8rem; }
  .filters { display: grid; grid-template-columns: minmax(0, 2fr) 7rem minmax(0, 1fr); gap: 12px; }
  label { display: grid; min-width: 0; gap: 5px; font-weight: 600; }
  .input { width: 100%; min-width: 0; max-width: none; }
  p, .legend { color: var(--muted); font-size: .76rem; margin: 10px 0 0; }
  .legend { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .months { display: grid; grid-template-columns: repeat(12, minmax(0, 1fr)); gap: 6px; margin-top: 12px; }
  .month {
    display: grid; gap: 3px; padding: 8px 2px; font-size: .75rem; font-variant-numeric: tabular-nums;
    border: 1px solid var(--line); border-radius: 8px; background: var(--tint); color: var(--accent);
    cursor: pointer; touch-action: manipulation;
  }
  strong { font-size: .95rem; }
  .month:disabled { cursor: default; border-style: dashed; color: var(--muted); background: var(--surface); }
  button[aria-pressed='true'] { border-color: var(--accent); box-shadow: inset 0 0 0 1px var(--accent); }
  .month:enabled:active { transform: scale(.97); }
  .matches { margin-top: 12px; border-top: 1px solid var(--line); }
  a { display: block; padding: 9px 0; color: var(--accent); overflow-wrap: anywhere; }
  @media (hover: hover) and (pointer: fine) {
    .month:enabled:hover { border-color: var(--accent); }
    a:hover { text-decoration: underline; }
  }
  @media (max-width: 900px) {
    .months { grid-template-columns: repeat(6, minmax(0, 1fr)); }
  }
  @media (max-width: 620px) {
    section { padding: 14px; }
    .filters { grid-template-columns: 6.5rem minmax(0, 1fr); }
    label:first-child { grid-column: 1 / -1; }
    .months { grid-template-columns: repeat(4, minmax(0, 1fr)); }
  }
  @media (max-width: 360px) {
    .filters { grid-template-columns: minmax(0, 1fr); }
  }
  @media (pointer: coarse) {
    .input { font-size: 16px; }
    .input, .btn, a { min-height: 44px; }
  }
</style>
