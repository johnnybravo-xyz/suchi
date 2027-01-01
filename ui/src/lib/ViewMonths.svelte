<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { getAbortSignal } from 'svelte'
  import { savedViewCoverage } from './api.js'
  import { savedViewHash } from './documentFilters.js'
  import { formatDate, formatList, formatNumber, plural } from './format.js'
  import { t } from './i18n.svelte.js'
  import { intelligenceRoleLabel } from './intelligence.js'
  import { scopedHash } from './systems.svelte.js'
  import Icon from './Icon.svelte'

  import { cycleStart, cycleYear, cycleLabel, trackerWindow } from './viewCycle.js'

  let { view, year, start, basis = 'saved', compare = '', onlyGaps = false, children } = $props()
  const period = $derived(view.filters.coverage)
  const now = new Date()
  const current = now.getFullYear()
  const tracker = $derived(year == null ? trackerWindow(period, now) : null)
  const firstMonth = $derived(start ?? tracker.start)
  const shownYear = $derived(year ?? tracker.year)
  const date = $derived(basis === 'saved' ? period.basis : basis)
  const dateLabel = $derived(date === 'document' ? t('views.documentDate') : date === 'any' ? t('views.coverageAny') : intelligenceRoleLabel(date))
  const href = $derived(scopedHash(savedViewHash(view) + compare))
  let visible = $state(false)
  let retry = $state(0)

  function whenVisible(node) {
    const observer = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting) return
      observer.disconnect()
      visible = true
    })
    observer.observe(node)
    return { destroy: () => observer.disconnect() }
  }

  const summary = $derived.by(() => {
    retry
    if (!visible && !children) return
    return savedViewCoverage(view.id, { year: shownYear, basis: date, start_month: firstMonth }, getAbortSignal())
  })

  function describe(counts) {
    const months = counts.months.map((count, i) => {
      const number = (firstMonth - 1 + i) % 12 + 1
      const year = number < firstMonth ? shownYear + 1 : shownYear
      const key = `${year}-${String(number).padStart(2, '0')}`
      const outside = period && (year < 1000 || year > 9999 || key < period.from || key > period.to)
      const finished = !outside && (year < current || (year === current && number <= now.getMonth()))
      return { year, number, key, count, outside, finished, gap: finished && !count }
    })
    const active = months.filter(m => !m.outside)
    const gaps = active.filter(m => m.gap)
    const finished = active.filter(m => m.finished).length
    const status = !finished ? t('views.noFinished') : gaps.length ? plural('views.checkCount', gaps.length) : t('views.allMatched')
    return { months, active, gaps, finished, status, unknown: counts.unknown }
  }

  function monthName(month, length) {
    return formatDate(new Date(month.year, month.number - 1, 1), { month: length })
  }
</script>

{#snippet strip(months)}
  <span class="strip" aria-hidden="true">
    {#each months as m}
      <i class:gap={m.gap} class:hit={!m.outside && !!m.count} class:upcoming={!m.outside && !m.finished && !m.count}></i>
    {/each}
  </span>
{/snippet}

{#snippet title(data)}
  <span class="name">
    <strong dir="auto">{view.name}</strong>
    {#if !compare}<Icon name="chev" size={15} />{/if}
  </span>
  <small class="meta">
    <span>{cycleLabel(shownYear, firstMonth, tracker?.length)} · {dateLabel}{#if view.shared} · {t('views.shared')}{/if}</span>
    {#if data}
      <span class="status" class:attention={data.gaps.length} class:complete={data.finished && !data.gaps.length}>
        {#if !data.finished}
          {t('views.notDue')}
        {:else if !data.gaps.length}
          {t('views.upToDate')}
        {:else if data.gaps.length <= 2}
          {t('views.checkNamed', { months: formatList(data.gaps.map(m => monthName(m, 'short')), { type: 'unit' }) })}
        {:else}
          {data.status}
        {/if}
      </span>
    {/if}
  </small>
{/snippet}

{#snippet row(data)}
  {#if compare}
    <div class="matrix-row">
      <a class="identity" {href}>
        <strong dir="auto">{view.name} <Icon name="chev" size={14} /></strong>
        <small class:attention={data.gaps.length}>{dateLabel} · {data.status}</small>
      </a>
      {#each data.months as m}
        {@const label = monthName(m, 'short')}
        {@const full = monthName(m, 'long')}
        {#if m.outside || (!m.finished && !m.count)}
          {@const hint = t(m.outside ? 'views.outside' : 'views.notDue')}
          <span class="cell" class:pending={!m.outside} title={hint} role="img" aria-label="{full} · {hint}"><span>{label}</span>{m.outside ? '–' : '·'}</span>
        {:else}
          {@const count = m.gap ? t('views.noMatch') : plural('documents.documentCount', m.count)}
          <a class="cell" class:gap={m.gap} href="{href}&month={m.number}" title="{full} · {count}"
             aria-label="{view.name} · {full} · {count}"><span>{label}</span>{m.gap ? '?' : formatNumber(m.count)}</a>
        {/if}
      {/each}
    </div>
  {:else}
    {@const focus = data.gaps[0] ?? data.active.findLast(m => m.finished) ?? data.active[0]}
    <a class="overview" href="{href}&year={cycleYear(focus.key, cycleStart(period))}">
      {@render title(data)}
      {@render strip(data.active)}
    </a>
  {/if}
{/snippet}

{#await summary}
  {#if children}<p role="status">{t('common.loading')}</p>{:else}<a class="overview" {href}>{@render title()}<span class="skel"></span></a>{/if}
{:then counts}
  {#if counts}
    {@const data = describe(counts)}
    {#if children}
      {@render children(data, strip)}
    {:else if !onlyGaps || data.gaps.length}
      {@render row(data)}
    {/if}
  {:else}
    <a class="overview" {href} use:whenVisible>{@render title()}<span class="skel"></span></a>
  {/if}
{:catch}
  <div class="failed" role="alert">
    {#if !children}<a {href}>{@render title()}</a>{/if}
    {t('views.coverageError')}
    <button class="btn sm" onclick={() => retry++}>{t('common.retry')}</button>
  </div>
{/await}

<style>
  a { text-decoration: none; }
  .overview, .matrix-row, .failed { font-size: .86rem; color: var(--muted); }
  .matrix-row, .failed { padding: 14px 20px; border-top: 1px solid var(--line); align-items: center; }
  .overview { display: flex; flex-direction: column; gap: 9px; padding: 16px 18px; min-height: 108px; }
  .name, .meta { display: flex; justify-content: space-between; gap: 3px 8px; overflow-wrap: anywhere; }
  .name { align-items: flex-start; line-height: 1.4; }
  .name :global(svg) { flex: none; margin-top: 2px; }
  .meta { flex-wrap: wrap; align-items: baseline; margin-top: auto; }
  .overview .skel { height: 8px; }
  .identity { display: grid; gap: 3px; overflow-wrap: anywhere; min-width: 0; }
  strong { font-weight: 640; color: var(--ink); }
  small { font-size: .78rem; color: var(--muted); }
  .status { font-weight: 550; }
  .attention { color: color-mix(in srgb, var(--warn) 82%, var(--ink)); }
  .complete { color: var(--ok); }
  .strip { display: flex; gap: 4px; }
  i { height: 8px; border-radius: 4px; flex: 1; background: var(--surface-2); }
  i.gap { background: color-mix(in srgb, var(--warn) 48%, var(--manila)); }
  i.hit { background: var(--accent); }
  i.upcoming { background: transparent; box-shadow: inset 0 0 0 1px var(--line-strong); }
  .matrix-row { display: grid; grid-template-columns: minmax(160px, 22%) repeat(12, minmax(0, 1fr)); gap: 6px; padding-inline: 0; }
  .cell {
    min-height: 44px; border-radius: 8px; display: grid; place-items: center; align-content: center;
    font-variant-numeric: tabular-nums; font-weight: 600; line-height: 1.4;
  }
  .cell span { display: none; font-size: .72rem; font-weight: 500; }
  .pending { border: 1px dashed var(--line-strong); }
  a.cell { color: var(--accent); background: var(--tint); }
  a.gap { color: color-mix(in srgb, var(--warn) 70%, var(--ink)); background: color-mix(in srgb, var(--manila) 80%, var(--surface)); }
  .failed { display: flex; flex-wrap: wrap; gap: 10px; font-size: .8rem; }
  .failed a { margin-right: auto; min-width: 0; }
  .overview:focus-visible { outline-offset: -3px; }
  @media (hover:hover) and (pointer:fine) {
    .overview:hover { background: var(--bg); }
    a:hover strong { color: var(--accent); }
    a.cell:hover { box-shadow: inset 0 0 0 1px currentColor; }
  }
  @container (max-width: 860px) {
    .matrix-row { grid-template-columns: repeat(12, minmax(0, 1fr)); gap: 5px; }
    .matrix-row .identity { grid-column: 1/-1; display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 3px 10px; margin-bottom: 4px; }
    .cell { min-height: 56px; }
    .cell span { display: block; }
  }
  @container (max-width: 650px) { .matrix-row { grid-template-columns: repeat(6, minmax(0, 1fr)); } }
  @media (max-width: 720px) {
    .overview { min-height: 0; gap: 7px; padding: 14px; }
  }
</style>
