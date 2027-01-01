<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t as translate } from "../lib/i18n.svelte.js";
  import { systems } from '../lib/systems.svelte.js'
  import { tick, untrack, onDestroy } from 'svelte'
  import { adminListUsers,
           getLLMSettings, saveLLMSettings, testLLMSettings, subscriptionLoginAction, getSubscriptionModels, saveSubscriptionModel,
           saveResearchContextMode, saveClassificationAutoApply, saveArchiveMatchingSettings,
           getVisionOCRSettings, saveVisionOCRSettings,
           getPreferences, savePreferences, getScanSettings, saveScanSettings, getIngestSettings, saveIngestSettings } from '../lib/api.js'
  import { isLocalEndpoint } from '../lib/net.js'
  import { ocrOption } from '../lib/locale-options.js'
  import { compareLocalized } from '../lib/format.js'
  import Icon from '../lib/Icon.svelte'

  let { section, notify } = $props()
  const RESEARCH_CONTEXT_MODES = [
    { id: 'focused', label: translate("configurationSection.focused"), bound: translate("configurationSection.1MatchingSectionUpTo1600Characters"), description: translate("configurationSection.lessTextForSmallerLocalModelsAndFaster") },
    { id: 'balanced', label: translate("configurationSection.balanced"), bound: translate("configurationSection.2MatchingSectionsUpTo3200Characters"), description: translate("configurationSection.recommendedForMostArchivesAndModels") },
    { id: 'detailed', label: translate("configurationSection.detailed"), bound: translate("configurationSection.3MatchingSectionsUpTo4800Characters"), description: translate("configurationSection.checksMorePlacesInLongDocumentsMayBe") },
  ]
  let loaded = $state(new Set())
  let loading = $state(new Set())
  let loadErrors = $state({})
  const LOAD_ERROR_MESSAGES = {
    users: translate("configurationSection.couldNotLoadArchiveUsers"),
    ingest: translate("configurationSection.couldNotLoadWatchedFolderSettings"),
    llm: translate("configurationSection.couldNotLoadClassificationSettings"),
    scan: translate("configurationSection.couldNotLoadScanProcessingSettings"),
    preferences: translate("configurationSection.couldNotLoadOcrAndBackupSettings"),
    vision: translate("configurationSection.visionLoadError"),
  }

  function loadOnce(key, fn) {
    if (loaded.has(key) || loading.has(key)) return
    loading = new Set([...loading, key])
    loadErrors = { ...loadErrors, [key]: '' }
    Promise.resolve()
      .then(fn)
      .then(() => { loaded = new Set([...loaded, key]) })
      .catch((ex) => {
        loadErrors = { ...loadErrors, [key]: ex.message || LOAD_ERROR_MESSAGES[key] || translate("configurationSection.couldNotLoadThisConfiguration") }
      })
      .finally(() => {
        const next = new Set(loading)
        next.delete(key)
        loading = next
      })
  }

  let busy = $state(false)
  let saveErrors = $state({})

  // Section form state.
  let owners = $state([])
  let modelDialogOpen = $state(false)
  let thresholdsOpen = $state(false)
  let researchOpen = $state(false)
  let researchOptions = $state()
  let llm = $state({
    endpoint_url: '', model: '', api_key: '', clear_api_key: false,
    egress_ack: false, confidence_threshold: 0.7,
    archive_enabled: true, archive_review_threshold: 0.5, archive_auto_threshold: 0.9,
  })
  let researchContextMode = $state('balanced')
  let autoApply = $state(false)
  let llmStatus = $state(null)
  let llmTesting = $state(false)
  let subscriptionProvider = $state('openai_chatgpt')
  let llmMode = $state('local')
  let modeDrafts = {}
  let loginCode = $state(null)
  let loginBusy = $state(false)
  let loginError = $state('')
  let subscriptionModels = $state([])
  let modelsLoading = $state(false)
  let modelsError = $state('')
  let modelSaving = $state(false)
  let modelSaveError = $state('')
  let modelsGeneration = 0
  let loginTimer
  let disposed = false
  let loginGeneration = 0
  onDestroy(() => { disposed = true; loginGeneration++; modelsGeneration++; clearTimeout(loginTimer) })

  async function toggleResearchOptions() {
    if (researchOpen) {
      researchOpen = false
      return
    }
    researchOpen = true
    await tick()
    researchOptions?.scrollIntoView({
      behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth',
      block: 'start',
    })
    researchOptions?.focus({ preventScroll: true })
  }

  async function loadSubscriptionModels() {
    const generation = ++modelsGeneration
    modelsLoading = true; modelsError = ''
    invalidateLLMTest()
    try {
      const result = await getSubscriptionModels(subscriptionProvider)
      if (disposed || generation !== modelsGeneration || llmMode !== 'subscription' || !llmStatus?.subscription_connected) return
      subscriptionModels = result.models || []
      if (!subscriptionModels.some(model => model.id === llm.model)) {
        const saved = llmStatus?.subscription_model
        llm.model = subscriptionModels.some(model => model.id === saved) ? saved : subscriptionModels[0]?.id || ''
      }
    } catch (ex) {
      if (!disposed && generation === modelsGeneration) { modelsError = ex.message || translate("configurationSection.couldNotLoadChatgptModels"); subscriptionModels = [] }
    } finally { if (!disposed && generation === modelsGeneration) modelsLoading = false }
  }

  async function persistSubscriptionModel() {
    const model = llm.model
    if (!model || modelSaving) return
    invalidateLLMTest()
    modelSaving = true; modelSaveError = ''
    try {
      const result = await saveSubscriptionModel(subscriptionProvider, model)
      if (disposed) return
      llmStatus = { ...llmStatus, subscription_model: result.subscription_model }
      notify?.(translate("configurationSection.modelSelectionSavedTestAndEnableItTo"))
    } catch (ex) {
      if (!disposed) modelSaveError = ex.message || translate("configurationSection.couldNotSaveModelSelection")
    } finally { if (!disposed) modelSaving = false }
  }

  async function startSubscriptionLogin() {
    clearTimeout(loginTimer)
    const generation = ++loginGeneration
    loginBusy = true; loginError = ''; loginCode = null
    try {
      const code = await subscriptionLoginAction(subscriptionProvider, 'start')
      if (disposed || generation !== loginGeneration) return
      loginCode = code
      loginTimer = setTimeout(() => pollSubscriptionLogin(generation), code.interval * 1000)
    } catch (ex) { if (!disposed && generation === loginGeneration) loginError = ex.message }
    finally { if (!disposed && generation === loginGeneration) loginBusy = false }
  }
  async function pollSubscriptionLogin(generation) {
    if (disposed || generation !== loginGeneration) return
    try {
      const result = await subscriptionLoginAction(subscriptionProvider, 'poll')
      if (disposed || generation !== loginGeneration) return
      if (result.pending) {
        loginTimer = setTimeout(() => pollSubscriptionLogin(generation), (loginCode?.interval || 5) * 1000)
      } else {
        loginCode = null
        llmStatus = { ...llmStatus, subscription_connected: true }
        invalidateLLMTest()
        if (llmMode === 'subscription') void loadSubscriptionModels()
        notify?.(translate("configurationSection.chatgptConnectedTestTheModelBeforeEnablingIt"))
      }
    } catch (ex) { if (!disposed && generation === loginGeneration) { loginError = ex.message; loginCode = null } }
  }
  async function endSubscriptionLogin(action) {
    loginGeneration++; clearTimeout(loginTimer); loginCode = null
    loginBusy = true; loginError = ''
    try {
      await subscriptionLoginAction(subscriptionProvider, action)
      if (disposed) return
      if (action === 'disconnect') {
        modelsGeneration++; modelsLoading = false; subscriptionModels = []; modelsError = ''; llm.model = ''
        llmStatus = { ...llmStatus, subscription_connected: false, active: llmStatus?.mode === 'subscription' ? false : llmStatus?.active }
        invalidateLLMTest()
      }
    } catch (ex) { if (!disposed) loginError = ex.message }
    finally { if (!disposed) loginBusy = false }
  }
  let llmTestResult = $state(null)
  let llmTestError = $state('')
  let llmTestGeneration = 0
  let prefs = $state.raw({ ocr_languages: [], ocr_engines: [] })
  let backupHours = $state()
  let ocrLanguages = $state.raw([])
  let ocrQuery = $state('')
  let customCode = $state('')
  let addedCodes = $state([])
  const httpOCR = $derived(prefs.ocr_engines?.includes('http'))
  const localOCR = $derived(!httpOCR || prefs.ocr_engines.length > 1)
  const ocrManaged = $derived(prefs.managed?.ocr_languages)
  const backupManaged = $derived(prefs.managed?.backup_interval_hours)
  const ocrChanged = $derived(!ocrManaged && ocrLanguages.join(',') !== prefs.ocr_languages.join(','))
  const backupChanged = $derived(!backupManaged && backupHours !== prefs.backup_interval_hours)
  const invalidHours = $derived(backupChanged && (!Number.isInteger(backupHours) || backupHours < 0 || backupHours > 720))
  const installed = $derived(new Set(prefs.tesseract?.installed))
  const missing = $derived(prefs.tesseract ? ocrLanguages.filter(code => !installed.has(code)) : [])

  // Offer known Tesseract models even before installation. Keep engine IDs
  // intact: only the name displayed beside a code uses a locale identifier.
  const packCode = /^(script\/)?[A-Za-z][A-Za-z0-9_-]{0,63}$/
  const ocrOptions = $derived.by(() => {
    const known = `afr amh ara asm aze aze_cyrl bel ben bod bos bre bul cat ceb ces chi_sim chi_tra chr cos cym dan deu
      div dzo ell eng enm epo est eus fao fas fil fin fra frm fry gla gle glg grc guj hat heb hin hrv hun hye iku ind
      isl ita jav jpn kan kat kaz khm kir kmr kor lao lat lav lit ltz mal mar mkd mlt mon mri msa mya nep nld nor oci
      ori pan pol por pus que ron rus san sin slk slv snd spa sqi srp srp_latn sun swa swe syr tam tat tel tgk tha tir
      ton tur uig ukr urd uzb uzb_cyrl vie yid yor`
    const codes = new Set([...prefs.ocr_languages, ...addedCodes])
    for (const code of installed) {
      if (packCode.test(code) && code !== 'osd' && code !== 'equ') codes.add(code)
    }
    const suggestions = known.split(/\s+/).filter(code => !codes.has(code)).map(ocrOption)
    return [...Array.from(codes, ocrOption), ...suggestions.sort((a, b) => compareLocalized(a.name, b.name))]
  })
  const filteredOCR = $derived.by(() => {
    const query = ocrQuery.trim().toLowerCase()
    return query ? ocrOptions.filter(({ name, native, code }) =>
      `${name} ${native} ${code}`.toLowerCase().includes(query)) : ocrOptions
  })
  const customValid = $derived(packCode.test(customCode.trim()))
  let scan = $state({
    scan_asn_mode: 'off', scan_asn_prefix: 'ASN', scan_split_dpi: 150,
    managed: { scan_asn_mode: false, scan_asn_prefix: false, scan_split_dpi: false },
  })
  let scanSaved = { scan_asn_prefix: 'ASN', scan_split_dpi: 150 }
  const SCAN_MODE_OPTIONS = [
    { id: 'off', label: translate("configurationSection.asnModeOff"), description: translate("configurationSection.asnModeOffDesc") },
    { id: 'assign', label: translate("configurationSection.asnModeAssign"), description: translate("configurationSection.asnModeAssignDesc") },
    { id: 'split', label: translate("configurationSection.asnModeSplit"), description: translate("configurationSection.asnModeSplitDesc") },
  ]
  const scanPrefixValid = $derived(/^[A-Za-z][A-Za-z0-9._:-]*$/.test(scan.scan_asn_prefix))
  const scanDpiValid = $derived(Number.isInteger(Number(scan.scan_split_dpi))
    && Number(scan.scan_split_dpi) >= 72 && Number(scan.scan_split_dpi) <= 600)
  const allScanSettingsManaged = $derived(scan.managed.scan_asn_mode
    && scan.managed.scan_asn_prefix && scan.managed.scan_split_dpi)
  let ingest = $state({ fs_watch_dir: '', fs_watch_owner_email: '', fs_watch_system: '' })
  let ingestRecursive = $state(true)
  let folderConfigured = $state(false)
  const folderValid = $derived(ingest.fs_watch_dir.trim()
    ? !!ingest.fs_watch_owner_email
    : folderConfigured && !ingest.fs_watch_owner_email)


  async function loadUsers() {
    const result = await adminListUsers()
    owners = result.results.filter(user => !user.disabled)
    seedSourceOwner()
  }

  function seedSourceOwner() {
    if (!ingest.fs_watch_owner_email) {
      ingest.fs_watch_owner_email = owners[0]?.email || ''
    }
  }


  async function loadLLM() {
    const st = await getLLMSettings()
    llmStatus = st
    modeDrafts = {}
    llm.endpoint_url = st?.endpoint_url || 'http://host.suchi.local:11434/v1'
    llm.model = st?.model || 'qwen2.5:7b'
    llm.egress_ack = !!st?.egress_ack
    llm.confidence_threshold = st?.confidence_threshold ?? 0.7
    llm.archive_enabled = st?.archive_enabled ?? true
    llm.archive_review_threshold = st?.archive_review_threshold ?? 0.5
    llm.archive_auto_threshold = st?.archive_auto_threshold ?? 0.9
    autoApply = st?.auto_apply ?? true
    researchContextMode = RESEARCH_CONTEXT_MODES.some(mode => mode.id === st?.research_context_mode)
      ? st.research_context_mode : 'balanced'
    llm.api_key = ''
    llm.clear_api_key = false
    subscriptionProvider = st?.subscription_provider || 'openai_chatgpt'
    llmMode = st?.mode === 'subscription' || (!st?.endpoint_url && st?.subscription_connected) ? 'subscription' : st?.endpoint_url && !isLocalEndpoint(st.endpoint_url) ? 'hosted' : 'local'
    if (llmMode === 'subscription') {
      llm.endpoint_url = ''
      llm.model = st?.subscription_model || st?.model || ''
      if (st?.subscription_connected) void loadSubscriptionModels()
    }
  }
  let vision = $state.raw(null)
  let visionMode = $state('off')
  let visionURL = $state('')
  let visionModel = $state('')
  let visionKey = $state('')
  let removeKey = $state(false)
  let visionConsent = $state(false)
  const useClassifier = $derived(visionMode === 'classifier')
  const targetURL = $derived(useClassifier ? vision?.classifier?.endpoint_url : visionURL.trim())
  const targetModel = $derived(useClassifier ? vision?.classifier?.model : visionModel.trim())
  const hosted = $derived(visionMode !== 'off' && targetURL && !isLocalEndpoint(targetURL))
  const hasSavedKey = $derived(vision?.mode === 'custom' && vision.has_key && targetURL === vision.endpoint_url)
  const visionChanged = $derived(visionMode !== vision?.mode || (visionMode !== 'off' && (
    targetURL !== vision.endpoint_url || targetModel !== vision.model || visionKey || removeKey ||
    (hosted && visionConsent !== vision.egress_ack) || !vision.active
  )))

  function resetVisionCredentials() {
    visionKey = ''
    removeKey = false
    visionConsent = false
    saveErrors.vision = ''
  }

  function setVision(current) {
    vision = current
    visionMode = current.mode
    visionURL = current.mode === 'custom' ? current.endpoint_url : ''
    visionModel = current.mode === 'custom' ? current.model : ''
    resetVisionCredentials()
    visionConsent = current.egress_ack && targetURL === current.endpoint_url && targetModel === current.model
  }

  async function saveVision() {
    await saveAnd(async () => {
      const changes = { mode: visionMode }
      if (visionMode !== 'off') {
        changes.endpoint_url = targetURL
        changes.model = targetModel
        changes.egress_ack = hosted && visionConsent
        if (!useClassifier && (removeKey || visionKey)) changes.api_key = removeKey ? '' : visionKey
      }
      setVision(await saveVisionOCRSettings(changes))
    }, translate("configurationSection.visionSaved"), 'vision')
  }

  async function loadPreferences() {
    prefs = await getPreferences(section === 'ocr' ? { inspect_ocr: 1 } : undefined)
    backupHours = prefs.backup_interval_hours
    ocrLanguages = prefs.ocr_languages
  }

  function toggleOCR(code, enabled) {
    ocrLanguages = enabled ? [...ocrLanguages, code] : ocrLanguages.filter(value => value !== code)
  }

  function addOCRCode(event) {
    event.preventDefault()
    const code = customCode.trim()
    if (!customValid || ocrLanguages.includes(code) || busy) return
    if (!ocrOptions.some(option => option.code === code)) addedCodes.push(code)
    toggleOCR(code, true)
    customCode = ''
    ocrQuery = code
  }

  async function savePrefs() {
    await saveAnd(async () => {
      const changes = {}
      if (backupChanged) changes.backup_interval_hours = backupHours
      if (ocrChanged) changes.ocr_languages = ocrLanguages
      await savePreferences(changes)
      prefs = { ...prefs, ...changes }
    }, translate("configurationSection.preferencesSaved"))
  }
  async function loadScan() {
    const current = await getScanSettings()
    scan.scan_asn_mode = current?.scan_asn_mode || 'off'
    scan.scan_asn_prefix = current?.scan_asn_prefix || 'ASN'
    scan.scan_split_dpi = current?.scan_split_dpi ?? 150
    scan.managed = {
      scan_asn_mode: !!current?.managed?.scan_asn_mode,
      scan_asn_prefix: !!current?.managed?.scan_asn_prefix,
      scan_split_dpi: !!current?.managed?.scan_split_dpi,
    }
    scanSaved = { scan_asn_prefix: scan.scan_asn_prefix, scan_split_dpi: scan.scan_split_dpi }
  }
  async function loadIngest() {
    const current = await getIngestSettings()
    ingest.fs_watch_dir = current?.fs_watch_dir || ''
    folderConfigured = !!ingest.fs_watch_dir
    ingest.fs_watch_owner_email = current?.fs_watch_owner_email || ''
    ingest.fs_watch_system = current?.fs_watch_system || ''
    ingestRecursive = current?.fs_watch_recursive !== false
    seedSourceOwner()
  }
  const loadFunctions = {
    users: loadUsers,
    ingest: loadIngest,
    llm: loadLLM,
    preferences: loadPreferences,
    vision: async () => setVision(await getVisionOCRSettings()),
    scan: loadScan,
  }
  const requiredLoadKeys = $derived(({
    sources: ['users', 'ingest'],
    llm: ['llm'],
    ocr: ['preferences'],
    backups: ['preferences'],
    'scan-processing': ['scan'],
  })[section] || [])
  const activeLoadFailure = $derived.by(() => {
    const key = requiredLoadKeys.find((candidate) => loadErrors[candidate])
    return key ? { key, message: loadErrors[key] } : null
  })
  const activeLoading = $derived(requiredLoadKeys.some((key) => loading.has(key) || !loaded.has(key)))

  // A key enters loaded only on success, so a failed key can load again.
  function retryLoad(key) {
    loadOnce(key, loadFunctions[key])
  }

  $effect(() => {
    const keys = requiredLoadKeys
    untrack(() => {
      for (const key of keys) loadOnce(key, loadFunctions[key])
      if (section === 'ocr') loadOnce('vision', loadFunctions.vision)
    })
  })

  async function saveAnd(fn, label, key = section) {
    saveErrors[key] = ''
    busy = true
    try {
      const result = await fn()
      notify?.(typeof label === 'function' ? label(result) : label)
    } catch (ex) {
      saveErrors[key] = ex.message || translate("configurationSection.theServerRejectedThat")
    } finally { busy = false }
  }

  async function saveFolder() {
    await saveIngestSettings(ingest)
    // Deployment settings can override individual saved values.
    await loadIngest()
  }

  async function saveScan() {
    const inactive = scan.scan_asn_mode === 'off'
    await saveAnd(async () => {
      const settings = {
        scan_asn_mode: scan.scan_asn_mode,
        scan_asn_prefix: inactive ? scanSaved.scan_asn_prefix : scan.scan_asn_prefix,
        scan_split_dpi: inactive ? scanSaved.scan_split_dpi : scan.scan_split_dpi,
      }
      await saveScanSettings(settings)
      scanSaved = settings
    }, translate("configurationSection.scanProcessingSaved"))
  }


  // Omit independent matching settings so a model save cannot replay stale thresholds.
  function llmPayload(enabled) {
    return {
      enabled,
      subscription_provider: llmMode === 'subscription' ? subscriptionProvider : '',
      endpoint_url: llm.endpoint_url,
      model: llm.model,
      api_key: llm.api_key || '',
      clear_api_key: !!llm.clear_api_key,
      egress_ack: !!llm.egress_ack,
      confidence_threshold: Number(llm.confidence_threshold),
    }
  }

  function saveMatching() {
    return saveArchiveMatchingSettings({
      archive_enabled: llm.archive_enabled,
      archive_review_threshold: Number(llm.archive_review_threshold),
      archive_auto_threshold: Number(llm.archive_auto_threshold),
    })
  }

  function invalidateLLMTest() {
    llmTestGeneration++
    saveErrors.model = ''
    llmTestResult = null
    llmTestError = ''
  }

  function setLLMMode(mode) {
    if (llmMode === mode) return
    if (loginCode) void endSubscriptionLogin('cancel')
    modelsGeneration++; modelsLoading = false; subscriptionModels = []; modelsError = ''
    modeDrafts[llmMode] = { endpoint_url: llm.endpoint_url, model: llm.model, egress_ack: llm.egress_ack }
    llmMode = mode
    modelSaveError = ''
    llm.api_key = ''
    llm.clear_api_key = false
    invalidateLLMTest()
    const draft = modeDrafts[mode] || (mode === 'local'
      ? { endpoint_url: 'http://host.suchi.local:11434/v1', model: 'qwen2.5:7b', egress_ack: false }
      : { endpoint_url: '', model: mode === 'subscription' ? llmStatus?.subscription_model || (llmStatus?.mode === 'subscription' ? llmStatus.model : '') : '', egress_ack: false })
    llm.endpoint_url = draft.endpoint_url
    llm.model = draft.model
    llm.egress_ack = draft.egress_ack
    if (mode === 'subscription' && llmStatus?.subscription_connected) void loadSubscriptionModels()
  }

  function setClearAPIKey(event) {
    llm.clear_api_key = event.currentTarget.checked
    if (llm.clear_api_key) llm.api_key = ''
    invalidateLLMTest()
  }

  function saveClassifier(enabled) {
    return saveAnd(async () => {
      await saveLLMSettings(llmPayload(enabled))
      // Re-read the available image provider when returning to OCR settings.
      loaded = new Set([...loaded].filter(key => key !== 'vision'))
      // Refresh only the saved model, not the independent matching and research drafts.
      const st = await getLLMSettings()
      llmStatus = st
      llm.endpoint_url = st.endpoint_url
      llm.model = st.model
      llm.egress_ack = !!st.egress_ack
      llm.confidence_threshold = st.confidence_threshold
      llm.api_key = ''
      llm.clear_api_key = false
      invalidateLLMTest()
      modelDialogOpen = false
      return st
    }, st => translate(enabled && st.active ? "configurationSection.modelEnabled" : "configurationSection.preferencesSaved"), 'model')
  }

  async function testClassifier() {
    saveErrors.model = ''; llmTesting = true; llmTestResult = null; llmTestError = ''
    const generation = ++llmTestGeneration
    try {
      const result = await testLLMSettings(llmPayload(true))
      if (disposed || generation !== llmTestGeneration) return
      llmTestResult = result?.result || null
      notify?.(result?.message || translate("configurationSection.modelConnectionAndResponseFormatChecked"))
    } catch (ex) {
      if (!disposed && generation === llmTestGeneration) llmTestError = ex.message || translate("configurationSection.theDocumentModelDidNotReturnAValid")
    } finally { llmTesting = false }
  }

  function subscriptionTestHint() {
    if (!llmStatus?.subscription_connected) {
      return translate("configurationSection.connectAndAcknowledgeFirstSendsOneSampleSentence")
    }
    if (modelsLoading) return translate("configurationSection.loadingModelsFromTheConnectedAccount")
    if (modelsError) return translate("configurationSection.refreshTheModelListBeforeTesting")
    if (!subscriptionModels.some((model) => model.id === llm.model)) {
      return translate("configurationSection.chooseAnAvailableModelBeforeTesting")
    }
    if (!llm.egress_ack) {
      return translate("configurationSection.acknowledgeDocumentEgressFirstTheTestSendsOne")
    }
    return translate("configurationSection.sendsOneSampleSentenceNeverYourDocuments")
  }

  function elapsedLabel(milliseconds) {
    const value = Number(milliseconds) || 0
    if (value < 1000) return translate("configurationSection.valueMs", { "value": Math.round(value) })
    return translate("configurationSection.valueS", { "seconds": (value / 1000).toFixed(1).replace(/\.0$/, '') })
  }

  const llmIsRemote = $derived(llmMode === 'subscription' || (!!llm.endpoint_url && !isLocalEndpoint(llm.endpoint_url)))
</script>

<div class="configuration-section">
  {#if activeLoadFailure}
    <div class="configuration-load-error">
      <div class="err" role="alert">{activeLoadFailure.message}</div>
      <div class="toolbar">
        <button class="btn sm" onclick={() => retryLoad(activeLoadFailure.key)}>{translate("common.retry")}</button>
      </div>
    </div>
  {:else if activeLoading}
    <div class="configuration-loading" aria-label={translate("configurationSection.loadingConfiguration")}>
      <div class="skel" style="width:32%;height:16px"></div>
      <div class="skel" style="width:78%"></div>
      <div class="skel" style="width:62%"></div>
    </div>
  {:else}
    {#if saveErrors[section]}<div class="err" role="alert">{saveErrors[section]}</div>{/if}

    {#if section === 'sources'}
      <h3>{translate("configurationSection.watchedFolder")}</h3>
      <p class="wiz-p">{translate("configurationSection.suchiReadsNewFilesFromThisServer", { configuration: translate(ingestRecursive ? "configurationSection.subfoldersIncluded" : "configurationSection.directFilesOnly") })}</p>
      <div class="field"><label for="i-dir">{translate("configurationSection.watchedDirectoryOnTheServer")}</label>
        <input id="i-dir" class="input mono" placeholder={translate("configurationSection.dataStaging")} bind:value={ingest.fs_watch_dir} disabled={busy} /></div>
      <p class="sub">{translate("configurationSection.theDirectoryMustAlreadyExistAndBe")} <span class="mono">{translate("configurationSection.errors")}</span> {translate("configurationSection.directoryAreIgnored")}</p>
      <div class="field"><label for="i-owner">{translate("configurationSection.documentsFromItBelongTo")}</label>
        <select id="i-owner" class="input" bind:value={ingest.fs_watch_owner_email} disabled={busy}>
          <option value="">{translate("configurationSection.selectOwner")}</option>
          {#each owners as u}
            <option value={u.email}>{u.display_name || u.email} · {u.email}</option>
          {/each}
        </select></div>
      {#if systems.introduced}
        <div class="field"><label for="i-system">{translate("configurationSection.watchedFolderFilingSystem")}</label>
          <select id="i-system" class="input" bind:value={ingest.fs_watch_system} disabled={busy}>
            <option value="">{translate("configurationSection.originalArchiveDefault")}</option>
            {#each systems.results as system (system.code)}<option value={system.code}>{system.code} · {system.name}</option>{/each}
          </select>
          <p class="sub">{translate("configurationSection.thisIsTheServerWideWatchedFolder")}</p>
        </div>
      {/if}
      <div class="toolbar">
        <button class="btn primary sm" disabled={busy || !folderValid}
                onclick={() => saveAnd(saveFolder, translate("configurationSection.watchedFolderSaved"))}>{translate("configurationSection.saveFolder")}</button>
      </div>

    {:else if section === 'llm'}
      <div class="cls-card">
        <div class="cls-head"><h3>{translate("configurationSection.suggestions")}</h3><p>{translate("configurationSection.howSuggestionsAreMadeAndApplied")}</p></div>
        <div class="cls-row">
          <div class="apply-mode" role="radiogroup" aria-label={translate("configurationSection.suggestionApplication")} aria-describedby="application-mode-help">
            <label class="apply-opt"><input type="radio" name="application-mode" value="review" checked={!autoApply} disabled={busy} onchange={() => (autoApply = false)} />
              <span><b>{translate("configurationSection.reviewFirst")}</b><small>{translate("configurationSection.everySuggestionWaitsInApprovals")}</small></span></label>
            <label class="apply-opt"><input type="radio" name="application-mode" value="auto" checked={autoApply} disabled={busy} onchange={() => (autoApply = true)} />
              <span><b>{translate("configurationSection.applyWhenConfident")}</b><small>{translate("configurationSection.suggestionsAtOrAboveYourThresholdApply")}</small></span></label>
          </div>
          <p class="cls-note" id="application-mode-help">{translate("configurationSection.datesFollowTheSameChoiceIntoCalendar")}</p>
          <button class="btn sm" disabled={busy} onclick={() => saveAnd(() => saveClassificationAutoApply(autoApply), translate("configurationSection.applicationModeSaved"))}>{translate("configurationSection.saveApplicationMode")}</button>
        </div>
        <div class="cls-row">
          <button type="button" class="switch" role="switch" aria-checked={llm.archive_enabled}
                  aria-label={translate("configurationSection.offerFilingSuggestionsFromSimilarDocuments")}
                  onclick={() => (llm.archive_enabled = !llm.archive_enabled)}></button>
          <div class="cls-main"><b>{translate("configurationSection.similarDocuments")}</b><small>{translate("configurationSection.learnsFromWhatIsAlreadyFiledNothing")}</small></div>
          <div class="cls-right"><span class="mono-sum">{translate("configurationSection.reviewValueAutoValue", { "archive_review_threshold": Math.round(Number(llm.archive_review_threshold) * 100), "archive_auto_threshold": Math.round(Number(llm.archive_auto_threshold) * 100) })}</span>
            <button class="act-link" onclick={() => (thresholdsOpen = !thresholdsOpen)}>{thresholdsOpen ? translate("configurationSection.hide") : translate("configurationSection.adjust")}</button></div>
        </div>
        {#if thresholdsOpen}
          <div class="cls-disc">
            <div class="field"><label for="archive-review">{translate("configurationSection.minimumSimilarityToSuggestForReviewValue", { "archive_review_threshold": Math.round(Number(llm.archive_review_threshold) * 100) })}</label>
              <input id="archive-review" class="range" type="range" min="0.5" max="0.9" step="0.05" bind:value={llm.archive_review_threshold} /></div>
            <div class="field"><label for="archive-auto">{translate("configurationSection.minimumSimilarityToApplyAutomaticallyValue", { "archive_auto_threshold": Math.round(Number(llm.archive_auto_threshold) * 100) })}</label>
              <input id="archive-auto" class="range" type="range" min="0.55" max="0.95" step="0.05" bind:value={llm.archive_auto_threshold} disabled={!autoApply} /></div>
            <p class="cls-note">{translate("configurationSection.theAutomaticLevelMustStayAboveThe")}</p>
            {#if Number(llm.archive_review_threshold) >= Number(llm.archive_auto_threshold)}<p role="alert">{translate("configurationSection.theReviewLevelMustBeBelowThe")}</p>{/if}
          </div>
        {/if}
        <div class="cls-row">
          <div class="cls-main">
            <b>{translate("configurationSection.documentModel")}{#if llmStatus?.active}<span class="mdot"></span><em>{translate("configurationSection.active")}</em>{/if}</b>
            {#if llmStatus?.active}<small><span class="mono">{llmStatus.model}</span> · {llmStatus.mode === 'subscription' ? translate("configurationSection.accountSubscription2") : llmStatus.mode === 'hosted' ? translate("configurationSection.hostedModel2") : translate("configurationSection.localModel2")}</small>
            {:else}<small>{translate("configurationSection.documentSuggestionsAndQuestionsOff")}</small>{/if}
          </div>
          <div class="cls-right">{#if llmStatus?.active}<button class="act-link" onclick={() => (modelDialogOpen = true)}>{translate("configurationSection.manage")}</button>
            {:else}<button class="btn sm" onclick={() => (modelDialogOpen = true)}>{translate("configurationSection.setUpModel")}</button>{/if}</div>
        </div>
        <div class="cls-foot"><span class="cls-note">{translate("configurationSection.newDocumentsOnlyUseRescanInDocuments")}</span>
          <button class="btn primary sm" disabled={busy || Number(llm.archive_review_threshold) >= Number(llm.archive_auto_threshold)}
                  onclick={() => saveAnd(saveMatching, translate("configurationSection.similarDocumentMatchingSaved"))}>{translate("configurationSection.saveMatchingOptions")}</button></div>
      </div>
      <div class="cls-card" role="region" aria-label={translate("configurationSection.askYourDocumentsSettings")}>
        <div class="cls-head"><h3 id="research-context-title">{translate("configurationSection.askYourDocuments")}</h3><p>{translate("configurationSection.answersQuestionsFromYourDocuments")}</p><span class="cls-when">{translate("configurationSection.appliesToTheNextQuestion")}</span></div>
        <div class="cls-row"><div class="cls-main"><b>{translate("configurationSection.readingPerDocument")}</b>
            {#if llmStatus?.active}<small>{RESEARCH_CONTEXT_MODES.find(mode => mode.id === researchContextMode).label}</small>
            {:else}<small>{translate("configurationSection.needsTheDocumentModel")}</small>{/if}</div>
          <div class="cls-right"><button class="act-link" onclick={toggleResearchOptions}>{researchOpen ? translate("configurationSection.hide") : translate("configurationSection.change")}</button></div></div>
        {#if researchOpen}<div class="cls-disc" bind:this={researchOptions} tabindex="-1" aria-labelledby="research-context-title"><div class="context-presets" role="radiogroup" aria-label={translate("configurationSection.howMuchToRead")}>
          {#each RESEARCH_CONTEXT_MODES as mode, index (mode.id)}
            <label class="context-preset" class:on={researchContextMode === mode.id}>
              <input type="radio" name="research-context-mode" bind:group={researchContextMode} value={mode.id} />
              <span class="context-copy">
                <span class="context-label">
                  <b>{mode.label}</b>
                  {#if mode.id === 'balanced'}<span class="recommended">{translate("configurationSection.recommended")}</span>{/if}
                </span>
                <span>{mode.description}</span>
                <small>{mode.bound}</small>
              </span>
              <span class="context-depth" aria-hidden="true">
                {#each Array(index + 1) as _}<i></i>{/each}
              </span>
            </label>
          {/each}
        </div>
        <div class="toolbar option-save">
          <button class="btn primary sm" disabled={busy || llmTesting}
                  onclick={() => saveAnd(() => saveResearchContextMode(researchContextMode), translate("configurationSection.readingAmountSaved"))}>{translate("configurationSection.saveReadingAmount")}</button>
        </div>
      </div>{/if}
      </div>
      {#if modelDialogOpen}
        <div class="mdl-dim" aria-hidden="true"></div>
        <div class="mdl" role="dialog" aria-label={translate("configurationSection.setUpDocumentModel")}>
          <div class="mdl-head">
            <b>{translate("configurationSection.setUpDocumentModel")}</b>
            <button class="btn sm" disabled={busy} aria-label={translate("common.close")} onclick={() => (modelDialogOpen = false)}><Icon name="x" size={13} /></button>
          </div>
          <div class="mdl-body" inert={busy}>
      <span class="seg" style="margin-bottom:14px">
        <button disabled={modelSaving || loginBusy} class:on={llmMode === 'local'} onclick={() => setLLMMode('local')}>{translate("configurationSection.localModel")}</button>
        <button disabled={modelSaving || loginBusy} class:on={llmMode === 'hosted'} onclick={() => setLLMMode('hosted')}>{translate("configurationSection.hostedModel")}</button>
        <button disabled={modelSaving || loginBusy} class:on={llmMode === 'subscription'} onclick={() => setLLMMode('subscription')}>{translate("configurationSection.accountSubscription")}</button>
      </span>
      {#if llmMode === 'subscription'}
        <div class="subscription-maturity"><span class="experimental-tag">{translate("configurationSection.experimental")}</span></div>
        <div class="field subscription-provider"><label for="l-provider">{translate("configurationSection.provider")}</label>
          <select id="l-provider" class="input" bind:value={subscriptionProvider} disabled={loginBusy || modelSaving}><option value="openai_chatgpt">{translate("configurationSection.openaiChatgptCodex")}</option></select>
        </div>
        <div class="subscription-account" class:connected={llmStatus?.subscription_connected}>
          <div class="subscription-account-copy">
            <span class="subscription-state-title">
              {#if llmStatus?.subscription_connected}<span class="subscription-state-dot" aria-hidden="true"></span>{/if}
              <strong role="status">{llmStatus?.subscription_connected ? translate("configurationSection.chatgptConnected") : translate("configurationSection.chatgpt")}</strong>
            </span>
            <span>{llmStatus?.subscription_connected
              ? translate("configurationSection.subscriptionLimitsApplyToThisArchive")
              : translate("configurationSection.powersDocumentSuggestionsAndQuestionsForThisArchive")}</span>
          </div>
          <div class="subscription-account-actions">
            {#if llmStatus?.subscription_connected}
              <button class="act-link subscription-disconnect" disabled={loginBusy} onclick={() => endSubscriptionLogin('disconnect')}>{translate("configurationSection.disconnectChatgpt")}</button>
            {:else}
              <button class="btn sm" disabled={loginBusy || !!loginCode} onclick={startSubscriptionLogin}>
                {loginBusy ? translate("configurationSection.connecting") : translate("configurationSection.connectChatgpt")}
              </button>
            {/if}
          </div>
          {#if loginCode}
            <div class="subscription-login">
              <p>{translate("configurationSection.open")} <a href={loginCode.verification_url} target="_blank" rel="noopener noreferrer">{translate("configurationSection.chatgptDeviceLogin")}</a> {translate("configurationSection.andEnter")} <strong class="mono">{loginCode.user_code}</strong>{translate("configurationSection.waitingForSignIn")}</p>
              <button class="btn sm" onclick={() => endSubscriptionLogin('cancel')}>{translate("configurationSection.cancelLogin")}</button>
            </div>
          {/if}
          {#if loginError}<p class="err subscription-account-error" role="alert">{loginError}</p>{/if}
        </div>
      {:else if llmMode === 'local'}
        <p class="wiz-p sub" style="font-size:.8rem">{translate("configurationSection.theDockerComposeDefaultReachesOllamaOn")}</p>
      {:else}
        <p class="wiz-p sub" style="font-size:.8rem">{translate("configurationSection.useTheOpenaiCompatibleBaseUrlFrom")}</p>
      {/if}
      {#if llmMode !== 'subscription'}
      <div class="field"><label for="l-url">{translate("configurationSection.modelServiceUrl")}</label>
        <input id="l-url" class="input mono" placeholder={translate("configurationSection.httpHostSuchiLocal11434V1")} bind:value={llm.endpoint_url} oninput={invalidateLLMTest} /></div>
      {/if}
      <div class="field model-field">
        <div class="field-label-row">
          <label for="l-model">{translate("configurationSection.model")}</label>
          {#if llmMode === 'subscription' && llmStatus?.subscription_connected}
            <button class="act-link refresh-models" disabled={modelsLoading || modelSaving || loginBusy} onclick={loadSubscriptionModels}>{translate("configurationSection.refreshModels")}</button>
          {/if}
        </div>
        {#if llmMode === 'subscription'}
          <select id="l-model" class="input" bind:value={llm.model} onchange={persistSubscriptionModel} disabled={!llmStatus?.subscription_connected || modelsLoading || modelSaving || !subscriptionModels.length}>
            {#if !subscriptionModels.length}<option value="">{modelsLoading ? translate("configurationSection.loadingModels") : llmStatus?.subscription_connected ? translate("configurationSection.noModelsAvailable") : translate("configurationSection.connectToChooseAModel")}</option>{/if}
            {#each subscriptionModels as model (model.id)}<option value={model.id}>{model.name} ({model.id})</option>{/each}
          </select>
        {:else}
          <input id="l-model" class="input mono" placeholder={translate("configurationSection.qwen257b")} bind:value={llm.model} oninput={invalidateLLMTest} />
        {/if}
      </div>
      {#if llmMode === 'subscription'}
        {#if modelsError}<p class="err subscription-model-status" role="alert">{modelsError}</p>{/if}
        {#if modelSaving}<p class="sub subscription-model-status" role="status">{translate("configurationSection.savingModelSelection")}</p>{/if}
        {#if modelSaveError}<p class="err subscription-model-status" role="alert">{modelSaveError}</p><button class="btn sm" onclick={persistSubscriptionModel}>{translate("configurationSection.retrySavingModel")}</button>{/if}
      {:else}
      <div class="field"><label for="l-key">{translate("configurationSection.apiKeyBlankForLocal")}</label>
        <input id="l-key" class="input mono" type="password" bind:value={llm.api_key} autocomplete="off"
               oninput={invalidateLLMTest}
               disabled={llm.clear_api_key}
               placeholder={llmStatus?.has_api_key ? translate("configurationSection.storedKeyLeaveBlankToKeep") : ''} /></div>
      {#if llmStatus?.has_api_key}
        <label class="wiz-check"><input type="checkbox" checked={llm.clear_api_key} onchange={setClearAPIKey} />
          {translate("configurationSection.clearTheSavedApiKeyWhenSaving")}</label>
      {/if}
      {/if}
      {#if llmIsRemote}
        <label class="wiz-check attn" class:subscription-ack={llmMode === 'subscription'}><input type="checkbox" bind:checked={llm.egress_ack} onchange={invalidateLLMTest} />
          {translate("configurationSection.thisModelRunsOutsideThisMachineI")}</label>
      {/if}

      <div class="field model-confidence"><label for="l-confidence">{translate("configurationSection.minimumModelConfidenceToApplyAutomaticallyValue", { "confidence_threshold": Math.round(Number(llm.confidence_threshold) * 100) })}</label>
        <input id="l-confidence" class="range" type="range" min="0.5" max="0.95" step="0.05" bind:value={llm.confidence_threshold} disabled={!autoApply} oninput={invalidateLLMTest} /></div>
      {#if llmMode === 'subscription'}
        <div class="subscription-test" class:tested={!!llmTestResult}>
          <div class="subscription-test-main">
            <button class="btn sm" disabled={busy || llmTesting || modelSaving || !!modelSaveError || !llm.model || !llmStatus?.subscription_connected || modelsLoading || !subscriptionModels.some(model => model.id === llm.model) || !llm.egress_ack}
                    onclick={testClassifier}>{llmTesting ? translate("configurationSection.testing") : translate("configurationSection.testConnection")}</button>
            {#if llmTestError}
              <span class="subscription-test-verdict failed" role="alert">
                <span class="verdict-mark" aria-hidden="true">!</span>
                {translate("configurationSection.connectionFailedValue", { "llmTestError": llmTestError })}
              </span>
            {:else if llmTestResult}
              <span class="subscription-test-verdict" role="status">
                <span class="verdict-mark" aria-hidden="true">✓</span>
                {translate("configurationSection.respondedInValueModelConfidenceValueSelf", { "elapsed_ms": elapsedLabel(llmTestResult.elapsed_ms), "confidence": Math.round(Number(llmTestResult.confidence) * 100) })}
              </span>
            {/if}
          </div>
          <p>{subscriptionTestHint()}</p>
        </div>
      {:else}
        <div class="toolbar connection-actions">
          <button class="btn primary sm" disabled={busy || llmTesting || modelSaving || !!modelSaveError || !llm.endpoint_url || !llm.model || (llmIsRemote && !llm.egress_ack)}
                  onclick={testClassifier}>{llmTesting ? translate("configurationSection.testing") : translate("configurationSection.testConnection")}</button>
        </div>
        {#if llmTestError}
          <div class="test-result failed">
            <b>{translate("configurationSection.connectionFailed")}</b>
            <span>{llmTestError}</span>
          </div>
        {:else if llmTestResult}
          <div class="test-result">
            <b>{translate("configurationSection.connectionRespondedInValueMs", { "elapsed_ms": llmTestResult.elapsed_ms })}</b>
            <span>{translate("configurationSection.valueModelConfidenceValueSelfReported", { "title": llmTestResult.title || 'No title', "confidence": Math.round(Number(llmTestResult.confidence) * 100) })}</span>
            {#if llmTestResult.tags?.length}<span class="sub">{translate("configurationSection.tagsValue", { "join": llmTestResult.tags.join(', ') })}</span>{/if}
          </div>
        {/if}
        <p class="wiz-p sub" style="font-size:.8rem;margin-top:12px">{translate("configurationSection.sendsOneSampleSentenceNeverYourDocuments")}</p>
      {/if}

          </div>
          {#if saveErrors.model}<div class="err" role="alert">{saveErrors.model}</div>{/if}
          <div class="mdl-foot modal-actions">
            <span class="cls-note">{translate("configurationSection.enablingStartsSuggestionsForNewDocuments")}</span>
            {#if llmStatus?.enabled}<button class="act-link" style="color:var(--muted)" disabled={busy || llmTesting || modelSaving || loginBusy}
                onclick={() => saveClassifier(false)}>{translate("configurationSection.disableModel")}</button>{/if}
            <button class="btn sm" disabled={busy} onclick={() => (modelDialogOpen = false)}>{translate("common.cancel")}</button>
            <button class="btn primary sm" disabled={busy || llmTesting || modelSaving || loginBusy || !!modelSaveError || !llmTestResult || (llmMode !== 'subscription' && !llm.endpoint_url) || !llm.model || (llmMode === 'subscription' && (!llmStatus?.subscription_connected || modelsLoading || !subscriptionModels.some(model => model.id === llm.model))) || (llmIsRemote && !llm.egress_ack)}
                onclick={() => saveClassifier(true)}>{translate("configurationSection.enableModel")}</button>
          </div>
        </div>
      {/if}

    {:else if section === 'scan-processing'}
      <h3>{translate("configurationSection.barcodeAssistedScanFiling")}</h3>
      <p class="wiz-p">{translate("configurationSection.scanProcessingDescription")}</p>
      {#if scan.managed.scan_asn_mode}
        <p class="sub">{translate("configurationSection.modeManagedByServer")}</p>
      {/if}
      <div class="context-presets" role="radiogroup" aria-label={translate("configurationSection.archiveSerialNumberMode")}>
        {#each SCAN_MODE_OPTIONS as option (option.id)}
          <label class="context-preset" class:on={scan.scan_asn_mode === option.id} class:locked={scan.managed.scan_asn_mode}>
            <input type="radio" name="scan-asn-mode" value={option.id} aria-label={option.label}
                   bind:group={scan.scan_asn_mode} disabled={scan.managed.scan_asn_mode} />
            <span class="context-copy">
              <span class="context-label"><b>{option.label}</b></span>
              <small>{option.description}</small>
            </span>
          </label>
        {/each}
      </div>

      {#if scan.scan_asn_mode !== 'off'}
        <div class="field"><label for="scan-prefix">{translate("configurationSection.qrLabelPrefix")}</label>
          <input id="scan-prefix" class="input mono" required pattern="[A-Za-z][A-Za-z0-9._:-]*"
                 bind:value={scan.scan_asn_prefix} disabled={scan.managed.scan_asn_prefix} />
          <p class="sub">
            {translate("configurationSection.qrLabelPrefixHelp")}
            <code>{scan.scan_asn_prefix || '…'}4021</code>
            {#if scan.managed.scan_asn_prefix} · {translate("configurationSection.setByServerConfiguration")}{/if}
          </p>
        </div>
        <div class="field"><label for="scan-dpi">{translate("configurationSection.pageAnalysisDpi")}</label>
          <input id="scan-dpi" class="input" type="number" min="72" max="600" step="1"
                 bind:value={scan.scan_split_dpi} disabled={scan.managed.scan_split_dpi} />
          <p class="sub">
            {translate("configurationSection.pageAnalysisDpiHelp")}
            {#if scan.managed.scan_split_dpi} · {translate("configurationSection.setByServerConfiguration")}{/if}
          </p>
        </div>
      {/if}
      <p class="wiz-p sub" style="font-size:.8rem">{translate("configurationSection.scanSettingsRuntimeHelp")}</p>
      <div class="toolbar">
        <button class="btn primary sm"
                disabled={busy || allScanSettingsManaged || (scan.scan_asn_mode !== 'off' && (!scanPrefixValid || !scanDpiValid))}
                onclick={saveScan}>{translate("configurationSection.saveScanProcessing")}</button>
      </div>

    {:else if section === 'ocr'}
      <h3>{translate("configuration.ocr.label")}</h3>
      <div class="ocr-settings">
        <div class="field">
          <label for="p-ocr">{translate("configurationSection.ocrLanguages")}</label>
          <input id="p-ocr" class="input" type="search" dir="auto" placeholder={translate("configurationSection.ocrSearch")}
                 bind:value={ocrQuery} autocapitalize="none" spellcheck="false" />
          {#if ocrManaged}<span class="sub">{translate("configurationSection.ocrManaged")}</span>{/if}
        </div>
        <div class="ocr-options" role="group" aria-label={translate("configurationSection.ocrLanguages")}>
          {#each filteredOCR as option (option.code)}
            {@const code = option.code}
            {@const checked = ocrLanguages.includes(code)}
            {@const active = installed.has(code) && prefs.ocr_languages.includes(code)}
            <label class="ocr-option">
              <input type="checkbox" {checked} disabled={busy || ocrManaged}
                     onchange={event => toggleOCR(code, event.currentTarget.checked)} />
              <span><bdi>{option.name}</bdi>{#if option.native} · <bdi>{option.native}</bdi>{/if}
                {#if option.name !== code}<small class="mono" dir="ltr">{code}</small>{/if}
              </span>
              {#if prefs.tesseract}
                <small class:active class:warning={checked && !installed.has(code)}>
                  {translate(active ? "configurationSection.ocrActive" : installed.has(code) ? "configurationSection.ocrInstalled" : "configurationSection.ocrNotInstalled")}
                </small>
              {/if}
            </label>
          {:else}
            <p class="sub">{translate("configurationSection.ocrNoMatches")}</p>
          {/each}
        </div>
        <div class="ocr-summary" aria-live="polite">
          {#if ocrLanguages.length}
            <p>{translate("configurationSection.ocrSelected", { codes: ocrLanguages.join(', ') })}</p>
          {:else}
            <p class="warning">{translate("configurationSection.ocrRequired")}</p>
          {/if}
          {#if missing.length}
            <p class="warning">{translate("configurationSection.ocrMissing", { codes: missing.join(', ') })}</p>
          {/if}
        </div>
        {#if localOCR}
          <p class="sub">{translate(prefs.tesseract ? "configurationSection.ocrInstallHelp" : "configurationSection.ocrUnavailable")}
            <a href="https://docs.suchi.page/formats#additional-ocr-languages" target="_blank" rel="noopener noreferrer">{translate("configurationSection.ocrInstall")}</a>
          </p>
        {/if}
        {#if httpOCR}<p class="sub">{translate("configurationSection.ocrHttp")}</p>{/if}
        {#if !ocrManaged}
          <details>
            <summary>{translate("configurationSection.ocrCustom")}</summary>
            <form onsubmit={addOCRCode}>
              <input class="input mono" aria-label={translate("configurationSection.ocrCode")} dir="ltr"
                     autocapitalize="none" autocomplete="off" spellcheck="false" bind:value={customCode} disabled={busy} />
              <button class="btn sm" disabled={busy || !customValid || ocrLanguages.includes(customCode.trim())}>
                {translate("configurationSection.ocrAdd")}
              </button>
            </form>
            {#if customCode && !customValid}<p class="warning">{translate("configurationSection.ocrInvalid")}</p>{/if}
          </details>
        {/if}
      </div>
      <div class="toolbar">
        <button class="btn primary sm" disabled={busy || !ocrLanguages.length || !ocrChanged}
                onclick={savePrefs}>{translate("configurationSection.savePreferences")}</button>
      </div>
      <section class="ocr-settings vision" aria-labelledby="vision-title">
        <h3 id="vision-title">{translate("configurationSection.visionTitle")}</h3>
        {#if loadErrors.vision}
          <div class="err" role="alert">{loadErrors.vision}</div>
          <button class="btn sm" onclick={() => retryLoad('vision')}>{translate("common.retry")}</button>
        {:else if vision}
          <p class="sub">{translate("configurationSection.visionHelp")}</p>
          {#if vision.managed}
            <p>{translate("configurationSection.setByServerConfiguration")}</p>
            <p class="mono"><bdi>{vision.model}</bdi> <bdi>{vision.endpoint_url}</bdi></p>
          {:else}
            <div class="field">
              <label for="vision-mode">{translate("configurationSection.visionMode")}</label>
              <select id="vision-mode" class="input" bind:value={visionMode} disabled={busy} onchange={resetVisionCredentials}>
                <option value="off">{translate("configurationSection.visionOff")}</option>
                <option value="classifier" disabled={!vision.classifier}>{translate("configurationSection.visionClassifier")}</option>
                <option value="custom">{translate("configurationSection.visionCustom")}</option>
              </select>
            </div>
            {#if !vision.classifier && visionMode !== 'custom'}
              <p class="sub">{translate("configurationSection.visionUnavailable")}</p>
            {/if}
            {#if visionMode === 'off' && vision.mode !== 'off'}
              <p class="warning">{translate("configurationSection.visionClear")}</p>
            {:else if useClassifier && vision.classifier}
              <p class="mono"><bdi>{targetModel}</bdi> · <bdi>{targetURL}</bdi></p>
            {:else if visionMode === 'custom'}
              <div class="field">
                <label for="vision-url">{translate("configurationSection.visionEndpoint")}</label>
                <input class="input mono" id="vision-url" type="url" dir="ltr" placeholder="https://example.com/v1/chat/completions"
                       bind:value={visionURL} disabled={busy} oninput={resetVisionCredentials} />
              </div>
              <div class="field">
                <label for="vision-model">{translate("configurationSection.model")}</label>
                <input class="input mono" id="vision-model" dir="ltr" bind:value={visionModel} disabled={busy} spellcheck="false" />
              </div>
              <div class="field">
                <label for="vision-key">{translate("configurationSection.visionKey")}</label>
                <input class="input" id="vision-key" type="password" autocomplete="new-password" bind:value={visionKey}
                       disabled={busy || removeKey} placeholder={hasSavedKey && !removeKey ? translate("configurationSection.storedKeyLeaveBlankToKeep") : ''} />
              </div>
              {#if hasSavedKey}
                <label class="wiz-check"><input type="checkbox" bind:checked={removeKey} disabled={busy} onchange={() => visionKey = ''} />
                  {translate("configurationSection.visionRemoveKey")}</label>
              {/if}
            {/if}
            {#if hosted}
              <label class="wiz-check attn"><input type="checkbox" bind:checked={visionConsent} disabled={busy} />
                {translate("configurationSection.visionConsent")}</label>
            {/if}
            {#if saveErrors.vision}<div class="err" role="alert">{saveErrors.vision}</div>{/if}
            <div class="toolbar">
              <button class="btn sm" onclick={saveVision}
                      disabled={busy || !visionChanged || (visionMode !== 'off' && (!targetURL || !targetModel || (hosted && !visionConsent)))}>
                {translate("configurationSection.visionSave")}
              </button>
            </div>
          {/if}
          {#if !vision.active && vision.mode !== 'off' && vision.mode === visionMode}
            <p class="warning">{translate("configurationSection.visionInactive")}</p>
          {/if}
        {/if}
      </section>
    {:else if section === 'backups'}
      <h3>{translate("configuration.backups.label")}</h3>
      <div class="field"><label for="p-bk">{translate("configurationSection.databaseSnapshotIntervalHours0Disables")}</label>
        <input id="p-bk" class="input" type="number" min="0" max="720" bind:value={backupHours} disabled={busy || backupManaged} />
        {#if backupManaged}<span class="sub">{translate("configurationSection.setByServerConfiguration")}</span>{/if}
        {#if invalidHours}<span class="warning">{translate("configurationSection.backupInvalid")}</span>{/if}
      </div>
      <p class="wiz-p sub" style="font-size:.8rem">{translate("configurationSection.snapshotsIncludeOnlyTheDatabaseAComplete")}</p>
      <div class="toolbar">
        <button class="btn primary sm" disabled={busy || invalidHours || !backupChanged}
                onclick={savePrefs}>{translate("configurationSection.savePreferences")}</button>
      </div>
    {/if}
  {/if}
  </div>

<style>
  .wiz-p { color: var(--muted); font-size: .92rem; margin: 6px 0 16px; max-width: 46em; }
  .ocr-settings { margin: 16px 0; font-size: .84rem; overflow-wrap: anywhere; }
  .ocr-settings p, .ocr-settings .field { margin: 6px 0; }
  .vision { border-block: 1px solid var(--line); padding-block: 16px; }
  .vision .field, .vision .wiz-check { margin-block: 12px; }
  .ocr-options { max-height: min(16rem, 36dvh); overflow-y: auto; overscroll-behavior: contain; border: 1px solid var(--line); border-radius: var(--r-sm); }
  .ocr-option { display: grid; align-items: center; grid-template-columns: auto minmax(0, 1fr) auto; gap: 10px; min-height: 44px; padding: 7px 12px; }
  .ocr-option + .ocr-option { border-top: 1px solid var(--line); }
  .ocr-option:has(:enabled) { cursor: pointer; }
  .ocr-option:has(:checked) { background: var(--tint); }
  .ocr-option input { accent-color: var(--accent); }
  .ocr-option small { color: var(--muted); font-size: .76rem; }
  .ocr-option .active { color: var(--ok); }
  .ocr-options p { padding: 8px 12px; }
  .ocr-summary { margin-top: 10px; }
  .warning { color: var(--warn); font-size: .8rem; }
  .ocr-settings summary { cursor: pointer; padding-block: 8px; color: var(--accent); }
  .ocr-settings form { display: flex; gap: 8px; }
  .ocr-settings form input { min-width: 0; }
  .ocr-settings form button { flex: none; }
  @media (pointer: coarse) {
    .ocr-settings .input, #p-bk { font-size: 16px; }
  }
  .apply-mode { margin: 0 0 14px; display: flex; flex-direction: column; gap: 10px }
  .apply-opt { display: flex; gap: 10px; align-items: flex-start; cursor: pointer }
  .apply-opt input { margin-top: 3px }
  .apply-opt b { display: block; font-size: .88rem; font-weight: 600; color: var(--ink) }
  .apply-opt small { display: block; font-size: .78rem; color: var(--muted); margin-top: 2px }
  .wiz-check { display: flex; gap: 9px; align-items: baseline; font-size: .86rem; color: var(--muted); margin: 0 0 14px; }
  .wiz-check.attn { color: var(--warn); }
  .range { width: 100%; accent-color: var(--accent); }
  .context-presets { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
  .context-preset {
    position: relative; display: grid; grid-template-columns: auto 1fr; gap: 8px; min-width: 0;
    padding: 11px; border: 1px solid var(--line); border-radius: var(--r-sm); background: var(--surface); cursor: pointer;
  }
  .context-preset:hover { border-color: var(--line-strong); }
  .context-preset.on { border-color: var(--accent); box-shadow: inset 0 0 0 1px var(--accent); }
  .context-preset.locked { cursor: default; opacity: .7; }
  .context-preset input { margin: 3px 0 0; accent-color: var(--accent); }
  .context-copy { display: flex; flex-direction: column; gap: 3px; color: var(--muted); font-size: .76rem; line-height: 1.4; }
  .context-label { display: flex; flex-wrap: wrap; align-items: center; gap: 5px; color: var(--ink); font-size: .82rem; }
  .context-copy small { margin-top: 3px; color: var(--muted); font-size: .75rem; }
  .recommended { padding: 2px 5px; border-radius: 999px; background: var(--tint); color: var(--accent); font-size: .65rem; font-weight: 700; text-transform: uppercase; letter-spacing: .04em; }
  .context-depth { position: absolute; right: 9px; top: 10px; display: flex; align-items: end; gap: 2px; height: 12px; opacity: .38; }
  .context-depth i { display: block; width: 3px; height: 5px; border-radius: 2px; background: var(--accent); }
  .context-depth i:nth-child(2) { height: 8px; }
  .context-depth i:nth-child(3) { height: 11px; }
  .option-save { margin-top: 14px; }
  .configuration-loading { display:grid;gap:12px;padding:8px 0; }
  .configuration-load-error .toolbar { margin-top:10px; }
  @media (max-width: 760px) {
    .context-presets { grid-template-columns: 1fr; }
  }
  .cls-card { background: var(--surface); border: 1px solid var(--line); border-radius: var(--r); margin-top: 16px; overflow: visible }
  .cls-head { display: flex; align-items: baseline; gap: 10px; padding: 14px 20px; border-bottom: 1px solid var(--line) }
  .cls-head h3 { margin: 0; font-size: .95rem } .cls-head p { margin: 0; color: var(--muted); font-size: .8rem }
  .cls-when { margin-left: auto; color: var(--faint); font-size: .76rem }
  .cls-row { display: flex; align-items: center; gap: 14px; padding: 13px 20px; border-top: 1px solid var(--line) }
  .cls-row:nth-child(2) { border-top: 0 }
  .cls-main { min-width: 0 } .cls-main b { display: flex; align-items: center; gap: 8px; font-size: .9rem }
  .cls-main small { display: block; color: var(--muted); font-size: .78rem; margin-top: 2px }
  .cls-main em { font-style: normal; font-size: .76rem; font-weight: 600; color: var(--ok) }
  .mdot { width: 8px; height: 8px; border-radius: 4px; background: var(--ok) }
  .cls-right { margin-left: auto; display: flex; align-items: center; gap: 12px; flex: none }
  .mono-sum { font-family: 'Spline Sans Mono', ui-monospace, Menlo, monospace; font-size: .76rem; color: var(--faint) }
  .cls-disc { margin: 0 20px 14px 20px; border: 1px solid var(--line); border-radius: var(--r-sm); background: var(--surface-2); padding: 14px 16px }
  .cls-note { color: var(--muted); font-size: .76rem; margin: 6px 0 0 }
  .cls-foot { display: flex; align-items: center; gap: 14px; padding: 12px 20px; border-top: 1px solid var(--line) }
  .cls-foot .btn { margin-left: auto }
  .act-link { background: none; border: 0; padding: 0; color: var(--accent); font: inherit; font-size: .8rem; font-weight: 600; cursor: pointer }
  .act-link:hover { text-decoration: underline }
  .mdl-dim { position: fixed; inset: 0; background: rgba(23,24,26,.4); z-index: 60 }
  .mdl { position: fixed; left: 50%; top: 7vh; transform: translateX(-50%); width: min(740px, 94vw); background: var(--surface); border-radius: var(--r); box-shadow: 0 30px 70px rgba(20,22,28,.3); z-index: 61; max-height: 86vh; overflow: auto }
  .mdl-head { display: flex; justify-content: space-between; align-items: center; padding: 18px 26px; border-bottom: 1px solid var(--line) } .mdl-head b { font-size: 1rem }
  .mdl-body { padding: 22px 26px } .mdl-body .seg { display: flex; width: 100%; margin-bottom: 18px }
  .mdl-body .seg button { display: inline-flex; align-items: center; justify-content: center; gap: 6px; flex: 1; }
  .mdl-foot { margin-top: 0; padding: 16px 26px; border-top: 1px solid var(--line); background: color-mix(in srgb, var(--surface-2) 55%, var(--surface)) }
  .mdl-foot .cls-note { flex: 1 1 240px; margin: 0; }
  .subscription-provider { margin-bottom: 14px; }
  .subscription-maturity { display: flex; margin: 0 0 8px; }
  .experimental-tag {
    padding: 1px 6px;
    border: 1px solid color-mix(in srgb, var(--warn) 55%, transparent);
    border-radius: 999px;
    background: color-mix(in srgb, var(--warn) 30%, var(--surface));
    color: color-mix(in srgb, var(--warn) 82%, var(--ink));
    font-size: .52rem;
    font-weight: 800;
    letter-spacing: .04em;
    line-height: 1.2;
    text-transform: uppercase;
  }
  .subscription-account {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: center;
    gap: 14px;
    margin-bottom: 18px;
    padding: 14px 16px;
    border: 1px solid var(--line);
    border-radius: var(--r-sm);
    background: var(--surface-2);
  }
  .subscription-account-copy { display: flex; min-width: 0; flex-direction: column; gap: 3px; }
  .subscription-account-copy > span:last-child { color: var(--muted); font-size: .8rem; line-height: 1.4; }
  .subscription-state-title { display: flex; align-items: center; gap: 10px; color: var(--ink); font-size: .9rem; }
  .subscription-state-dot { width: 8px; height: 8px; flex: none; border-radius: 50%; background: var(--ok); }
  .subscription-account-actions { display: flex; align-items: center; justify-content: flex-end; }
  .subscription-disconnect { color: var(--muted); }
  .subscription-login {
    display: flex;
    grid-column: 1 / -1;
    align-items: center;
    justify-content: space-between;
    gap: 14px;
    padding-top: 12px;
    border-top: 1px solid var(--line);
  }
  .subscription-login p { margin: 0; color: var(--muted); font-size: .8rem; line-height: 1.45; }
  .subscription-account-error { grid-column: 1 / -1; margin: 0; }
  .field-label-row { display: flex; align-items: baseline; justify-content: space-between; gap: 12px; }
  .refresh-models { color: var(--muted); }
  .subscription-model-status { margin: -4px 0 12px; font-size: .78rem; }
  .subscription-ack { align-items: center; margin: 4px 0 18px; color: var(--warn); font-weight: 600; }
  .subscription-ack input { margin: 0; accent-color: var(--warn); }
  .model-confidence { margin-top: 16px; }
  .subscription-test {
    margin-top: 16px;
    padding: 14px 16px;
    border: 1px solid var(--line);
    border-radius: var(--r-sm);
    background: var(--surface-2);
  }
  .subscription-test-main { display: flex; align-items: center; gap: 14px; min-height: 34px; }
  .subscription-test-verdict { display: flex; align-items: center; gap: 8px; color: var(--ok); font-size: .8rem; font-weight: 650; }
  .subscription-test-verdict.failed { color: var(--danger); }
  .verdict-mark {
    display: inline-grid;
    width: 18px;
    height: 18px;
    flex: none;
    place-items: center;
    border-radius: 50%;
    background: var(--ok);
    color: white;
    font-size: .7rem;
    line-height: 1;
  }
  .subscription-test-verdict.failed .verdict-mark { background: var(--danger); }
  .subscription-test p { margin: 12px 0 0; color: var(--muted); font-size: .78rem; line-height: 1.45; }
  .subscription-test.tested p { text-align: right; }
  @media (max-width: 620px) {
    .mdl { top: 3vh; max-height: 94vh; }
    .mdl-head,
    .mdl-body,
    .mdl-foot { padding-right: 18px; padding-left: 18px; }
    .subscription-account { grid-template-columns: 1fr; }
    .subscription-account-actions { justify-content: flex-start; }
    .subscription-login,
    .subscription-test-main { align-items: flex-start; flex-direction: column; }
    .subscription-test.tested p { text-align: left; }
  }
</style>
