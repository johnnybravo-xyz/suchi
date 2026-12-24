// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict'
import test from 'node:test'
import { initializeLocale } from './locale-runtime.js'
import { localeRuntimeState, setLocale } from './i18n.svelte.js'
import { askArchive, changeMyEmail, enableTwoFactor, login, logout, uploadDocument, uploadDocumentVersion, exportTaxonomy, cancelMobilePairing, getDemoMode, whoami } from './api.js'
import { systems, resetSystems } from './systems.svelte.js'

test('translates known errors and preserves actionable details and transport metadata', async () => {
  const originalFetch = globalThis.fetch
  const catalog = {
    '_meta.locale': 'fr', '_meta.direction': 'ltr',
    'apiError.forbidden': 'Accès refusé.',
    'apiError.notFound': 'Élément introuvable.',
    'apiError.server': 'Erreur du serveur.',
    'apiError.unsupportedLocale': 'Langue indisponible.',
  }
  try {
    await initializeLocale({ './fr.json': async () => catalog })
    await setLocale('fr', { persist: false })
    for (const [status, code, error, expected] of [
      [403, 'forbidden', 'admin role required', 'admin role required'],
      [404, 'not_found', 'email account not found', 'email account not found'],
      [403, 'forbidden', undefined, 'Accès refusé.'],
      [404, 'not_found', undefined, 'Élément introuvable.'],
      [400, 'unsupported_locale', 'locale is not available', 'Langue indisponible.'],
      [409, 'conflict', 'Name already in use', 'Name already in use'],
      [503, 'approvals_disabled', 'Configure approvals first', 'Configure approvals first'],
      [500, 'internal', 'database error', 'Erreur du serveur.'],
    ]) {
      globalThis.fetch = async () => Response.json({ code, error }, { status })
      await assert.rejects(whoami(), err => err.message === expected && err.status === status &&
        err.code === code && err.data.error === error)
    }
  } finally {
    globalThis.fetch = originalFetch
    await setLocale('en', { persist: false })
    localeRuntimeState.loaders.clear()
    localeRuntimeState.catalogs.delete('fr')
  }
})

test('shows client-error text from the server while preserving transport details', async () => {
  const originalFetch = globalThis.fetch
  const serverMessage = 'Microsoft did not complete sign-in'
  globalThis.fetch = async () => new Response(JSON.stringify({
    code: 'oauth_failed',
    error: serverMessage,
  }), {
    status: 400,
    headers: { 'content-type': 'application/json' },
  })
  try {
    await assert.rejects(
      () => login('admin@example.test', 'wrong-password'),
      (err) => err.status === 400 && err.code === 'oauth_failed' &&
        err.data?.error === serverMessage && err.message === serverMessage,
    )
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('preserves JSON error codes despite missing or mislabeled content types', async () => {
  const originalFetch = globalThis.fetch
  try {
    for (const contentType of [null, 'text/plain', 'Application/JSON']) {
      globalThis.fetch = async () => {
        const response = new Response(JSON.stringify({
          code: 'invalid_provider_response', error: 'upstream service error',
        }), { status: 502 })
        if (contentType) response.headers.set('content-type', contentType)
        else response.headers.delete('content-type')
        return response
      }
      await assert.rejects(
        () => askArchive({ question: 'How much did I spend?' }),
        (err) => err.status === 502 && err.code === 'invalid_provider_response' &&
          err.data?.error === 'upstream service error' && err.message !== err.data.error,
      )
    }
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('does not expose a non-JSON gateway error body', async () => {
  const originalFetch = globalThis.fetch
  globalThis.fetch = async () => new Response('<html>private upstream details</html>', {
    status: 502, headers: { 'content-type': 'text/html' },
  })
  try {
    await assert.rejects(
      () => askArchive({ question: 'How much did I spend?' }),
      (err) => err.status === 502 && !err.message.includes('private upstream details') && err.data === null,
    )
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('concurrent demo uploads share one cookie-session upgrade', async () => {
  const originalFetch = globalThis.fetch
  let finishUpgrade
  const upgrade = new Promise(resolve => { finishUpgrade = resolve })
  let upgradeStarted
  const started = new Promise(resolve => { upgradeStarted = resolve })
  let upgrades = 0
  let uploads = 0
  let upgraded = false
  globalThis.fetch = async (path, options) => {
    assert.equal(options.headers?.Authorization, undefined)
    assert.equal(options.headers?.['X-Suchi-Demo-Token'], undefined)
    if (path === '/api/demo/session/upgrade') {
      upgrades++
      upgradeStarted()
      await upgrade
      upgraded = true
      return new Response(null, { status: 200 })
    }
    uploads++
    return new Response(JSON.stringify(upgraded ? { id: uploads } : { code: 'demo_upgrade_required' }), {
      status: upgraded ? 201 : 403, headers: { 'content-type': 'application/json' },
    })
  }
  try {
    const first = uploadDocument(new File(['first'], 'first.txt'))
    const second = uploadDocument(new File(['second'], 'second.txt'))
    await started
    assert.equal(upgrades, 1)
    finishUpgrade()
    const results = await Promise.all([first, second])
    assert.equal(results.length, 2)
    assert.equal(uploads, 4)
    assert.equal(upgrades, 1)
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('document upload sends its retry idempotency key', async () => {
  const originalFetch = globalThis.fetch
  const previousCode = systems.code
  let request
  systems.code = 'S01'
  globalThis.fetch = async (path, options) => {
    request = { path, options }
    return new Response(JSON.stringify({ id: 41 }), {
      status: 201,
      headers: { 'content-type': 'application/json' },
    })
  }
  try {
    const result = await uploadDocument(new File(['scan'], 'scan.pdf'), 'S01', '123e4567-e89b-42d3-a456-426614174000')
    assert.equal(result.id, 41)
    assert.equal(request.path, '/api/documents/?system=S01')
    assert.equal(request.options.headers['Idempotency-Key'], '123e4567-e89b-42d3-a456-426614174000')
  } finally {
    systems.code = previousCode
    globalThis.fetch = originalFetch
  }
})

test('version upload preserves source time and sends a stable idempotency key', async () => {
  const originalFetch = globalThis.fetch
  const previousCode = systems.code
  let request
  systems.code = 'S01'
  globalThis.fetch = async (path, options) => {
    request = { path, options }
    return new Response(JSON.stringify({ id: 92 }), {
      status: 201,
      headers: { 'content-type': 'application/json' },
    })
  }
  try {
    const file = new File(['replacement'], 'replacement.pdf', { lastModified: 1704067200123 })
    const result = await uploadDocumentVersion(91, file, 'retry-key')
    assert.equal(result.id, 92)
    assert.equal(request.path, '/api/documents/91/versions/?system=S01')
    assert.equal(request.options.headers['Idempotency-Key'], 'retry-key')
    assert.equal(request.options.body.get('document').name, 'replacement.pdf')
    assert.equal(request.options.body.get('source_mtime'), '1704067200')
  } finally {
    systems.code = previousCode
    globalThis.fetch = originalFetch
  }
})

test('successful email rotation invalidates older account requests', async () => {
  const originalFetch = globalThis.fetch
  let finishIdentity
  let changeRequest
  globalThis.fetch = async (path, options = {}) => {
    if (path === '/api/whoami') {
      return new Promise(resolve => { finishIdentity = resolve })
    }
    changeRequest = { path, method: options.method, body: JSON.parse(options.body) }
    return new Response(null, { status: 204 })
  }
  try {
    const staleIdentity = whoami()
    await changeMyEmail('changed@example.test', 'current secret')
    assert.deepEqual(changeRequest, {
      path: '/api/users/me/email',
      method: 'POST',
      body: { email: 'changed@example.test', current_password: 'current secret' },
    })
    finishIdentity(new Response(JSON.stringify({ email: 'old@example.test' })))
    await assert.rejects(staleIdentity, error => error.name === 'AbortError')
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('successful two-factor enable rejects requests from the rotated browser session', async () => {
  const originalFetch = globalThis.fetch
  let finishIdentity
  let enableRequest
  globalThis.fetch = async (path, options = {}) => {
    if (path === '/api/whoami') {
      return new Promise(resolve => { finishIdentity = resolve })
    }
    enableRequest = { path, method: options.method, body: JSON.parse(options.body) }
    return new Response(JSON.stringify({ recovery_codes: ['AAAA-BBBB'] }))
  }
  try {
    const staleIdentity = whoami()
    await enableTwoFactor('sealed enrollment', '123456')
    assert.deepEqual(enableRequest, {
      path: '/api/account/two-factor',
      method: 'POST',
      body: { enrollment_token: 'sealed enrollment', authenticator_code: '123456' },
    })
    finishIdentity(new Response(JSON.stringify({ email: 'old@example.test' })))
    await assert.rejects(staleIdentity, error => error.name === 'AbortError')
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('failed email change leaves unrelated account requests current', async () => {
  const originalFetch = globalThis.fetch
  let finishIdentity
  globalThis.fetch = async path => {
    if (path === '/api/whoami') {
      return new Promise(resolve => { finishIdentity = resolve })
    }
    return new Response(JSON.stringify({
      code: 'reauthentication_failed',
      error: 'current password is incorrect',
    }), { status: 401 })
  }
  try {
    const currentIdentity = whoami()
    await assert.rejects(
      () => changeMyEmail('changed@example.test', 'wrong secret'),
      error => error.status === 401 && error.code === 'reauthentication_failed',
    )
    finishIdentity(new Response(JSON.stringify({ email: 'current@example.test' })))
    assert.deepEqual(await currentIdentity, { email: 'current@example.test' })
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('taxonomy exports default to TOML and capture the filing system', async () => {
  const originalFetch = globalThis.fetch
  resetSystems({ user_id: 1 })
  systems.code = 'S02'
  globalThis.fetch = async (path, options) => {
    assert.equal(path, '/api/admin/taxonomy/export?format=toml&system=S02')
    assert.equal(options.credentials, 'same-origin')
    return new Response('system = "S02"\n', { headers: { 'content-type': 'text/plain' } })
  }
  try {
    assert.equal(await exportTaxonomy(), 'system = "S02"\n')
  } finally {
    globalThis.fetch = originalFetch
    resetSystems()
  }
})

test('taxonomy export rejects a late download as soon as logout starts', async () => {
  const originalFetch = globalThis.fetch
  let finishExport
  globalThis.fetch = path => path.startsWith('/api/admin/taxonomy/export')
    ? new Promise(resolve => { finishExport = resolve })
    : Promise.resolve(new Response(null, { status: 204 }))
  try {
    const pending = exportTaxonomy()
    await logout()
    finishExport(new Response('private taxonomy'))
    await assert.rejects(pending, err => err.name === 'AbortError')
  } finally {
    globalThis.fetch = originalFetch
  }
})

test('taxonomy export invalidates an unavailable system and preserves the error code', async () => {
  const originalFetch = globalThis.fetch
  resetSystems({ user_id: 1 })
  systems.code = 'S02'
  systems.ready = true
  globalThis.fetch = async () => new Response(JSON.stringify({
    code: 'system_unavailable', error: 'System unavailable',
  }), { status: 404 })
  try {
    await assert.rejects(exportTaxonomy(), err => err.code === 'system_unavailable' && err.status === 404)
    assert.equal(systems.ready, false)
  } finally {
    globalThis.fetch = originalFetch
    resetSystems()
  }
})

test('background uploads and pairing cancellation cannot invalidate a different active system', async () => {
  const originalFetch = globalThis.fetch
  resetSystems({ user_id: 1 })
  systems.code = 'S02'
  systems.ready = true
  globalThis.fetch = async path => {
    assert.equal(new URL(path, 'https://archive.example.test').searchParams.get('system'), 'S01')
    return new Response(JSON.stringify({ code: 'system_unavailable', error: 'System unavailable' }), { status: 404 })
  }
  try {
    await assert.rejects(uploadDocument(new File(['old batch'], 'old.txt'), 'S01'), err => err.code === 'system_unavailable')
    await assert.rejects(cancelMobilePairing('old-code', 'S01'), err => err.code === 'system_unavailable')
    assert.equal(systems.code, 'S02')
    assert.equal(systems.ready, true)
    assert.equal(systems.error, '')
  } finally {
    globalThis.fetch = originalFetch
    resetSystems()
  }
})

test('public demo detection survives initialization of the filing context', async () => {
  const originalFetch = globalThis.fetch
  let finishMode
  globalThis.fetch = () => new Promise(resolve => { finishMode = resolve })
  try {
    const pending = getDemoMode()
    resetSystems()
    finishMode(new Response(JSON.stringify({ enabled: true })))
    assert.deepEqual(await pending, { enabled: true })
  } finally {
    globalThis.fetch = originalFetch
    resetSystems()
  }
})
