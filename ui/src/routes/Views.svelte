<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t as translate } from "../lib/i18n.svelte.js";
  import { getAbortSignal, onDestroy, tick, untrack } from 'svelte'
  import { session } from '../lib/session.svelte.js'
  import { scopedHash as filingHref } from '../lib/systems.svelte.js'
  import { listAllSavedViews, createSavedView, patchSavedView, deleteSavedView,
           listDocuments, listAllTags, listCorrespondents, listCustomFields, createTaxon } from '../lib/api.js'
  import {
    canonicalSavedViewQuery,
    savedViewHash,
    extractFieldPresence,
    fieldPresenceSelection,
    parseFieldPresenceSelection,
    parseSavedViewFilters,
  } from '../lib/documentFilters.js'
  import { SENSITIVITY_OPTIONS, customFieldLabel, formatDate, formatNumber, plural, sensitivityLabel } from '../lib/format.js'
  import { DATE_ROLES, intelligenceRoleLabel, localISODate } from '../lib/intelligence.js'
  import Icon from '../lib/Icon.svelte'
  import ISODateInput from '../lib/ISODateInput.svelte'
  import RuleWorkspace from '../lib/RuleWorkspace.svelte'
  import ViewCoverage from '../lib/ViewCoverage.svelte'
  import ViewMonths from '../lib/ViewMonths.svelte'
  import { cycleStart, cycleYear } from '../lib/viewCycle.js'
  import RuleRow from '../lib/RuleRow.svelte'
  import RuleEmpty from '../lib/RuleEmpty.svelte'
  import RuleSection from '../lib/RuleSection.svelte'
  import ConfirmDialog from '../lib/ConfirmDialog.svelte'
  import { go, route } from '../lib/router.svelte.js'

  let { notify, canShare = false, startCreate = false, createQuery = '', createDocumentIDs = '', jdCategories = [] } = $props()
  let views = $state([])
  let loading = $state(true)
  let loadError = $state('')
  let saving = $state(false)
  let saveError = $state('')
  let editorOpen = $state(false)
  const coverage = $derived(route.query.get('recurring'))
  const recurring = $derived(views.filter(view => view.filters.coverage))
  const ordinary = $derived(views.filter(view => !view.filters.coverage))
  let columns = $state(1)
  let showAll = $state(false)
  const limit = $derived(columns === 1 ? 3 : columns * 2)
  const trackers = $derived(showAll || recurring.length <= limit ? recurring : recurring.slice(0, limit))
  const validMonth = /^[1-9]\d{3}-(0[1-9]|1[0-2])$/
  const invalidRange = $derived(nv.coverage && (!validMonth.test(nv.coverage.from) || !validMonth.test(nv.coverage.to) || nv.coverage.from > nv.coverage.to))
  let editing = $state(null)
  let nameInput = $state()
  let tags = $state([]), corrs = $state([]), customFields = $state([])
  let visibleFilters = $state([])
  let matchCount = $state(null)
  let matchLoading = $state(false)
  let matchError = $state(false)
  const filingCategories = $derived(jdCategories.filter((category) => !category.is_area))
  let facets = $state('idle')
  let newEntry = $state(null)
  let listController
  let nv = $state(emptyView())
  let deleteRequest = $state(null)
  let deleteBusy = $state(false)

  const filterFields = {
    tag: 'tags__id__in',
    corr: 'correspondents__id__in',
    jd: 'jd_category_id',
    sens: 'sensitivity',
  }
  const VIEW_FILTERS = [
    { kind: 'jd', label: translate('views.filingCategory'), keys: ['jd'] },
    { kind: 'tag', label: translate('views.tag'), keys: ['tag'] },
    { kind: 'corr', label: translate('views.correspondent'), keys: ['corr'] },
    { kind: 'sender', label: translate('views.sender'), keys: ['sender'] },
    { kind: 'fieldPresence', label: translate("views.customField2"), keys: ['fieldPresence'] },
    { kind: 'sens', label: translate('views.sensitivity'), keys: ['sens'] },
    { kind: 'dates', label: translate('views.documentDate'), keys: ['dateFrom', 'dateTo', 'dateRole'] },
    { kind: 'q', label: translate("views.searchText2"), keys: ['q'] },
  ]
  const DEFAULT_VIEW_PATTERNS = [
    { value: 'waiting', label: translate("views.waitingToFile") },
    { value: 'taxes', label: translate("views.thisYearSTaxes") },
    { value: 'correspondent', label: translate("views.fromOneCorrespondent") },
  ]
  const viewPatterns = $derived.by(() => {
    const categories = filingCategories.filter((category) => !category.system)
    const selected = []
    const selectedIDs = new Set()
    const selectedAreas = new Set()
    const add = (category) => {
      selected.push({
        value: `category:${category.id}`,
        label: translate("views.valueValue", { "code": category.code, "name": category.name }),
      })
      selectedIDs.add(category.id)
    }
    for (const category of categories) {
      const area = String(category.area_code ?? '')
      if (selectedAreas.has(area)) continue
      selectedAreas.add(area)
      add(category)
      if (selected.length === 3) return selected
    }
    for (const category of categories) {
      if (selectedIDs.has(category.id)) continue
      add(category)
      if (selected.length === 3) return selected
    }
    for (const pattern of DEFAULT_VIEW_PATTERNS) {
      selected.push(pattern)
      if (selected.length === 3) return selected
    }
    return selected
  })

  function resetEditor() {
    editorOpen = false
    newEntry = null
    editing = null
    visibleFilters = []
    nv = emptyView()
  }

  function emptyView() {
    return { name: '', q: '', tag: '', corr: '', sender: '', jd: '', sens: '', dateFrom: '', dateTo: '', dateRole: '', fieldPresence: '', ids: [], shared: false, coverage: null }
  }

  function parseDocumentIDs(value) {
    return [...new Set(String(value || '').split(',')
      .map(id => Number(id.trim()))
      .filter(id => Number.isInteger(id) && id > 0))].slice(0, 100)
  }

  async function load() {
    listController?.abort()
    listController = new AbortController()
    const { signal } = listController
    loading = true
    loadError = ''
    try {
      const raw = await listAllSavedViews(signal)
      if (signal.aborted) return
      const current = localISODate().slice(0, 7)
      views = raw.map(view => {
        const filters = parseSavedViewFilters(view.filter_json)
        if (!filters.coverage) return { ...view, filters }
        const start = cycleStart(filters.coverage)
        const first = cycleYear(filters.coverage.from, start)
        const last = cycleYear(filters.coverage.to, start)
        return { ...view, filters, year: Math.max(first, Math.min(last, cycleYear(current, start))) }
      })
    } catch (ex) {
      if (!signal.aborted) loadError = ex.message || translate("views.couldNotLoadSavedViews2")
    } finally {
      if (!signal.aborted) loading = false
    }
  }


  function nameFor(items, id, fallback, format = (item) => item.name) {
    const item = items.find((candidate) => String(candidate.id) === String(id))
    return item ? format(item) : fallback
  }

  function filterSummary(filters) {
    const summary = []
    if (Array.isArray(filters.document_ids) && filters.document_ids.length) {
      summary.push(plural("views.savedDocumentCount", filters.document_ids.length))
    }
    if (filters.q) summary.push(filters.q === 'is:inbox' ? translate("views.inInbox") : filters.q)
    if (filters.jd_category_id) {
      summary.push(translate("views.filedUnderValue", { name: nameFor(filingCategories, filters.jd_category_id, translate("views.aCategory"), (category) => `${category.code} ${category.name}`) }))
    }
    if (filters.tags__id__in) summary.push(translate("views.tagValue", { tag: nameFor(tags, filters.tags__id__in, translate("views.selectedTag")) }))
    if (filters.correspondents__id__in) summary.push(translate("views.correspondentValue", { correspondent: nameFor(corrs, filters.correspondents__id__in, translate("views.selectedCorrespondent")) }))
    if (filters.sensitivity) summary.push(sensitivityLabel(filters.sensitivity))
    if (filters.ordering) summary.push(filters.ordering === 'title' ? translate("views.titleOrder") : filters.ordering === '-created_at' ? translate("views.newestFirst") : translate("views.customOrder"))
    return summary.join(' · ') || translate("views.allDocuments")
  }


  function knownFieldPresence(value) {
    const selection = parseFieldPresenceSelection(value)
    return selection && customFields.some((field) => field.name === selection.name)
  }

  function fieldPresenceLabel(value) {
    const selection = parseFieldPresenceSelection(value)
    if (!selection) return translate("views.savedCustomField")
    const field = customFields.find(candidate => candidate.name === selection.name)
    const name = field ? customFieldLabel(field) : selection.name
    return translate("views.valueValue2", { value: translate(selection.missing ? "views.missingValue" : "views.hasValue"), name })
  }

  function configuredFilters(draft) {
    return VIEW_FILTERS.filter((filter) => filter.keys.some((key) => {
      const value = draft[key]
      return Array.isArray(value) ? value.length > 0 : String(value || '').trim() !== ''
    })).map((filter) => filter.kind)
  }

  const availableFilters = $derived(VIEW_FILTERS.filter(filter => !visibleFilters.includes(filter.kind)))

  function addFilter(event) {
    const kind = event.currentTarget.value
    event.currentTarget.value = ''
    if (!kind || visibleFilters.includes(kind)) return
    visibleFilters = [...visibleFilters, kind]
  }

  function removeFilter(kind) {
    const filter = VIEW_FILTERS.find((candidate) => candidate.kind === kind)
    if (!filter) return
    for (const key of filter.keys) nv[key] = ''
    visibleFilters = visibleFilters.filter((candidate) => candidate !== kind)
  }

  function openCreate(q = '', ids = []) {
    editing = null
    const presence = extractFieldPresence(q)
    nv = { ...emptyView(), q: presence.query, fieldPresence: presence.selection, ids }
    openEditor()
  }

  function openPattern(kind) {
    editing = null
    nv = emptyView()
    let filters = []
    const category = String(kind).startsWith('category:')
      ? filingCategories.find((item) => `category:${item.id}` === kind)
      : null
    if (category) {
      nv.name = translate("views.valueValue", { "code": category.code, "name": category.name })
      nv.jd = String(category.id)
      filters = ['jd']
    } else if (kind === 'missing') {
      const to = localISODate().slice(0, 7)
      nv.coverage = { from: `${to.slice(0, 4)}-01`, to, basis: 'issued' }
      filters = ['tag', 'sender']
    } else if (kind === 'waiting') {
      nv.name = translate("views.waitingToFile")
      nv.q = 'is:inbox'
      filters = ['q']
    } else if (kind === 'taxes') {
      const year = new Date().getFullYear()
      nv.name = translate("views.thisYearSTaxes")
      nv.q = 'tax'
      nv.dateFrom = `${year}-01-01`
      nv.dateTo = `${year}-12-31`
      filters = ['q', 'dates']
    } else if (kind === 'correspondent') {
      nv.name = translate("views.fromOneCorrespondent")
      filters = ['corr']
    }
    openEditor(filters)
  }

  function openEdit(view) {
    if (view.owner_id) return
    editing = view
    // The builder always emits a quoted sender first. Leave free-form
    // expressions (including negations and additional senders) untouched.
    const query = view.filters.q || ''
    const sender = /^sender:"((?:\\.|[^"\\])*)"(?:\s|$)/.exec(query)
    const presence = extractFieldPresence(sender ? query.slice(sender[0].length) : query)
    nv = {
      ...emptyView(),
      name: view.name,
      sender: sender ? sender[1].replace(/\\(.)/g, '$1') : '',
      coverage: view.filters.coverage ? { ...view.filters.coverage } : null,
      q: presence.query,
      fieldPresence: presence.selection,
      ids: view.filters.document_ids || [],
      shared: !!view.shared,
    }
    for (const [field, key] of Object.entries(filterFields)) {
      nv[field] = String(view.filters[key] ?? '')
    }
    openEditor(nv.coverage ? [...new Set(['tag', 'sender', ...configuredFilters(nv)])] : null)
  }

  function openEditor(filters = null) {
    if (!nv.ids.length) loadFacets()
    saveError = ''
    visibleFilters = filters ?? configuredFilters(nv)
    editorOpen = true
    queueMicrotask(() => nameInput?.focus())
  }

  async function loadFacets() {
    if (facets === 'loading' || facets === 'ready') return
    facets = 'loading'
    const results = await Promise.allSettled([
      listAllTags().then(items => (tags = items)),
      listCorrespondents().then((r) => (corrs = r?.results || r || [])),
      listCustomFields().then((r) => (customFields = r?.results || r || [])),
    ])
    facets = results.every(result => result.status === 'fulfilled') ? 'ready' : 'error'
  }

  function sizeTrackers(header) {
    const observer = new ResizeObserver(() => {
      columns = Math.max(1, Math.min(4, Math.floor(header.clientWidth / 280)))
    })
    observer.observe(header)
    return { destroy: () => observer.disconnect() }
  }

  function focusInput(node) {
    node.focus()
  }

  function selectEntry(kind, value) {
    if (value === null) newEntry = { kind, name: '', error: '', busy: false }
    else nv[kind] = value
  }

  async function finishEntry() {
    const { kind } = newEntry
    newEntry = null
    await tick()
    document.getElementById(`view-${kind}`)?.focus()
  }

  async function createEntry() {
    const entry = newEntry
    const name = entry.name.trim()
    if (!name || entry.busy) return
    entry.busy = true
    entry.error = ''
    try {
      const tag = entry.kind === 'tag'
      const { id } = await createTaxon(tag ? 'tags' : 'correspondents', { name })
      const items = tag ? tags : corrs
      items.push({ id, name })
      if (entry !== newEntry) return
      nv[entry.kind] = entry.kind === 'sender' ? name : String(id)
      finishEntry()
    } catch (ex) {
      entry.error = ex.message || translate('peopleSettings.couldNotCreate')
      entry.busy = false
    }
  }

  function closeEditor() {
    if (saving || newEntry?.busy) return
    resetEditor()
    saveError = ''
    if (startCreate) go('#/views')
  }

  function draftFilters() {
    const filters = editing ? { ...editing.filters } : {}
    // The saved month window controls the checklist, not the document count.
    delete filters.coverage
    if (nv.ids.length) {
      filters.document_ids = nv.ids
      return filters
    }

    const draft = { ...nv }
    if (nv.coverage) {
      // Retain the chosen type as a picker value on the next edit.
      if (nv.tag) filters.tags__id__in = String(nv.tag).split(',').map(Number)
      else delete filters.tags__id__in
    }
    // Keep untouched legacy filters, including multi-value scopes.
    // Only changed selections join the rich query; ordering stays intact.
    for (const [field, key] of Object.entries(filterFields)) {
      if (String(filters[key] ?? '') === String(nv[field])) {
        draft[field] = ''
      } else {
        delete filters[key]
      }
    }
    const query = canonicalSavedViewQuery(draft, {
      tags,
      correspondents: corrs,
      categories: filingCategories,
    })
    if (query) filters.q = query
    else delete filters.q
    return filters
  }

  async function save(event) {
    event.preventDefault()
    if (!nv.name.trim() || saving || invalidRange || newEntry) return

    saveError = ''
    saving = true
    const draft = nv
    try {
      const filters = draftFilters()
      if (nv.coverage) filters.coverage = nv.coverage
      const body = {
        name: nv.name.trim(),
        filter_json: JSON.stringify(filters),
        shared: canShare && nv.shared,
      }
      let id = editing?.id
      if (editing) {
        await patchSavedView(id, body)
      } else {
        const created = await createSavedView({
          ...body,
          display: 'list',
          position: views.filter((view) => !view.owner_id).length,
        })
        id = created.id
      }
      if (listController.signal.aborted || nv !== draft) return
      notify?.(editing ? translate("views.viewUpdated") : translate("views.viewSaved"))
      resetEditor()
      if (filters.coverage) go(`#/views?recurring=${id}`)
      else if (startCreate) go('#/views')
      await load()
    } catch (ex) {
      if (nv === draft) saveError = ex.message || translate("views.couldNotSaveTheView")
    } finally {
      saving = false
    }
  }

  function remove(view) {
    if (deleteBusy || deleteRequest) return
    deleteRequest = view
  }

  async function confirmRemove() {
    const view = deleteRequest
    if (!view || deleteBusy) return
    deleteBusy = true
    try {
      await deleteSavedView(view.id)
      views = views.filter(candidate => candidate.id !== view.id)
      if (editing?.id === view.id) resetEditor()
      if (coverage === String(view.id)) go('#/views', { replace: true })
      notify?.(translate("views.viewDeleted"))
      deleteRequest = null
    } catch (ex) {
      notify?.(ex.message || translate("views.couldNotDelete"))
      deleteRequest = null
    } finally {
      deleteBusy = false
    }
  }

  $effect(() => {
    if (!editorOpen) {
      matchCount = null
      matchLoading = false
      matchError = false
      return
    }
    // Track filter values only. Adding an empty control or renaming the view
    // doesn't change which documents match.
    for (const filter of VIEW_FILTERS) {
      for (const key of filter.keys) nv[key]
    }
    nv.ids
    const signal = getAbortSignal()
    matchLoading = true
    matchError = false
    const timer = setTimeout(async () => {
      try {
        const result = await listDocuments({ ...draftFilters(), page_size: 1 }, signal)
        if (!signal.aborted) matchCount = result?.count ?? 0
      } catch {
        if (signal.aborted) return
        matchCount = null
        matchError = true
      } finally {
        if (!signal.aborted) matchLoading = false
      }
    }, 180)
    return () => clearTimeout(timer)
  })

  $effect(() => {
    if (!startCreate) return
    const q = createQuery
    const ids = parseDocumentIDs(createDocumentIDs)
    untrack(() => openCreate(q, ids))
    return resetEditor
  })

  onDestroy(() => listController.abort())
  load()
</script>

<svelte:window onkeydown={(event) => {
  if (!editorOpen || deleteRequest || event.isComposing || event.key !== 'Escape' || newEntry?.busy) return
  if (newEntry) finishEntry()
  else closeEditor()
}} />

<div class="views-page">
  {#if editorOpen}
    <RuleWorkspace class="view-builder"
                   title={editing ? translate("views.editView") : nv.coverage ? translate("views.checkMissing") : translate("views.newView")}
                   headingId="view-editor-heading">
      <form id="view-editor-form" onsubmit={save}>
        {#if saveError}<div class="err editor-error" role="alert">{saveError}</div>{/if}

        <div class="builder-name">
          <input class="input" dir="auto" bind:this={nameInput}
                 aria-label={translate("views.viewName")}
                 placeholder={translate(nv.coverage ? 'views.checkExample' : 'views.nameEGTaxDocumentsToReview')}
                 bind:value={nv.name}
                 required />
        </div>

        {#if nv.coverage}
          <RuleSection title={translate('views.coverage')} headingId="view-coverage-heading">
            <div class="period">
              <label>{translate('views.monthFrom')}
                <input class="input" type="month" min="1000-01" max="9999-12" required
                       placeholder={translate('views.monthFormat')} bind:value={nv.coverage.from} />
              </label>
              <label>{translate('views.monthTo')}
                <input class="input" type="month" min={nv.coverage.from} max="9999-12" required
                       placeholder={translate('views.monthFormat')} bind:value={nv.coverage.to} />
              </label>
              <label>{translate('views.coverageBasis')}
                <select class="input" bind:value={nv.coverage.basis}>
                  <option value="document">{translate('views.documentDate')}</option>
                  {#each DATE_ROLES as role}<option value={role}>{intelligenceRoleLabel(role)}</option>{/each}
                  <option value="any">{translate('views.coverageAny')}</option>
                </select>
              </label>
              {#if editing}
                <label>{translate('views.yearStart')}
                  <select class="input" value={cycleStart(nv.coverage)} onchange={e => nv.coverage.start_month = Number(e.currentTarget.value)}>
                    {#each Array(12) as _, i}
                      <option value={i + 1}>{formatDate(new Date(2025, i, 1), { month: 'long' })}</option>
                    {/each}
                  </select>
                </label>
              {/if}
            </div>
            <p class="period-hint" class:err={invalidRange}>{translate(invalidRange ? 'views.rangeError' : 'views.checkHint')}</p>
          </RuleSection>
        {/if}

        <RuleSection class="view-filter-section" title={translate("views.showDocumentsWhere")} headingId="view-filters-heading">
          {#if nv.ids.length}
            <div class="snapshot-note">
              <span class="snapshot-mark"><Icon name="docs" size={18} /></span>
              <span>
                <strong>{translate("views.exactDocumentSet")}</strong>
                <small>{plural("views.keepsDocumentCount", nv.ids.length)}</small>
              </span>
            </div>
          {:else}
            {#if facets === 'error'}
              <div class="err facet-error">
                <span>{translate("views.someFiltersCouldNotBeLoaded")}</span>
                <button type="button" class="btn sm" disabled={!!newEntry} onclick={loadFacets}>{translate("common.retry")}</button>
              </div>
            {/if}

            <div class="view-filters">
              {#each visibleFilters as kind, filterIndex (kind)}
                {@const adding = newEntry?.kind === kind}
                <div class="filter-row">
                  <span class="conjunction">{filterIndex ? translate('views.and') : ''}</span>
                  {#if kind === 'jd'}
                    <span class="field-token">{translate("views.filedUnder")}</span>
                    <span class="operator-token">{translate("views.is")}</span>
                    <select class="input filter-value" aria-label={translate("views.filingCategory")} bind:value={nv.jd}>
                      <option value="">{translate("views.chooseCategory")}</option>
                      {#each filingCategories as category}<option value={String(category.id)}>{category.code} {category.name}</option>{/each}
                      {#if nv.jd && !filingCategories.some(category => String(category.id) === String(nv.jd))}
                        <option value={nv.jd}>{translate("views.savedCategoryValue", { "jd": nv.jd })}</option>
                      {/if}
                    </select>
                  {:else if kind === 'tag' || kind === 'sender' || kind === 'corr'}
                    {@const tag = kind === 'tag'}
                    {@const sender = kind === 'sender'}
                    {@const items = tag ? tags : corrs}
                    {@const label = tag ? translate(nv.coverage ? 'views.typeTag' : 'views.tag')
                      : translate(sender ? 'views.sender' : 'views.correspondent')}
                    <span class="field-token">{label}</span>
                    <span class="operator-token">{translate("views.is")}</span>
                    {#if adding}
                      {@const prompt = translate(tag ? 'peopleSettings.newTagName' : 'peopleSettings.newCorrespondentName')}
                      <div class="filter-value new-entry">
                        <input class="input" dir="auto" placeholder={prompt} aria-label={prompt}
                               bind:value={newEntry.name} disabled={newEntry.busy} use:focusInput
                               onkeydown={(event) => {
                                 if (event.key === 'Enter' && !event.isComposing) {
                                   event.preventDefault()
                                   createEntry()
                                 }
                               }} />
                        <button type="button" class="btn sm" disabled={newEntry.busy || !newEntry.name.trim()} onclick={createEntry}>
                          {translate(newEntry.busy ? 'common.saving' : 'common.create')}
                        </button>
                        {#if newEntry.error}<span role="alert" class="err">{newEntry.error}</span>{/if}
                      </div>
                    {:else}
                      <select class="input filter-value" id="view-{kind}" aria-label={label}
                              bind:value={() => nv[kind], value => selectEntry(kind, value)}>
                        <option value="">{translate(tag ? 'views.chooseTag' : sender ? 'views.anySender' : 'views.chooseCorrespondent')}</option>
                        {#each items as item}<option value={sender ? item.name : String(item.id)}>{item.name}</option>{/each}
                        {#if nv[kind] && !items.some(item => (sender ? item.name : String(item.id)) === nv[kind])}
                          <option value={nv[kind]}>
                            {#if sender}{nv.sender}
                            {:else if tag}{translate('views.savedTagsValue', { tag: nv.tag })}
                            {:else}{translate('views.savedCorrespondentsValue', { corr: nv.corr })}{/if}
                          </option>
                        {/if}
                        {#if session.user?.role === 'admin'}
                          <option value={null} disabled={facets === 'loading' || !!newEntry || saving}>
                            {translate(tag ? 'peopleSettings.createTag' : 'peopleSettings.createCorrespondent')}
                          </option>
                        {/if}
                      </select>
                    {/if}
                  {:else if kind === 'fieldPresence'}
                    <span class="field-token">{translate("views.customField")}</span>
                    <span class="operator-token">{translate("views.is")}</span>
                    <select class="input filter-value" aria-label={translate("views.customFieldValue")} bind:value={nv.fieldPresence}>
                      <option value="">{translate("views.chooseFieldCondition")}</option>
                      {#each customFields as field}
                        <option value={fieldPresenceSelection(field.name)}>{translate("views.hasValueValue", { "name": customFieldLabel(field) })}</option>
                        <option value={fieldPresenceSelection(field.name, true)}>{translate("views.missingValueValue", { "name": customFieldLabel(field) })}</option>
                      {/each}
                      {#if nv.fieldPresence && !knownFieldPresence(nv.fieldPresence)}
                        <option value={nv.fieldPresence}>{fieldPresenceLabel(nv.fieldPresence)}</option>
                      {/if}
                    </select>
                  {:else if kind === 'sens'}
                    <span class="field-token">{translate("views.sensitivity")}</span>
                    <span class="operator-token">{translate("views.is")}</span>
                    <select class="input filter-value" aria-label={translate("views.sensitivity")} bind:value={nv.sens}>
                      <option value="">{translate("views.chooseSensitivity")}</option>
                      {#each SENSITIVITY_OPTIONS as option (option.value)}
                        <option value={option.value}>{option.label}</option>
                      {/each}
                      {#if nv.sens && !SENSITIVITY_OPTIONS.some(option => option.value === nv.sens)}
                        <option value={nv.sens}>{sensitivityLabel(nv.sens)}</option>
                      {/if}
                    </select>
                  {:else if kind === 'dates'}
                    <span class="field-token">{translate("views.documentDate")}</span>
                    <span class="operator-token">{translate("views.isWithin")}</span>
                    <div class="date-values">
                      <ISODateInput id="view-date-from" bind:value={nv.dateFrom} label={translate("views.documentDateFrom")} compact />
                      <span>{translate("views.to")}</span>
                      <ISODateInput id="view-date-to" bind:value={nv.dateTo} label={translate("views.documentDateTo")} compact />
                      <select class="input date-role" aria-label={translate("views.documentDateRole")} bind:value={nv.dateRole}>
                        <option value="">{translate("views.everyRole")}</option>
                        {#each DATE_ROLES as role}<option value={role}>{intelligenceRoleLabel(role)}</option>{/each}
                      </select>
                    </div>
                  {:else if kind === 'q'}
                    <span class="field-token">{translate("views.searchText")}</span>
                    <span class="operator-token">{translate("views.matches")}</span>
                    <input class="input filter-value search-value" dir="auto"
                           aria-label={translate("views.query")}
                           placeholder={translate("views.eGInvoiceIsTrash")}
                           bind:value={nv.q} />
                  {/if}
                  <button class="remove-filter" type="button" disabled={adding && newEntry.busy}
                          aria-label={adding ? translate('common.cancel') : translate("views.removeValueFilter", { "kind": VIEW_FILTERS.find(filter => filter.kind === kind)?.label || kind })}
                          onclick={() => adding ? finishEntry() : removeFilter(kind)}>
                    <Icon name="x" size={12} />
                  </button>
                </div>
              {/each}
            </div>

            {#if availableFilters.length}
              <div class="add-filter-row">
                <span class="plus-mark" aria-hidden="true">+</span>
                <select class="add-filter-select" value="" aria-label={translate("views.addViewFilter")} onchange={addFilter}>
                  <option value="">{translate("views.addAFilter")}</option>
                  {#each availableFilters as filter}<option value={filter.kind}>{filter.label}</option>{/each}
                </select>
                <span class="available-filter-hint">{availableFilters.map(filter => filter.label).join(' · ')}</span>
              </div>
            {/if}
          {/if}
        </RuleSection>

        {#if canShare}
          <RuleSection class="share-section" tone="quiet">
            <div class="share-heading">
              <button type="button" class="switch" role="switch"
                      aria-label={translate("views.shareThisView")} aria-checked={nv.shared}
                      onclick={() => (nv.shared = !nv.shared)}></button>
              <div>
                <h3>{translate("views.shareThisView")}</h3>
                <p>{translate("views.showsInEveryUserSViewsAnd")}</p>
              </div>
            </div>
          </RuleSection>
        {/if}
      </form>

      {#snippet footer()}
        <div class="footer-note">
          <span class="match-count" aria-live="polite">
            {#if matchLoading}
              <b>{translate("views.countingMatchingDocuments")}</b>
            {:else if matchError}
              <b>{translate("views.matchCountUnavailable")}</b>
            {:else}
              <b>{plural("views.matchingDocumentCount", matchCount ?? 0)}</b> {translate(nv.coverage ? "views.allDates" : "views.rightNow")}
            {/if}
          </span>
          {#if editing}
            <button class="delete-view" type="button" disabled={saving || deleteBusy || !!deleteRequest || !!newEntry} onclick={() => remove(editing)}>{translate("views.deleteView")}</button>
          {/if}
        </div>
        <div class="footer-actions">
          <button class="btn" type="button" disabled={saving || newEntry?.busy} onclick={closeEditor}>{translate("common.cancel")}</button>
          <button class="btn primary save-view" type="submit" form="view-editor-form"
                  disabled={saving || !!newEntry || invalidRange || !nv.name.trim()}>
            {saving ? translate("common.saving") : editing ? translate("views.saveChanges") : translate("views.saveView")}
          </button>
        </div>
      {/snippet}
    </RuleWorkspace>
  {:else if coverage !== null && !loading && !loadError}
    {#key coverage === 'all' ? `all:${route.query.get('ids')}:${route.query.get('start_month')}` : route.query.toString()}
      <ViewCoverage {recurring} view={views.find(view => view.id === Number(coverage))}
                    comparing={coverage === 'all'} onedit={openEdit} />
    {/key}
  {:else}
    {#snippet createRecurring()}
      <button class={recurring.length ? 'btn primary' : 'check-missing'} onclick={() => openPattern('missing')}>
        <Icon name="plus" size={16} /> {translate('views.checkMissing')}
      </button>
    {/snippet}
    {#if !loading && !loadError && recurring.length}
      <section class="recurring" aria-labelledby="recurring-heading">
        <header use:sizeTrackers>
          <h2 id="recurring-heading">{translate('views.coverage')} <small aria-hidden="true">{formatNumber(recurring.length)}</small></h2>
          {@render createRecurring()}
        </header>
        <div class="trackers" id="trackers" style:--columns={Math.min(columns, recurring.length)}>
          {#each trackers as view (view.id)}
            <ViewMonths {view} />
          {/each}
        </div>
        <footer>
          <a href={filingHref('#/views?recurring=all')}>{translate('views.compareAll')} <Icon name="chev" size={15} /></a>
          {#if recurring.length > limit}
            <button class="toggle" aria-controls="trackers" aria-expanded={showAll} onclick={() => showAll = !showAll}>
              {showAll ? translate('views.showFewer') : translate('views.showAll', { count: formatNumber(recurring.length) })}
              <Icon name="chev" size={15} />
            </button>
          {/if}
        </footer>
      </section>
    {/if}
    <RuleWorkspace class="views-panel"
                   title={translate(recurring.length ? 'views.savedViews' : 'views.views')}
                   description={translate("views.savedFiltersThatReopenExactlyWhereYou")}
                   headingId="views-heading">
      {#snippet actions()}
        <button class="btn primary new-view" onclick={() => openCreate()}>
          <Icon name="plus" size={15} /> {translate("views.newView")}
        </button>
      {/snippet}

      {#if loading}
        <div class="views-list" role="list" aria-label={translate("views.loadingSavedViews")}>
          {#each Array(3) as _}
            <div class="loading-row"><div class="skel"></div></div>
          {/each}
        </div>
      {:else if loadError}
        <RuleEmpty title={translate("views.couldNotLoadSavedViews")} description={loadError}>
          {#snippet actions()}
            <button class="btn sm retry-views" onclick={load}><Icon name="refresh" size={13} /> {translate("common.retry")}</button>
          {/snippet}
        </RuleEmpty>
      {:else}
        {#if !recurring.length}{@render createRecurring()}{/if}
        {#if !ordinary.length}
          <RuleEmpty title={translate(recurring.length ? 'dashboard.noSavedViewsYet' : 'views.noViewsYet')}
                     description={translate("views.aViewIsAFilterYouKeep")}
                     patterns={viewPatterns}
                     onselect={openPattern} />
        {/if}
      {/if}
      {#if !loading && !loadError && ordinary.length}
        <div class="views-list" role="list">
          {#each ordinary as view (view.id)}
            <RuleRow class="view-row"
                     title={view.name}
                     summary={filterSummary(view.filters)}
                     href={filingHref(savedViewHash(view))}
                     actionText={view.owner_id ? '' : translate("views.edit")}
                     actionLabel={translate("views.editValue", { "name": view.name })}
                     onaction={() => openEdit(view)}>
              {#snippet trailing()}
                <button class="calendar-check" title={translate('views.checkMonths', { name: view.name })}
                        aria-label={translate('views.checkMonths', { name: view.name })}
                        onclick={() => go(`#/views?recurring=${view.id}`)}><Icon name="calendar" /></button>
                {#if view.shared}
                  <span class="shared-pill" title={view.owner_id ? translate("views.sharedByUserValue", { "owner_id": view.owner_id }) : translate("views.sharedWithEveryUser")}>{translate("views.shared")}</span>
                {/if}
              {/snippet}
            </RuleRow>
          {/each}
        </div>
      {/if}
    </RuleWorkspace>
  {/if}
</div>

{#if deleteRequest}
  <ConfirmDialog
    title={translate("views.deleteTheViewValue", { "name": deleteRequest.name })}
    message={translate("views.theSavedFilterWillBeRemovedDocuments")}
    confirmLabel={translate("views.deleteView")}
    busyLabel={translate("views.deleting")}
    busy={deleteBusy}
    onConfirm={confirmRemove}
    onCancel={() => (deleteRequest = null)} />
{/if}

<style>
  .views-page {
    width: min(100%, 1240px);
    margin: 0 auto;
  }
  .new-view { padding: 9px 15px; }
  .views-list { background: var(--surface); }
  .shared-pill {
    padding: 2px 7px;
    border-radius: 999px;
    background: var(--tint);
    color: var(--accent);
    font-family: "Spline Sans Mono", ui-monospace, monospace;
    font-size: .6rem;
    font-weight: 700;
    letter-spacing: .04em;
    text-transform: uppercase;
    white-space: nowrap;
  }
  .loading-row {
    min-height: 68px;
    padding: 28px 18px;
    border-bottom: 1px solid var(--line);
  }
  .loading-row:last-child { border-bottom: 0; }
  .loading-row .skel { width: 48%; }
  .retry-views { margin-top: 10px; }
  .editor-error { margin: 14px 20px 0; }
  .builder-name {
    padding: 16px 20px;
    border-bottom: 1px solid var(--line);
  }
  .builder-name .input {
    width: min(100%, 430px);
    max-width: none;
  }
  .facet-error {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    margin-bottom: 12px;
  }
  .snapshot-note {
    display: flex;
    gap: 11px;
    max-width: 680px;
    padding: 13px;
    border: 1px solid color-mix(in srgb, var(--accent) 28%, var(--line));
    border-radius: 10px;
    background: var(--tint);
  }
  .snapshot-mark {
    display: grid;
    place-items: center;
    width: 34px;
    height: 34px;
    flex: none;
    border-radius: 9px;
    background: var(--surface);
    color: var(--accent);
  }
  .snapshot-note > span:last-child { display: flex; flex-direction: column; gap: 3px; }
  .snapshot-note strong { font-size: .82rem; }
  .snapshot-note small { color: var(--muted); font-size: .72rem; line-height: 1.45; }
  .recurring { margin-bottom: 20px; background: var(--surface); border: 1px solid var(--line); border-radius: var(--r); overflow: hidden; }
  .recurring header { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 4px 12px; padding: 12px 20px; }
  .recurring h2 { font-size: 1rem; }
  .recurring h2 small { margin-inline-start: 4px; font-size: .8rem; color: var(--muted); font-weight: 500; }
  .trackers {
    display: grid;
    grid-template-columns: repeat(var(--columns), minmax(0, 1fr));
    border-block: 1px solid var(--line);
    overflow: hidden;
  }
  .trackers > :global(*) { box-shadow: -1px 0 var(--line), 0 -1px var(--line); }
  .recurring footer { display: flex; justify-content: space-between; flex-wrap: wrap; }
  .recurring a, .check-missing, .toggle, .calendar-check {
    display: inline-flex; align-items: center; gap: 6px; min-height: 38px; color: var(--accent);
    text-decoration: none; font-size: .84rem; font-weight: 600; background: none; border: 0;
  }
  .check-missing { width: 100%; padding: 14px 20px; border-bottom: 1px solid var(--line); text-align: start; }
  .recurring footer a, .toggle { padding: 12px 20px; overflow-wrap: anywhere; }
  .toggle :global(svg) { transform: rotate(90deg); }
  .toggle[aria-expanded=true] :global(svg) { transform: rotate(-90deg); }
  .check-missing:focus-visible, .toggle:focus-visible { outline-offset: -3px; }
  .calendar-check { justify-content: center; color: var(--muted); min-width: 34px; border-radius: 6px; }
  @media (hover:hover) and (pointer:fine) {
    .recurring a:hover { text-decoration: underline; }
    .check-missing:hover, .toggle:hover, .calendar-check:hover { background: var(--tint); color: var(--accent); }
  }
  @media (pointer: coarse) {
    .calendar-check, .recurring a { min-height: 44px; min-width: 44px; }
  }
  .period { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(165px, 100%), 1fr)); gap: 10px; max-width: 760px; }
  .period label { display: grid; gap: 5px; min-width: 0; font-size: .8rem; font-weight: 600; }
  .period .input { width: 100%; min-width: 0; }
  .period-hint { font-size: .8rem; margin: 10px 0 0; }
  .period-hint:not(.err) { color: var(--muted); }
  .view-filters { display: grid; gap: 6px; }
  .filter-row {
    display: flex;
    align-items: center;
    gap: 8px;
    min-height: 36px;
    flex-wrap: wrap;
  }
  .conjunction {
    width: 30px;
    flex: 0 0 30px;
    color: var(--muted);
    font-size: .76rem;
    text-align: right;
  }
  .field-token,
  .operator-token {
    width: auto;
    min-width: 0;
    min-height: 34px;
    padding: 8px 11px;
    border: 1px solid var(--line);
    border-radius: 7px;
    background: var(--surface);
    font-size: .75rem;
    line-height: 1.25;
  }
  .field-token { min-width: 104px; font-weight: 600; }
  .operator-token { color: var(--muted); }
  .filter-value {
    width: min(100%, 300px);
    max-width: 300px;
  }
  .new-entry { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 6px; }
  .new-entry .input { min-width: 0; width: 100%; }
  .new-entry .err { grid-column: 1 / -1; overflow-wrap: anywhere; }
  .search-value {
    font-family: "Spline Sans Mono", ui-monospace, monospace;
    font-size: .74rem;
  }
  .date-values {
    display: flex;
    align-items: center;
    gap: 7px;
    min-width: 0;
    flex-wrap: wrap;
  }
  .date-values > span { color: var(--muted); font-size: .72rem; }
  .date-role { width: auto; min-width: 135px; }
  .remove-filter {
    display: inline-grid;
    place-items: center;
    width: 28px;
    height: 28px;
    padding: 0;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: var(--muted);
    cursor: pointer;
  }
  .remove-filter:hover { background: var(--surface-2); color: var(--ink); }
  .add-filter-row {
    display: flex;
    align-items: center;
    gap: 6px;
    margin: 10px 0 0 38px;
  }
  .plus-mark { color: var(--accent); font-weight: 700; }
  .add-filter-select {
    padding: 2px 20px 2px 0;
    border: 0;
    background-color: transparent;
    color: var(--accent);
    font-size: .75rem;
    font-weight: 650;
    cursor: pointer;
  }
  .available-filter-hint { color: var(--muted); font-size: .69rem; }
  .share-heading {
    display: flex;
    align-items: flex-start;
    gap: 10px;
  }
  .share-heading .switch { margin-top: 2px; }
  .share-heading h3 { margin: 0; font-size: .82rem; }
  .share-heading p { margin: 3px 0 0; color: var(--muted); font-size: .74rem; }
  .footer-note {
    display: flex;
    align-items: center;
    gap: 14px;
    min-width: 0;
    color: var(--muted);
    font-size: .72rem;
  }
  .match-count b { color: var(--ink); }
  .delete-view {
    padding: 4px 0;
    border: 0;
    background: transparent;
    color: var(--danger, #b42318);
    font-size: .72rem;
    cursor: pointer;
  }
  .footer-actions {
    display: flex;
    align-items: center;
    gap: 12px;
    flex: none;
  }
  .save-view { min-width: 112px; justify-content: center; }

  @media (max-width: 760px) {
    .filter-row { align-items: flex-start; }
    .date-values { flex: 1; }
  }
  @media (max-width: 520px) {
    .recurring header { padding: 8px 14px; }
    .recurring header .btn { margin-inline-start: auto; }
    .recurring footer a, .toggle { width: 100%; justify-content: center; padding: 12px 14px; }
    .toggle { border-top: 1px solid var(--line); }
    .builder-name { padding-left: 14px; padding-right: 14px; }
    .filter-row {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      align-items: center;
      row-gap: 0;
    }
    .conjunction, .operator-token { display: none; }
    .field-token { padding: 0; min-height: 0; border: 0; font-size: .8rem; }
    .filter-value,
    .date-values { grid-column: 1 / -1; width: 100%; max-width: none; }
    .remove-filter { grid-column: 2; grid-row: 1; width: 44px; height: 44px; }
    .add-filter-select { min-height: 44px; }
    .available-filter-hint { display: none; }
    .add-filter-row { margin-left: 0; }
    .date-values { display: grid; grid-template-columns: minmax(0, 1fr); }
    .date-values :global(.iso-date-input) { flex: none; width: 100%; max-width: none; }
    .date-role { width: 100%; }
    .footer-note { align-items: flex-start; flex-direction: column; gap: 5px; }
    .footer-actions { justify-content: flex-end; }
  }
  @media (max-width: 360px) {
    .views-page :global(.rule-workspace-actions .btn) { padding-inline: 6px; font-size: .8125rem; min-height: 44px; }
  }
</style>
