// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, test } from '@playwright/test'

const docs = [42, 43].map(id => ({
  id, owner_id: 1, title: `Scan ${id}`, content: '', original_size: 2048,
  mime_type: 'application/pdf', jd_category_id: 1, created_at: 1780000000,
  sources: [], tags: [], correspondents: [], custom_fields: [], notes: [],
}))

async function archive(page) {
  const writes = []
  await page.route('**/preview/**', route => route.fulfill({ contentType: 'text/html', body: '<p>Preview</p>' }))
  await page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    let body = { results: [], count: 0 }
    if (path === '/api/demo/mode') body = { enabled: false }
    else if (path === '/api/whoami') body = { user_id: 1, email: 'reader@example.test', role: 'member', capabilities: [] }
    else if (path === '/api/jd/systems') body = { introduced: false, default_system_code: '', results: [] }
    else if (path === '/api/documents/') body = { results: docs, count: docs.length }
    else if (path === '/api/documents/42') body = docs[0]
    else if (path === '/api/documents/bulk_edit') {
      const edit = request.postDataJSON()
      writes.push(edit)
      body = { applied: edit.documents.length, results: edit.documents.map(id => ({ id, ok: true })) }
    } else if (path.startsWith('/api/admin/settings/preferences')) {
      throw new Error('A rescan must not access administrative preferences')
    }
    return route.fulfill({ json: body })
  })
  return writes
}

test('rescan OCR languages are loaded on demand and submitted in selection order for the whole selection', async ({ page }) => {
  const writes = await archive(page)
  let probes = 0
  await page.route('**/api/documents/rescan-languages', route => {
    probes++
    return route.fulfill({ json: { available: ['chi_sim', 'deu', 'eng', 'fra', 'hin', 'ita', 'jpn', 'nep', 'spa'] } })
  })
  await page.goto('/#/documents')
  for (const doc of docs) await page.getByLabel(`Select ${doc.title}`).check()
  const rescan = page.getByRole('button', { name: 'Rescan', exact: true })
  expect(probes).toBe(0)
  await rescan.click()
  const dialog = page.getByRole('dialog', { name: 'Rescan 2 documents' })
  await expect(dialog.getByRole('radio', { name: 'Use archive settings' })).toBeChecked()
  await dialog.getByRole('radio', { name: 'Choose languages' }).check()
  const start = dialog.getByRole('button', { name: 'Start rescan' })
  await expect(start).toBeDisabled()
  const search = dialog.getByRole('searchbox')
  await search.fill('हिन्दी')
  await dialog.getByRole('checkbox', { name: /hin/ }).check()
  await search.fill('chi_sim')
  await dialog.getByRole('checkbox', { name: /chi_sim/ }).check()
  await expect(dialog.getByRole('status')).toContainText('hin, chi_sim')
  expect(await dialog.evaluate(node => node.scrollWidth <= node.clientWidth && node.getBoundingClientRect().right <= innerWidth)).toBe(true)
  await start.click()
  await expect.poll(() => writes).toEqual([{ documents: [42, 43], method: 'rescan_enqueue', parameters: { ocr_languages: ['hin', 'chi_sim'] } }])
  expect(probes).toBe(1)
  await expect(rescan).toHaveCount(0)
})

for (const available of [[], ['eng']]) {
  test(`rescan starts immediately for a selection with ${available.length} OCR choices`, async ({ page }) => {
    const writes = await archive(page)
    await page.route('**/api/documents/rescan-languages', route => route.fulfill({ json: { available } }))
    await page.goto('/#/documents')
    for (const doc of docs) await page.getByLabel(`Select ${doc.title}`).check()
    await page.getByRole('button', { name: 'Rescan', exact: true }).click()
    await expect.poll(() => writes).toEqual([{ documents: [42, 43], method: 'rescan_enqueue', parameters: {} }])
    await expect(page.getByRole('dialog')).toHaveCount(0)
  })
}

test('changing the selection cancels a pending rescan language check', async ({ page }) => {
  const writes = await archive(page)
  let pending
  await page.route('**/api/documents/rescan-languages', route => { pending = route })
  await page.goto('/#/documents')
  await page.getByLabel('Select Scan 42').check()
  const rescan = page.getByRole('button', { name: 'Rescan', exact: true })
  await rescan.click()
  await expect.poll(() => Boolean(pending)).toBe(true)
  const aborted = page.waitForEvent('requestfailed', req => req === pending.request())
  await page.getByLabel('Select Scan 43').check()
  await aborted
  await page.route('**/api/documents/rescan-languages', route => route.fulfill({ json: { available: [] } }))
  await rescan.click()
  await expect.poll(() => writes).toEqual([{ documents: [42, 43], method: 'rescan_enqueue', parameters: {} }])
})

test('detail rescan OCR language choices reset on cancel and recover from unavailable packs', async ({ page }) => {
  const writes = await archive(page)
  let probes = 0
  await page.route('**/api/documents/rescan-languages', route => {
    probes++
    if (probes === 1) return route.fulfill({ status: 503, json: {} })
    return route.fulfill({ json: { available: ['eng', 'deu'] } })
  })
  await page.goto('/#/doc/42')
  const rescan = page.getByRole('button', { name: 'Rescan', exact: true })
  const dialog = page.getByRole('dialog', { name: 'Rescan 1 document' })
  await rescan.click()
  await expect(page.locator('.notice')).toContainText('Could not load OCR languages')
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([])
  await rescan.click()
  await dialog.getByRole('radio', { name: 'Choose languages' }).check()
  await dialog.getByRole('checkbox', { name: /deu/ }).check()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(rescan).toBeFocused()
  expect(writes).toEqual([])
  await rescan.click()
  await expect(dialog.getByRole('radio', { name: 'Use archive settings' })).toBeChecked()
  await dialog.getByRole('radio', { name: 'Choose languages' }).check()
  await expect(dialog.getByRole('checkbox', { name: /deu/ })).not.toBeChecked()
  await dialog.getByRole('checkbox', { name: /eng/ }).check()
  await dialog.getByRole('button', { name: 'Start rescan' }).click()
  await expect.poll(() => writes).toEqual([{ documents: [42], method: 'rescan_enqueue', parameters: { ocr_languages: ['eng'] } }])
})
