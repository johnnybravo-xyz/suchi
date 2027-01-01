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
  await page.route('**/api/documents/rescan-languages?documents=*', route => {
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
    await page.route('**/api/documents/rescan-languages?documents=*', route => route.fulfill({ json: { available } }))
    await page.goto('/#/documents')
    for (const doc of docs) await page.getByLabel(`Select ${doc.title}`).check()
    await page.getByRole('button', { name: 'Rescan', exact: true }).click()
    await expect.poll(() => writes).toEqual([{ documents: [42, 43], method: 'rescan_enqueue', parameters: {} }])
    await expect(page.getByRole('dialog')).toHaveCount(0)
  })
}

test('Vision lists rejected documents before consent and keeps the selection on cancel', async ({ page }) => {
  const writes = await archive(page)
  await page.route('**/api/documents/rescan-languages?documents=42,43', route => route.fulfill({
    json: { available: [], vision: { model: 'reader', hosted: true, target: 'destination', issues: { 42: 'unsupported_format', 43: 'forbidden' } } },
  }))
  await page.goto('/#/documents')
  for (const doc of docs) await page.getByLabel(`Select ${doc.title}`).check()
  await page.getByRole('button', { name: 'Rescan', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Rescan 2 documents' })
  await expect(dialog.getByRole('radio', { name: /Vision OCR/ })).toBeDisabled()
  await expect(dialog.getByRole('listitem')).toHaveText(['Scan 42 — Unsupported file type', 'Scan 43 — No permission to rescan'])
  await expect(dialog.getByRole('checkbox')).toHaveCount(0)
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  for (const doc of docs) await expect(page.getByLabel(`Select ${doc.title}`)).toBeChecked()
  expect(writes).toEqual([])
})

test('a partial archive rescan keeps only failed documents selected', async ({ page }) => {
  await archive(page)
  await page.route('**/api/documents/rescan-languages?documents=*', route => route.fulfill({ json: { available: [] } }))
  await page.route('**/api/documents/bulk_edit', route => route.fulfill({
    json: { applied: 1, results: [{ id: 42, ok: true }, { id: 43, ok: false, code: 'forbidden' }] },
  }))
  await page.goto('/#/documents')
  for (const doc of docs) await page.getByLabel(`Select ${doc.title}`).check()
  await page.getByRole('button', { name: 'Rescan', exact: true }).click()
  await expect(page.getByLabel('Select Scan 42')).not.toBeChecked()
  await expect(page.getByLabel('Select Scan 43')).toBeChecked()
})

test('bulk hosted vision rescan requires fresh consent and never sends a language override', async ({ page }) => {
  const writes = await archive(page)
  await page.route('**/api/documents/rescan-languages?documents=*', route => route.fulfill({
    json: { available: ['eng', 'deu'], vision: { model: 'reader-1', hosted: true, target: 'hosted-target' } },
  }))
  await page.goto('/#/documents')
  for (const doc of docs) await page.getByLabel(`Select ${doc.title}`).check()
  await page.getByRole('button', { name: 'Rescan', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Rescan 2 documents' })
  await expect(dialog.getByRole('radio')).toHaveCount(3)
  const defaults = dialog.getByRole('radio', { name: 'Use archive settings' })
  await expect(defaults).toBeChecked()
  await dialog.getByRole('radio', { name: 'Choose languages' }).check()
  await dialog.getByRole('checkbox', { name: /deu/ }).check()

  const vision = dialog.getByRole('radio', { name: /Vision OCR.*reader-1.*Hosted/ })
  await vision.check()
  await expect(dialog.getByRole('group', { name: /OCR language/ })).toHaveCount(0)
  const consent = dialog.getByRole('checkbox', { name: 'Allow sending page images for this rescan' })
  await expect(consent).toHaveAccessibleDescription(/page images to the hosted model provider.*charges may apply/)
  const start = dialog.getByRole('button', { name: 'Start rescan' })
  await expect(start).toBeDisabled()
  await consent.check()
  await expect(start).toBeEnabled()
  await defaults.check()
  await vision.check()
  await expect(consent).not.toBeChecked()
  await expect(start).toBeDisabled()
  expect(writes).toEqual([])
  await consent.check()
  await start.click()
  await expect.poll(() => writes).toEqual([{ documents: [42, 43], method: 'rescan_enqueue', parameters: { ocr_engine: 'vision', vision_target: 'hosted-target' } }])
})

test('detail rescan offers local vision without language choices or hosted consent', async ({ page }) => {
  const writes = await archive(page)
  await page.route('**/api/documents/rescan-languages?documents=*', route => route.fulfill({
    json: { available: [], vision: { model: 'local-reader', hosted: false, target: 'local-target' } },
  }))
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Rescan', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Rescan 1 document' })
  await expect(dialog.getByRole('radio', { name: 'Use archive settings' })).toBeChecked()
  await expect(dialog.getByRole('radio', { name: 'Choose languages' })).toHaveCount(0)
  await dialog.getByRole('radio', { name: /Vision OCR.*local-reader.*Local/ }).check()
  await expect(dialog.getByRole('checkbox')).toHaveCount(0)
  await expect(dialog).not.toContainText('charges')
  await expect(dialog).toContainText('page images to the configured model on this server or your local network')
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: 'Start rescan' }).click()
  await expect.poll(() => writes).toEqual([{ documents: [42], method: 'rescan_enqueue', parameters: { ocr_engine: 'vision', vision_target: 'local-target' } }])
})

test('single-language rescan defaults to archive settings again after cancelling hosted vision', async ({ page }) => {
  const writes = await archive(page)
  await page.route('**/api/documents/rescan-languages?documents=*', route => route.fulfill({
    json: { available: ['eng'], vision: { model: 'reader-1', hosted: true, target: 'hosted-target' } },
  }))
  await page.goto('/#/doc/42')
  const rescan = page.getByRole('button', { name: 'Rescan', exact: true })
  await rescan.click()
  const dialog = page.getByRole('dialog', { name: 'Rescan 1 document' })
  await expect(dialog.getByRole('radio')).toHaveCount(2)
  await dialog.getByRole('radio', { name: /Vision OCR/ }).check()
  await dialog.getByRole('checkbox').check()
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([])
  await rescan.click()
  await expect(dialog.getByRole('radio', { name: 'Use archive settings' })).toBeChecked()
  await dialog.getByRole('button', { name: 'Start rescan' }).click()
  await expect.poll(() => writes).toEqual([{ documents: [42], method: 'rescan_enqueue', parameters: {} }])
})

test('changing the selection cancels a pending rescan language check', async ({ page }) => {
  const writes = await archive(page)
  let pending
  await page.route('**/api/documents/rescan-languages?documents=*', route => { pending = route })
  await page.goto('/#/documents')
  await page.getByLabel('Select Scan 42').check()
  const rescan = page.getByRole('button', { name: 'Rescan', exact: true })
  await rescan.click()
  await expect.poll(() => Boolean(pending)).toBe(true)
  const aborted = page.waitForEvent('requestfailed', req => req === pending.request())
  await page.getByLabel('Select Scan 43').check()
  await aborted
  await page.route('**/api/documents/rescan-languages?documents=*', route => route.fulfill({ json: { available: [] } }))
  await rescan.click()
  await expect.poll(() => writes).toEqual([{ documents: [42, 43], method: 'rescan_enqueue', parameters: {} }])
})

test('detail rescan OCR language choices reset on cancel and recover from unavailable packs', async ({ page }) => {
  const writes = await archive(page)
  let probes = 0
  await page.route('**/api/documents/rescan-languages?documents=*', route => {
    probes++
    if (probes === 1) return route.fulfill({ status: 503, json: {} })
    return route.fulfill({ json: { available: ['eng', 'deu'] } })
  })
  await page.goto('/#/doc/42')
  const rescan = page.getByRole('button', { name: 'Rescan', exact: true })
  const dialog = page.getByRole('dialog', { name: 'Rescan 1 document' })
  await rescan.click()
  await expect(page.locator('.notice')).toContainText('Could not load OCR options')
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
