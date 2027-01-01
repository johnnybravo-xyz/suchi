// SPDX-License-Identifier: AGPL-3.0-or-later

// Screen endpoints. The request machinery and first-paint endpoints live in
// api-core.js so the app shell does not ship this module.
import { systems, scopedURL } from './systems.svelte.js'
import { api, req, qs, resetSessionRequests, singleFlightGet } from './api-core.js'

export * from './api-core.js'

export const systemMembers = (code) => api.get(`/api/admin/jd/systems/${code}/members`)
export const putSystemMembers = (code, user_ids) => api.put(`/api/admin/jd/systems/${code}/members`, { user_ids })
export const renameSystem = (code, name) => api.patch(`/api/admin/jd/systems/${code}`, { name })
export const createMobilePairing = (name, system = systems.code) =>
  req('POST', '/api/mobile/pairing', { name }, { system, keepScope: true, signal: AbortSignal.timeout(15000) })
export const cancelMobilePairing = (code, system = systems.code) =>
  req('DELETE', '/api/mobile/pairing', { code }, { system, keepScope: true, signal: AbortSignal.timeout(10000) })
export function login(email, password, twoFactorCode = '') {
  resetSessionRequests()
  return api.post('/api/login', {
    email,
    password,
    ...(twoFactorCode ? { two_factor_code: twoFactorCode } : {}),
  })
}

export const listDocumentFolders = (signal) => api.get('/api/documents/folders', { signal })
export const patchDocument = (id, body) => api.patch(`/api/documents/${id}`, body)
export const getOcrReview = (id, signal) => api.get(`/api/documents/${id}/ocr-review`, { signal })
export const resolveOcrReview = (documentID, id, accept) => api.post(`/api/documents/${documentID}/ocr-review`, { id, accept })
export const deleteDocument = (id) => api.del(`/api/documents/${id}`)
export const restoreDocument = (id) => api.post(`/api/documents/${id}/restore`)
export const documentVersions = (id, params, signal) => api.get(`/api/documents/${id}/versions/${qs(params)}`, { signal })
export const documentBacklinks = (id, params, signal) => api.get(`/api/documents/${id}/referenced-by/${qs(params)}`, { signal })
export const documentEmailAttachments = (id, params, signal) => api.get(`/api/documents/${id}/email-attachments/${qs(params)}`, { signal })
export const setDocumentCustomField = (id, field, value) => api.put(`/api/documents/${id}/custom_fields/${field}`, { value })
export const clearDocumentCustomField = (id, field) => api.del(`/api/documents/${id}/custom_fields/${field}`)
export const createDocumentNote = (id, note) => api.post(`/api/documents/${id}/notes/`, { note })
export const updateDocumentNote = (id, noteID, note) => api.patch(`/api/documents/${id}/notes/${noteID}`, { note })
export const deleteDocumentNote = (id, noteID) => api.del(`/api/documents/${id}/notes/${noteID}`)

export const search = (q, params, signal) => api.get(`/api/search/${qs({ q, ...params })}`, { signal })
export const autocomplete = (q, limit = 8, signal) => api.get(`/api/autocomplete/${qs({ q, limit })}`, { signal })
export const listLanguages = () => api.get('/api/languages/')
export const askArchive = (body, signal) => req('POST', '/api/chat', body, { signal })
export const listIntelligence = (params, signal) => api.get(`/api/intelligence/${qs(params)}`, { signal })
export const extractIntelligence = (body) => api.post('/api/intelligence/extract', body)
export const resolveIntelligence = (body) => api.post('/api/intelligence/resolve', body)

// suchi-taxonomy/v1 admin import/export.
export const importTaxonomy = (b, signal) => req('POST', '/api/admin/taxonomy/import', b, { signal })
export const exportTaxonomy = (format = 'toml') =>
  req('GET', `/api/admin/taxonomy/export${qs({ format })}`,
    undefined, { responseType: 'text' })


export const listTags = (params) => api.get(`/api/tags/${qs({ page_size: 500, ...params })}`)
export async function listAllTags(firstPage) {
  let result = firstPage ?? await listTags({ page: 1 })
  if (!result.next) return result.results ?? []
  const tags = [...result.results]
  let page = 1
  while (result.next) {
    result = await listTags({ page: ++page })
    tags.push(...result.results)
  }
  return tags
}
export const listCorrespondents = () => api.get(`/api/correspondents/${qs({ page_size: 500 })}`)

export const intakeStats = (signal) => api.get('/api/stats/intake', { signal })
export const setProcessingPaused = (paused) => api.put('/api/processing/', { paused })
export const listTasks = (params) => api.get(`/api/tasks/${qs(params)}`)
export const resolveApprovalTask = (id, body) => api.post(`/api/approvals/tasks/${id}/resolve`, body)
export const retryDeadJob = (id) => api.post(`/api/tasks/${id}/retry`)
export const dismissDeadJob = (id) => api.post(`/api/tasks/${id}/dismiss`)

export const listAutomations = (params) => api.get(`/api/automations/${qs(params)}`)
export const testAutomation = (triggers, signal) => req('POST', '/api/automations/test', { triggers }, { signal })
export const createAutomation = (b) => api.post('/api/automations/', b)
export const patchAutomation = (id, b) => api.patch(`/api/automations/${id}`, b)
export const deleteAutomation = (id) => api.del(`/api/automations/${id}`)

export const listShareLinks = (params) => api.get(`/api/share_links/${qs(params)}`)
export const createShareLink = ({ doc_ids, label = '', visibility = 'network', expires_in_sec = 0, password = '' }) =>
  api.post('/api/share_links/', { doc_ids, label, visibility, expires_in_sec, password })
export const deleteShareLink = (id) => api.del(`/api/share_links/${id}`)


export const listTrash = (params, signal) => api.get(`/api/trash/${qs(params)}`, { signal })
export const permanentlyDeleteDocument = (id) => api.del(`/api/trash/${id}`)
export const emptyTrash = () => api.del('/api/trash/')

export const rescanLanguages = (ids, signal) => api.get(`/api/documents/rescan-languages?documents=${ids.join(',')}`, { signal })
export const bulkEdit = (documents, method, parameters) =>
  api.post('/api/documents/bulk_edit', { documents, method, parameters })

export const similarDocs = (id, signal) => api.get(`/api/documents/${id}/similar`, { signal })

export const decryptDocument = (id, b) => api.post(`/api/documents/${id}/decrypt`, b)
export const decryptBatch = (b) => api.post('/api/documents/decrypt-batch', b)

// Vault responses expose metadata only, never plaintext passwords.
export const listDecryptionPasswords = (params) => api.get(`/api/decryption-passwords/${qs(params)}`)
export const renameDecryptionPassword = (id, label) => api.patch(`/api/decryption-passwords/${id}`, { label })
export const deleteDecryptionPassword = (id) => api.del(`/api/decryption-passwords/${id}`)

// ---- admin CRUD ----
export const listGroups = () => api.get('/api/groups/')
export const createGroup = (b) => api.post('/api/groups/', b)
export const deleteGroup = (id) => api.del(`/api/groups/${id}`)
export const groupMembers = (id) => api.get(`/api/groups/${id}/members`)
export const addGroupMember = (id, user_id) => api.post(`/api/groups/${id}/members`, { user_id })
export const removeGroupMember = (id, uid) => api.del(`/api/groups/${id}/members/${uid}`)

export const listGrants = (kind, id, signal) => api.get(`/api/acls/${kind}/${id}`, { signal })
export const putGrant = (kind, id, body) => api.put(`/api/acls/${kind}/${id}`, body)
export const deleteGrant = (kind, id, principal_kind, principal_id) =>
  api.del(`/api/acls/${kind}/${id}${qs({ principal_kind, principal_id })}`)

export const listCustomFields = (signal) => api.get('/api/custom_fields/', { signal })
export const createCustomField = (b) => api.post('/api/custom_fields/', b)
export const patchCustomField = (id, b) => api.patch(`/api/custom_fields/${id}`, b)
export const deleteCustomField = (id) => api.del(`/api/custom_fields/${id}`)

export const createTaxon = (kind, b) => api.post(`/api/${kind}/`, b)
export const patchTaxon = (kind, id, b) => api.patch(`/api/${kind}/${id}`, b)
export const deleteTaxon = (kind, id) => api.del(`/api/${kind}/${id}`)
export const deleteTags = (ids) => req('DELETE', '/api/tags/', { ids })
export const listRenderedLayouts = (params) => api.get(`/api/rendered_layouts/${qs({ page_size: 500, ...params })}`)
export const createRenderedLayout = (body) => api.post('/api/rendered_layouts/', body)
export const patchRenderedLayout = (id, body) => api.patch(`/api/rendered_layouts/${id}`, body)
export const deleteRenderedLayout = (id) => api.del(`/api/rendered_layouts/${id}`)
export const previewRenderedLayout = (template) => api.post('/api/rendered_layouts/preview', { template })

// Mailbox secrets remain sealed server-side; list visibility is capability-scoped.
export const listEmailAccounts = (params) => api.get(`/api/email-accounts${qs(params)}`)
export const createEmailAccount = (b) => api.post('/api/email-accounts', b)
export const patchEmailAccount = (id, b) => api.patch(`/api/email-accounts/${id}`, b)
export const deleteEmailAccount = (id) => api.del(`/api/email-accounts/${id}`)
export const testEmailAccount = (id) => api.post(`/api/email-accounts/${id}/test`)
export const previewEmailAccount = (id, intake_policy) =>
  api.post(`/api/email-accounts/${id}/preview`, { intake_policy })
export const startEmailOAuth = (provider) => api.post('/api/email-accounts/oauth/start', { provider })
export const completeEmailOAuth = (flow_handle, { account_id, signal } = {}) =>
  req('POST', '/api/email-accounts/oauth/complete',
    account_id ? { flow_handle, account_id } : { flow_handle }, { signal })
export const revokeEmailOAuth = (id) => api.post(`/api/email-accounts/${id}/oauth/revoke`)
export const thumbPath = (id, reveal) => scopedURL(`/api/documents/${id}/thumb${reveal ? '?reveal=1' : ''}`)
export const automationsSchema = () => api.get('/api/automations/schema')
export const listPresets = () => api.get('/api/presets/')
export const listFilingSets = () => api.get('/api/filing-sets/')

export const listSavedViews = (params, signal) => api.get(`/api/saved_views/${qs(params)}`, { signal })
export async function listAllSavedViews(signal) {
  const params = { include: 'shared', page_size: 500, page: 1 }
  let result = await listSavedViews(params, signal)
  const views = result.results
  while (result.next) {
    params.page++
    result = await listSavedViews(params, signal)
    views.push(...result.results)
  }
  return views
}
export const savedViewCoverage = (id, params, signal) => api.get(`/api/saved_views/${id}/coverage${qs(params)}`, { signal })
export const createSavedView = (b) => api.post('/api/saved_views/', b)
export const patchSavedView = (id, b) => api.patch(`/api/saved_views/${id}`, b)
export const deleteSavedView = (id) => api.del(`/api/saved_views/${id}`)


export const patchMe = (b) => api.patch('/api/users/me', b)
export async function changeMyEmail(email, currentPassword, twoFactorCode = '') {
  const result = await api.post('/api/users/me/email', {
    email,
    current_password: currentPassword,
    ...(twoFactorCode ? { two_factor_code: twoFactorCode } : {}),
  })
  resetSessionRequests()
  return result
}

export const getTwoFactorStatus = () => api.get('/api/account/two-factor')
export const startTwoFactorEnrollment = (currentPassword) =>
  api.post('/api/account/two-factor/enrollment', { current_password: currentPassword })
export async function enableTwoFactor(enrollmentToken, authenticatorCode) {
  const result = await api.post('/api/account/two-factor', {
    enrollment_token: enrollmentToken,
    authenticator_code: authenticatorCode,
  })
  resetSessionRequests()
  return result
}
export async function regenerateTwoFactorRecoveryCodes(currentPassword, twoFactorCode) {
  const result = await api.post('/api/account/two-factor/recovery-codes', {
    current_password: currentPassword,
    two_factor_code: twoFactorCode,
  })
  resetSessionRequests()
  return result
}
export async function disableTwoFactor(currentPassword, twoFactorCode) {
  const result = await api.post('/api/account/two-factor/disable', {
    current_password: currentPassword,
    two_factor_code: twoFactorCode,
  })
  resetSessionRequests()
  return result
}
export const adminResetTwoFactor = (userID, currentPassword, twoFactorCode) =>
  api.post(`/api/admin/users/${userID}/two-factor/reset`, {
    current_password: currentPassword,
    two_factor_code: twoFactorCode,
  })
export const uploadAvatar = (file) => {
  const fd = new FormData()
  fd.append('avatar', file)
  return req('POST', '/api/users/me/avatar', fd)
}

export const listTokens = (signal) => api.get('/api/tokens/', { signal })
export const createToken = (b) => api.post('/api/tokens/', b)
export const deleteToken = (id) => api.del(`/api/tokens/${id}`)
export const listWatchedFolders = (signal) => api.get('/api/watched-folders', { signal })

export const previewPath = (id, reveal) => scopedURL(`/preview/${id}${reveal ? '?reveal=1' : ''}`)
export const downloadPath = (id) => scopedURL(`/download/${id}`)

// ---- archive configuration (admin) ----
export const adminCreateUser = (b) => api.post('/api/admin/users', b)
export const adminListUsers = (params) => singleFlightGet(`/api/admin/users${qs(params)}`)
export const adminPatchUser = (id, b) => api.patch(`/api/admin/users/${id}`, b)
export const previewPresetChange = (b) => api.post('/api/admin/setup/preset/preview', b)
export const applyPresetChange = (b) => api.post('/api/admin/setup/preset/apply', b)
export const getLLMSettings = () => api.get('/api/admin/settings/llm')
export const saveLLMSettings = (b) => api.post('/api/admin/settings/llm', b)
export const saveResearchContextMode = (research_context_mode) =>
  api.patch('/api/admin/settings/llm', { research_context_mode })
export const saveClassificationAutoApply = (auto_apply) =>
  api.patch('/api/admin/settings/llm', { auto_apply })
export const saveSuggestionsEnabled = (suggestions_enabled) =>
  api.patch('/api/admin/settings/llm', { suggestions_enabled })
export const testLLMSettings = (b) => api.post('/api/admin/settings/llm/test', b)
export const getPreferences = (params) => api.get(`/api/admin/settings/preferences${qs(params)}`)
export const savePreferences = (b) => api.post('/api/admin/settings/preferences', b)
export const getVisionOCRSettings = () => api.get('/api/admin/settings/vision-ocr')
export const saveVisionOCRSettings = (b) => api.patch('/api/admin/settings/vision-ocr', b)
export const getScanSettings = () => api.get('/api/admin/settings/scan')
export const saveScanSettings = (b) => api.post('/api/admin/settings/scan', b)
export const getIngestSettings = () => api.get('/api/admin/settings/ingest')
export const saveIngestSettings = (b) => api.post('/api/admin/settings/ingest', b)

function uploadMultipart(path, file, { system = systems.code, keepScope = true, idempotencyKey = '' } = {}) {
  const fd = new FormData()
  fd.append('document', file)
  // Preserve source mtime separately from ingestion time.
  if (file?.lastModified) {
    fd.append('source_mtime', String(Math.floor(file.lastModified / 1000)))
  }
  const headers = idempotencyKey ? { 'Idempotency-Key': idempotencyKey } : undefined
  return req('POST', path, fd, { system, keepScope, headers })
}

export function uploadDocument(file, system = systems.code, idempotencyKey = '') {
  return uploadMultipart('/api/documents/', file, { system, idempotencyKey })
}

export function uploadDocumentVersion(id, file, idempotencyKey) {
  return uploadMultipart(`/api/documents/${id}/versions/`, file, { idempotencyKey })
}

export const subscriptionLoginAction = (provider, action) => api.post(`/api/admin/settings/llm/subscriptions/${encodeURIComponent(provider)}/${action}`, {})

export const getSubscriptionModels = (provider) => api.get(`/api/admin/settings/llm/subscriptions/${encodeURIComponent(provider)}/models`)

export const saveArchiveMatchingSettings = (settings) => api.patch('/api/admin/settings/llm', settings)

export const saveSubscriptionModel = (subscription_provider, subscription_model) => api.patch('/api/admin/settings/llm', { subscription_provider, subscription_model })
