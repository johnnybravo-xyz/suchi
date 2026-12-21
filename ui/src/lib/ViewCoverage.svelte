<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { untrack } from 'svelte'
  import { MediaQuery } from 'svelte/reactivity'
  import { formatDate } from './format.js'
  import { t } from './i18n.svelte.js'
  import { DATE_ROLES, intelligenceRoleLabel } from './intelligence.js'
  import { scopedHash } from './systems.svelte.js'
  import { go, route } from './router.svelte.js'
  import Icon from './Icon.svelte'
  import ViewMonths from './ViewMonths.svelte'
  import ViewChecklist from './ViewChecklist.svelte'

  let { view, recurring, comparing, onedit } = $props()
  const tablet = new MediaQuery('(min-width: 700px) and (max-width: 1100px), (min-width: 700px) and (pointer: coarse)')
  const period = $derived(view?.filters.coverage)
  const today = new Date().getFullYear()
  const query = untrack(() => route.query)
  const fromGrid = query.has('compare')
  const back = new URLSearchParams(query)
  back.set('recurring', 'all')
  back.delete('month')
  back.delete('compare')
  const first = $derived(comparing ? Math.min(...recurring.map(v => v.first)) : view?.first ?? 1000)
  const last = $derived(comparing ? Math.max(...recurring.map(v => v.last)) : view?.last ?? 9999)

  function initialYear() {
    const requested = Number(query.get('year'))
    if (Number.isInteger(requested) && requested >= first && requested <= last) return requested
    if (!comparing) return period ? first : today
    // The current year can fall between two disjoint saved ranges.
    let nearest
    for (const { year: candidate } of recurring) {
      if (!nearest || Math.abs(candidate - today) < Math.abs(nearest - today)) nearest = candidate
    }
    return nearest ?? today
  }

  const requestedBasis = query.get('basis')
  let year = $state(untrack(initialYear))
  let basis = $state(untrack(() => ['document', 'any', ...DATE_ROLES].includes(requestedBasis)
    ? requestedBasis : comparing ? 'saved' : period?.basis ?? 'issued'))
  let onlyGaps = $state(query.has('gaps'))
  let initialMonth = $state(Number(query.get('month')))
  const validYear = $derived(Number.isInteger(year) && year >= first && year <= last)
  const settings = $derived(`&year=${year}&basis=${basis}${onlyGaps ? '&gaps=1' : ''}`)
  const inYear = $derived(recurring.filter(v => year >= v.first && year <= v.last))

  function adjust(nextYear, nextBasis, gaps = onlyGaps) {
    year = nextYear
    basis = nextBasis
    onlyGaps = gaps
    initialMonth = 0
    if (comparing && validYear) go(`#/views?recurring=all${settings}`, { replace: true })
  }

  function showSheet(node) {
    node.showModal()
    return { destroy: () => node.close() }
  }
</script>

{#snippet contents()}
  <header>
    {#if fromGrid || (tablet.current && period)}
      <a class="link" href={scopedHash(`#/views?${back}`)}><Icon name="left" size={16} />{t('views.compareAll')}</a>
    {:else if !tablet.current}
      <a class="link" href={scopedHash('#/views')}><Icon name="left" size={16} />{t('views.back')}</a>
    {/if}
    {#if view && !view.owner_id}
      <button class="link" aria-label={t('views.editValue', { name: view.name })} onclick={() => onedit(view)}>
        <Icon name="edit" size={15} /> {t('views.editView')}
      </button>
    {/if}
  </header>
  {#if !view && (!comparing || !recurring.length)}
    <p role="status">{t('views.missingView')}</p>
  {:else}
    <div class="panel">
      <div class="heading">
        <div>
          <h2 dir="auto">{comparing ? t('views.compareAll') : view.name}</h2>
          {#if period}<p>{t('views.coverageRange', period)}</p>{/if}
        </div>
        <div class="controls">
          {#if first === last}
            <b>{year}</b>
          {:else}
            <div class="years">
              <button aria-label={t('views.previousYear')} disabled={!validYear || year === first} onclick={() => adjust(year - 1, basis)}><Icon name="left" /></button>
              <input aria-label={t('views.coverageYear')} type="number" inputmode="numeric" min={first} max={last} value={year} required
                     oninput={e => adjust(e.currentTarget.valueAsNumber, basis)} />
              <button aria-label={t('views.nextYear')} disabled={!validYear || year === last} onclick={() => adjust(year + 1, basis)}><Icon name="chev" /></button>
            </div>
          {/if}
          <label><span>{t('views.coverageBasis')}</span>
            <select class="input" value={basis} aria-label={t('views.coverageBasis')} onchange={e => adjust(year, e.currentTarget.value)}>
              {#if comparing}<option value="saved">{t('views.savedBasis')}</option>{/if}
              <option value="document">{t('views.documentDate')}</option>
              {#each DATE_ROLES as role}<option value={role}>{intelligenceRoleLabel(role)}</option>{/each}
              <option value="any">{t('views.coverageAny')}</option>
            </select>
          </label>
        </div>
      </div>
      {#if !validYear}
        <p role="status">{t('views.coverageYearHint', { first, last })}</p>
      {:else if comparing}
        <div class="options">
          <label><input type="checkbox" checked={onlyGaps} onchange={e => adjust(year, basis, e.currentTarget.checked)} />{t('views.onlyGaps')}</label>
          <span>{t('views.compareLegend')}</span>
        </div>
        <div class="matrix">
          <div class="months" aria-hidden="true">
            <span></span>
            {#each Array(12) as _, i}<span>{formatDate(new Date(year, i, 1), { month: 'short' })}</span>{/each}
          </div>
          {#each inYear as item (item.id)}
            <ViewMonths view={item} {year} {basis} {onlyGaps} compare="&compare=1{settings}" />
          {/each}
          <p class="empty" role="status">{t(onlyGaps ? 'views.noGaps' : 'views.outside')}</p>
        </div>
      {:else}
        <ViewMonths {view} {year} {basis}>
          {#snippet children(data, strip)}
            <ViewChecklist id={view.id} {year} {basis} {data} {strip} {initialMonth} />
          {/snippet}
        </ViewMonths>
        <p class="note">{t(basis === 'document' ? 'views.coverageSource' : 'views.coverageAccepted')}</p>
      {/if}
    </div>
  {/if}
{/snippet}

{#if tablet.current}
  <dialog use:showSheet class:comparing aria-label={t('views.coverage')} oncancel={() => go('#/views')}>
    <div class="sheet-title"><h2>{t('views.coverage')}</h2><a class="link" href={scopedHash('#/views')}>{t('common.close')}</a></div>
    {@render contents()}
  </dialog>
{:else}
  <section class:comparing aria-label={t('views.coverage')}>
    {@render contents()}
  </section>
{/if}

<style>
  section { max-width: 780px; margin: 0 auto; }
  section.comparing { max-width: none; }
  header, .heading, .controls, .years, .options, .sheet-title, label, .link {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
  }
  header { margin-bottom: 10px; flex-wrap: wrap; }
  button, .link { border: 0; background: none; padding: 0; }
  .link { gap: 5px; font-size: .85rem; min-height: 34px; text-decoration: none; font-weight: 570; color: var(--accent); }
  .panel { padding: 20px 22px; border-radius: var(--r); background: var(--surface); border: 1px solid var(--line); container-type: inline-size; }
  .heading { margin-bottom: 16px; flex-wrap: wrap; gap: 14px; }
  h2 { font-size: 1.2rem; overflow-wrap: anywhere; letter-spacing: -.02em; }
  .controls { min-width: 0; font-size: .87rem; gap: 16px; }
  .years { flex: none; border: 1px solid var(--line-strong); border-radius: 9px; gap: 0; }
  .years button { display: grid; place-items: center; width: 32px; min-height: 34px; }
  button:disabled { color: var(--faint); cursor: default; }
  .years input { appearance: textfield; width: 3.3em; padding: 0; text-align: center; background: transparent; border: 0; font-weight: 600; }
  .years input::-webkit-inner-spin-button { appearance: none; }
  label, p, .options { font-size: .8rem; color: var(--muted); min-width: 0; }
  label span { white-space: nowrap; }
  label select.input { min-width: 0; width: auto; max-width: 100%; font-size: .84rem; padding: 6px 10px; min-height: 36px; }
  p { margin: 4px 0 0; }
  .note { margin-top: 14px; }
  .options { flex-wrap: wrap; margin: 0 0 14px; }
  .options label { cursor: pointer; min-height: 32px; }
  .options input { margin: 0; width: 16px; height: 16px; accent-color: var(--accent); }
  .months { display: grid; grid-template-columns: minmax(160px, 22%) repeat(12, minmax(0, 1fr)); gap: 6px; font-size: .77rem; color: var(--muted); text-align: center; padding-bottom: 8px; }
  .empty { display: none; padding: 12px 0; }
  .months + .empty { display: block; }
  dialog {
    width: min(560px, 94vw); max-height: calc(100dvh - 48px); overflow-y: auto; overscroll-behavior: contain;
    border-radius: 20px; padding: 16px 22px 22px; border: 1px solid var(--line); background: var(--surface); color: var(--ink); box-shadow: var(--shadow);
  }
  dialog.comparing { width: min(880px, 94vw); }
  dialog::backdrop { background: color-mix(in srgb, var(--ink) 23%, transparent); }
  dialog .panel { padding: 0; border: none; }
  .sheet-title { margin-bottom: 6px; }
  .sheet-title h2 { font-size: 1.05rem; }
  @container (max-width: 860px) { .months { display: none; } }
  @container (max-width: 600px) {
    .controls { width: 100%; gap: 8px; }
    label span { display: none; }
    label select.input { width: 100%; }
  }
  @media (max-width: 600px) {
    .panel { padding: 16px 14px; }
    h2 { font-size: 1.05rem; }
    .years button { width: 27px; }
  }
  @media (hover:hover) and (pointer:fine) { .link:hover { text-decoration: underline; } .years button:enabled:hover { color: var(--accent); } }
  @media (pointer: coarse) {
    label select.input, .years input { font-size: 16px; }
    label select.input, .years button, .options label, .link { min-height: 44px; }
    .years button { width: 38px; }
  }
</style>
