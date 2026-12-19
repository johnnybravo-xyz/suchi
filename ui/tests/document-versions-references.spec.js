// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, test } from '@playwright/test'

const replacementFile = {
  name: 'corrected.pdf',
  mimeType: 'application/pdf',
  buffer: Buffer.from('%PDF-corrected'),
}

function detail(id, overrides = {}) {
  return {
    id,
    owner_id: 1,
    title: `Document ${id}`,
    content: '',
    content_source: 'server',
    original_blob: `blob-${id}`,
    original_size: 2048,
    mime_type: 'application/pdf',
    jd_category_id: 1,
    created_at: 1780000000 + id,
    added_at: 1780000000 + id,
    updated_at: 1780000000 + id,
    sources: [],
    tags: [],
    correspondents: [],
    custom_fields: [],
    notes: [],
    ...overrides,
  }
}

async function installDetailAPI(page, handler) {
  await page.route('**/preview/**', route => route.fulfill({ contentType: 'text/html', body: '<p>Preview</p>' }))
  await page.route('**/api/**', async route => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname
    if (handler && await handler({ route, request, url, path })) return
    let body = { results: [], count: 0 }
    if (path === '/api/demo/mode') body = { enabled: false }
    else if (path === '/api/whoami') body = { user_id: 1, email: 'admin@example.test', display_name: 'Admin', role: 'admin', capabilities: [] }
    else if (path === '/api/jd/systems') body = { introduced: false, default_system_code: '', results: [] }
    else if (path === '/api/jd/categories/') body = { results: [] }
    else if (path === '/api/admin/setup/state') body = { filing_tree_chosen: true }
    else if (/^\/api\/acls\/document\/\d+$/.test(path)) body = { results: [], principals: [] }
    else if (/^\/api\/documents\/\d+\/similar$/.test(path)) body = { results: [] }
    else if (path === '/api/custom_fields/') body = { results: [] }
    else if (path === '/api/rendered_layouts/') body = { results: [] }
    else if (/^\/api\/documents\/\d+\/referenced-by\/$/.test(path)) body = { results: [], count: 0 }
    else if (/^\/api\/documents\/\d+\/email-attachments\/$/.test(path)) body = { results: [], count: 0 }
    else if (/^\/api\/documents\/\d+\/versions\/$/.test(path)) body = { results: [], count: 0, head_id: null, can_upload: false }
    else if (/^\/api\/documents\/\d+$/.test(path)) body = detail(Number(path.split('/').at(-1)))
    return route.fulfill({ json: body })
  })
}

async function openVersions(page) {
  await page.getByRole('tab', { name: /^Versions/ }).click()
  return page.getByRole('tabpanel', { name: /^Versions/ })
}

test('shows explicit revision state and retries an uncertain replacement with one key', async ({ page }) => {
  const keys = []
  let attempts = 0
  let historyReads = 0
  await installDetailAPI(page, async ({ route, request, path, url }) => {
    if (path === '/api/documents/42') {
      await route.fulfill({ json: detail(42, { title: 'Viewed revision' }) })
      return true
    }
    if (path === '/api/documents/44') {
      await route.fulfill({ json: detail(44, { title: 'Uploaded revision' }) })
      return true
    }
    if (path === '/api/documents/42/versions/' && request.method() === 'GET') {
      if (url.searchParams.get('counts') === '1') {
        await route.fulfill({ json: { count: 2 } })
        return true
      }
      historyReads++
      await route.fulfill({ json: {
        count: 2,
        head_id: 42,
        can_upload: true,
        results: [
          { id: 42, title: 'Viewed revision', created_at: 1780000042, is_head: true },
          { id: 41, title: 'Earlier revision', created_at: 1780000041, is_head: false },
        ],
      } })
      return true
    }
    if (path === '/api/documents/42/versions/' && request.method() === 'POST') {
      keys.push(request.headers()['idempotency-key'])
      attempts++
      if (attempts === 1) {
        await route.fulfill({ status: 500, json: { code: 'db_write', error: 'server error' } })
      } else {
        await route.fulfill({ status: 201, json: { id: 44 } })
      }
      return true
    }
    if (path === '/api/documents/44/versions/' && request.method() === 'GET') {
      await route.fulfill({ json: {
        count: 3, head_id: 44, can_upload: true,
        results: [{ id: 44, title: 'Uploaded revision', created_at: 1780000044, is_head: true }],
      } })
      return true
    }
    return false
  })

  await page.goto('/#/doc/42')
  const similarTab = page.getByRole('tab', { name: /^Similar documents/ })
  await expect(similarTab).toHaveAttribute('aria-selected', 'true')
  await similarTab.scrollIntoViewIfNeeded()
  await expect(page.getByRole('tabpanel', { name: /^Similar documents/ })).toContainText(
    'No similar documents found.',
  )
  await expect(page.getByRole('tab', { name: 'Versions 1' })).toBeVisible()
  expect(historyReads).toBe(0)
  const history = await openVersions(page)
  await expect(history.locator('.version-notice')).toHaveCount(0)
  await expect(history.getByText('Latest', { exact: true })).toBeVisible()
  await expect(history.getByText('Viewing', { exact: true })).toBeVisible()
  await expect(history.getByText('Earlier', { exact: true })).toBeVisible()
  await similarTab.click()
  await openVersions(page)
  expect(historyReads).toBe(1)
  await history.locator('input[type=file]').setInputFiles(replacementFile)
  await expect(history.getByText('corrected.pdf', { exact: true })).toBeVisible()
  await history.getByRole('button', { name: 'Upload replacement', exact: true }).click()
  await expect(history.getByText('The server could not complete the request.', { exact: true })).toBeVisible()
  await expect(history.getByText('corrected.pdf', { exact: true })).toBeVisible()
  await history.getByRole('button', { name: 'Retry upload', exact: true }).click()
  await expect(page).toHaveURL(/#\/doc\/44/)
  await expect(page.getByText('Uploaded revision', { exact: true }).first()).toBeVisible()
  expect(keys).toHaveLength(2)
  expect(keys[0]).toBeTruthy()
  expect(keys[1]).toBe(keys[0])
})

test('edits archive serial numbers and shows them on the current version', async ({ page }) => {
  const patches = []
  await installDetailAPI(page, async ({ route, request, path }) => {
    if (path === '/api/documents/42' && request.method() === 'GET') {
      await route.fulfill({ json: detail(42, { archive_serial_number: 4021 }) })
      return true
    }
    if (path === '/api/documents/42' && request.method() === 'PATCH') {
      const patch = request.postDataJSON()
      patches.push(patch)
      if (patch.archive_serial_number === 4022) {
        await route.fulfill({
          status: 409,
          json: {
            code: 'archive_serial_number_conflict',
            error: 'archive serial number is already retained; search ASN 4022 including Trash and versions',
          },
        })
      } else {
        await route.fulfill({ json: { id: 42 } })
      }
      return true
    }
    if (path === '/api/documents/42/versions/' && request.method() === 'GET') {
      await route.fulfill({ json: {
        count: 1,
        head_id: 42,
        can_upload: true,
        results: [{ id: 42, title: 'Document 42', created_at: 1780000042, is_head: true, archive_serial_number: 4021 }],
      } })
      return true
    }
    return false
  })

  await page.goto('/#/doc/42')
  const label = page.getByText('Archive serial number', { exact: true })
  const field = label.locator('xpath=following-sibling::dd[1]')
  await expect(field.getByText('ASN 4021', { exact: true })).toBeVisible()
  await field.getByRole('button', { name: 'Edit', exact: true }).click()
  const input = field.getByRole('textbox', { name: 'Archive serial number' })
  await input.fill('0')
  await field.getByRole('button', { name: 'Save', exact: true }).click()
  await expect(field.getByText('Enter a positive whole number no greater than 9007199254740991.', { exact: true })).toBeVisible()
  expect(patches).toHaveLength(0)

  await input.fill('4022')
  await field.getByRole('button', { name: 'Save', exact: true }).click()
  await expect(field.getByText('archive serial number is already retained; search ASN 4022 including Trash and versions', { exact: true })).toBeVisible()
  await input.fill('4023')
  await field.getByRole('button', { name: 'Save', exact: true }).click()
  await expect(field.getByText('ASN 4023', { exact: true })).toBeVisible()
  expect(patches).toEqual([{ archive_serial_number: 4022 }, { archive_serial_number: 4023 }])

  const versions = await openVersions(page)
  await expect(versions.getByText('ASN 4021', { exact: true })).toBeVisible()
})

for (const failure of [
  {
    name: 'duplicate conflict',
    status: 409,
    body: { code: 'duplicate_version_blob', error: 'uploaded bytes already belong to a live document', existing_id: 77 },
    message: 'These bytes already belong to live document #77. Choose a different file.',
  },
  {
    name: 'version head conflict',
    status: 409,
    body: {
      code: 'version_head_changed',
      error: 'the document version head changed; reload and upload from the latest revision',
    },
    message: 'the document version head changed; reload and upload from the latest revision',
  },
  {
    name: 'permission loss',
    status: 403,
    body: { code: 'forbidden', error: 'forbidden' },
    message: 'You no longer have permission to upload a replacement.',
  },
  {
    name: 'oversized upload',
    status: 413,
    body: { code: 'too_large', error: 'too large' },
    message: 'This file is larger than the configured upload limit.',
  },
]) {
  test(`keeps the selected replacement after ${failure.name}`, async ({ page }) => {
    await installDetailAPI(page, async ({ route, request, path }) => {
      if (path === '/api/documents/42') {
        await route.fulfill({ json: detail(42) })
        return true
      }
      if (path === '/api/documents/42/versions/' && request.method() === 'GET') {
        await route.fulfill({ json: {
          count: 1, head_id: 42, can_upload: true,
          results: [{ id: 42, title: 'Document 42', created_at: 1780000042, is_head: true }],
        } })
        return true
      }
      if (path === '/api/documents/42/versions/' && request.method() === 'POST') {
        await route.fulfill({ status: failure.status, json: failure.body })
        return true
      }
      return false
    })

    await page.goto('/#/doc/42')
    const history = await openVersions(page)
    await history.locator('input[type=file]').setInputFiles(replacementFile)
    await history.getByRole('button', { name: 'Upload replacement', exact: true }).click()
    await expect(history.getByText(failure.message, { exact: true })).toBeVisible()
    await expect(history.getByText('corrected.pdf', { exact: true })).toBeVisible()
    await expect(history.getByRole('button', { name: 'Retry upload', exact: true })).toBeVisible()
  })
}
test('offers link type setup and counts only other revisions', async ({ page }) => {
  await installDetailAPI(page, async ({ route, request, path }) => {
    if (path === '/api/documents/42/versions/' && request.method() === 'GET') {
      await route.fulfill({ json: {
        count: 1,
        head_id: 42,
        can_upload: true,
        results: [{ id: 42, title: 'Document 42', created_at: 1780000042, is_head: true }],
      } })
      return true
    }
    return false
  })

  await page.goto('/#/doc/42')
  const contextTabs = page.getByRole('tablist', { name: 'Document context' })
  for (const name of ['Linked documents', 'Versions', 'Notes']) {
    const tab = contextTabs.getByRole('tab', { name, exact: true })
    await expect(tab).toBeVisible()
    await expect(tab.locator('.pill')).toHaveCount(0)
  }
  await contextTabs.getByRole('tab', { name: 'Linked documents', exact: true }).click()
  const linksFrom = page.getByRole('region', { name: 'This document links to' })
  await expect(linksFrom.getByRole('button', { name: 'Add link', exact: true })).toHaveCount(0)
  const createLinkField = linksFrom.getByRole('button', { name: 'Create Document link field' })
  await expect(createLinkField).toBeVisible()
  await expect(createLinkField).toHaveAttribute('href', /metadata=custom_fields/)
})

test('shows email attachment family as built-in links', async ({ page }) => {
  let firstPageAttempts = 0
  await installDetailAPI(page, async ({ route, url, path }) => {
    if (path !== '/api/documents/42/email-attachments/') return false
    if (url.searchParams.get('counts') === '1') {
      await route.fulfill({ json: { count: 2, has_parent: true } })
      return true
    }
    const pageNumber = Number(url.searchParams.get('page') || 1)
    if (pageNumber === 1 && firstPageAttempts++ === 0) {
      await route.fulfill({ status: 500, json: { code: 'server_error', error: 'server error' } })
      return true
    }
    const parent = {
      id: 40, title: 'Quarterly statements', system_code: 'S01', jd_address: 'S01.13',
      created_at: 1780000040, is_latest: true,
    }
    const siblings = [
      { id: 43, title: 'statement.pdf', system_code: 'S01', jd_address: 'S01.14', created_at: 1780000043, is_latest: true },
      { id: 44, title: 'summary.xlsx', system_code: 'S01', jd_address: 'S01.15', created_at: 1780000044, is_latest: false },
    ]
    await route.fulfill({ json: {
      count: 2,
      parent,
      results: [siblings[pageNumber - 1]],
      previous: pageNumber === 2 ? '/api/documents/42/email-attachments/?page=1&page_size=50' : null,
      next: pageNumber === 1 ? '/api/documents/42/email-attachments/?page=2&page_size=50' : null,
    } })
    return true
  })

  await page.goto('/#/doc/42')
  const linkedTab = page.getByRole('tab', { name: /^Linked documents/ })
  await linkedTab.scrollIntoViewIfNeeded()
  await expect(linkedTab).toContainText('3')
  expect(firstPageAttempts).toBe(0)
  await linkedTab.click()
  const family = page.getByRole('region', { name: 'Email attachments' })
  await expect(family.getByRole('alert')).toBeVisible()
  await family.getByRole('button', { name: 'Retry', exact: true }).click()

  await expect(linkedTab).toContainText('3')
  await expect(family.getByText('Parent email', { exact: true })).toBeVisible()
  await expect(family.getByText('Attachment', { exact: true })).toBeVisible()
  await expect(family.getByRole('link', { name: /Quarterly statements/ })).toHaveAttribute('href', '#/doc/40?system=S01')
  await expect(family.getByRole('link', { name: /statement\.pdf/ })).toHaveAttribute('href', '#/doc/43?system=S01')
  await expect(family.getByText('S01.13', { exact: true })).toBeVisible()
  await expect(family.getByRole('button', { name: /^(Add|Change|Remove)/ })).toHaveCount(0)

  await family.getByRole('button', { name: 'Next', exact: true }).click()
  await expect(family.getByRole('link', { name: /summary\.xlsx/ })).toHaveAttribute('href', '#/doc/44?system=S01')
  await expect(family.getByText('Earlier version', { exact: true })).toBeVisible()
  await expect(family.getByRole('link', { name: /statement\.pdf/ })).toHaveCount(0)
  await expect(family.getByRole('button', { name: 'Previous', exact: true })).toBeEnabled()
})

test('keeps outgoing and incoming document links in one compact tab', async ({ page }) => {
  let targetID = 70

  const writes = []
  const exactReads = []
  const sourceReads = []
  await installDetailAPI(page, async ({ route, request, path, url }) => {
    if (path === '/api/jd/systems') {
      await route.fulfill({ json: {
        introduced: true, default_system_code: 'S01',
        results: [{ code: 'S01', name: 'First' }, { code: 'S02', name: 'Second' }],
      } })
      return true
    }
    if (path === '/api/documents/42' && request.method() === 'GET') {
      const include = url.searchParams.get('include_content')
      sourceReads.push([url.searchParams.get('system'), include])
      const custom_fields = [
        { field_id: 4, name: 'Amount', data_type: 'number', value: 12.5 },
      ]
      if (targetID) custom_fields.push({
        field_id: 9, name: 'Governing record', data_type: 'documentlink',
        value: { id: targetID, title: targetID === 70 ? 'Original record' : 'Replacement target', system_code: 'S02', jd_address: 'S02.13', created_at: 1780000000, is_latest: targetID !== 70 },
      })
      await route.fulfill({ json: detail(42, {
        title: 'Amendment', system_code: 'S01', custom_fields, content: include === '0' ? '' : 'Terms of the amendment',
      }) })
      return true
    }
    if (path === '/api/documents/42/similar') {
      await route.fulfill({ json: {
        method: 'fts',
        results: [{ id: 71, title: 'Related receipt', created_at: 1780000071 }],
      } })
      return true
    }
    if (path === '/api/documents/77' && request.method() === 'GET') {
      exactReads.push([url.searchParams.get('system'), url.searchParams.get('include_content')])
      await route.fulfill({ json: detail(77, { title: 'Replacement target', system_code: 'S02', jd_address: 'S02.13' }) })
      return true
    }
    if (path === '/api/custom_fields/') {
      await route.fulfill({ json: { results: [
        { id: 9, name: 'Governing record', data_type: 'documentlink' },
        { id: 10, name: 'Supporting record', data_type: 'documentlink' },
        { id: 11, name: 'Superseded by', data_type: 'documentlink' },
      ] } })
      return true
    }
    if (path === '/api/documents/42/referenced-by/') {
      if (url.searchParams.get('counts') === '1') {
        await route.fulfill({ json: { count: 1 } })
        return true
      }
      await route.fulfill({ json: {
        count: 1,
        results: [{ id: 55, title: 'Follow-up note', system_code: 'S02', jd_address: 'S02.13', created_at: 1780000055, is_latest: false, field_id: 12, field_name: 'Previous agreement' }],
      } })
      return true
    }
    if (path === '/api/documents/42/custom_fields/9') {
      writes.push({ method: request.method(), body: request.postDataJSON?.() })
      if (request.method() === 'PUT') targetID = request.postDataJSON().value
      else targetID = 0
      await route.fulfill({ status: 204 })
      return true
    }
    return false
  })

  await page.goto('/#/doc/42?system=S01')
  const similarDocuments = page.getByRole('tabpanel', { name: 'Similar documents' })
  await page.getByRole('tab', { name: 'Similar documents' }).scrollIntoViewIfNeeded()
  await expect(similarDocuments.getByText('Related receipt', { exact: true })).toBeVisible()
  await expect(similarDocuments.getByText('fts', { exact: true })).toHaveCount(0)
  await page.getByRole('button', { name: 'More · 1 field' }).click()
  await expect(page.getByText('Amount', { exact: true })).toBeVisible()
  await expect(page.getByText('12.5', { exact: true })).toBeVisible()
  await expect(page.getByRole('region', { name: 'Document references' })).toHaveCount(0)
  const linkedTab = page.getByRole('tab', { name: /^Linked documents/ })
  await linkedTab.scrollIntoViewIfNeeded()
  await expect(linkedTab).toContainText('2')
  await linkedTab.click()
  const linkedDocuments = page.getByRole('tabpanel', { name: /^Linked documents/ })
  const linksFrom = linkedDocuments.getByRole('region', { name: 'This document links to' })
  const linksTo = linkedDocuments.getByRole('region', { name: 'Documents linking to this version' })
  await expect(linksFrom.getByText('Original record', { exact: true })).toBeVisible()
  await expect(linksFrom.getByText('#70', { exact: true })).toHaveCount(0)
  await expect(linksFrom.getByText('Earlier version', { exact: true })).toBeVisible()
  await expect(linksFrom.getByText('Supporting record', { exact: true })).toHaveCount(0)
  await expect(linksTo.getByText('Follow-up note', { exact: true })).toBeVisible()
  await expect(linksFrom.getByText('S02.13', { exact: true })).toBeVisible()
  await expect(linksFrom.getByRole('link', { name: 'Original record', exact: true })).toHaveAttribute('href', '#/doc/70?system=S02')
  await expect(linksTo.getByText('S02.13', { exact: true })).toBeVisible()
  await expect(linksTo.getByRole('link').filter({ hasText: 'Follow-up note' })).toHaveAttribute('href', '#/doc/55?system=S02')
  await expect(linksTo.getByText('Linked here as “Previous agreement”', { exact: true })).toBeVisible()
  await expect(linksTo.getByText('Earlier version', { exact: true })).toBeVisible()
  await linkedTab.focus()
  await linkedTab.press('ArrowRight')
  await expect(page.getByRole('tab', { name: /^Versions/ })).toHaveAttribute('aria-selected', 'true')
  await linkedTab.click()

  await linksFrom.getByRole('button', { name: 'Change link', exact: true }).click()
  const input = linksFrom.getByLabel('Governing record document')
  await input.fill('https://remote.example/#/doc/77')
  await linksFrom.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(linksFrom.getByText('Only links from this archive can be used.', { exact: true })).toBeVisible()
  expect(exactReads).toEqual([])

  const encodedTargetURL = encodeURIComponent(`${new URL(page.url()).origin}/#/doc/77?system=S02`)
  await input.fill(encodedTargetURL)
  await linksFrom.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(linksFrom.getByRole('button', { name: /Replacement target/ })).toBeVisible()
  await expect(linksFrom.getByText('#77 · S02.13', { exact: true })).toBeVisible()
  expect(exactReads).toEqual([[null, '0']])
  await linksFrom.getByRole('button', { name: 'Use selected document', exact: true }).click()
  await expect(linksFrom.getByText('Replacement target', { exact: true })).toBeVisible()
  await expect(linksFrom.getByText('S02.13', { exact: true })).toBeVisible()
  await expect(linksFrom.getByRole('link', { name: 'Replacement target', exact: true })).toHaveAttribute('href', '#/doc/77?system=S02')
  expect(writes[0]).toEqual({ method: 'PUT', body: { value: 77 } })

  await linksFrom.getByRole('button', { name: 'Remove link', exact: true }).click()
  await expect(linksFrom.getByText('This document does not link to another document yet.', { exact: true })).toBeVisible()
  await expect(linkedTab).toContainText('1')
  await linksFrom.getByRole('button', { name: 'Add link', exact: true }).click()
  const linkType = linksFrom.getByLabel('Link type')
  await expect(linkType.getByRole('option', { name: 'Supporting record' })).toHaveCount(1)
  await linkType.selectOption('9')
  await expect(linksFrom.getByLabel('Governing record document')).toBeVisible()
  expect(writes[1].method).toBe('DELETE')
  expect(sourceReads).toEqual([['S01', 'preview'], ['S01', '0']])
  await expect(page.locator('.extracted')).toHaveText('Terms of the amendment')
})

test('shows only populated typed metadata and keeps compact add and edit controls', async ({ page }) => {
  const writes = []
  const notes = [{
    id: 9, user_id: 1, author: 'Admin', note: 'Check the tariff',
    created_at: 1780000100, updated_at: 1780000100, can_edit: true,
  }]
  let invoiceAmount = 125
  let finishFieldRead
  await installDetailAPI(page, async ({ route, request, path, url }) => {
    if (path === '/api/documents/42' && request.method() === 'GET') {
      const document = detail(42, {
        title: 'Electricity bill', content: url.searchParams.get('include_content') === '0' ? '' : 'Electricity usage',
        custom_fields: [
          {
            field_id: 11, name: 'Invoice amount', data_type: 'number',
            extra_data: {}, value: invoiceAmount, display_value: String(invoiceAmount),
          },
          {
            field_id: 13, name: 'invoice_seller', data_type: 'text', managed_by: 'zugferd',
            extra_data: {}, value: 'Example Energy', display_value: 'Example Energy',
          },
        ],
        notes,
      })
      if (writes.length) {
        expect(url.searchParams.get('include_content')).toBe('0')
        finishFieldRead = () => route.fulfill({ json: document })
      } else await route.fulfill({ json: document })
      return true
    }
    if (path === '/api/custom_fields/') {
      await route.fulfill({ json: { results: [
        { id: 11, name: 'Invoice amount', data_type: 'number', extra_data: '{}' },
        { id: 12, name: 'invoice_currency', data_type: 'text', extra_data: '{}', managed_by: 'zugferd' },
        { id: 13, name: 'invoice_seller', data_type: 'text', extra_data: '{}', managed_by: 'zugferd' },
        { id: 14, name: 'Warranty end', data_type: 'date', extra_data: '{}' },
      ] } })
      return true
    }
    if (path === '/api/documents/42/custom_fields/11' && request.method() === 'PUT') {
      const body = request.postDataJSON()
      writes.push({ kind: 'field', body })
      invoiceAmount = body.value
      await route.fulfill({ status: 204, body: '' })
      return true
    }
    if (path === '/api/documents/42/notes/' && request.method() === 'POST') {
      const body = request.postDataJSON()
      writes.push({ kind: 'note', body })
      await route.fulfill({ status: 201, json: {
        id: 10, user_id: 1, author: 'Admin', note: body.note,
        created_at: 1780000200, updated_at: 1780000200, can_edit: true,
      } })
      return true
    }
    return false
  })

  await page.goto('/#/doc/42')
  await expect(page.getByText('Not set', { exact: true })).toHaveCount(0)
  await expect(page.locator('dl.kv > dt').last()).toHaveText('Languages')
  await expect(page.locator('dt').filter({ hasText: /^Invoice amount$/ })).toHaveCount(0)
  await expect(page.locator('dt').filter({ hasText: /^Archive serial number$/ })).toHaveCount(0)
  const more = page.getByRole('button', { name: 'More · 2 fields' })
  await expect(more).toHaveAttribute('aria-expanded', 'false')
  await more.click()
  await expect(page.getByRole('button', { name: 'Less' })).toHaveAttribute('aria-expanded', 'true')
  const serialRow = page.locator('dt').filter({ hasText: /^Archive serial number$/ }).locator('xpath=following-sibling::dd[1]')
  await expect(serialRow.getByRole('button', { name: 'Edit' })).toBeFocused()
  await expect(page.locator('dt').filter({ hasText: /^Invoice amount$/ })).toHaveCount(1)
  await expect(page.locator('dt').filter({ hasText: /^invoice_currency$/ })).toHaveCount(0)
  await expect(page.locator('dt').filter({ hasText: /^invoice_seller$/ })).toHaveCount(0)
  await expect(page.locator('dt').filter({ hasText: /^Invoice seller$/ })).toHaveCount(1)
  await expect(page.locator('dl.kv dt').last()).toHaveText('Custom fields')
  const customFieldsRow = page.locator('dt').filter({ hasText: /^Custom fields$/ }).locator('xpath=following-sibling::dd[1]')
  await expect(customFieldsRow.getByRole('combobox', { name: 'Add custom field' })).toHaveCount(0)
  await customFieldsRow.getByRole('button', { name: 'Edit custom fields' }).click()
  const addField = customFieldsRow.getByRole('combobox', { name: 'Add custom field' })
  await expect(addField.getByRole('option', { name: 'Invoice currency' })).toHaveCount(0)
  await expect(addField.getByRole('option', { name: 'Warranty end' })).toHaveCount(1)
  await addField.selectOption('14')
  const warrantyRow = page.locator('dt').filter({ hasText: /^Warranty end$/ }).locator('xpath=following-sibling::dd[1]')
  await expect(warrantyRow.getByLabel('Warranty end')).toBeVisible()
  await warrantyRow.getByRole('button', { name: 'Cancel' }).click()
  await expect(customFieldsRow.getByRole('combobox', { name: 'Add custom field' })).toHaveCount(0)

  const fieldRow = page.locator('dt').filter({ hasText: /^Invoice amount$/ }).locator('xpath=following-sibling::dd[1]')
  await fieldRow.getByRole('button', { name: 'Edit' }).click()
  await fieldRow.getByLabel('Invoice amount').fill('250.5')
  await fieldRow.getByRole('button', { name: 'Save' }).click()
  await expect.poll(() => !!finishFieldRead).toBe(true)

  await expect(page.getByRole('tab', { name: 'Notes 1' })).toBeVisible()
  const contextTabs = page.getByRole('tablist', { name: 'Document context' }).getByRole('tab')
  await expect(contextTabs.last()).toHaveAccessibleName('Notes 1')
  await page.getByRole('tab', { name: 'Notes 1' }).click()
  const notesCard = page.getByRole('region', { name: 'Document notes' })
  await expect(notesCard.getByText('Check the tariff', { exact: true })).toBeVisible()
  await notesCard.getByLabel('Add a note').fill('Call the utility')
  await notesCard.getByRole('button', { name: 'Add note' }).click()
  await expect(notesCard.getByText('Call the utility', { exact: true })).toBeVisible()
  await expect(page.getByRole('tab', { name: 'Notes 2' })).toBeVisible()

  // This metadata snapshot predates the new note and has no extracted text.
  await finishFieldRead()
  await expect(fieldRow.getByText('250.5', { exact: true })).toBeVisible()
  await expect(notesCard.getByText('Call the utility', { exact: true })).toBeVisible()
  await expect(page.locator('.extracted')).toHaveText('Electricity usage')
  await expect(page.getByRole('combobox', { name: 'Folder layout' })).toHaveCount(0)
  await expect(page.getByText('Folder layout', { exact: true })).toHaveCount(0)
  expect(writes).toEqual([
    { kind: 'field', body: { value: 250.5 } },
    { kind: 'note', body: { note: 'Call the utility' } },
  ])
})

test('ignores late history and backlink responses after exact-route navigation', async ({ page }) => {
  let oldVersions
  let oldBacklinks
  await installDetailAPI(page, async ({ route, request, path, url }) => {
    if (url.searchParams.get('counts') === '1') return false
    if (path === '/api/documents/42') {
      await route.fulfill({ json: detail(42, { title: 'First route' }) })
      return true
    }
    if (path === '/api/documents/43') {
      await route.fulfill({ json: detail(43, { title: 'Second route' }) })
      return true
    }
    if (path === '/api/documents/42/versions/' && request.method() === 'GET') {
      oldVersions = route
      return true
    }
    if (path === '/api/documents/42/referenced-by/') {
      oldBacklinks = route
      return true
    }
    return false
  })

  await page.goto('/#/doc/42')
  await expect(page.getByText('First route', { exact: true }).first()).toBeVisible()
  await openVersions(page)
  await page.getByRole('tab', { name: /^Linked documents/ }).click()
  await expect.poll(() => Boolean(oldVersions && oldBacklinks)).toBe(true)
  await page.evaluate(() => { location.hash = '#/doc/43' })
  await expect(page.getByText('Second route', { exact: true }).first()).toBeVisible()
  await oldVersions.fulfill({ json: { count: 1, head_id: 99, can_upload: false, results: [{ id: 99, title: 'Late private revision', created_at: 1, is_head: true }] } })
  await oldBacklinks.fulfill({ json: { count: 1, results: [{ id: 98, title: 'Late private backlink', field_id: 1, field_name: 'Secret', is_latest: true }] } })
  await openVersions(page)
  await expect(page.getByText(/Late private revision/)).toHaveCount(0)
  await page.getByRole('tab', { name: /^Linked documents/ }).click()
  await expect(page.getByText(/Late private backlink/)).toHaveCount(0)
})

test('groups original file facts and folds repeated sources', async ({ page }) => {
  await installDetailAPI(page, async ({ route, path }) => {
    if (path !== '/api/documents/42') return false
    await route.fulfill({ json: detail(42, {
      source_mtime: 1779000000,
      sources: [
        { kind: 'api', label: 'Admin', detail: 'Scan 01.pdf', observed_at: 1780000000 },
        { kind: 'mailbox', label: 'Work', detail: 'me / Old', observed_at: 1780000100 },
        { kind: 'api', label: 'Admin', detail: 'bill.pdf', observed_at: 1780000200 },
        { kind: 'api', label: 'Admin', client: 'companion_app', detail: 'bill.pdf', observed_at: 1780000250 },
        { kind: 'mailbox', label: 'Work', detail: 'me / New', observed_at: 1780000300 },
      ],
    }) })
    return true
  })
  await page.goto('/#/doc/42')

  const original = page.locator('dt', { hasText: /^Original$/ }).locator('xpath=following-sibling::dd[1]')
  await expect(original).toContainText('Scan 01.pdf')
  await expect(original).toContainText('PDF · 2 KB · file dated')
  await expect(original.locator('summary')).toHaveText('1 other name')
  await expect(page.getByText('Original file date')).toHaveCount(0)

  const addedFrom = page.locator('dt', { hasText: 'Added from' }).locator('xpath=following-sibling::dd[1]')
  await expect(addedFrom.locator(':scope > div')).toHaveCount(3)
  await expect(addedFrom).not.toContainText('Scan 01.pdf')
  await expect(addedFrom.getByText('Suchi Companion · Admin', { exact: true })).toBeVisible()
  await expect(addedFrom.getByText('API upload by Admin', { exact: true })).toBeVisible()
  await expect(addedFrom).toContainText('Work · me / New')
  await expect(addedFrom.locator('summary')).toHaveText('1 earlier place')
})
