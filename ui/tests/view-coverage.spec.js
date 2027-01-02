// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, test } from '@playwright/test'

async function archive(page) {
  await page.clock.setFixedTime(new Date(2025, 5, 15))
  const requests = []
  await page.route('**/api/**', route => {
    const { pathname, searchParams } = new URL(route.request().url())
    let body = { results: [], count: 0 }
    if (pathname === '/api/demo/mode') body = { enabled: false }
    else if (pathname === '/api/whoami') body = { user_id: 1, email: 'admin@example.test', display_name: 'Admin', role: 'admin', capabilities: [] }
    else if (pathname === '/api/jd/systems') body = { introduced: false, default_system_code: '', results: [] }
    else if (pathname === '/api/admin/setup/state') body = { filing_tree_chosen: true }
    else if (pathname === '/api/saved_views/') body = { results: [
      { id: 1, name: 'Insurance', filter_json: '{"q":"tag:insurance"}' },
      { id: 4, name: 'Bills', filter_json: '{"coverage":{"from":"2025-04","to":"2025-08","basis":"issued"}}' },
      { id: 7, name: 'Statements', owner_id: 2, shared: true, filter_json: '{"coverage":{"from":"2024-02","to":"2025-04","basis":"service"}}' },
      { id: 9, name: 'Rent', filter_json: '{"coverage":{"from":"2025-01","to":"2025-02","basis":"issued"}}' },
    ] }
    else if (pathname.endsWith('/coverage')) {
      const id = Number(pathname.split('/')[3])
      const { year, basis, month, page: number } = Object.fromEntries(searchParams)
      requests.push({ id, year, basis, month })
      if (month) {
        if (month === 'unknown') body = { results: [{ id: 43, title: 'Unsorted statement' }] }
        else if (month === '3' && basis === 'service') body = { results: [{ id: 42, title: 'March statement' }] }
        else if (month === '5' && number === '1') body = { results: [{ id: 45, title: 'May bill' }], has_more: true }
        else if (month === '5' && number === '2') body = { results: [{ id: 46, title: 'May adjustment' }] }
        else return route.fulfill({ status: 400, json: {} })
      } else {
        const months = Array(12).fill(0)
        if (id === 7 || id === 1) months[basis === 'service' ? 2 : 3] = 1
        if (id === 4) months[4] = 2
        if (id === 9) months[0] = months[1] = 1
        const offset = Number(searchParams.get('start_month') || 1) - 1
        body = { months: months.slice(offset).concat(months.slice(0, offset)), unknown: id === 9 ? 0 : 1 }
      }
    }
    return route.fulfill({ json: body })
  })
  return requests
}

test('recurring documents list each view once, then open only that checklist', async ({ page }) => {
  const requests = await archive(page)
  await page.goto('/#/views')
  const recurring = page.getByRole('region', { name: 'Recurring Documents' })
  await expect(recurring.getByText('Check Apr', { exact: true })).toBeVisible()
  await expect(recurring.getByText('Up to date')).toBeVisible()
  await expect(recurring.getByRole('link', { name: /Bills/ }).locator('.strip')).toBeVisible()
  await expect(page.getByText('Bills', { exact: true })).toHaveCount(1)
  await expect(page.getByRole('link', { name: /Insurance/ })).toHaveAttribute('href', '#/documents?q=tag%3Ainsurance')
  expect(requests.some(r => r.id === 1 || r.month)).toBe(false)
  await recurring.getByRole('link', { name: /Bills/ }).click()
  await expect(page.getByRole('heading', { name: '1 month to check' })).toBeVisible()
  await expect(page.getByText('1 of 2 finished months matched.')).toBeVisible()
  await expect(page.getByText(/Insurance|Statements|Rent/)).toHaveCount(0)
  await expect(page.getByRole('combobox')).toHaveCount(1)
  await page.getByRole('button', { name: 'April 2025 No match' }).click()
  await page.getByRole('button', { name: 'Review documents without a month' }).click()
  await expect(page.getByRole('link', { name: 'Unsorted statement' })).toHaveAttribute('href', '#/doc/43')
  await page.getByText('Matched months (1)').click()
  await page.getByRole('button', { name: 'May 2025 2 documents' }).click()
  await expect(page.getByRole('link', { name: 'May bill' })).toBeVisible()
  await page.getByRole('button', { name: 'Next page' }).click()
  await expect(page.getByRole('link', { name: 'May adjustment' })).toBeVisible()
  await page.getByRole('link', { name: 'Back to Views' }).click()
  await expect(page.getByRole('link', { name: /Insurance/ })).toBeVisible()
})

test('trackers keep the saved months and December gaps across New Year', async ({ page }, testInfo) => {
  await archive(page)
  await page.clock.setFixedTime(new Date(2027, 0, 1))
  const results = [
    { id: 10, name: 'Rent', filter_json: '{"coverage":{"from":"2026-11","to":"2027-02","basis":"issued"}}' },
    { id: 11, name: 'Bills', filter_json: '{"coverage":{"from":"2025-03","to":"2027-12","basis":"issued","start_month":4}}' },
    { id: 12, name: 'Renewal', filter_json: '{"coverage":{"from":"2027-03","to":"2027-03","basis":"issued"}}' },
  ]
  await page.route('**/api/saved_views/?*', route => route.fulfill({ json: { results } }))
  await page.route('**/api/saved_views/*/coverage?*', route => {
    const params = new URL(route.request().url()).searchParams
    const months = Array(12).fill(0)
    if (params.get('year') === '2026') months[11 - Number(params.get('start_month'))] = 1
    return route.fulfill({ json: { months, unknown: 0 } })
  })
  await page.goto('/#/views')
  const rent = page.getByRole('link', { name: /Rent/ })
  await expect(rent).toContainText('Nov 2026 – Feb 2027')
  await expect(rent).toContainText('Check Dec')
  await expect(rent.locator('.strip i')).toHaveCount(4)
  await expect(rent.locator('.strip .hit')).toHaveCount(1)
  await expect(rent.locator('.strip .upcoming')).toHaveCount(2)
  const bills = page.getByRole('link', { name: /Bills/ })
  await expect(bills).toContainText('2026 · Issued')
  await expect(bills.locator('.strip .gap')).toHaveCount(11)
  const renewal = page.getByRole('link', { name: /Renewal/ })
  await expect(renewal).toContainText('Mar 2027 · Issued')
  await expect(renewal.locator('.strip .upcoming')).toHaveCount(1)
  await page.locator('.recurring').screenshot({ path: testInfo.outputPath('recurring-new-year.png') })
  await rent.click()
  await expect(page.getByRole('button', { name: 'December 2026 No match' })).toBeVisible()
  await page.goBack()
  await expect(bills.locator('.strip')).toBeVisible()
  await bills.click()
  await expect(page.getByText('Apr 2025 – Mar 2026', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'January 2026 No match' })).toBeVisible()
})

test('long trackers stop at the last saved month or the last finished month', async ({ page }) => {
  await archive(page)
  const results = [
    { id: 2, name: 'Past', filter_json: '{"coverage":{"from":"2020-03","to":"2024-08","basis":"issued"}}' },
    { id: 3, name: 'Ongoing', filter_json: '{"coverage":{"from":"2023-01","to":"2028-12","basis":"issued"}}' },
    { id: 5, name: 'Recent', filter_json: '{"coverage":{"from":"2025-04","to":"2027-12","basis":"issued"}}' },
  ]
  await page.route('**/api/saved_views/?*', route => route.fulfill({ json: { results } }))
  await page.goto('/#/views')
  await expect(page.getByRole('link', { name: /Past/ })).toContainText('Sep 2023 – Aug 2024')
  await expect(page.getByRole('link', { name: /Ongoing/ })).toContainText('Jun 2024 – May 2025')
  const recent = page.getByRole('link', { name: /Recent/ })
  await expect(recent).toContainText('Apr 2025 – Mar 2026')
  await expect(recent.locator('.strip .upcoming')).toHaveCount(10)
})

test('recurring overview adapts to available space without fetching collapsed trackers', async ({ page }) => {
  const requests = await archive(page)
  const results = Array.from({ length: 12 }, (_, i) => ({
    id: 20 + i, name: i ? `Statement ${i + 1}` : 'HDFC Bank Infinia Credit Card Statements',
    filter_json: JSON.stringify({ coverage: { from: i === 1 ? '2025-06' : '2025-04', to: '2025-12', basis: 'issued' } }),
  }))
  await page.route('**/api/saved_views/?*', route => route.fulfill({ json: { results } }))
  await page.setViewportSize({ width: 390, height: 900 })
  await page.goto('/#/views')
  const overview = page.getByRole('region', { name: 'Recurring Documents' })
  const strips = overview.locator('.strip')
  await expect(strips).toHaveCount(3)
  await expect(overview.getByText('Not due yet')).toBeVisible()
  await expect(overview.getByText('Check Apr, May')).toHaveCount(2)
  expect(requests.map(r => r.id).sort()).toEqual([20, 21, 22])
  for (const [width, count] of [[834, 4], [1194, 6], [1512, 8]]) {
    await page.setViewportSize({ width, height: 1050 })
    await expect(strips).toHaveCount(count)
    const rows = await strips.evaluateAll(items => items.map(item => item.getBoundingClientRect().top))
    expect(new Set(rows).size).toBe(2)
  }
  await overview.getByRole('button', { name: 'Show all 12 views' }).click()
  await overview.getByRole('link', { name: /Statement 12/ }).click()
  await expect(page.getByRole('heading', { name: 'Statement 12' })).toBeVisible()
  await page.goBack()
  await overview.getByRole('button', { name: 'Show fewer' }).click()
  await expect(overview.getByRole('link', { name: /Statement 12/ })).toHaveCount(0)
  await expect(overview.getByRole('button', { name: 'Show all 12 views' })).toHaveAttribute('aria-expanded', 'false')
})

test('a shared recurring view on a later page opens from its checklist link', async ({ page }) => {
  await archive(page)
  await page.route('**/api/saved_views/?*', route => {
    const { searchParams } = new URL(route.request().url())
    const first = searchParams.get('page') !== '2'
    return route.fulfill({ json: {
      results: first
        ? [{ id: 1, name: 'Insurance', filter_json: '{}' }]
        : [{ id: 7, name: 'Statements', owner_id: 2, shared: true, filter_json: '{"coverage":{"from":"2025-01","to":"2025-04","basis":"service"}}' }],
      next: first ? '/api/saved_views/?page=2' : null,
    } })
  })
  await page.goto('/#/views?recurring=7&month=3')
  await expect(page.getByRole('heading', { name: 'Statements' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'March statement' })).toHaveAttribute('href', '#/doc/42')
  await expect(page.getByRole('button', { name: /Edit/ })).toHaveCount(0)
})

test('a checklist defaults to the current saved cycle but honors an explicit January link', async ({ page }) => {
  await archive(page)
  const results = [{ id: 7, name: 'Statements', filter_json: '{"coverage":{"from":"2021-04","to":"2027-03","basis":"service"}}' }]
  await page.route('**/api/saved_views/?*', route => route.fulfill({ json: { results } }))
  await page.goto('/#/views?recurring=7')
  await expect(page.getByText('Apr 2025 – Mar 2026', { exact: true })).toBeVisible()
  await page.goto('/#/views?recurring=7&basis=service&year=2025&start_month=1&month=3')
  await expect(page.getByRole('button', { name: 'March 2025 1 document' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'March statement' })).toBeVisible()
})

test('explicit recurring links never substitute a saved year or flag an outside month', async ({ page }) => {
  const requests = await archive(page)
  await page.goto('/#/views?recurring=4&year=2023&start_month=4&basis=issued&month=5')
  await expect(page.getByText('Apr 2023 – Mar 2024')).toBeVisible()
  await expect(page.getByText('Outside saved range')).toBeVisible()
  expect(requests).toEqual([])
  await page.getByRole('button', { name: 'Next year' }).click()
  await expect(page.getByText('Apr 2025 – Mar 2026')).toBeVisible()
  await expect(page.getByRole('button', { name: 'April 2025 No match' })).toBeVisible()

  await page.goto('/#/views?recurring=4&year=2025&start_month=4&basis=issued&month=3')
  await expect(page.getByText('Mar 2026 · Outside saved range')).toBeVisible()
  await expect(page.getByRole('button', { name: /March 2026/ })).toHaveCount(0)
  expect(requests.every(r => r.year === '2025' && !r.month)).toBe(true)

  await page.clock.setFixedTime(new Date(2028, 5, 15))
  await page.goto('/#/views?recurring=4')
  await expect(page.getByRole('button', { name: 'April 2025 No match' })).toBeVisible()
})

test('mobile comparison keeps labels and pending choices when filtering existing counts', async ({ page }) => {
  const requests = await archive(page)
  await page.setViewportSize({ width: 390, height: 900 })
  await page.goto('/#/views?recurring=all')
  await expect(page.getByText('Year starts in', { exact: true })).toBeVisible()
  await expect(page.getByText('Date basis', { exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: /Rent · January/ })).toBeVisible()
  await page.getByText('Choose views').click()
  const bills = page.getByRole('checkbox', { name: 'Bills' })
  await bills.uncheck()
  requests.length = 0
  await page.getByLabel('Only views with gaps').check()
  await expect(page.getByRole('link', { name: /Rent · January/ })).toHaveCount(0)
  await expect(bills).toBeVisible()
  await expect(bills).not.toBeChecked()
  await expect(page).not.toHaveURL(/start_month=/)
  expect(requests).toEqual([])
})

test('recurring comparison bookmarks selected views and drills into the following March', async ({ page }) => {
  const requests = await archive(page)
  await page.goto('/#/views?recurring=all')
  await page.getByText('Choose views').click()
  await page.getByRole('button', { name: 'Clear selection' }).click()
  await expect(page.getByRole('button', { name: 'Compare selected (0)' })).toBeDisabled()
  await page.getByRole('checkbox', { name: 'Statements' }).check()
  await page.getByRole('checkbox', { name: 'Rent' }).check()
  await page.getByRole('button', { name: 'Compare selected (2)' }).click()
  await page.getByLabel('Year', { exact: true }).fill('2024')
  await page.getByLabel('Year starts in').selectOption('4')
  await expect(page.getByText('Apr 2024 – Mar 2025', { exact: true })).toBeVisible()
  requests.length = 0
  await page.reload()
  await page.getByRole('link', { name: 'Statements · March · 1 document' }).click()
  await expect(page.getByRole('button', { name: 'March 2025 1 document' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'March statement' })).toBeVisible()
  await page.getByRole('link', { name: 'Compare selected (2)' }).click()
  await expect(page.getByRole('link', { name: /Rent · January/ })).toBeVisible()
  expect(new Set(requests.map(r => r.id))).toEqual(new Set([7, 9]))
  await page.getByText('Choose views').click()
  await page.getByRole('button', { name: 'Select all' }).click()
  await page.getByRole('button', { name: 'Compare selected (3)' }).click()
  await expect(page.getByRole('heading', { name: 'Compare all' })).toBeVisible()
})

test('recurring comparison never substitutes other views for unavailable selections', async ({ page }) => {
  const requests = await archive(page)
  await page.goto('/#/views?recurring=all&ids=1,999')
  await expect(page.getByText(/None of the selected views/)).toBeVisible()
  expect(requests).toEqual([])
})

test('compare recurring documents respects saved bases, finished months and back navigation', async ({ page }) => {
  await archive(page)
  await page.goto('/#/views?recurring=all')
  await expect(page.getByRole('link', { name: 'Statements · March · 1 document' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Bills · May · 2 documents' })).toBeVisible()
  await expect(page.getByRole('link', { name: /Bills · (March|June|July|September)/ })).toHaveCount(0)
  await expect(page.getByText('Insurance')).toHaveCount(0)
  await expect(page.getByRole('link', { name: /Rent · January/ })).toBeVisible()
  await page.getByLabel('Only views with gaps').check()
  await expect(page.getByRole('link', { name: /Rent/ })).toHaveCount(0)
  await page.getByRole('link', { name: 'Statements · March · 1 document' }).click()
  await expect(page.getByRole('link', { name: 'March statement' })).toHaveAttribute('href', '#/doc/42')
  await expect(page.getByRole('button', { name: /Edit/ })).toHaveCount(0)
  await page.getByLabel('Date basis').selectOption('issued')
  await expect(page.getByRole('button', { name: 'March 2025 No match' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'March statement' })).toHaveCount(0)
  await page.getByRole('link', { name: 'Compare all' }).click()
  await expect(page.getByLabel('Only views with gaps')).toBeChecked()
  await expect(page.getByLabel('Date basis')).toHaveValue('saved')
  await page.getByLabel('Date basis').selectOption('issued')
  await page.getByRole('button', { name: 'Previous year' }).click()
  await expect(page.getByRole('link', { name: /Bills/ })).toHaveCount(0)
  await page.getByRole('link', { name: 'Statements · March · No match' }).click()
  await expect(page.getByText(/No documents matched this month/)).toBeVisible()
  await page.goBack()
  await expect(page.getByLabel('Year', { exact: true })).toHaveValue('2024')
  await expect(page.getByLabel('Date basis')).toHaveValue('issued')
  expect(await page.locator('.matrix').evaluate(node => node.scrollWidth <= node.clientWidth)).toBe(true)
})

test('recurring checks keep one-time filters separate and never substitute another view', async ({ page }) => {
  const requests = await archive(page)
  await page.goto('/#/views?recurring=999')
  await expect(page.getByText('This view is no longer available.')).toBeVisible()
  expect(requests).toEqual([])
  await page.getByRole('link', { name: 'Back to Views' }).click()
  await page.getByRole('button', { name: 'Check months for Insurance' }).click()
  await page.getByLabel('Year', { exact: true }).fill('2024')
  await page.getByLabel('Date basis').selectOption('service')
  await page.getByText('Matched months (1)').click()
  await page.getByRole('button', { name: 'March 2024 1 document' }).click()
  await expect(page.getByRole('link', { name: 'March statement' })).toBeVisible()
  expect(requests.at(-1)).toEqual({ id: 1, year: '2024', basis: 'service', month: '3' })
  await page.getByLabel('Year', { exact: true }).fill('2026')
  await expect(page.getByText('No finished months in range')).toBeVisible()
  await expect(page.getByRole('link', { name: 'March statement' })).toHaveCount(0)
})

test('recurring documents on tablets open in a sheet; one failed row can retry', async ({ page }) => {
  await page.setViewportSize({ width: 834, height: 1112 })
  await archive(page)
  await page.route('**/api/saved_views/4/coverage?*', route => route.fulfill({ status: 500, json: {} }), { times: 1 })
  await page.goto('/#/views?recurring=all')
  const sheet = page.getByRole('dialog', { name: 'Recurring Documents' })
  await expect(sheet.getByRole('link', { name: /Rent · February/ })).toBeVisible()
  await sheet.getByRole('button', { name: 'Retry' }).click()
  await sheet.getByRole('link', { name: 'Bills · April · No match' }).click()
  await expect(sheet.getByText(/No documents matched this month/)).toBeVisible()
  await sheet.getByRole('link', { name: 'Compare all' }).click()
  await expect(sheet.getByRole('heading', { name: 'Compare all' })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(sheet).toBeHidden()
  await expect(page.getByRole('link', { name: /Bills/ })).toBeVisible()
})
