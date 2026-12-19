// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, test } from '@playwright/test'

const dashboard = '/#/dashboard?system=S01'
const processing = page => page.getByRole('dialog', { name: 'Document queue' })
const ribbon = page => page.locator('.processing-ribbon')

async function archive(page, state) {
  const requests = []
  await page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    const path = url.pathname
    let json = { results: [], count: 0 }
    if (path === '/api/demo/mode') json = { enabled: false }
    if (path === '/api/whoami') json = { user_id: 5, email: 'reader@example.test', role: state.role || 'member', capabilities: state.capabilities ?? [] }
    if (path === '/api/admin/setup/state') json = { filing_tree_chosen: true }
    if (path === '/api/jd/systems') json = {
      introduced: true, default_system_code: 'S01', results: [{ code: 'S01', name: 'Home', is_default: true }],
    }
    if (path === '/api/stats/') json = state.stats
    if (path === '/api/processing/') {
      if (state.denyPause) return route.fulfill({ status: 403, json: { error: 'Admin only' } })
      json = route.request().postDataJSON()
      state.stats.processing_paused = json.paused
    }
    if (path === '/api/stats/intake') {
      requests.push(url.searchParams.get('system'))
      if (state.unavailable) return route.fulfill({ status: 503, json: { error: 'Offline' } })
      json = { sources: state.sources }
    }
    if (path === '/api/tasks/' && url.searchParams.get('include') === 'approvals') {
      json = { approval_tasks: state.approvals, counts: { approvals_open: state.approvals.length } }
    }
    return route.fulfill({ json })
  })
  return requests
}

const source = (kind, documents, fields) => ({
  source: kind, documents, inbox: 0, with_suggestions: 0, reading: 0, classifying: 0, stopped: 0, encrypted: 0, ...fields,
})

const suggestion = (id, doc, tag) => ({
  id, doc_id: doc, doc_title: `Receipt ${doc}`, approval_name: 'document-change',
  status: 'open', choices: ['apply', 'reject'],
  vars: { field: 'tag', proposed_value: tag, source: 'archive', source_current: true },
})

const job = id => ({ id, kind: 'post-ingest', state: 'dead', doc_id: id, doc_title: `Scan ${id}` })

test('a late refresh does not bring back a dismissed processing issue', async ({ page }) => {
  await archive(page, { role: 'admin', approvals: [], stats: {} })
  const jobs = [job(41), job(42)]
  let reads = 0
  let stale, dismiss
  await page.route('**/api/tasks/**', route => {
    const url = new URL(route.request().url())
    if (url.searchParams.get('include') === 'jobs') {
      if (++reads === 2) { stale = route; return }
      return route.fulfill({ json: { results: reads === 1 ? jobs : [jobs[1]] } })
    }
    if (url.pathname === '/api/tasks/41/dismiss') { dismiss = route; return }
    return route.fallback()
  })
  await page.goto('/#/tasks?tab=issues&system=S01')
  const issues = page.locator('.processing-issue')
  await expect(issues).toHaveCount(2)
  // Dispatch both actions before the loading state replaces the list.
  await issues.first().getByRole('button', { name: 'Dismiss' }).evaluate(button => {
    document.querySelector('.review-toolbar button').click()
    button.click()
  })
  await expect.poll(() => Boolean(stale && dismiss)).toBe(true)
  await dismiss.fulfill({ status: 204 })
  await expect(issues).toHaveText([/Scan 42/])

  const finished = page.waitForEvent('requestfinished', request => request === stale.request())
  await stale.fulfill({ json: { results: jobs } })
  await finished
  await page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))))
  await expect(issues).toHaveText([/Scan 42/])
})

test('keeps dismissed processing issues out of overlapping job actions', async ({ page }) => {
  await archive(page, { role: 'admin', approvals: [], stats: {} })
  let jobs = [job(41), job(42)]
  let retry
  await page.route('**/api/tasks/**', route => {
    const url = new URL(route.request().url())
    if (url.searchParams.get('include') === 'jobs') return route.fulfill({ json: { results: jobs } })
    if (url.pathname === '/api/tasks/42/retry') {
      retry = route
      return
    }
    if (url.pathname === '/api/tasks/41/dismiss') {
      jobs = [job(42)]
      return route.fulfill({ status: 204 })
    }
    return route.fallback()
  })
  await page.goto('/#/tasks?tab=issues&system=S01')
  const issues = page.locator('.processing-issue')
  await issues.filter({ hasText: 'Scan 42' }).getByRole('button', { name: 'Retry' }).click()
  await expect.poll(() => Boolean(retry)).toBe(true)
  await issues.filter({ hasText: 'Scan 41' }).getByRole('button', { name: 'Dismiss' }).click()
  await expect(issues.filter({ hasText: 'Scan 41' })).toHaveCount(0)
  await expect(issues.getByRole('button', { name: 'Retry' })).toBeDisabled()
  jobs = [job(43)]
  await retry.fulfill({ status: 204 })
  await expect(issues).toHaveText([/Scan 43/])
})

test('intake opens grouped review for an imported archive and keeps it on reload', async ({ page }) => {
  const requests = await archive(page, {
    stats: { documents_total: 800, inbox_count: 103, pending_approvals: 3, pending_intelligence: 5 },
    sources: [source('import', 800, { inbox: 103, with_suggestions: 2 })],
    approvals: [suggestion(1, 71, 'Travel'), suggestion(2, 72, 'Travel'), suggestion(3, 72, 'Food')],
  })
  await page.goto(dashboard)
  const status = processing(page)
  await expect(ribbon(page)).toHaveAccessibleName('Document queue')
  await expect(ribbon(page)).toHaveText('')
  expect(requests).toEqual([])
  await ribbon(page).click()
  await expect(status.getByRole('row').filter({ hasText: 'Bulk import' }).getByRole('cell')).toHaveText(['697', '103', '0'])
  await expect(status).toContainText('No documents waiting to be read or classified')
  await expect(status.getByRole('link', { name: 'Open Inbox' })).toHaveCount(0)
  expect(requests).toEqual(['S01'])
  await status.getByRole('link', { name: 'Review changes to 2 documents' }).click()
  await expect(status).toHaveCount(0)
  await expect(page).toHaveURL(/#\/tasks\?group=suggestion&system=S01$/)
  await expect(page.locator('.suggestion-card')).toHaveCount(2)
  await expect(page.locator('.suggestion-card').first().getByRole('link')).toHaveCount(2)
  await page.getByRole('button', { name: 'Tags 3' }).click()
  await page.reload()
  await expect(page.getByRole('button', { name: 'Tags 3' })).toHaveAttribute('aria-pressed', 'true')
  const groups = page.getByRole('heading', { name: 'By suggestion' })
  await expect(groups).toBeVisible()
  if (page.viewportSize().width <= 1050) {
    const documents = page.getByRole('heading', { name: 'By document' })
    expect((await groups.boundingBox()).y).toBeLessThan((await documents.boundingBox()).y)
  }
  await page.getByRole('button', { name: 'Hide suggestion groups' }).click()
  await expect(page).toHaveURL(/#\/tasks\?tab=tags&system=S01$/)
  await expect(groups).toHaveCount(0)
})

test('intake keeps mailbox failures and document issues in one menu', async ({ page }) => {
  const state = {
    capabilities: ['mailboxes'],
    stats: { documents_total: 3, mailbox_errors: 2, processing_attention: true },
    sources: [source('mailbox', 3, { encrypted: 1 })],
  }
  await archive(page, state)
  await page.clock.install()
  await page.goto(dashboard)
  const attention = ribbon(page)
  await expect(attention).toHaveAccessibleName('Mail error')
  await expect(attention).toHaveText('Mail error', { useInnerText: true })
  await expect(page.getByRole('link', { name: /mailboxes need attention/ })).toHaveCount(0)
  await attention.press('Enter')
  const mail = processing(page).getByRole('link', { name: '2 mailboxes need attention' })
  await expect(mail).toHaveAttribute('href', '#/settings?system=S01')
  await expect(processing(page).getByRole('link', { name: 'View locked documents' })).toBeVisible()
  state.stats.processing_reading = 1
  await page.clock.runFor(15_000)
  await expect(attention).toHaveAccessibleName('Processing · 1 left · Mail error')
  await expect(mail).toBeVisible()
  await page.setViewportSize({ width: 890, height: 800 })
  await expect(attention).toHaveText(/1 left\s*Mail error/, { useInnerText: true })
  await expect(page.locator('.topbar-upload')).toBeInViewport({ ratio: 1 })
  state.stats.processing_paused = true
  await page.clock.runFor(5_000)
  await expect(attention).toHaveAccessibleName('Paused · 1 waiting · Mail error')
  state.stats.processing_paused = false
  state.stats.mailbox_errors = state.stats.processing_reading = 0
  await page.clock.runFor(15_000)
  await expect(mail).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expect(attention).toBeFocused()
  await expect(attention).toHaveAccessibleName('Document queue')
  await expect(attention).toHaveText('')
})

test('intake follows job stages across sources and stops fetching on idle stats', async ({ page }) => {
  const state = {
    stats: { documents_total: 7, inbox_count: 4, processing_reading: 1, processing_classifying: 1, dead_jobs: 0 },
    sources: [source('watched_folder', 3, { inbox: 3, reading: 1 }), source('mailbox', 1, { classifying: 1 }),
      source('companion_app', 1, { inbox: 1, stopped: 1 }), source('api', 1, { encrypted: 1 }), source('upload', 1)],
  }
  const requests = await archive(page, state)
  await page.clock.install()
  await page.goto(dashboard)
  const status = processing(page)
  await expect(ribbon(page)).toHaveAccessibleName('Processing · 2 left')
  await ribbon(page).click()
  await expect(status.getByRole('button', { name: 'Pause queue' })).toHaveCount(0)
  await expect(status.getByRole('row').filter({ hasText: 'Watched folder' }).getByRole('cell')).toHaveText(['0', '3', '1'])
  await expect(status.getByRole('row').filter({ hasText: 'Email' }).getByRole('cell')).toHaveText(['1', '0', '1'])
  await expect(status.getByRole('row').filter({ hasText: 'Suchi Companion' })).toContainText('1 stopped')
  await expect(status).toContainText('Ask an administrator')
  await expect(status.getByRole('link', { name: 'Open processing issues' })).toHaveCount(0)
  await expect(status.getByRole('link', { name: 'View queued documents' })).toHaveAttribute('href', '#/documents?q=is%3Aprocessing+version%3Aall&system=S01')
  await expect(status.getByRole('link', { name: 'View locked documents' })).toHaveAttribute('href', '#/documents?q=is%3Aencrypted+version%3Aall&system=S01')
  expect(await status.evaluate(node => node.scrollWidth <= node.clientWidth)).toBe(true)
  state.stats.processing_reading = state.stats.processing_classifying = 0
  state.sources[0].reading = state.sources[1].classifying = state.sources[2].stopped = 0
  await page.clock.runFor(5_000)
  await expect(status).toContainText('No documents waiting to be read or classified')
  await expect(status).not.toContainText('1 stopped')
  await expect(status.getByRole('link', { name: 'View queued documents' })).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expect(status).toHaveCount(0)
  await page.clock.runFor(60_000)
  expect(requests).toEqual(['S01', 'S01'])
  state.stats.pending_approvals = 1 // a workflow decision, not a document suggestion
  await page.reload()
  await ribbon(page).click()
  await expect(status).toContainText('Web upload')
  await expect(status.getByRole('link', { name: 'Review changes', exact: false })).toHaveCount(0)
  await expect(status.getByRole('link', { name: 'Approvals' })).toHaveAttribute('href', '#/tasks?system=S01')
})

test('intake links accepted uploads to durable status without guessing an unavailable job state', async ({ page }) => {
  await archive(page, {
    stats: { documents_total: 1, inbox_count: 1, processing_reading: 1 },
    sources: [source('upload', 1, { inbox: 1, reading: 1 })],
  })
  await page.route('**/api/documents/**', route => route.request().method() === 'POST'
    ? route.fulfill({ json: { id: 41 } })
    : route.fallback())
  await page.route('**/api/tasks/**', route => route.fulfill({ status: 503, json: { error: 'Unavailable' } }))
  await page.goto('/#/upload?system=S01')
  await page.locator('input[type=file]').setInputFiles({ name: 'archive.txt', mimeType: 'text/plain', buffer: Buffer.from('Example') })
  await expect(page.locator('.queue-summary [role=status]')).toHaveText('1 uploaded · 1 status unknown')
  await page.getByRole('button', { name: 'Open document queue' }).click()
  await expect(processing(page)).toContainText('Reading1')
  await expect(page).toHaveURL(/#\/upload\?system=S01$/)
  await page.reload()
  await ribbon(page).click()
  await expect(processing(page)).toContainText('Web upload')
})

test('intake distinguishes first-document processing, unavailable details and a stopped job', async ({ page }) => {
  const state = {
    role: 'admin', stats: { documents_total: 1, inbox_count: 1, processing_reading: 1 },
    sources: [source('upload', 1, { inbox: 1, reading: 1 })],
  }
  await archive(page, state)
  await page.goto(dashboard)
  await expect(page.getByRole('heading', { name: 'Processing your first document' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Finish filing your first document' })).toHaveCount(0)
  state.stats.processing_reading = 0
  state.stats.dead_jobs = 2
  state.stats.processing_attention = true
  state.unavailable = true
  await page.reload()
  const status = processing(page)
  await ribbon(page).click()
  await expect(status.getByRole('alert')).toContainText('Could not load processing details')
  await expect(status.getByRole('link', { name: 'Open processing issues' })).toHaveAttribute('href', '#/tasks?tab=issues&system=S01')
  state.unavailable = false
  state.sources = [source('upload', 1, { inbox: 1, stopped: 1 })]
  await status.getByRole('button', { name: 'Retry' }).click()
  await expect(status).toContainText('1 stopped')
  await expect(status.getByRole('link', { name: 'Open processing issues' })).toHaveAttribute('href', '#/tasks?tab=issues&system=S01')
  await expect(page.getByRole('heading', { name: 'Finish filing your first document' })).toHaveCount(0)
})

test('intake pauses only the selected system, keeps failures actionable and resumes an empty queue', async ({ page }) => {
  const state = {
    role: 'admin', stats: { documents_total: 2, processing_reading: 2 },
    sources: [source('upload', 2, { reading: 2 })], denyPause: true,
  }
  await archive(page, state)
  await page.goto(dashboard)
  await ribbon(page).click()
  const panel = processing(page)
  const pause = panel.getByRole('button', { name: 'Pause queue' })
  await expect(panel).toContainText('Pausing affects everyone in Home.')
  await pause.click()
  await expect(panel.getByRole('alert')).toContainText('Admin only')
  await expect(pause).toBeEnabled()
  state.denyPause = false
  const write = page.waitForRequest(r => r.method() === 'PUT' && r.url().endsWith('/api/processing/?system=S01'))
  await pause.click()
  expect((await write).postDataJSON()).toEqual({ paused: true })
  await expect(panel).toContainText('2 documents waiting')
  await page.keyboard.press('Escape')
  await expect(ribbon(page)).toHaveAccessibleName('Paused · 2 waiting')
  state.stats.processing_reading = 0
  state.sources[0].reading = 0
  await page.reload()
  await ribbon(page).click()
  await panel.getByRole('button', { name: 'Resume queue' }).click()
  await expect(pause).toBeVisible()
  await panel.getByRole('button', { name: 'Close' }).click()
  await expect(ribbon(page)).toHaveAccessibleName('Document queue')
  await expect(ribbon(page)).toHaveText('')
  await page.getByRole('searchbox', { name: 'Search or run a command' }).fill('document queue')
  await page.getByRole('option', { name: 'Document queue' }).click()
  await expect(panel).toContainText('Web upload')
})
