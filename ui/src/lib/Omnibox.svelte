<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { onDestroy } from 'svelte'
  import { t as translate } from "./i18n.svelte.js";
  // Combined command palette and query entry point.
  import { go } from './router.svelte.js'
  import { resolveAddress } from './api-core.js'
  import { isCanonicalFilingAddress, resolvedFilingAddressHash } from './filing-address.js'
  import { captureScope, scopeCurrent, scopedHash, systems } from './systems.svelte.js'
  import { session } from './session.svelte.js'
  import { recentDocuments } from './recentDocuments.js'
  import Icon from './Icon.svelte'

  let { pages = [], commands = [], canAsk = false, onAsk } = $props()
  let q = $state('')
  let open = $state(false)
  let selected = $state(null)
  let error = $state('')
  let queryVersion = 0
  let box, input
  const appleShortcut = typeof navigator !== 'undefined' && /Mac|iPhone|iPad|iPod/.test(navigator.platform)
  const shortcutLabel = appleShortcut ? translate("omnibox.k") : translate("omnibox.ctrlK")
  const shortcutKeys = appleShortcut ? translate("omnibox.metaK") : translate("omnibox.controlK")

  // Documents and saved views load on demand; their API modules stay out of
  // the initial page.
  const DOCUMENT_LIMIT = 5
  const SEARCH_DELAY = 200
  let documentHits = $state([])
  let recent = $state([])
  let views = $state(null)              // [{ id, name, href }] once loaded
  let settings = $state.raw([])
  let searchTimer
  let searchController

  function cancelSearch() {
    queryVersion++
    clearTimeout(searchTimer)
    searchController?.abort()
    searchController = undefined
  }
  onDestroy(cancelSearch)

  const query = $derived(q.trim())
  const needle = $derived(query.toLowerCase())
  function matches(label) {
    return label.toLowerCase().includes(needle)
  }

  const documentRows = $derived((query ? documentHits : recent).map(doc => ({
    key: `doc-${doc.id}`, ico: 'docs', href: scopedHash(`#/doc/${doc.id}`),
    label: doc.title || translate("omnibox.documentValue", { id: doc.id }),
  })))
  const viewRows = $derived(query ? (views || []).filter(view => matches(view.name)).slice(0, 3)
    .map(view => ({ key: `view-${view.id}`, ico: 'eye', href: view.href, label: view.name })) : [])
  const commandRows = $derived(commands.filter(c => matches(c.label)).slice(0, 6)
    .map((c, i) => ({ key: `cmd-${i}`, ico: c.ico, run: c.run, href: c.href, label: c.label })))
  const pageRows = $derived([...pages, ...settings].filter(p => matches(p.label)).slice(0, query ? 3 : 5)
    .map(p => ({ key: `page-${p.href}`, ico: p.ico || p.icon, href: p.href, label: p.label })))

  // Keyboard order is the rendered order: one flat list across the groups.
  const groups = $derived([
    { label: query ? translate("omnibox.documents") : translate("omnibox.recent"), rows: documentRows },
    { label: translate("omnibox.views"), rows: viewRows },
    { label: translate("omnibox.commands"), rows: commandRows },
    { label: translate("omnibox.pages"), rows: pageRows },
  ].filter(group => group.rows.length))
  const items = $derived(groups.flatMap(group => group.rows))
  // Results can arrive above a command the user already chose.
  const idx = $derived(selected ? items.findIndex(row => row.key === selected) : -1)
  $effect(() => {
    if (idx >= 0) box.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' })
  })

  function opened() {
    if (open) return
    open = true
    recent = session.user ? recentDocuments(session.user.user_id, systems.code).slice(0, DOCUMENT_LIMIT) : []
    if (!views) void loadViews()
    if (session.user?.role === 'admin' && !settings.length) {
      import('./configuration.js').then(({ ARCHIVE_SETTINGS_ITEMS }) => {
        // Automations already has a direct link in the main navigation.
        settings = ARCHIVE_SETTINGS_ITEMS.filter(item => item.name !== 'automations')
      }).catch(() => {})
    }
  }

  async function loadViews() {
    const scope = captureScope()
    try {
      const [{ listSavedViews }, { savedViewHash }] = await Promise.all([
        import('./api.js'), import('./documentFilters.js'),
      ])
      const res = await listSavedViews({ include: 'shared' })
      if (!open || !scopeCurrent(scope)) return
      views = (res?.results || res || []).map(view => ({
        id: view.id, name: view.name, href: scopedHash(savedViewHash(view)),
      }))
    } catch {
      views = []
    }
  }

  function handleInput(event) {
    open = true
    selected = null
    error = ''
    cancelSearch()
    documentHits = []
    const version = queryVersion
    const value = event.currentTarget.value.trim()
    if (event.isComposing || value.length < 2) return
    const scope = captureScope()
    searchTimer = setTimeout(async () => {
      try {
        const { search } = await import('./api.js')
        if (version !== queryVersion || !scopeCurrent(scope)) return
        searchController = new AbortController()
        const res = await search(value, { page_size: DOCUMENT_LIMIT, include_snippets: 0 }, searchController.signal)
        if (version === queryVersion && scopeCurrent(scope)) documentHits = res?.results || []
      } catch {
        // A partial rich query such as `field:` is still being typed.
      }
    }, SEARCH_DELAY)
  }

  async function activate(item) {
    if (item) {
      if (item.run) item.run()
      else if (item.href) go(item.href)
    } else if (query) {
      const value = query
      let result
      if (isCanonicalFilingAddress(value)) {
        cancelSearch()
        const version = queryVersion
        const scope = captureScope()
        try {
          result = await resolveAddress(value)
        } catch (ex) {
          // A missing category is ordinary text, such as the price 10.15.
          if (ex?.status !== 404) {
            if (scopeCurrent(scope) && version === queryVersion) error = ex.message || translate("omnibox.addressUnavailable")
            return
          }
        }
        if (!scopeCurrent(scope) || version !== queryVersion) return
      }
      go(result ? resolvedFilingAddressHash(result) : `#/search?q=${encodeURIComponent(value)}`)
    }
    close()
  }
  function close() {
    cancelSearch()
    open = false; selected = null; q = ''; error = ''; documentHits = []; views = null; input?.blur()
  }
  function restoreFocusWithoutMenu() {
    input?.focus()
    open = false
    selected = null
  }

  function ask() {
    const question = query
    close()
    onAsk?.(question, restoreFocusWithoutMenu)
  }

  function onKey(e) {
    if (e.isComposing) return
    if (e.key === 'Escape') { close(); return }
    if (!open) return
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const next = e.key === 'ArrowDown' ? Math.min(idx + 1, items.length - 1) : idx - 1
      selected = items[next]?.key ?? null
    } else if (e.key === 'Enter') { e.preventDefault(); activate(items[idx]) }
  }

  function globalKey(e) {
    if (!e.isComposing && (e.metaKey || e.ctrlKey) && e.key === 'k') {
      if (document.querySelector('dialog[open], [role="dialog"], [role="alertdialog"]')) return
      e.preventDefault(); input?.focus(); opened()
    }
  }
  function outside(e) { if (open && !box.contains(e.target)) close() }
</script>

<svelte:window onkeydown={globalKey} onmousedown={outside} />

<div class="omni" bind:this={box}>
  <Icon name="search" size={15} />
  <input bind:this={input} bind:value={q} type="search" dir="auto" placeholder={translate("omnibox.searchOrRunACommand")}
         maxlength="2000"
         autocomplete="off" spellcheck="false" aria-label={translate("omnibox.searchOrRunACommand")}
         aria-keyshortcuts={shortcutKeys} aria-controls={open ? 'omni-options' : undefined}
         aria-activedescendant={idx >= 0 ? `omni-${selected}` : undefined}
         onfocus={opened} oninput={handleInput} oncompositionend={handleInput}
         onkeydown={onKey} />

  {#if !open && !q}<kbd class="omni-shortcut" aria-hidden="true">{shortcutLabel}</kbd>{/if}

  {#if canAsk}
    <button type="button" class="omni-ask" aria-label={translate("omnibox.askYourDocuments")} title={translate("omnibox.askYourDocuments")}
            onmousedown={(e) => e.preventDefault()} onclick={ask}>
      <Icon name="ask" size={14} /><span>{translate("omnibox.ask")}</span>
    </button>
  {/if}

  {#if open}
    <div class="omni-drop" id="omni-options" role="listbox">
      {#if error}<p class="err" role="alert">{error}</p>{/if}
      {#each groups as group (group.label)}
        <div class="omni-lbl">{group.label}</div>
        {#each group.rows as row (row.key)}
          <button class="omni-row" id={`omni-${row.key}`} class:hot={row.key === selected} role="option" aria-selected={row.key === selected}
                  onmousedown={(e) => e.preventDefault()} onclick={() => activate(row)}>
            <Icon name={row.ico} size={13} /><span class="grow" dir="auto">{row.label}</span>
          </button>
        {/each}
      {/each}
      {#if query}
        <button class="omni-row all" class:hot={idx === -1}
                onmousedown={(e) => e.preventDefault()} onclick={() => activate()}>
          <Icon name="search" size={13} /><span class="grow">{translate("omnibox.searchEverythingForValue", { trim: query })}</span>
        </button>
      {/if}
    </div>
  {/if}
</div>
