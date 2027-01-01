// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, test } from '@playwright/test'

async function archive(page, documents, hits = []) {
  const previews = []
  await page.route('**/preview/**', route => {
    previews.push(new URL(route.request().url()).pathname)
    return route.fulfill({ contentType: 'text/html', body: '<p>Preview</p>' })
  })
  await page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    const path = url.pathname
    let body = { results: [], count: 0 }
    if (path === '/api/demo/mode') body = { enabled: false }
    else if (path === '/api/whoami') body = { user_id: 1, email: 'admin@example.test', role: 'admin', capabilities: [] }
    else if (path === '/api/jd/systems') body = { introduced: false, default_system_code: '', results: [] }
    else if (path === '/api/admin/setup/state') body = { filing_tree_chosen: true }
    else if (path === '/api/search/') {
      const start = (Number(url.searchParams.get('page')) - 1) * 25
      body = { count: hits.length, results: hits.slice(start, start + 25) }
    } else if (/^\/api\/documents\/\d+$/.test(path)) {
      const id = Number(path.split('/').at(-1))
      if (!documents[id]) return route.fulfill({ status: 403, json: { code: 'forbidden', error: 'Access denied' } })
      body = {
        id, owner_id: 1, title: `Document ${id}`, content_source: 'server', mime_type: 'application/pdf',
        created_at: 1780000000, added_at: 1780000000, updated_at: 1780000000,
        sources: [], tags: [], correspondents: [], custom_fields: [], notes: [], ...documents[id],
      }
      if (url.searchParams.get('include_content') === 'preview' && body.content?.length > 4096) {
        body.content = body.content.slice(0, 4096)
        body.content_truncated = true
      }
    }
    return route.fulfill({ json: body })
  })
  return previews
}

for (const accept of [true, false]) {
  test(`OCR review ${accept ? 'accepts new' : 'keeps original'} text after revealing the full comparison`, async ({ page }) => {
    const original = 'Original line\n'.repeat(400) + 'Original end'
    const proposed = 'New line\n'.repeat(600) + 'New end'
    const doc = { sensitivity: 'restricted', content: original, ocr_review_id: 7, archive_blob: 'archive' }
    await archive(page, { 42: doc })
    const writes = []
    let reads = 0
    await page.route('**/api/documents/42/ocr-review', route => {
      if (route.request().method() === 'GET') {
        reads++
        return route.fulfill({ json: { id: 7, content: proposed } })
      }
      writes.push(route.request().postDataJSON())
      if (accept) doc.content = proposed
      delete doc.ocr_review_id
      return route.fulfill({ status: 204 })
    })
    await page.goto('/#/doc/42')
    const review = page.getByRole('region', { name: 'New OCR text ready for review' })
    await expect(review).toBeVisible()
    expect(reads).toBe(0)
    await review.getByRole('button', { name: 'Reveal' }).click()
    await review.getByRole('button', { name: 'Compare text' }).click()
    await expect(review).toContainText('Original end')
    await expect(review).toContainText('New end')
    await page.getByRole('button', { name: 'Hide', exact: true }).click()
    await expect(review).not.toContainText('New end')
    await expect(review).not.toContainText('Original end')
    await review.getByRole('button', { name: 'Reveal' }).click()
    const current = review.getByRole('region', { name: 'Current text' })
    await current.focus()
    await page.keyboard.press('Tab')
    await expect(review.getByRole('region', { name: 'Vision OCR proposal' })).toBeFocused()
    await page.getByRole('button', { name: 'Document 42', exact: true }).click()
    const title = page.getByRole('textbox', { name: 'Document title' })
    await title.fill('Unsaved title')
    await page.getByRole('tab', { name: 'Notes' }).click()
    const note = page.getByRole('textbox', { name: 'Add a note' })
    await note.fill('Unsaved note')
    await review.getByRole('button', { name: accept ? 'Accept new text' : 'Keep current text' }).click()
    await expect(review).toHaveCount(0)
    await expect(title).toHaveValue('Unsaved title')
    await expect(note).toHaveValue('Unsaved note')
    expect(writes).toEqual([{ id: 7, accept }])
    await expect(page.getByRole('region', { name: 'Extracted text', exact: true })).toContainText(accept ? 'New line' : 'Original line')
    await expect(page.getByText(/PDF preview ·/)).toBeVisible()
  })
}

test('OCR review keeps the comparison open when processing starts before acceptance', async ({ page }) => {
  const doc = { content: 'Current', ocr_review_id: 7 }
  await archive(page, { 42: doc })
  await page.route('**/api/documents/42/ocr-review', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { id: 7, content: 'Proposal' } })
    doc.processing = true
    return route.fulfill({ status: 409, json: { code: 'document_processing', error: 'Processing' } })
  })
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Compare text' }).click()
  const accept = page.getByRole('button', { name: 'Accept new text' })
  await accept.click()
  await expect(accept).toBeDisabled()
  await expect(page.getByRole('button', { name: 'Keep current text' })).toBeEnabled()
})

test('OCR review never offers a decision on a superseded comparison', async ({ page }) => {
  const doc = { content: 'Original', ocr_review_id: 7 }
  await archive(page, { 42: doc })
  await page.route('**/api/documents/42/ocr-review', route => {
    doc.ocr_review_id = 8
    return route.fulfill({ json: { id: 8, content: 'Replacement' } })
  })
  await page.goto('/#/doc/42')
  const compare = page.getByRole('button', { name: 'Compare text' })
  await compare.click()
  await expect(compare).toBeEnabled()
  await expect(page.getByRole('button', { name: 'Accept new text' })).toHaveCount(0)
  await compare.click()
  await expect(page.getByText('Replacement', { exact: true })).toBeVisible()
})

test('OCR review refreshes after a conflicting decision without applying the old proposal', async ({ page }) => {
  const doc = { content: 'Original text', ocr_review_id: 7 }
  await archive(page, { 42: doc })
  await page.route('**/api/documents/42/ocr-review', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { id: 7, content: 'Obsolete proposal' } })
    delete doc.ocr_review_id
    doc.content = 'Other editor’s text'
    return route.fulfill({ status: 409, json: { error: 'Review changed' } })
  })
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Compare text' }).click()
  await page.getByRole('button', { name: 'Accept new text' }).click()
  await expect(page.getByRole('region', { name: 'Extracted text', exact: true })).toContainText('Other editor’s text')
  await expect(page.getByText('Obsolete proposal')).toHaveCount(0)
})

test('search passage opens the ranked occurrence, steps across matches and returns to the same results page', async ({ page }) => {
  const hits = Array.from({ length: 25 }, (_, i) => ({ id: i + 1, title: `Result ${i + 1}` }))
  hits.push({ id: 42, title: 'Water bill', snippet: '…Total <mark>BILLS</mark> paid <img src=x>…' },
    { id: 43, title: 'Gas bill', snippet: '<mark>billing</mark> date' })
  const previews = await archive(page, {
    42: { archive_blob: 'archive', content: 'Bills overdue\f' + 'Other lines.\n'.repeat(500) + 'Total BILLS paid <img src=x> today. Bills pending.' },
    43: { content: 'billing date' },
  }, hits)
  await page.goto('/#/search?q=bill+tag%3Atax&lang=en')
  await page.getByRole('button', { name: 'Next ›' }).click()
  const hit = page.getByRole('link', { name: /Water bill/ })
  await expect(hit.locator('img')).toHaveCount(0)
  await expect(hit.locator('mark')).toHaveText('BILLS')
  await hit.click()
  await expect(page).toHaveURL(/#\/doc\/42$/)
  const finder = page.getByRole('region', { name: 'Find in extracted text' })
  const current = finder.locator('mark[aria-current=true]')
  await expect(current).toHaveText('BILLS')
  await expect(current).toBeInViewport()
  await expect(finder.locator('img')).toHaveCount(0)
  await expect(finder.getByRole('status')).toHaveText('2 of 3')
  await expect(finder.getByRole('link', { name: 'Open PDF at page 2' })).toHaveAttribute('href', '/preview/42#page=2')
  expect(await finder.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  await finder.getByRole('button', { name: 'Previous match' }).click()
  await expect(finder.getByRole('status')).toHaveText('1 of 3')
  await expect(finder.getByRole('link', { name: 'Open PDF at page 1' })).toHaveAttribute('href', '/preview/42#page=1')
  await finder.getByRole('button', { name: 'Previous match' }).click()
  await expect(finder.getByRole('status')).toHaveText('3 of 3')
  await finder.getByRole('button', { name: 'Next match' }).click()
  await expect(finder.getByRole('status')).toHaveText('1 of 3')
  await page.getByRole('button', { name: 'Next document' }).click()
  await expect(current).toHaveText('billing')
  await expect(finder.getByRole('button', { name: 'Next match' })).toBeDisabled()
  await expect(finder.getByRole('link')).toHaveCount(0)
  expect(previews).toEqual([])
  await page.getByRole('button', { name: 'Back to results' }).click()
  await expect(page).toHaveURL(/#\/search\?q=bill\+tag%3Atax&lang=en$/)
  await expect(hit).toBeVisible()
})

test('search paging reapplies equivalent URLs and recovers when the last page disappears', async ({ page }) => {
  const hits = Array.from({ length: 26 }, (_, i) => ({ id: i + 1, title: `Bill ${i + 1}` }))
  await archive(page, {}, hits)
  await page.goto('/#/search?q=water%20bill&lang=en')
  const next = page.getByRole('button', { name: 'Next ›' })
  await next.click()
  await expect(page.getByText('Bill 26', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByText('Bill 1', { exact: true })).toBeVisible()

  const input = page.getByPlaceholder('Search text or use jd:, tag:, from:…')
  await input.fill('unsubmitted edit')
  hits.splice(0, 25)
  const restored = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/search/' && url.searchParams.get('page') === '1'
  })
  await next.click()
  const params = new URL((await restored).url()).searchParams
  expect(params.get('q')).toBe('water bill')
  expect(params.get('lang')).toBe('en')
  await expect(page.getByText('1 result', { exact: true })).toBeVisible()
  await expect(page.getByText('Bill 26', { exact: true })).toBeVisible()
  await expect(input).toHaveValue('unsubmitted edit')
  await expect(next).toHaveCount(0)
})

test('search cancels a pending category lookup when the query changes', async ({ page }) => {
  await archive(page, {}, [{ id: 42, title: 'Water bill' }])
  let pending
  await page.route('**/api/jd/resolve?*', route => { pending = route.request() })
  await page.goto('/#/search?q=S01.21')
  await expect.poll(() => !!pending).toBe(true)
  const canceled = page.waitForEvent('requestfailed', failed => failed === pending)
  const input = page.getByPlaceholder('Search text or use jd:, tag:, from:…')
  await input.fill('water')
  await input.press('Enter')
  await canceled
  await expect(page.getByText('Water bill', { exact: true })).toBeVisible()
  await expect(page).toHaveURL(/#\/search\?q=water$/)
})

test('long document opens without the full text and Find reads beyond the preview once', async ({ page }) => {
  const content = 'A line of text. '.repeat(500) + 'Last paragraph.'
  await archive(page, { 42: { content } })
  let fullReads = 0
  await page.route('**/api/documents/42', route => {
    fullReads++
    return route.fallback()
  })
  await page.goto('/#/doc/42')
  await expect(page.locator('.preview iframe')).toBeVisible()
  await expect(page.locator('.extracted')).not.toContainText('Last paragraph')
  expect(fullReads).toBe(0)
  await page.getByRole('button', { name: 'Find in extracted text' }).click()
  const field = page.getByRole('searchbox', { name: 'Find in extracted text' })
  await field.fill('Last paragraph')
  await expect(page.locator('.preview mark')).toHaveText('Last paragraph')
  await page.getByRole('button', { name: 'Read all' }).click()
  await expect(page.locator('.extracted')).toContainText('Last paragraph')
  expect(fullReads).toBe(1)
})

test('a refused full-text read never copies the preview, and a retry copies the whole text', async ({ page }) => {
  const content = 'Annual statement. '.repeat(350) + 'Closing balance.'
  await archive(page, { 42: { content } })
  await page.addInitScript(() => {
    window.copies = []
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: text => window.copies.push(text) } })
  })
  await page.route('**/api/documents/42', route => route.fulfill({ status: 403, json: { error: 'Access denied' } }), { times: 1 })
  await page.goto('/#/doc/42')
  const copy = page.getByRole('button', { name: 'Copy text' })
  await copy.click()
  await expect(page.locator('.notice')).toContainText('Access denied')
  expect(await page.evaluate(() => window.copies)).toEqual([])
  await copy.click()
  await expect(page.getByText('Text copied', { exact: true })).toBeVisible()
  expect(await page.evaluate(() => window.copies)).toEqual([content])
})

test('search passage direct find leaves native previews as default and treats special characters literally', async ({ page }) => {
  await archive(page, { 42: { content: 'A + B [x].* <img src=x>\fA + B [x].*' } })
  await page.goto('/#/doc/42')
  const frame = page.locator('.preview iframe')
  await expect(frame).toHaveAttribute('src', '/preview/42')
  const find = page.getByRole('button', { name: 'Find in extracted text' })
  await find.click()
  const input = page.getByRole('searchbox', { name: 'Find in extracted text' })
  await expect(input).toBeFocused()
  await input.fill('a + b [x].*')
  const finder = page.getByRole('region', { name: 'Find in extracted text' })
  await expect(finder.locator('mark')).toHaveText(['A + B [x].*', 'A + B [x].*'])
  await expect(finder.getByRole('link')).toHaveCount(0)
  await input.press('Enter')
  await expect(finder.getByRole('status')).toHaveText('2 of 2')
  await input.press('Shift+Enter')
  await expect(finder.getByRole('status')).toHaveText('1 of 2')
  await input.fill('<img src=x>')
  await expect(finder.locator('mark')).toHaveText('<img src=x>')
  await expect(finder.locator('img')).toHaveCount(0)
  await input.fill('not there')
  await expect(finder.getByRole('status')).toHaveText('No matches in extracted text')
  await expect(finder.getByRole('button', { name: 'Next match' })).toBeDisabled()
  await input.press('Escape')
  await expect(input).toHaveValue('')
  await input.press('Escape')
  await expect(find).toBeFocused()
  await expect(frame).toHaveAttribute('src', '/preview/42')
  await expect(page).toHaveURL(/#\/doc\/42$/)
})

test('search passage respects Reveal and Hide, and clears sensitive matches on document changes', async ({ page }) => {
  const previews = await archive(page, {
    42: { sensitivity: 'restricted', content: 'Lease for apartment 12' },
    43: { sensitivity: 'confidential', content: 'Lease for apartment 13' },
  }, [
    { id: 42, title: 'First contract', sensitivity: 'restricted', snippet: '<mark>Lease</mark> for apartment 12' },
    { id: 43, title: 'Second contract', sensitivity: 'confidential', snippet: '' },
  ])
  await page.goto('/#/search?q=lease')
  const hit = page.getByRole('link', { name: 'First contract' })
  await expect(hit).not.toContainText('apartment')
  await hit.click()
  const reveal = page.getByRole('button', { name: 'Reveal preview', exact: true })
  await expect(reveal).toBeVisible()
  await expect(page.locator('.document-view')).not.toContainText('apartment')
  await reveal.click()
  await expect(page.locator('.preview mark')).toHaveText('Lease')
  await page.getByRole('button', { name: 'Hide', exact: true }).click()
  await expect(page.locator('.document-view')).not.toContainText('apartment')
  await expect(page.getByRole('searchbox', { name: 'Find in extracted text' })).toHaveCount(0)
  await reveal.click()
  await page.getByRole('button', { name: 'Next document' }).click()
  await expect(reveal).toBeVisible()
  await expect(page.locator('.document-view')).not.toContainText('apartment')
  expect(previews).toEqual([])
})

test('search passage never substitutes the old snippet for missing, changed or refused text', async ({ page }) => {
  await archive(page, { 42: { content: '' }, 43: { content: 'Updated content' } },
    [42, 43, 44].map(id => ({ id, title: `File ${id}`, snippet: '<mark>previously indexed</mark>' })))
  await page.goto('/#/search?q=indexed')
  await page.getByRole('link', { name: /File 42/ }).click()
  await expect(page.getByText('No text was extracted')).toBeVisible()
  await expect(page.locator('.preview iframe')).toBeVisible()
  const next = page.getByRole('button', { name: 'Next document' })
  await next.click()
  await expect(page.getByText('No matches in extracted text')).toBeVisible()
  await expect(page.locator('.preview')).toContainText('Updated content')
  await expect(page.locator('.document-view')).not.toContainText('previously indexed')
  await next.click()
  await expect(page.locator('.document-view .err')).toBeVisible()
  await expect(page.locator('.document-view')).not.toContainText('previously indexed')
  await expect(page.locator('.preview')).toHaveCount(0)
})
