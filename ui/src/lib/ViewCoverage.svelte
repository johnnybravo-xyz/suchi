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
  import { cycleStart, cycleYear, cycleLabel } from './viewCycle.js'

  let { view, recurring, comparing, onedit } = $props()
  const tablet = new MediaQuery('(min-width: 700px) and (max-width: 1100px), (min-width: 700px) and (pointer: coarse)')
  const period = $derived(view?.filters.coverage)
  const now = new Date()
  const query = untrack(() => route.query)
  const fromGrid = query.has('compare')
  const back = new URLSearchParams(query)
  back.set('recurring', 'all')
  back.delete('month')
  back.delete('compare')
  const ids = query.has('ids') ? new Set(query.get('ids').split(',').map(Number)) : null
  const selected = $derived(ids ? recurring.filter(v => ids.has(v.id)) : recurring)
  let choices = $state(untrack(() => selected.map(v => v.id)))
  let choosing = $state(untrack(() => !selected.length))
  const title = $derived(ids ? t('views.compareSelected', { count: selected.length }) : t('views.compareAll'))
  const requestedStart = Number(query.get('start_month'))
  const start = $derived.by(() => {
    if (Number.isInteger(requestedStart) && requestedStart >= 1 && requestedStart <= 12) return requestedStart
    if (!comparing && !fromGrid) return cycleStart(period)
    const common = cycleStart(selected[0]?.filters.coverage)
    return selected.every(v => cycleStart(v.filters.coverage) === common) ? common : 1
  })
  const today = $derived(now.getFullYear() - (now.getMonth() + 1 < start ? 1 : 0))
  const ranges = $derived((comparing ? selected : period ? [view] : []).map(v => ({
    view: v, first: cycleYear(v.filters.coverage.from, start), last: cycleYear(v.filters.coverage.to, start),
  })))
  const first = $derived(ranges.length ? Math.min(...ranges.map(r => r.first)) : 1000)
  const last = $derived(ranges.length ? Math.max(...ranges.map(r => r.last)) : 9999)

  function initialYear() {
    const requested = Number(query.get('year'))
    if (Number.isInteger(requested) && requested >= 1000 && requested <= 9999) return requested
    // The current year can fall between two disjoint saved ranges.
    let nearest
    for (const range of ranges) {
      const candidate = Math.max(range.first, Math.min(range.last, today))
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
  const validYear = $derived(Number.isInteger(year) && year >= 1000 && year <= 9999)
  const settings = $derived(`&year=${year}&basis=${basis}${query.has('start_month') ? `&start_month=${start}` : ''}${ids ? `&ids=${selected.map(v => v.id).join(',')}` : ''}${onlyGaps ? '&gaps=1' : ''}`)
  const inYear = $derived(ranges.filter(r => year >= r.first && year <= r.last))

  function applySelection(event) {
    event.preventDefault()
    const params = new URLSearchParams(`recurring=all${settings}`)
    if (choices.length === recurring.length) params.delete('ids')
    else params.set('ids', choices.join(','))
    choosing = false
    go(`#/views?${params}`, { replace: true })
  }

  function changeStart(event) {
    const params = new URLSearchParams(`recurring=all${settings}`)
    params.set('start_month', event.currentTarget.value)
    go(`#/views?${params}`, { replace: true })
  }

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
      <a class="link" href={scopedHash(`#/views?${back}`)}><Icon name="left" size={16} />{title}</a>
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
          <h2 dir="auto">{comparing ? title : view.name}</h2>
          {#if period}<p>{t('views.coverageRange', period)}</p>{/if}
          {#if validYear && start !== 1}<p>{cycleLabel(year, start)}</p>{/if}
        </div>
        <div class="controls">
          {#if first === last && year === first}
            <b>{year}</b>
          {:else}
            <div class="years">
              <button aria-label={t('views.previousYear')} disabled={!validYear || year <= first} onclick={() => adjust(Math.min(year - 1, last), basis)}><Icon name="left" /></button>
              <input aria-label={t('views.coverageYear')} type="number" inputmode="numeric" min={first} max={last} value={year} required
                     oninput={e => adjust(e.currentTarget.valueAsNumber, basis)} />
              <button aria-label={t('views.nextYear')} disabled={!validYear || year >= last} onclick={() => adjust(Math.max(year + 1, first), basis)}><Icon name="chev" /></button>
            </div>
          {/if}
          {#if comparing}
            <label><span>{t('views.yearStart')}</span>
              <select class="input" aria-label={t('views.yearStart')} value={start} onchange={changeStart}>
                {#each Array(12) as _, i}
                  <option value={i + 1}>{formatDate(new Date(2025, i, 1), { month: 'long' })}</option>
                {/each}
              </select>
            </label>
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
      {#if comparing}
        <button class="link" aria-expanded={choosing} onclick={() => choosing = !choosing}>
          {t('views.choose')} <Icon name="chev" size={14} />
        </button>
        {#if choosing}
          <form onsubmit={applySelection}>
            <div class="choices">
              {#each recurring as item (item.id)}
                <label><input type="checkbox" bind:group={choices} value={item.id} /><bdi>{item.name}</bdi></label>
              {/each}
            </div>
            <button class="btn sm primary" disabled={!choices.length}>{t('views.compareSelected', { count: choices.length })}</button>
            <button type="button" class="link" onclick={() => choices = recurring.map(v => v.id)}>{t('views.selectAll')}</button>
            <button type="button" class="link" onclick={() => choices = []}>{t('views.clearSelection')}</button>
          </form>
        {/if}
      {/if}
      {#if comparing && !selected.length}
        <p role="status">{t('views.unavailableSelection')}</p>
      {:else if !validYear}
        <p role="status">{t('views.coverageYearHint', { first, last })}</p>
      {:else if (period || comparing) && !inYear.length}
        <p role="status">{t('views.outside')}</p>
      {:else if comparing}
        <div class="options">
          <label><input type="checkbox" checked={onlyGaps} onchange={e => adjust(year, basis, e.currentTarget.checked)} />{t('views.onlyGaps')}</label>
          <span>{t('views.compareLegend')}</span>
        </div>
        <div class="matrix">
          <div class="months" aria-hidden="true">
            <span></span>
            {#each Array(12) as _, i}<span>{formatDate(new Date(year, start - 1 + i, 1), { month: 'short' })}</span>{/each}
          </div>
          {#each inYear as item (item.view.id)}
            <ViewMonths view={item.view} {year} {start} {basis} {onlyGaps} compare="&compare=1{settings}" />
          {/each}
          <p class="empty" role="status">{t(onlyGaps ? 'views.noGaps' : 'views.outside')}</p>
        </div>
      {:else}
        <ViewMonths {view} {year} {start} {basis}>
          {#snippet children(data, strip)}
            {@const requested = initialMonth && data.months.find(m => m.number === initialMonth)}
            {#if requested && requested.outside}
              <p role="status">{cycleLabel(requested.year, requested.number, 1)} · {t('views.outside')}</p>
            {/if}
            <ViewChecklist id={view.id} {year} {start} {basis} {data} {strip} {initialMonth} />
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
  .years button, .link { border: 0; background: none; padding: 0; }
  .link[aria-expanded=true] :global(svg) { transform: rotate(90deg); }
  form { display: flex; flex-wrap: wrap; gap: 10px 16px; padding: 12px 0; border-bottom: 1px solid var(--line); }
  .choices { width: 100%; display: grid; grid-template-columns: repeat(auto-fit, minmax(min(230px, 100%), 1fr)); max-height: 35vh; overflow: auto; }
  .choices label { cursor: pointer; justify-content: start; min-height: 36px; color: var(--ink); overflow-wrap: anywhere; }
  .choices input { flex: none; accent-color: var(--accent); }
  .link { gap: 5px; font-size: .85rem; min-height: 34px; text-decoration: none; font-weight: 570; color: var(--accent); }
  .panel { padding: 20px 22px; border-radius: var(--r); background: var(--surface); border: 1px solid var(--line); container-type: inline-size; }
  .heading { margin-bottom: 16px; flex-wrap: wrap; gap: 14px; }
  h2 { font-size: 1.2rem; overflow-wrap: anywhere; letter-spacing: -.02em; }
  .controls { min-width: 0; font-size: .87rem; gap: 16px; flex-wrap: wrap; }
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
    .controls label { flex: 1 1 10rem; flex-direction: column; align-items: stretch; gap: 4px; }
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
