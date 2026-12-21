<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { untrack } from 'svelte'
  import { go, route } from '../lib/router.svelte.js'
  import { t as translate } from "../lib/i18n.svelte.js";
  import { customFieldLabel, formatList } from '../lib/format.js'
  import { listAutomations, testAutomation, createAutomation, patchAutomation, deleteAutomation,
           listTags, listCorrespondents, listCustomFields, listRenderedLayouts,
           adminListUsers, systemMembers, automationsSchema } from '../lib/api.js'
  import { systems, scopedHash } from '../lib/systems.svelte.js'
  import Icon from '../lib/Icon.svelte'
  import RuleWorkspace from '../lib/RuleWorkspace.svelte'
  import RuleRow from '../lib/RuleRow.svelte'
  import RuleEmpty from '../lib/RuleEmpty.svelte'
  import RuleSection from '../lib/RuleSection.svelte'
  import ConfirmDialog from '../lib/ConfirmDialog.svelte'

  let { notify, readOnly = false, jdCategories = [] } = $props()
  let items = $state([])
  let loading = $state(true)
  let err = $state('')
  let editing = $state(null)        // null | working copy (id present = edit)
  let mode = $state('builder')      // 'builder' | 'json'
  let jsonDraft = $state('')
  let draftErr = $state('')
  let ruleTest = $state(null)
  const editID = $derived(route.query.get('edit'))
  let facets = $state({ tags: [], correspondents: [], customFields: [], renderedLayouts: [], owners: [] })
  let facetsPromise
  let facetsError = $state('')
  let peekID = $state(null)
  let toggleID = $state(null)
  let reorderID = $state(null)
  let saving = $state(false)
  let visibleFilters = $state([])
  let nameInput = $state()
  let draggedID = null
  let deleteRequest = $state(null)
  let deleteBusy = $state(false)

  const TRIGGER_LABEL_KEYS = {
    consumption: 'automations.triggerConsumption',
    document_added: 'automations.triggerDocumentAdded',
    document_updated: 'automations.triggerDocumentUpdated',
  }
  const TRIGGER_EVENT_KEYS = {
    consumption: 'automations.eventConsumption',
    document_added: 'automations.eventDocumentAdded',
    document_updated: 'automations.eventDocumentUpdated',
  }
  const ACTION_LABEL_KEYS = {
    assign_title: 'automations.actionAssignTitle',
    assign_tags: 'automations.actionAssignTags',
    assign_correspondent: 'automations.actionAssignCorrespondent',
    assign_jd_category: 'automations.actionAssignCategory',
    assign_storage_path: 'automations.actionAssignFolderLayout',
    assign_owner: 'automations.actionAssignOwner',
    assign_custom_field: 'automations.actionAssignCustomField',
  }
  const ASK_ANSWER_KEYS = {
    yes_no: 'automations.yesNo',
    choice: 'automations.multipleChoice',
  }


  let TRIGGER_TYPES = $state([])
  let ACTION_KINDS = $state([])
  let ASK_SCHEMA = $state({
    max_enabled: 5,
    answers: [{ type: 'yes_no', name: translate("automations.yesNo") }, { type: 'choice', name: translate("automations.multipleChoice") }],
    action_kinds: ['assign_tags', 'assign_correspondent', 'assign_jd_category', 'assign_custom_field'],
  })

  const FILTERS = [
    { kind: 'filename', key: 'filter_filename', label: translate("automations.filename"), operator: translate("automations.matches"), placeholder: '*.pdf' },
    { kind: 'title', key: 'filter_title_matching', label: translate("automations.title"), operator: translate("automations.matches"), placeholder: 'invoice|statement' },
    { kind: 'content', key: 'filter_content_matching', label: translate("automations.content"), operator: translate("automations.matches"), placeholder: translate("automations.accountNumber") },
    { kind: 'tag', key: 'filter_has_tag', label: translate("automations.tag"), operator: translate("automations.is"), type: 'tag' },
    { kind: 'correspondent', key: 'filter_has_correspondent', label: translate("automations.correspondent"), operator: translate("automations.is"), type: 'correspondent' },
  ]
  const AUTOMATION_PATTERNS = [
    { value: 'correspondent', label: translate("automations.tagByCorrespondent") },
    { value: 'title-route', label: translate("automations.routeByTitle") },
    { value: 'dated-title', label: translate("automations.titleScansByDate") },
  ]
  automationsSchema().then(sc => {
    if (sc?.triggers?.length) TRIGGER_TYPES = sc.triggers.map(item => ({
      code: item.code,
      type: item.type,
      label: TRIGGER_LABEL_KEYS[item.type] ? translate(TRIGGER_LABEL_KEYS[item.type]) : item.name || item.type,
      event: TRIGGER_EVENT_KEYS[item.type] ? translate(TRIGGER_EVENT_KEYS[item.type]) : item.name || item.type,
    }))
    if (sc?.actions?.length) ACTION_KINDS = sc.actions.map(item => ({
      kind: item.kind,
      label: ACTION_LABEL_KEYS[item.kind] ? translate(ACTION_LABEL_KEYS[item.kind]) : item.name || item.kind,
      params: item.params || [],
    }))
    if (sc?.ask) ASK_SCHEMA = {
      ...sc.ask,
      answers: (sc.ask.answers || []).map(answer => ({
        ...answer,
        name: ASK_ANSWER_KEYS[answer.type] ? translate(ASK_ANSWER_KEYS[answer.type]) : answer.name || answer.type,
      })),
    }
  }).catch(ex => { err = ex.message || translate("automations.couldNotLoadTheAutomationOptions") })

  const newTrigger = () => ({
    type: 2, filter_filename: '', filter_path: '', filter_title_matching: '', filter_content_matching: '',
    filter_has_tag: 0, filter_has_correspondent: 0,
  })
  const newAction = () => ({ type: 'assign_tags', params: { tag_ids: [] } })
  const blank = () => ({
    name: '', enabled: true, order: items.length,
    triggers: [newTrigger()],
    actions: [newAction()],
  })

  async function load() {
    loading = true; err = ''
    try {
      const res = await listAutomations()
      items = res?.results || res || []
      if (items.length) loadFacets()
    } catch (ex) { err = ex.message || translate("automations.couldNotLoadAutomations") }
    finally { loading = false }
  }
  async function loadOwners() {
    if (readOnly) return []
    const membershipRequest = systems.introduced && systems.code
      ? systemMembers(systems.code)
      : Promise.resolve(null)
    const [directory, membership] = await Promise.all([adminListUsers(), membershipRequest])
    const memberIDs = membership ? new Set(membership.user_ids || []) : null
    return (directory?.results || []).filter(user =>
      !user.disabled && (!memberIDs || user.role === 'admin' || memberIDs.has(user.id)))
  }

  function loadFacets() {
    if (facetsPromise) return facetsPromise
    facetsError = ''
    facetsPromise = Promise.all([listTags(), listCorrespondents(), listCustomFields(), listRenderedLayouts(), loadOwners()])
      .then(([tags, correspondents, customFields, renderedLayouts, owners]) => {
        facets = {
          tags: tags?.results || [],
          correspondents: correspondents?.results || [],
          customFields: customFields?.results || customFields || [],
          renderedLayouts: renderedLayouts?.results || renderedLayouts || [],
          owners,
        }
      })
      .catch((ex) => {
        facetsError = ex.message || translate("automations.couldNotLoadMetadataChoices")
        facetsPromise = null
      })
    return facetsPromise
  }

  function configuredFilters(trigger) {
    return FILTERS.filter(filter => filter.type
      ? Number(trigger?.[filter.key]) > 0
      : String(trigger?.[filter.key] || '').trim() !== '').map(filter => filter.kind)
  }

  function openEditor(a, filters = null) {
    loadFacets()
    editing = a ? JSON.parse(JSON.stringify(a)) : blank()
    editing.triggers = editing.triggers?.length ? editing.triggers : [newTrigger()]
    editing.actions = editing.actions?.length ? editing.actions : [newAction()]
    visibleFilters = filters || editing.triggers.map(configuredFilters)
    mode = 'builder'
    draftErr = ''
    duplicate = null
    queueMicrotask(() => nameInput?.focus())
  }

  function openTemplate(kind) {
    const draft = blank()
    let filters = [[]]
    switch (kind) {
      case 'correspondent':
        draft.name = translate("automations.tagByCorrespondent")
        filters = [['correspondent']]
        break
      case 'title-route':
        draft.name = translate("automations.routeByTitle")
        draft.actions = [{ type: 'assign_jd_category', params: { jd_category_id: 0 } }]
        filters = [['title']]
        break
      case 'dated-title':
        draft.name = translate("automations.titleScansByDate")
        draft.triggers[0].filter_filename = '*.pdf'
        draft.actions = [{ type: 'assign_title', params: { template: '{{date}} {{title}}' } }]
        filters = [['filename']]
        break
    }
    openEditor(draft, filters)
  }

  // The router reuses this screen for hash changes within the same system.
  $effect(() => {
    if (loading) return
    const id = editID
    if (id !== null && !readOnly) {
      const target = items.find(item => item.id > 0 && String(item.id) === id)
      if (target) untrack(() => openEditor(target))
    }
    return () => {
      clearTest()
      editing = null
      deleteRequest = null
    }
  })

  function closeEditor() {
    clearTest()
    editing = null
    draftErr = ''
    duplicate = null
    if (editID !== null) go('#/automations', { replace: true })
  }

  function switchMode(m) {
    draftErr = ''
    if (m === 'json') {
      try { jsonDraft = JSON.stringify(editing, null, 2); mode = 'json' }
      catch (ex) { draftErr = ex.message; return }
    } else {
      try {
        const draft = JSON.parse(jsonDraft)
        draft.id = editing.id
        editing = draft
        editing.triggers = editing.triggers?.length ? editing.triggers : [newTrigger()]
        editing.actions = editing.actions?.length ? editing.actions : [newAction()]
        visibleFilters = editing.triggers.map(configuredFilters)
        mode = 'builder'
      } catch { draftErr = translate("automations.fixTheJsonBeforeSwitchingBackToThe") }
    }
  }

  function addTrigger() {
    editing.triggers.push(newTrigger())
    visibleFilters.push([])
  }

  function removeTrigger(index) {
    editing.triggers.splice(index, 1)
    visibleFilters.splice(index, 1)
  }

  function filterSpec(kind) {
    return FILTERS.find(filter => filter.kind === kind)
  }

  function availableFilters(index) {
    const shown = new Set(visibleFilters[index] || [])
    return FILTERS.filter(filter => !shown.has(filter.kind) && (!editing.ask || filter.kind !== 'filename'))
  }

  function addFilter(index, event) {
    const kind = event.currentTarget.value
    event.currentTarget.value = ''
    if (!kind || visibleFilters[index]?.includes(kind)) return
    visibleFilters[index] = [...(visibleFilters[index] || []), kind]
  }

  function removeFilter(triggerIndex, kind) {
    const filter = filterSpec(kind)
    if (!filter) return
    editing.triggers[triggerIndex][filter.key] = filter.type ? 0 : ''
    visibleFilters[triggerIndex] = (visibleFilters[triggerIndex] || []).filter(item => item !== kind)
  }
  function answerBranches(ask = editing?.ask) {
    if (!ask) return []
    if (ask.answer?.type === 'yes_no') return ['yes', 'no']
    return (ask.answer?.choices || []).map(choice => choice.trim()).filter(Boolean)
  }
  function availableActionKinds() {
    if (!editing?.ask) return ACTION_KINDS
    const allowed = new Set(ASK_SCHEMA.action_kinds || [])
    return ACTION_KINDS.filter(kind => allowed.has(kind.kind))
  }
  function addAction() {
    const kind = availableActionKinds()[0]?.kind || 'assign_tags'
    const action = { type: kind, params: {} }
    actionKindChanged(action)
    if (editing.ask) action.when = answerBranches()[0] || ''
    editing.actions.push(action)
  }
  function actionKindChanged(a) {
    const spec = ACTION_KINDS.find(k => k.kind === a.type)
    a.params = Object.fromEntries((spec?.params || []).map(p => [
      p.name, p.name === 'tag_ids' ? [] : p.type === 'template' || p.type === 'string' ? '' : 0,
    ]))
  }

  function normalizeActionBranches() {
    const branches = answerBranches()
    for (const action of editing.actions || []) {
      if (!branches.includes(action.when)) action.when = branches[0] || ''
    }
  }

  function choiceAnswerSchema() {
    return ASK_SCHEMA.answers?.find(answer => answer.type === 'choice') || {}
  }

  function setAskEnabled(enabled) {
    if (!enabled) {
      editing.ask = null
      for (const action of editing.actions || []) delete action.when
      return
    }
    editing.ask = { question: '', answer: { type: 'yes_no', choices: [] } }
    editing.triggers = (editing.triggers?.length ? editing.triggers : [newTrigger()]).map(trigger => ({
      ...trigger,
      type: 2,
      filter_filename: '',
      filter_path: '',
      filter_email_from: '',
      filter_email_subject: '',
      filter_email_folder: '',
      filter_email_has_attachment: null,
    }))
    visibleFilters = visibleFilters.map(filters => filters.filter(kind => kind !== 'filename'))
    normalizeActionBranches()
  }

  function askAnswerTypeChanged() {
    editing.ask.answer.choices = editing.ask.answer.type === 'choice' ? [translate("automations.option1"), translate("automations.option2")] : []
    normalizeActionBranches()
  }

  function customFieldFor(action) {
    return facets.customFields.find(field => Number(field.id) === Number(action.params?.field_id))
  }

  function availableCustomFields() {
    return editing?.ask
      ? facets.customFields.filter(field => field.data_type !== 'documentlink')
      : facets.customFields
  }

  function customFieldChoices(field) {
    if (!field?.extra_data) return []
    let extra = field.extra_data
    if (typeof extra === 'string') {
      try { extra = JSON.parse(extra) } catch { return [] }
    }
    return Array.isArray(extra?.choices) ? extra.choices : []
  }

  function customFieldChanged(action) {
    const field = customFieldFor(action)
    action.params.value = field?.data_type === 'multi' ? [] : field?.data_type === 'bool' ? false : ''
  }

  function tagName(id) {
    return facets.tags.find(tag => Number(tag.id) === Number(id))?.name || translate("automations.tagValue", { "id": id })
  }

  function addTag(action, event) {
    const id = Number(event.currentTarget.value)
    event.currentTarget.value = ''
    if (!id) return
    const selected = (action.params.tag_ids || []).map(Number)
    if (!selected.includes(id)) action.params.tag_ids = [...selected, id]
  }

  function removeTag(action, id) {
    action.params.tag_ids = (action.params.tag_ids || []).map(Number).filter(tagID => tagID !== Number(id))
  }

  function readDraft() {
    const body = mode === 'json' ? JSON.parse(jsonDraft) : editing
    if (!Array.isArray(body?.triggers) || !body.triggers.length) throw new Error(translate("automations.needTrigger"))
    const triggers = body.triggers.map(trigger => {
      const normalized = { ...trigger }
      for (const key of ['type', 'filter_has_tag', 'filter_has_correspondent', 'filter_mailrule']) {
        const value = normalized[key]
        if (typeof value === 'string' && Number.isSafeInteger(Number(value))) normalized[key] = Number(value)
      }
      return normalized
    })
    return { ...body, id: editing.id, triggers }
  }

  function clearTest() {
    ruleTest?.controller?.abort()
    ruleTest = null
  }

  async function testRule() {
    ruleTest = { controller: new AbortController() }
    // A later edit detaches this run, even if the response is already in flight.
    const run = ruleTest
    try {
      run.result = await testAutomation(readDraft().triggers, run.controller.signal)
    } catch (ex) {
      run.error = ex.message || translate("automations.testFailed")
    } finally {
      run.controller = null
    }
  }

  async function save() {
    if (saving) return
    draftErr = ''
    const draft = editing
    let body
    try { body = readDraft() }
    catch (ex) { draftErr = ex.message || translate("automations.notValidJson"); return }
    if (!body.name?.trim()) { draftErr = translate("automations.giveItAName"); return }
    for (const a of body.actions || []) for (const k of Object.keys(a.params || {}))
      if (k.endsWith('_id')) a.params[k] = Number(a.params[k]) || 0
      else if (k === 'tag_ids') a.params[k] = (a.params[k] || []).map(Number)
    saving = true
    try {
      if (body.id) await patchAutomation(body.id, body)
      else await createAutomation(body)
      if (editing !== draft) return
      closeEditor()
      notify?.(translate("automations.automationSaved"))
      await load()
    } catch (ex) {
      if (editing !== draft) return
      if (ex.status === 409 && ex.code === 'duplicate_rule' && ex.data?.match) {
        duplicate = ex.data.match
        return
      }
      draftErr = ex.message || translate("automations.theServerRejectedThisSpec")
    } finally {
      saving = false
    }
  }

  let duplicate = $state(null)
  async function enableExistingDuplicate() {
    if (!duplicate) return
    const draft = editing
    const openID = duplicate.id
    try {
      await patchAutomation(openID, { enabled: true })
      if (editing !== draft) return
      closeEditor()
      notify?.(translate("automations.enabledExistingAutomation"))
      await load()
      queueMicrotask(() => document.getElementById(`automation-${openID}`)?.scrollIntoView({ behavior: 'smooth', block: 'center' }))
    } catch (ex) {
      if (editing === draft) draftErr = ex.message || translate("automations.couldNotEnableTheExistingAutomation")
    }
  }
  function openExistingDuplicate() {
    go(`#/automations?edit=${duplicate.id}`, { replace: true })
  }

  async function toggle(a) {
    if (toggleID !== null) return
    const enabled = !a.enabled
    toggleID = a.id
    try {
      await patchAutomation(a.id, { enabled })
      a.enabled = enabled
      notify?.(enabled ? translate("automations.enabled") : translate("automations.disabled"))
    } catch (ex) { notify?.(ex.message || translate("automations.couldNotUpdateTheAutomation")) }
    finally { toggleID = null }
  }
  function remove(automation) {
    if (deleteBusy || deleteRequest) return
    deleteRequest = automation
  }

  async function confirmRemove() {
    const automation = deleteRequest
    if (!automation || deleteBusy) return
    deleteBusy = true
    try {
      await deleteAutomation(automation.id)
      items = items.filter(item => item.id !== automation.id)
      if (editing === automation) closeEditor()
      notify?.(translate("automations.deleted"))
      deleteRequest = null
    } catch (ex) {
      notify?.(ex.message || translate("automations.couldNotDelete"))
      deleteRequest = null
    } finally {
      deleteBusy = false
    }
  }

  async function persistOrder(ordered, movedID) {
    if (reorderID !== null) return
    const previous = items
    const normalized = ordered.map((item, index) => ({ ...item, order: index }))
    items = normalized
    reorderID = movedID
    try {
      for (let index = 0; index < normalized.length; index++) {
        const before = ordered[index]
        if (Number(before.order) !== index) await patchAutomation(before.id, { order: index })
      }
    } catch (ex) {
      items = previous
      notify?.(ex.message || translate("automations.couldNotReorderAutomations"))
    } finally {
      reorderID = null
    }
  }

  function moveAutomation(id, direction) {
    const ordered = [...items]
    const from = ordered.findIndex(item => item.id === id)
    const to = Math.max(0, Math.min(ordered.length - 1, from + direction))
    if (from < 0 || from === to) return
    const [moved] = ordered.splice(from, 1)
    ordered.splice(to, 0, moved)
    persistOrder(ordered, id)
  }

  function startDrag(event, id) {
    draggedID = id
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('text/plain', String(id))
  }

  function dropAutomation(event, targetID) {
    event.preventDefault()
    const id = draggedID || Number(event.dataTransfer.getData('text/plain'))
    draggedID = null
    if (!id || id === targetID || reorderID !== null) return
    const ordered = [...items]
    const from = ordered.findIndex(item => item.id === id)
    let to = ordered.findIndex(item => item.id === targetID)
    if (from < 0 || to < 0) return
    const after = event.clientY > event.currentTarget.getBoundingClientRect().top + event.currentTarget.offsetHeight / 2
    const [moved] = ordered.splice(from, 1)
    if (from < to) to--
    if (after) to++
    ordered.splice(to, 0, moved)
    persistOrder(ordered, id)
  }

  function ownerLabel(owner) {
    if (!owner) return ''
    return owner.display_name ? translate("automations.valueValue", { "display_name": owner.display_name, "email": owner.email }) : owner.email
  }

  function triggerDescribe(trigger) {
    const configured = TRIGGER_TYPES.find(type => Number(type.code) === Number(trigger.type))
    const details = [configured?.event || translate("automations.triggerValue2", { type: trigger.type })]
    if (trigger.filter_filename) details.push(translate("automations.filenameMatchesValue", { "filter_filename": trigger.filter_filename }))
    if (trigger.filter_title_matching) details.push(translate("automations.titleMatchesValue", { "filter_title_matching": trigger.filter_title_matching }))
    if (trigger.filter_content_matching) details.push(translate("automations.contentMatchesValue", { "filter_content_matching": trigger.filter_content_matching }))
    if (trigger.filter_has_tag) details.push(translate("automations.tagIsValue", { "filter_has_tag": tagName(trigger.filter_has_tag) }))
    if (trigger.filter_has_correspondent) {
      const name = facets.correspondents.find(item => Number(item.id) === Number(trigger.filter_has_correspondent))?.name
      details.push(translate("automations.correspondentIsValue", { "filter_has_correspondent": name || `#${trigger.filter_has_correspondent}` }))
    }
    return formatList(details)
  }

  function summary(a) {
    const triggers = (a.triggers || []).length ? formatList((a.triggers || []).map(triggerDescribe), { type: 'disjunction' }) : translate("automations.noTrigger")
    const ask = a.ask?.question ? translate("automations.askValue", { "question": a.ask.question }) : ''
    const actions = (a.actions || []).length ? formatList((a.actions || []).map(actionDescribe)) : translate("automations.noActions")
    return translate("automations.whenValueValueValue", { "triggers": triggers, "ask": ask, "actions": actions })
  }

  function actionDescribe(a) {
    const spec = ACTION_KINDS.find(kind => kind.kind === a.type)
    const p = a.params || {}
    const branch = a.when ? translate("automations.ifValue2", { "when": a.when }) : ''
    switch (a.type) {
      case 'assign_tags': {
        const names = (p.tag_ids || []).map(tagName)
        return branch + (names.length ? translate("automations.addTagList", { names: formatList(names) }) : translate("automations.addTags"))
      }
      case 'assign_correspondent': {
        const name = facets.correspondents.find(item => Number(item.id) === Number(p.correspondent_id))?.name
        return branch + (name ? translate("automations.setCorrespondentValue", { "name": name }) : translate("automations.setCorrespondent"))
      }
      case 'assign_jd_category': {
        const jd = jdCategories.find(item => Number(item.id) === Number(p.jd_category_id))
        return branch + (jd ? translate("automations.fileInValueValue", { "code": jd.code, "name": jd.name }) : translate("automations.fileInACategory"))
      }
      case 'assign_title':
        return branch + (p.template ? translate("automations.setTitleValue", { "template": p.template }) : translate("automations.setTitle"))
      case 'assign_owner': {
        const owner = facets.owners.find(candidate => Number(candidate.id) === Number(p.owner_id))
        return branch + (owner ? translate("automations.setOwnerValue", { "owner": ownerLabel(owner) }) : translate("automations.setOwner"))
      }
      case 'assign_storage_path': {
        const layout = facets.renderedLayouts.find(candidate => Number(candidate.id) === Number(p.storage_path_id))
        return branch + (layout ? translate("automations.useFolderLayoutValue", { "name": layout.name }) : translate("automations.useFolderLayout"))
      }
      case 'assign_custom_field': {
        const field = facets.customFields.find(candidate => Number(candidate.id) === Number(p.field_id))
        const value = Array.isArray(p.value) ? formatList(p.value.map(item => String(item))) : String(p.value ?? '')
        return branch + (field ? translate("automations.setValueToValue", { "name": customFieldLabel(field), "value": value }) : translate("automations.setCustomField"))
      }
      default:
        return branch + (spec?.label || a.type)
    }
  }

  function automationLabel(automation) {
    return automation.name || translate("automations.automationValue", { id: automation.id })
  }

  load()
</script>

{#snippet automationRow(a)}
  <RuleRow class="automation-row"
           id={`automation-${a.id}`}
           title={automationLabel(a)}
           summary={summary(a)}
           disabled={!a.enabled}
           actionText={readOnly ? (peekID === a.id ? translate("automations.hideJson") : translate("automations.viewJson")) : translate("automations.edit")}
           actionLabel={readOnly ? (peekID === a.id ? translate("automations.hideJson") : translate("automations.viewJson")) : translate("automations.editValue", { id: automationLabel(a) })}
           detailText={readOnly && peekID === a.id ? JSON.stringify(a, null, 2) : ''}
           onaction={() => readOnly ? (peekID = peekID === a.id ? null : a.id) : go(`#/automations?edit=${a.id}`)}
           ondragover={(event) => { if (!readOnly) event.preventDefault() }}
           ondrop={(event) => { if (!readOnly) dropAutomation(event, a.id) }}>
    {#snippet leading()}
      {#if !readOnly}
        <button class="drag-handle" type="button" draggable="true"
                disabled={reorderID !== null}
                aria-label={translate("automations.moveValue", { id: automationLabel(a) })}
                title={translate("automations.dragToReorderUseArrowKeysFor")}
                ondragstart={(event) => startDrag(event, a.id)}
                ondragend={() => (draggedID = null)}
                onkeydown={(event) => {
                  if (event.key === 'ArrowUp') {
                    event.preventDefault()
                    moveAutomation(a.id, -1)
                  } else if (event.key === 'ArrowDown') {
                    event.preventDefault()
                    moveAutomation(a.id, 1)
                  }
                }}>
          <span aria-hidden="true">⠿</span>
        </button>
      {:else}
        <span class="row-indent" aria-hidden="true"></span>
      {/if}
    {/snippet}
    {#snippet trailing()}
      {#if readOnly}
        <span class="pill" class:ok={a.enabled} class:warn={!a.enabled}>{a.enabled ? 'enabled' : 'disabled'}</span>
      {:else}
        <button type="button" class="switch" role="switch" aria-checked={a.enabled}
                aria-label={translate("automations.valueEnabled", { id: automationLabel(a) })}
                disabled={toggleID !== null}
                onclick={() => toggle(a)}></button>
      {/if}
    {/snippet}
  </RuleRow>
{/snippet}

<div class="automations-page" oninput={clearTest} onchange={clearTest}
     onclickcapture={event => { if (event.target.closest('button')) clearTest() }}>
  {#if err}<div class="err page-error">{err}</div>{/if}

  {#if editing !== null}
    <RuleWorkspace class="automation-builder"
                   title={editing.id ? translate("automations.editAutomation") : translate("automations.newAutomation")}
                   headingId="automation-editor-heading">
      {#snippet actions()}
        <button class="text-action editor-mode" disabled={saving} onclick={() => switchMode(mode === 'builder' ? 'json' : 'builder')}>
          {mode === 'builder' ? translate("automations.editAsJson") : translate("automations.backToBuilder")}
        </button>
      {/snippet}

      {#if draftErr}<div class="err editor-error">{draftErr}</div>{/if}
      {#if facetsError}
        <div class="err editor-error facet-error">
          <span>{facetsError}</span><button class="btn sm" onclick={loadFacets}>{translate("common.retry")}</button>
        </div>
      {/if}
      {#if duplicate}
        <div class="duplicate-warning">
          <div>
            {translate("automations.thisAutomationAlreadyExistsAs")} <b>“{duplicate.name}”</b>
            {duplicate.enabled ? translate("automations.currentlyEnabled") : translate("automations.currentlyDisabled")}
          </div>
          <div class="duplicate-actions">
            {#if duplicate.enabled}
              <button class="btn sm primary" onclick={openExistingDuplicate}>{translate("automations.openExisting")}</button>
            {:else}
              <button class="btn sm primary" onclick={enableExistingDuplicate}>{translate("automations.useExisting")}</button>
              <button class="btn sm" onclick={openExistingDuplicate}>{translate("automations.editExisting")}</button>
            {/if}
            <button class="btn sm" onclick={() => (duplicate = null)}>{translate("automations.dismiss")}</button>
          </div>
        </div>
      {/if}

      {#if mode === 'json'}
        <div class="json-editor">
          <textarea class="input" rows="22" bind:value={jsonDraft} spellcheck="false"
                    aria-label={translate("automations.automationJson")}></textarea>
        </div>
      {:else}
        <div class="builder-name">
          <input class="input" bind:this={nameInput}
                 placeholder={translate("automations.nameEGTagUtilityBills")}
                 aria-label={translate("automations.automationName")}
                 bind:value={editing.name} />
          {#if editing.id && !editing.enabled}
            <span class="list-order">{translate("automations.disabledReview")}</span>
          {/if}
        </div>

        <RuleSection class="builder-section trigger-section" title={translate("automations.when")} headingId="when-heading">
          {#each editing.triggers as trigger, triggerIndex (triggerIndex)}
            <div class="trigger-block">
              <div class="sentence-row trigger-row">
                {#if triggerIndex > 0}<span class="conjunction">{translate("automations.or")}</span>{/if}
                <select class="input sentence-select trigger-select"
                        bind:value={trigger.type}
                        disabled={!!editing.ask}
                        aria-label={translate("automations.triggerValue", { "triggerIndex": triggerIndex + 1 })}>
                  {#each TRIGGER_TYPES as type}<option value={type.code}>{type.label}</option>{/each}
                </select>
                {#if editing.triggers.length > 1}
                  <button class="icon-button" type="button"
                          onclick={() => removeTrigger(triggerIndex)}
                          aria-label={translate("automations.removeTriggerValue", { "triggerIndex": triggerIndex + 1 })}>
                    <Icon name="x" size={12} />
                  </button>
                {/if}
              </div>

              {#each visibleFilters[triggerIndex] || [] as kind (kind)}
                {@const filter = filterSpec(kind)}
                <div class="sentence-row filter-row">
                  <span class="conjunction">{translate("automations.and")}</span>
                  <span class="field-token">{filter.label}</span>
                  <span class="operator-token">{filter.operator}</span>
                  {#if filter.type === 'tag'}
                    <select class="input sentence-value" bind:value={trigger[filter.key]}
                            aria-label={translate("automations.tagFilterValue", { "triggerIndex": triggerIndex + 1 })}>
                      <option value={0}>{translate("automations.chooseTag")}</option>
                      {#each facets.tags as tag}<option value={tag.id}>{tag.name}</option>{/each}
                    </select>
                  {:else if filter.type === 'correspondent'}
                    <select class="input sentence-value" bind:value={trigger[filter.key]}
                            aria-label={translate("automations.correspondentFilterValue", { "triggerIndex": triggerIndex + 1 })}>
                      <option value={0}>{translate("automations.chooseCorrespondent")}</option>
                      {#each facets.correspondents as correspondent}
                        <option value={correspondent.id}>{correspondent.name}</option>
                      {/each}
                    </select>
                  {:else}
                    <input class="input sentence-value filter-text"
                           aria-label={translate("automations.valueFilterValue", { "label": filter.label, "triggerIndex": triggerIndex + 1 })}
                           placeholder={filter.placeholder}
                           bind:value={trigger[filter.key]} />
                  {/if}
                  <button class="icon-button" type="button"
                          onclick={() => removeFilter(triggerIndex, kind)}
                          aria-label={translate("automations.removeFilter", { label: filter.label })}>
                    <Icon name="x" size={12} />
                  </button>
                </div>
              {/each}

              {#if availableFilters(triggerIndex).length}
                <div class="add-filter-row">
                  <span class="plus-mark" aria-hidden="true">+</span>
                  <select class="add-filter-select" value=""
                          aria-label={translate("automations.addFilterToTriggerValue", { "triggerIndex": triggerIndex + 1 })}
                          onchange={(event) => addFilter(triggerIndex, event)}>
                    <option value="">{translate("automations.addAFilter")}</option>
                    {#each availableFilters(triggerIndex) as filter}
                      <option value={filter.kind}>{filter.label}</option>
                    {/each}
                  </select>
                  <span class="available-filter-hint">
                    {formatList(availableFilters(triggerIndex).map(filter => filter.label))}
                  </span>
                </div>
              {/if}
            </div>
          {/each}
          <button class="inline-add" type="button" onclick={addTrigger}>
            <span aria-hidden="true">+</span> {translate("automations.addAnotherTrigger")}
          </button>
        </RuleSection>

        <RuleSection class="builder-section model-section" tone="quiet">
          <div class="model-heading">
            <button type="button" class="switch" role="switch" aria-checked={!!editing.ask}
                    aria-label={translate("automations.askTheDocumentModel")}
                    onclick={() => setAskEnabled(!editing.ask)}></button>
            <div>
              <h3 id="ask-heading">{translate("automations.askTheDocumentModel")}</h3>
              <p>{translate("automations.oneClosedQuestionCanChooseWhichFixed")}</p>
            </div>
          </div>
          {#if editing.ask}
            <div class="question-grid">
              <label class="question-field question-copy">
                <span>{translate("automations.question")}</span>
                <input class="input" aria-label={translate("automations.modelQuestion")} maxlength="1000"
                       placeholder={translate("automations.isThisAUtilityBill")}
                       bind:value={editing.ask.question} />
              </label>
              <label class="question-field answer-type">
                <span>{translate("automations.answers")}</span>
                <select class="input" aria-label={translate("automations.answerType")}
                        bind:value={editing.ask.answer.type}
                        onchange={askAnswerTypeChanged}>
                  {#each ASK_SCHEMA.answers as answer}
                    <option value={answer.type}>{answer.name || answer.type}</option>
                  {/each}
                </select>
              </label>
            </div>
            {#if editing.ask.answer.type === 'yes_no'}
              <p class="model-note">{translate("automations.chooseYesOrNoOnEachAction")}</p>
            {:else}
              <div class="choice-editor">
                {#each editing.ask.answer.choices as choice, choiceIndex (choiceIndex)}
                  <div class="choice-row">
                    <input class="input" aria-label={translate("automations.answerChoiceValue", { "choiceIndex": choiceIndex + 1 })} maxlength="40"
                           bind:value={editing.ask.answer.choices[choiceIndex]}
                           onblur={normalizeActionBranches} />
                    {#if editing.ask.answer.choices.length > (choiceAnswerSchema().min_choices || 2)}
                      <button class="icon-button" type="button"
                              aria-label={translate("automations.removeAnswerChoiceValue", { "choiceIndex": choiceIndex + 1 })}
                              onclick={() => {
                                editing.ask.answer.choices.splice(choiceIndex, 1)
                                normalizeActionBranches()
                              }}>
                        <Icon name="x" size={12} />
                      </button>
                    {/if}
                  </div>
                {/each}
                {#if editing.ask.answer.choices.length < (choiceAnswerSchema().max_choices || 10)}
                  <button class="inline-add" type="button"
                          onclick={() => editing.ask.answer.choices.push(translate("automations.optionValue", { "length": editing.ask.answer.choices.length + 1 }))}>
                    <span aria-hidden="true">+</span> {translate("automations.addAnswer")}
                  </button>
                {/if}
              </div>
            {/if}
          {/if}
        </RuleSection>

        <RuleSection class="builder-section action-section" title={translate("automations.then")} headingId="then-heading">
          {#each editing.actions as action, actionIndex (actionIndex)}
            <div class="sentence-row action-row">
              {#if actionIndex > 0}<span class="conjunction">{translate("automations.then2")}</span>{/if}
              {#if editing.ask}
                <select class="input sentence-select branch-select"
                        aria-label={translate("automations.answerForActionValue", { "actionIndex": actionIndex + 1 })}
                        bind:value={action.when}>
                  {#each answerBranches() as answer}<option value={answer}>{translate("automations.ifValue", { "answer": answer })}</option>{/each}
                </select>
              {/if}
              <select class="input sentence-select action-select"
                      aria-label={translate("automations.actionValue", { "actionIndex": actionIndex + 1 })}
                      value={action.type}
                      onchange={(event) => {
                        action.type = event.currentTarget.value
                        actionKindChanged(action)
                      }}>
                {#if editing.ask && !availableActionKinds().some(kind => kind.kind === action.type)}
                  <option value={action.type}>{translate("automations.unsupportedForAQuestion")}</option>
                {/if}
                {#each availableActionKinds() as kind}<option value={kind.kind}>{kind.label}</option>{/each}
              </select>

              {#if action.type === 'assign_title'}
                <input class="input action-input" aria-label={translate("automations.titleTemplate")}
                       placeholder={'e.g. {{correspondent}} {{date}}'}
                       bind:value={action.params.template} />
              {:else if action.type === 'assign_tags'}
                <div class="tag-picker">
                  {#each action.params.tag_ids || [] as tagID (tagID)}
                    <span class="tag-chip">
                      {tagName(tagID)}
                      <button type="button" aria-label={translate("automations.removeTagValue", { "tagID": tagName(tagID) })}
                              onclick={() => removeTag(action, tagID)}>×</button>
                    </span>
                  {/each}
                  <select class="tag-add" value=""
                          aria-label={translate("automations.tagsForActionValue", { "actionIndex": actionIndex + 1 })}
                          onchange={(event) => addTag(action, event)}>
                    <option value="">{translate("automations.addTag")}</option>
                    {#each facets.tags.filter(tag => !(action.params.tag_ids || []).map(Number).includes(Number(tag.id))) as tag}
                      <option value={tag.id}>{tag.name}</option>
                    {/each}
                  </select>
                </div>
              {:else if action.type === 'assign_correspondent'}
                <select class="input action-value" aria-label={translate("automations.correspondent")} bind:value={action.params.correspondent_id}>
                  <option value={0}>{translate("automations.chooseCorrespondent")}</option>
                  {#each facets.correspondents as correspondent}
                    <option value={correspondent.id}>{correspondent.name}</option>
                  {/each}
                </select>
              {:else if action.type === 'assign_jd_category'}
                <select class="input action-value" aria-label={translate("automations.filingCategory")} bind:value={action.params.jd_category_id}>
                  <option value={0}>{translate("automations.chooseFilingCategory")}</option>
                  {#each jdCategories as category}
                    <option value={category.id}>{category.code} · {category.name}</option>
                  {/each}
                </select>
              {:else if action.type === 'assign_owner'}
                <select class="input action-value" aria-label={translate("automations.owner")} bind:value={action.params.owner_id}>
                  <option value={0}>{translate("automations.chooseOwner")}</option>
                  {#each facets.owners as owner}<option value={owner.id}>{ownerLabel(owner)}</option>{/each}
                  {#if action.params.owner_id && !facets.owners.some(owner => Number(owner.id) === Number(action.params.owner_id))}
                    <option value={action.params.owner_id}>{translate("automations.unavailableOwner")}</option>
                  {/if}
                </select>
              {:else if action.type === 'assign_storage_path'}
                <select class="input action-value" aria-label={translate("automations.folderLayout")} bind:value={action.params.storage_path_id}>
                  <option value={0}>{translate("automations.chooseFolderLayout")}</option>
                  {#each facets.renderedLayouts as layout}
                    <option value={layout.id}>{layout.name}{layout.uses_asn ? translate("automations.archiveSerialNumberRequired") : ''}</option>
                  {/each}
                  {#if action.params.storage_path_id && !facets.renderedLayouts.some(layout => Number(layout.id) === Number(action.params.storage_path_id))}
                    <option value={action.params.storage_path_id}>{translate("automations.unavailableFolderLayout")}</option>
                  {/if}
                </select>
              {:else if action.type === 'assign_custom_field'}
                {@const field = customFieldFor(action)}
                <select class="input action-value" aria-label={translate("automations.customField")}
                        value={action.params.field_id}
                        onchange={(event) => {
                          action.params.field_id = Number(event.currentTarget.value)
                          customFieldChanged(action)
                        }}>
                  <option value={0}>{translate("automations.chooseCustomField")}</option>
                  {#each availableCustomFields() as candidate}
                    <option value={candidate.id}>{customFieldLabel(candidate)} · {candidate.data_type}</option>
                  {/each}
                  {#if action.params.field_id && !availableCustomFields().some(candidate => Number(candidate.id) === Number(action.params.field_id))}
                    <option value={action.params.field_id}>{translate("automations.unavailableCustomField")}</option>
                  {/if}
                </select>
                {#if field?.data_type === 'bool'}
                  <select class="input action-value compact-value" aria-label={translate("automations.customFieldValue")}
                          value={String(action.params.value)}
                          onchange={(event) => (action.params.value = event.currentTarget.value === 'true')}>
                    <option value="true">{translate("automations.yes")}</option><option value="false">{translate("automations.no")}</option>
                  </select>
                {:else if field?.data_type === 'select'}
                  <select class="input action-value" aria-label={translate("automations.customFieldValue")} bind:value={action.params.value}>
                    <option value="">{translate("automations.chooseValue")}</option>
                    {#each customFieldChoices(field) as choice}<option value={choice}>{choice}</option>{/each}
                  </select>
                {:else if field?.data_type === 'multi'}
                  <select class="input action-value" aria-label={translate("automations.customFieldValue")} multiple size="3"
                          onchange={(event) => (action.params.value = [...event.currentTarget.selectedOptions].map(option => option.value))}>
                    {#each customFieldChoices(field) as choice}
                      <option value={choice} selected={(action.params.value || []).includes(choice)}>{choice}</option>
                    {/each}
                  </select>
                {:else if field?.data_type === 'number' || field?.data_type === 'monetary'}
                  <input class="input action-value" aria-label={translate("automations.customFieldValue")} type="number" step="any"
                         placeholder={field.data_type === 'monetary' ? translate("automations.amount") : translate("automations.number")}
                         bind:value={action.params.value} />
                {:else if field?.data_type === 'date'}
                  <input class="input action-value" aria-label={translate("automations.customFieldValue")} type="date"
                         bind:value={action.params.value} />
                {:else if field?.data_type === 'url'}
                  <input class="input action-value" aria-label={translate("automations.customFieldValue")} type="url"
                         placeholder={translate("automations.https")} bind:value={action.params.value} />
                {:else if field}
                  <input class="input action-value" aria-label={translate("automations.customFieldValue")}
                         placeholder={translate("automations.value")} bind:value={action.params.value} />
                {:else}
                  <span class="field-help">{translate("automations.chooseAFieldToSetItsTyped")}</span>
                {/if}
              {:else}
                <input class="input compact-value" type="number" placeholder={translate("automations.id")}
                       aria-label={translate("automations.valueForActionValue", { "actionIndex": actionIndex + 1 })}
                       bind:value={action.params[Object.keys(action.params)[0]]} />
              {/if}

              {#if editing.actions.length > 1}
                <button class="icon-button" type="button"
                        onclick={() => editing.actions.splice(actionIndex, 1)}
                        aria-label={translate("automations.removeActionValue", { "actionIndex": actionIndex + 1 })}>
                  <Icon name="x" size={12} />
                </button>
              {/if}
            </div>
          {/each}
          <button class="inline-add" type="button" onclick={addAction}>
            <span aria-hidden="true">+</span> {translate("automations.addAnAction")}
          </button>
        </RuleSection>
      {/if}

      <RuleSection tone="quiet">
        <div class="test-controls">
          <button class="btn" type="button" disabled={!!ruleTest?.controller || saving} onclick={testRule}>
            {ruleTest?.controller ? translate("automations.testing") : translate("automations.testRule")}
          </button>
          <span>{translate("automations.testHint")}</span>
        </div>
        <div role="status">
          {#if ruleTest?.error}
            <div class="err test-summary">{ruleTest.error}</div>
          {:else if ruleTest?.result}
            {@const result = ruleTest.result}
            <div class="test-summary">
              {#if result.checked}
                <strong>{translate("automations.testMatches", { matches: result.matches.length, checked: result.checked })}</strong>
              {:else if !result.untestable}
                <strong>{translate("automations.testEmpty")}</strong>
              {/if}
              {#if result.untestable}
                <span>{translate("automations.testSkipped", { count: result.untestable })}</span>
              {/if}
            </div>
          {/if}
        </div>
        {#if ruleTest?.result?.matches.length}
          <ul class="test-matches">
            {#each ruleTest.result.matches as doc (doc.id)}
              <li>
                <a href={scopedHash(`#/doc/${doc.id}`)} target="_blank" rel="noopener"
                   title={translate("automations.opensNewTab")}>
                  <span>#{doc.id}</span> <bdi>{doc.title}</bdi>
                </a>
              </li>
            {/each}
          </ul>
        {/if}
      </RuleSection>

      {#snippet footer()}
        <div class="footer-note">
          {#if editing.id}
            <button class="delete-action" type="button" disabled={deleteBusy || !!deleteRequest} onclick={() => remove(editing)}>{translate("automations.deleteAutomation")}</button>
          {:else}
            {translate("automations.savedAutomationsAreOnByDefaultReorder")}
          {/if}
        </div>
        <div class="footer-actions">
          <button class="btn" type="button" disabled={saving} onclick={closeEditor}>{translate("common.cancel")}</button>
          <button class="btn primary save-automation" type="button" disabled={saving} onclick={save}>
            {saving ? translate("common.saving") : translate("automations.saveAutomation")}
          </button>
        </div>
      {/snippet}
    </RuleWorkspace>
  {:else}
    <RuleWorkspace class="automations-card"
                   title={translate("automations.automations")}
                   description={translate("automations.rulesThatTagTitleAndRouteDocuments")}
                   headingId="automations-heading">
      {#snippet actions()}
        {#if editID !== null}
          <button class="btn" type="button" onclick={closeEditor}>{translate("automations.backToList")}</button>
        {:else if !readOnly && !loading}
          {#if items.length > 1}<span class="list-order">{translate("automations.runTopToBottom")}</span>{/if}
          <button class="btn primary new-automation" onclick={() => openEditor(null)}>
            <Icon name="plus" size={15} /> {translate("automations.newAutomation")}
          </button>
        {/if}
      {/snippet}

      {#if loading}
        <div class="automation-list" role="list" aria-label={translate("automations.loadingAutomations")}>
          {#each Array(3) as _}
            <div class="loading-row"><span></span><div class="skel"></div></div>
          {/each}
        </div>
      {:else if editID !== null}
        <div class="review-error" role="alert">
          {readOnly ? translate("automations.reviewAdminOnly") : translate("automations.reviewUnavailable")}
        </div>
      {:else if items.length}
        <div class="automation-list" role="list">
          {#each items as automation (automation.id)}
            {@render automationRow(automation)}
          {/each}
        </div>
      {:else}
        <RuleEmpty class="automation-empty"
                   title={translate("automations.noAutomationsYet")}
                   description={readOnly ? translate("automations.anAdministratorCanCreateFilingAndMetadataRules") : translate("automations.theFirstOneTakesAboutAMinuteStart")}
                   patterns={readOnly ? [] : AUTOMATION_PATTERNS}
                   onselect={openTemplate} />
      {/if}
    </RuleWorkspace>

  {/if}
</div>

{#if deleteRequest}
  <ConfirmDialog
    title={translate("automations.deleteAutomationValue", { "name": deleteRequest.name })}
    message={translate("automations.thisAutomationWillStopRunningThisCannot")}
    confirmLabel={translate("automations.deleteAutomation")}
    busyLabel={translate("automations.deleting")}
    busy={deleteBusy}
    onConfirm={confirmRemove}
    onCancel={() => (deleteRequest = null)} />
{/if}

<style>
  .automations-page {
    width: min(100%, 1240px);
    margin: 0 auto;
  }
  .page-error { margin-bottom: 12px; }
  .review-error { padding: 18px 20px; }
  .test-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px 12px;
    color: var(--muted);
    font-size: .76rem;
  }
  .test-controls span { flex: 1 1 260px; }
  .test-summary {
    display: grid;
    gap: 4px;
    margin-top: 12px;
    font-size: .8rem;
    overflow-wrap: anywhere;
  }
  .test-matches {
    max-height: 15rem;
    overflow: auto;
    overscroll-behavior: contain;
    margin: 8px 0 0;
    padding: 0;
    list-style: none;
  }
  .test-matches a {
    display: flex;
    gap: 10px;
    align-items: baseline;
    padding: 9px 2px;
    border-top: 1px solid var(--line);
    color: var(--accent);
    font-size: .8rem;
    overflow-wrap: anywhere;
  }
  .test-matches span { color: var(--muted); font-variant-numeric: tabular-nums; }
  .footer-actions {
    display: flex;
    align-items: center;
    gap: 12px;
    flex: none;
  }
  .list-order {
    color: var(--muted);
    font-size: .74rem;
  }
  .new-automation { padding: 9px 15px; }
  .automation-list { background: var(--surface); }
  .drag-handle {
    width: 24px;
    height: 34px;
    padding: 0;
    border: 0;
    background: transparent;
    color: color-mix(in srgb, var(--muted) 55%, transparent);
    cursor: grab;
    font-size: 1.05rem;
    line-height: 1;
  }
  .drag-handle:active { cursor: grabbing; }
  .drag-handle:hover,
  .drag-handle:focus-visible { color: var(--accent); }
  .drag-handle:disabled { cursor: wait; opacity: .45; }
  .row-indent { width: 24px; }
  .text-action {
    padding: 5px 2px;
    border: 0;
    background: transparent;
    color: var(--ink);
    font: inherit;
    font-size: .78rem;
    cursor: pointer;
  }
  .text-action:hover { color: var(--accent); }
  .loading-row {
    display: grid;
    grid-template-columns: 24px minmax(0, 1fr);
    gap: 10px;
    padding: 25px 18px;
    border-bottom: 1px solid var(--line);
  }
  .loading-row .skel { width: 48%; }
  .editor-mode { color: var(--muted); }
  .editor-error { margin: 14px 18px 0; }
  .facet-error {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }
  .duplicate-warning {
    display: grid;
    gap: 10px;
    margin: 14px 18px 0;
    padding: 12px;
    border-left: 3px solid var(--accent);
    background: var(--surface-2);
    font-size: .8rem;
  }
  .duplicate-actions { display: flex; gap: 8px; flex-wrap: wrap; }
  .json-editor { padding: 20px; }
  .json-editor textarea {
    width: 100%;
    max-width: none;
    resize: vertical;
    font-family: "Spline Sans Mono", ui-monospace, monospace;
    font-size: .76rem;
  }
  .builder-name {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px 12px;
    padding: 16px 20px;
    border-bottom: 1px solid var(--line);
  }
  .builder-name .input { width: min(100%, 360px); max-width: none; }
  .trigger-block + .trigger-block {
    margin-top: 14px;
    padding-top: 14px;
    border-top: 1px dashed var(--line);
  }
  .sentence-row {
    display: flex;
    align-items: center;
    gap: 8px;
    min-height: 36px;
    flex-wrap: wrap;
  }
  .filter-row,
  .action-row { margin-top: 6px; }
  .conjunction {
    width: 28px;
    flex: 0 0 28px;
    color: var(--muted);
    font-size: .76rem;
    text-align: right;
  }
  .sentence-select,
  .field-token,
  .operator-token {
    width: auto;
    min-width: 0;
    max-width: none;
    flex: none;
  }
  .trigger-select { min-width: 190px; }
  .field-token,
  .operator-token {
    min-height: 34px;
    padding: 8px 11px;
    border: 1px solid var(--line);
    border-radius: 7px;
    background: var(--surface);
    font-size: .75rem;
    line-height: 1.25;
  }
  .field-token { min-width: 92px; font-weight: 600; }
  .operator-token { color: var(--muted); }
  .sentence-value {
    width: min(100%, 270px);
    max-width: 270px;
  }
  .filter-text {
    font-family: "Spline Sans Mono", ui-monospace, monospace;
    font-size: .74rem;
  }
  .icon-button {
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
  .icon-button:hover { background: var(--surface-2); color: var(--ink); }
  .add-filter-row {
    display: flex;
    align-items: center;
    gap: 6px;
    margin: 9px 0 0 36px;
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
  .inline-add {
    margin: 10px 0 0 36px;
    padding: 3px 0;
    border: 0;
    background: transparent;
    color: var(--accent);
    font-size: .75rem;
    font-weight: 650;
    cursor: pointer;
  }
  .model-heading {
    display: flex;
    align-items: flex-start;
    gap: 10px;
  }
  .model-heading .switch { margin-top: 2px; }
  .model-heading h3 { margin: 0; font-size: .82rem; }
  .model-heading p { margin: 3px 0 0; color: var(--muted); font-size: .74rem; }
  .question-grid {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(150px, 210px);
    gap: 12px;
    max-width: 760px;
    margin: 14px 0 0 44px;
  }
  .question-field {
    display: grid;
    gap: 5px;
    color: var(--muted);
    font-size: .7rem;
  }
  .question-field .input { width: 100%; max-width: none; }
  .model-note {
    margin: 8px 0 0 44px;
    color: var(--muted);
    font-size: .7rem;
  }
  .choice-editor {
    display: grid;
    gap: 7px;
    max-width: 430px;
    margin: 10px 0 0 44px;
  }
  .choice-row { display: flex; align-items: center; gap: 5px; }
  .choice-row .input { flex: 1; max-width: none; }
  .choice-editor .inline-add { margin: 2px 0 0; justify-self: start; }
  .action-row { min-height: 38px; }
  .action-row:first-of-type { padding-left: 36px; }
  .branch-select { min-width: 110px; }
  .action-select { min-width: 145px; }
  .action-input,
  .action-value {
    width: min(100%, 300px);
    max-width: 300px;
    flex: 1;
  }
  .compact-value { max-width: 150px; }
  .tag-picker {
    display: flex;
    align-items: center;
    gap: 5px;
    min-height: 34px;
    max-width: 430px;
    flex: 1;
    flex-wrap: wrap;
  }
  .tag-chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    min-height: 28px;
    padding: 4px 8px;
    border-radius: 999px;
    background: var(--tint);
    color: var(--accent);
    font-size: .7rem;
    font-weight: 650;
  }
  .tag-chip button {
    padding: 0;
    border: 0;
    background: transparent;
    color: inherit;
    cursor: pointer;
    font-size: .9rem;
    line-height: 1;
  }
  .tag-add {
    min-height: 30px;
    padding: 4px 22px 4px 9px;
    border: 1px dashed var(--line);
    border-radius: 999px;
    background: transparent;
    color: var(--muted);
    font-size: .7rem;
  }
  .field-help { color: var(--muted); font-size: .72rem; }
  .footer-note { min-width: 0; }
  .delete-action {
    padding: 4px 0;
    border: 0;
    background: transparent;
    color: var(--danger, #b42318);
    font-size: .72rem;
    cursor: pointer;
  }
  .save-automation { min-width: 126px; }
  @media (max-width: 760px) {
    .question-grid { grid-template-columns: 1fr; }
    .sentence-row { align-items: flex-start; }
    .conjunction { padding-top: 9px; }
    .action-row:first-of-type { padding-left: 36px; }
    .action-input,
    .action-value,
    .sentence-value,
    .tag-picker { max-width: none; }
  }
  @media (max-width: 520px) {
    .builder-name { padding-left: 14px; padding-right: 14px; }
    .footer-actions { justify-content: flex-end; }
    .question-grid,
    .model-note,
    .choice-editor { margin-left: 0; }
    .available-filter-hint { display: none; }
    .add-filter-row,
    .inline-add { margin-left: 0; }
    .sentence-row {
      display: grid;
      grid-template-columns: 28px minmax(0, 1fr) auto;
    }
    .sentence-row > .conjunction { grid-column: 1; grid-row: 1; }
    .trigger-row .sentence-select,
    .filter-row .field-token,
    .action-row .branch-select,
    .action-row .action-select { grid-column: 2; }
    .filter-row .operator-token,
    .filter-row .sentence-value,
    .action-row .action-input,
    .action-row .action-value,
    .action-row .tag-picker { grid-column: 2 / -1; width: 100%; }
    .filter-row .icon-button,
    .action-row .icon-button { grid-column: 3; grid-row: 1; }
    .action-row:first-of-type { padding-left: 0; }
  }
</style>
