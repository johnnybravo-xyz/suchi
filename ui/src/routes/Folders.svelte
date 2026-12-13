<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { getAbortSignal } from 'svelte'
  import { listDocumentFolders, listDocuments, qs } from '../lib/api.js'
  import { compareLocalized, fmtBytes, fmtDate, formatLabel, plural } from '../lib/format.js'
  import { t } from '../lib/i18n.svelte.js'
  import FolderIcon from '../lib/FolderIcon.svelte'
  import Icon from '../lib/Icon.svelte'
  import { go, route } from '../lib/router.svelte.js'
  import { scopedHash } from '../lib/systems.svelte.js'

  let { jdTree, taxonomyLoaded, taxonomyError, loadTaxonomy, openResult } = $props()
  const category = $derived(route.query.get('category'))
  const areaCode = $derived(route.query.get('area'))
  const root = $derived(category === null && areaCode === null)
  const area = $derived(root ? null : jdTree.find(a => category === null
    ? String(a.lo) === areaCode
    : a.categories.some(c => String(c.id) === category)))
  const folder = $derived(category === null ? null : area?.categories.find(c => String(c.id) === category))
  const parent = $derived(folder ? `#/folders?area=${area.lo}` : '#/folders')
  const page = $derived(Math.max(1, Number.parseInt(route.query.get('page'), 10) || 1))
  const pageSize = 50
  const defaultOrder = $derived(category === null ? 'code' : 'title')
  const ordering = $derived(route.query.get('ordering') || defaultOrder)
  const descending = $derived(ordering.startsWith('-'))
  const byName = $derived(category !== null || ordering === 'title' || ordering === '-title')
  const query = $derived(route.query.get('q') || '')
  let filter = $derived(route.query.get('q') || '')
  let retry = $state(0)
  const counts = $derived.by(() => {
    retry
    return listDocumentFolders(getAbortSignal())
  })
  const files = $derived.by(() => {
    retry
    // A literal title prefix, not a rich query. Apply it before server paging.
    const term = query.trim()
    const q = term && `title:${term.replace(/[\\:"<>=()*^{}\s]/gu, '\\$&')}`
    return listDocuments({ jd_category_id: folder.id, page, page_size: pageSize,
      ordering: descending ? '-title' : 'title', q }, getAbortSignal())
  })

  function listingHash(nextPage = 1, order = ordering) {
    return '#/folders' + qs({ area: areaCode, category, q: filter,
      ordering: order === defaultOrder ? undefined : order, page: nextPage > 1 ? nextPage : undefined })
  }

  // Folder matches are immediate. Debounce history updates and document reads together.
  $effect(() => {
    if (filter === query) return
    const hash = listingHash()
    const timer = setTimeout(() => go(hash, { replace: true }), 180)
    return () => clearTimeout(timer)
  })

  function range(area) {
    return `${area.lo}–${area.lo + 9}`
  }

  function folders(totals) {
    const needle = filter.trim().toLocaleLowerCase()
    const number = Number(needle)
    const rows = []
    for (const item of area ? area.categories : jdTree) {
      const count = area ? totals[item.id] : item.categories.reduce((n, c) => n + (totals[c.id] || 0), 0)
      if (!count) continue
      const code = area ? String(item.code) : range(item)
      const inRange = !area && number >= item.lo && number <= item.lo + 9
      if (needle && !inRange && !code.includes(needle) && !item.name.toLocaleLowerCase().includes(needle)) continue
      const href = area ? `#/folders?category=${item.id}` : `#/folders?area=${item.lo}`
      rows.push({ code, name: item.name, count, href })
    }
    if (byName) rows.sort((a, b) => compareLocalized(a.name, b.name))
    if (descending) rows.reverse()
    return rows
  }

  function move(event) {
    if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return
    event.preventDefault()
    const row = event.currentTarget
    const next = event.key === 'ArrowDown' ? row.nextElementSibling : row.previousElementSibling
    next?.focus()
  }

  function open(event, id, rows) {
    if (event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    openResult(id, { ids: rows.map(row => row.id), entry: history.state?.scrollKey })
  }
</script>

{#snippet loading()}
  <div role="status" aria-label={t('common.loading')}>
    {#each Array(3) as _}<div class="irow"><div class="skel" style="width:55%"></div></div>{/each}
  </div>
{/snippet}

{#snippet failed()}
  <div class="empty" role="alert">
    {taxonomyError || t('folders.loadError')}
    <button class="btn" onclick={() => taxonomyError ? loadTaxonomy() : retry++}>{t('common.retry')}</button>
  </div>
{/snippet}

{#snippet sortButton(key, label, selected)}
  <button aria-pressed={selected} title={selected ? t(descending ? 'folders.descending' : 'folders.ascending') : undefined}
          onclick={() => go(listingHash(1, selected && !descending ? `-${key}` : key), { replace: true })}>
    {label}
    {#if selected}<span class="direction" class:descending><Icon name="chev" size={12} /></span>{/if}
  </button>
{/snippet}

{#snippet header()}
  <div class="row heading">
    <div class="sort">
      {#if !folder}{@render sortButton('code', t('app.index'), !byName)}{/if}
      {@render sortButton('title', t('folders.name'), byName)}
    </div>
    <div class="details">
      {#if folder}<span class="date">{t('folders.added')}</span><span class="size">{t('folders.size')}</span>
      {:else}{t('folders.contents')}{/if}
    </div>
  </div>
{/snippet}

<div class="browser" class:root>
  <div class="tools">
    <nav aria-label={t('folders.path')}>
      {#if !root}
        <a class="up" href={scopedHash(parent)} aria-label={t('folders.up')}><Icon name="left" size={19} /></a>
        <a href={scopedHash('#/folders')}>{t('folders.all')}</a>
        {#if area}<Icon name="chev" size={14} />{/if}
      {/if}
      {#if folder}
        <a href={scopedHash(parent)}><span class="code">{range(area)}</span><bdi>{area.name}</bdi></a>
        <Icon name="chev" size={14} />
      {/if}
      {#if area}
        <strong aria-current="page"><span class="filing-code">{folder ? folder.code : range(area)}</span><bdi>{folder ? folder.name : area.name}</bdi></strong>
      {:else if root}
        <strong aria-current="page">{t('folders.all')}</strong>
      {/if}
    </nav>
    {#if root || area}
      <label class="find">
        <Icon name="search" size={15} />
        <input type="search" dir="auto" bind:value={filter} aria-label={t('folders.filter')}
               placeholder={folder ? t('folders.byName') : t('folders.byNameOrNumber')} />
      </label>
    {/if}
  </div>

  {#await counts}
    {@render loading()}
  {:then totals}
    {#if taxonomyError}
      {@render failed()}
    {:else if !taxonomyLoaded}
      {@render loading()}
    {:else if !root && !area}
      <p class="empty">{t('folders.unavailable')}</p>
    {:else if !folder}
      {@const rows = folders(totals)}
      <div class="index">
        {@render header()}
        {#each rows as item (item.href)}
          <a class="irow row" href={scopedHash(item.href)} onkeydown={move}>
            <span class="icon"><FolderIcon /><span class="filing-code">{item.code}</span></span>
            <bdi class="title">{item.name}</bdi>
            <span class="details">{plural('documents.documentCount', item.count)}</span>
            <span class="arrow"><Icon name="chev" size={16} /></span>
          </a>
        {:else}
          <p class="empty" role="status">{filter.trim() ? t('folders.noMatch') : root ? t('folders.empty') : t('folders.folderEmpty')}</p>
        {/each}
      </div>
      {#if rows.length && !filter.trim()}
        <footer>
          {plural(root ? 'folders.areaCount' : 'folders.folderCount', rows.length)}
          <span aria-hidden="true">·</span>
          {plural('documents.documentCount', rows.reduce((n, row) => n + row.count, 0))}
        </footer>
      {/if}
    {:else if !totals[folder.id]}
      <p class="empty" role="status">{t('folders.folderEmpty')}</p>
    {:else}
      <div class="index">
        {@render header()}
        {#if filter !== query}
          {@render loading()}
        {:else}
          {#await files}
            {@render loading()}
          {:then result}
            {#each result.results as doc (doc.id)}
              {@const format = formatLabel(doc.mime_type)}
              <a class="irow row" href={scopedHash(`#/doc/${doc.id}`)} onkeydown={move}
                 onclick={event => open(event, doc.id, result.results)}>
                <svg width="26" height="31" viewBox="0 0 27 32" role="img" aria-label={format || undefined}>
                  <path d="M5 1h12l7 7v21a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V3a2 2 0 0 1 2-2Z" stroke="#b1b9c4" fill="white" />
                  <path d="M17 1v7h7M7 12h12M7 15h9" stroke="#c0c7d1" fill="none" />
                  {#if format && format.length <= 4}
                    <rect x=".5" y="18" rx="2" width="24" height="10" fill={doc.mime_type === 'application/pdf' ? '#c85243' : '#467999'} />
                    <text x="12.5" y="25.5" text-anchor="middle" fill="white" font-size="8" font-weight="700">{format}</text>
                  {/if}
                </svg>
                <bdi class="title">{doc.title || t('documents.documentNumber', { id: doc.id })}</bdi>
                <span class="details">
                  {#if format}<span class="format" aria-hidden="true">{format} ·</span>{/if}
                  <span class="date">{fmtDate(doc.added_at)}</span>
                  <span class="size">{fmtBytes(doc.original_size)}</span>
                </span>
                <span class="arrow"><Icon name="chev" size={16} /></span>
              </a>
            {:else}
              <p class="empty" role="status">{query.trim() ? t('documents.noDocumentsMatch') : t('folders.folderEmpty')}</p>
            {/each}
            <footer>
              {plural('documents.documentCount', result.count)}
              {#if page > 1 || result.count > pageSize}
                {#if page > 1}<a class="btn" href={scopedHash(listingHash(page-1))}>{t('documents.previousPage')}</a>{/if}
                <span>{t('documents.pageValue', { number: page })}</span>
                {#if page * pageSize < result.count}<a class="btn" href={scopedHash(listingHash(page+1))}>{t('documents.nextPage')}</a>{/if}
              {/if}
            </footer>
          {:catch error}
            {#if error.code === 'bad_query'}<p class="empty" role="alert">{t('folders.shorterFilter')}</p>
            {:else}{@render failed()}{/if}
          {/await}
        {/if}
      </div>
    {/if}
  {:catch}
    {@render failed()}
  {/await}
</div>

<style>
  .browser { max-width: 1080px; margin: -5px auto 0; overflow-wrap: anywhere; }
  .tools, nav, nav a, strong, .find, .sort, button, .icon, .details, footer { display: flex; align-items: center; gap: 8px; }
  .tools { margin-bottom: 15px; gap: 14px; }
  nav { flex: 1; flex-wrap: wrap; min-width: 0; color: var(--muted); font-size: .875rem; }
  nav a, strong { min-width: 0; gap: 7px; }
  nav a { min-height: 36px; text-decoration: none; font-weight: 500; }
  .up { justify-content: center; width: 36px; border-radius: var(--r-sm); }
  strong { font-size: .94rem; color: var(--ink); font-weight: 630; }
  .code { font: 540 .75rem ui-monospace, monospace; color: var(--accent); white-space: nowrap; }
  .filing-code { font-size: .72rem; padding: 2px 5px; }
  .find { min-height: 36px; background: var(--surface); border: 1px solid var(--line-strong); border-radius: var(--r-sm); color: var(--muted); padding: 0 11px; }
  .find:focus-within { outline: 2px solid var(--accent); }
  input { width: 156px; min-width: 0; padding: 0; color: var(--ink); font: inherit; font-size: .82rem; background: none; border: 0; outline: none; }
  .row { display: grid; grid-template-columns: auto minmax(0, 1fr) auto 16px; align-items: center; gap: 12px; padding: 8px 18px; min-height: 56px; text-align: start; font-size: .91rem; }
  .heading { grid-template-columns: minmax(0, 1fr) auto 16px; border-bottom: 1px solid var(--line); min-height: 41px; padding-block: 0; }
  .sort { gap: 14px; }
  .sort button { padding: 0; min-height: 40px; gap: 4px; border: 0; background: none; }
  .sort button:first-child:not(:only-child) { min-width: 64px; }
  .root .sort button:first-child { min-width: 85px; }
  .heading .details, .sort button { color: var(--muted); font-weight: 560; font-size: .75rem; }
  .sort button[aria-pressed=true] { color: var(--ink); }
  .direction, .arrow { display: flex; color: var(--muted); }
  .direction { transform: rotate(-90deg); }
  .descending { transform: rotate(90deg); }
  .arrow { color: var(--faint); }
  .icon { gap: 12px; }
  .details { gap: 15px; font-size: .81rem; color: var(--muted); font-variant-numeric: tabular-nums; }
  .date { width: 8.5rem; }
  .size { width: 4.75rem; text-align: end; }
  .format { display: none; }
  footer { flex-wrap: wrap; padding: 12px 4px; font-size: .76rem; color: var(--muted); gap: 10px; }
  .index footer { padding-inline: 18px; }
  a, button { touch-action: manipulation; }
  .irow:focus-visible, .sort button:focus-visible { outline-offset: -2px; }
  .irow:active, .up:active { background: var(--tint); }
  @media (hover: hover) and (pointer: fine) {
    .sort button:hover, nav a:hover { color: var(--ink); }
    nav a:not(.up):hover { text-decoration: underline; text-underline-offset: 3px; }
    .up:hover { background: var(--surface-2); }
  }
  @media (pointer: coarse) {
    input { font-size: 16px; }
    nav a, .find, .sort button, .btn { min-height: 44px; }
  }
  @media (max-width: 665px) {
    .browser { margin: -8px -14px 0; }
    .tools { display: grid; grid-template-columns: 100%; gap: 7px; padding-inline: 14px; margin-bottom: 12px; }
    .find { min-height: 42px; }
    input { flex: 1; }
    nav { min-height: 42px; gap: 5px; }
    strong { font-size: .88rem; }
    .up { margin-inline-start: -10px; }
    .index { border-inline: 0; border-radius: 0; }
    .row { padding-inline: 14px; gap: 3px 10px; }
    .irow.row { grid-template-columns: auto minmax(0, 1fr) 14px; min-height: 66px; font-size: .875rem; }
    .icon, .row > svg, .arrow { grid-row: 1 / 3; }
    .icon { gap: 10px; }
    .arrow { grid-column: 3; }
    .title { align-self: end; }
    .details { grid-column: 2; align-self: start; flex-wrap: wrap; gap: 0 4px; font-size: .75rem; line-height: 1.45; }
    .heading .details { display: none; }
    .format { display: inline; }
    .date, .size { width: auto; }
    .date:not(:empty) + .size:not(:empty)::before { content: '· '; }
    footer { justify-content: center; padding: 14px; }
  }
</style>
