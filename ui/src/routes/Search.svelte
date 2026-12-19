<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t as translate } from "../lib/i18n.svelte.js";
  import { scopedHash as filingHref } from '../lib/systems.svelte.js'
  import { onDestroy, untrack } from 'svelte'
  import { search, listLanguages, resolveAddress } from '../lib/api.js'
  import { isCanonicalFilingAddress, resolvedFilingAddressHash } from '../lib/filing-address.js'
  import { route, go } from '../lib/router.svelte.js'
  import { fmtDate, formatNumber, isHighSensitivity, plural } from '../lib/format.js'
  import { displayLanguage, languageCode } from '../lib/locale-options.js'
  import { addDays, localISODate } from '../lib/intelligence.js'
  import Icon from '../lib/Icon.svelte'
  import { createQueryAssistant } from '../lib/queryAssist.js'

  let { results, openResult, onScopeChange } = $props()
  let returningPage = untrack(() => results?.entry === history.state?.scrollKey ? results?.searchPage : null)

  const urlQuery = $derived(route.query.get('q') || '')
  const urlLanguage = $derived((route.query.get('lang') || '').trim().toLowerCase())
  let q = $state('')
  let lang = $state('')
  let hits = $state.raw([])
  // Only exact mark pairs carry meaning. All parts, including any other
  // markup from the document, go through Svelte's normal text escaping.
  const snippets = $derived(hits.map(hit => hit.snippet && !isHighSensitivity(hit.sensitivity)
    ? hit.snippet.split(/<mark>(.*?)<\/mark>/gs) : []))
  const pageSize = 25
  let count = $state(0)
  let page = $state(1)
  let loading = $state(false)
  let err = $state('')
  let searched = $state(false)
  let languages = $state([])
  let activeController
  let suggestions = $state([])
  const queryAssistant = createQueryAssistant((next) => (suggestions = next))
  onDestroy(() => {
    queryAssistant.dispose()
    activeController?.abort()
  })

  function publishEmptyScope() {
    onScopeChange?.({
      label: translate("search.allDocuments"), query: '', document_ids: [], jd_category_id: 0,
      sensitivity: '', tag_ids: [], correspondent_ids: [],
      created_at_gte: null, created_at_lte: null, language: lang,
    })
  }

  // Load the language facet once on mount so the filter chips have
  // observed codes + counts to render.
  ;(async () => {
    try {
      const res = await listLanguages()
      languages = res?.languages || []
    } catch { /* facet is optional */ }
  })()

  async function run(requestPage = 1) {
    activeController?.abort()
    err = ''
    // Pagination and Back belong to the submitted query, not an unsubmitted edit.
    const query = urlQuery.trim()
    if (!query && !lang) {
      activeController = undefined
      loading = false; hits = []; count = 0; searched = false
      publishEmptyScope()
      return
    }
    const requestLang = lang
    activeController = new AbortController()
    const { signal } = activeController
    loading = true; searched = true
    try {
      if (isCanonicalFilingAddress(query)) {
        // A missing category is ordinary text, such as the price 10.15.
        const result = await resolveAddress(query, signal).catch(ex => { if (ex?.status === 404) return null; throw ex })
        if (signal.aborted) return
        if (result) {
          go(resolvedFilingAddressHash(result))
          return
        }
      }
      const params = { page: requestPage, page_size: pageSize }
      if (requestLang) params.lang = requestLang
      onScopeChange?.({
        label: translate("search.currentSearchResults"),
        query,
        document_ids: [], jd_category_id: 0, sensitivity: '',
        tag_ids: [], correspondent_ids: [], created_at_gte: null, created_at_lte: null,
        language: requestLang,
      })
      for (;;) {
        const res = await search(query, params, signal)
        if (signal.aborted) return
        // A page can disappear while viewing a document or paging through results.
        const lastPage = Math.ceil(res.count / pageSize)
        if (lastPage > 0 && params.page > lastPage) {
          params.page = lastPage
          continue
        }
        page = params.page
        hits = res.results
        count = res.count ?? hits.length
        break
      }
    } catch (ex) {
      if (signal.aborted) return
      err = ex.message || translate("search.searchFailed")
      hits = []
      count = 0
      searched = false
    } finally {
      if (!signal.aborted) {
        activeController = undefined
        loading = false
      }
    }
  }

  // Two rich queries shown before the first search; each runs when chosen.
  const today = localISODate()
  const examples = [
    { query: `is:inbox added:>=${addDays(today, -30)}`, label: translate("search.exampleRecentInbox") },
    { query: `date-role:expiry date:>=${today}`, label: translate("search.exampleUpcomingExpiry") },
  ]

  function runExample(query) {
    q = query
    navigateToQuery()
  }

  function navigateToQuery() {
    const query = q.trim()
    // Equivalent URL encodings (e.g. %20 and +) don't change the route values.
    if (query === urlQuery && lang === urlLanguage) {
      queryAssistant.clear()
      run()
      return
    }
    const params = new URLSearchParams()
    if (query) params.set('q', query)
    if (lang) params.set('lang', lang)
    go(`#/search${params.size ? `?${params}` : ''}`)
  }

  const selectedLanguage = $derived(languages.some(item => item.code === lang) ? lang : languageCode(lang))

  function setLang(code) {
    lang = code === selectedLanguage ? '' : code
    navigateToQuery()
  }

  function followResult(event, id) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return
    event.preventDefault()
    // Keep the applied query and its marked passages in the scoped result
    // context only. New tabs and copied links are ordinary document URLs.
    openResult(id, {
      ids: hits.map(hit => hit.id), entry: history.state?.scrollKey, searchPage: page,
      searchQuery: urlQuery.trim(), snippets,
    })
  }

  function submit(e) {
    e.preventDefault()
    navigateToQuery()
  }
  $effect(() => {
    const query = urlQuery
    const language = urlLanguage
    // Only applied URL values trigger a search; typing and pagination do not.
    untrack(() => {
      q = query
      lang = language
      queryAssistant.clear()
      run(returningPage ?? 1)
      returningPage = null
    })
  })
  const pages = $derived(Math.ceil(count / pageSize))
</script>

<div class="content-narrow">
  <form class="toolbar" onsubmit={submit}>
    <input class="input" style="flex:1" dir="auto" placeholder={translate("search.searchTextOrUseJdTagFrom")}
           bind:value={q} list="search-query-suggestions" oninput={queryAssistant.input} oncompositionend={queryAssistant.input} />
    <button class="btn primary">{translate("search.search")}</button>
  </form>
  <datalist id="search-query-suggestions">
    {#each suggestions as suggestion (suggestion.query)}
      <option value={suggestion.query}>{suggestion.value}</option>
    {/each}
  </datalist>

  {#if languages.length || lang}
    <div style="display:flex;flex-wrap:wrap;gap:6px;margin:6px 0 12px;align-items:center">
      <span class="sub">{translate("search.language")}</span>
      <button class="pill" class:accent={!lang} aria-pressed={!lang} type="button" onclick={() => setLang('')}>{translate("search.all")}</button>
      {#each languages as l}
        <button class="pill" class:accent={selectedLanguage === l.code} aria-pressed={selectedLanguage === l.code} title={l.code} type="button" onclick={() => setLang(l.code)}>
          <bdi>{displayLanguage(l.code)}</bdi> <span class="sub">({formatNumber(l.count)})</span>
        </button>
      {/each}
    </div>
  {/if}

  {#if err}<div class="err">{err}</div>{/if}

  {#if loading && !hits.length}
    <div class="index">{#each Array(4) as _}<div class="irow"><div class="skel" style="width:70%"></div></div>{/each}</div>
  {:else if searched && hits.length === 0}
    <div class="empty"><Icon name="search" size={56} /><b>{translate("search.nothingMatched")}</b><span>{translate("search.tryFewerWords")}</span></div>
  {:else if !searched && !q.trim()}
    <div class="search-examples">
      <span class="search-examples-label">{translate("search.tryAQuery")}</span>
      {#each examples as example (example.query)}
        <button class="search-example" type="button" onclick={() => runExample(example.query)}>
          <code>{example.query}</code><span>{example.label}</span>
        </button>
      {/each}
    </div>
  {:else if hits.length}
    <p class="sub" role="status" style="color:var(--muted);margin:0 0 10px">{loading ? translate("common.loading") : plural("search.resultCount", count)}</p>
    <div class="index" inert={loading} aria-busy={loading}>
      {#each hits as h, index (h.id)}
        <a class="irow filing-row" href={filingHref(`#/doc/${h.id}`)} onclick={event => followResult(event, h.id)} style="align-items:flex-start">
          <span class="dot accent" style="margin-top:7px"></span>
          <span class="filing-code filing-code-column" style="margin-top:2px">{h.jd_address || h.jd_category_code || ''}</span>
          <span class="grow">
            <span class="title" dir="auto" style="display:block">{h.title || translate("search.documentValue", { "id": h.id })}</span>
            {#if h.archive_serial_number != null}<span class="chip">{translate("common.asnValue", { value: String(h.archive_serial_number) })}</span>{/if}
            {#if snippets[index].length}
              <span class="sub" dir="auto" style="display:block;white-space:normal;overflow-wrap:anywhere">
                {#each snippets[index] as part, i}{#if i % 2}<mark>{part}</mark>{:else}{part}{/if}{/each}
              </span>
            {/if}
          </span>
          <span class="sub">{fmtDate(h.created_at)}</span>
        </a>
      {/each}
    </div>
    {#if pages > 1}
      <div class="pager" inert={loading}>
        <button class="btn sm" disabled={page <= 1} onclick={() => run(page - 1)}>{translate("search.prev")}</button>
        <span>{translate("search.pageValueOfValue", { "page": page, "pages": pages })}</span>
        <button class="btn sm" disabled={page >= pages} onclick={() => run(page + 1)}>{translate("search.next")}</button>
      </div>
    {/if}
  {/if}
</div>
