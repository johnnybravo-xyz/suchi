// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, test } from '@playwright/test'

test('monthly coverage switches saved views and date basis without carrying over matches', async ({ page }) => {
  const requests = []
  await page.route('**/api/**', route => {
    const { pathname, searchParams } = new URL(route.request().url())
    let body = { results: [], count: 0 }
    if (pathname === '/api/demo/mode') body = { enabled: false }
    else if (pathname === '/api/whoami') body = { user_id: 1, email: 'admin@example.test', display_name: 'Admin', role: 'admin', capabilities: [] }
    else if (pathname === '/api/jd/systems') body = { introduced: false, default_system_code: '', results: [] }
    else if (pathname === '/api/admin/setup/state') body = { filing_tree_chosen: true }
    else if (pathname === '/api/saved_views/') body = { results: [
      { id: 4, name: 'Bills', filter_json: '{}' },
      { id: 7, name: 'Statements', owner_id: 2, shared: true, filter_json: '{"document_ids":[42,43]}' },
    ] }
    else if (pathname.endsWith('/coverage')) {
      requests.push(pathname)
      const statements = pathname === '/api/saved_views/7/coverage' && searchParams.get('year') === '2024'
      const service = searchParams.get('basis') === 'service'
      const month = searchParams.get('month')
      if (month) {
        if (!statements || !service) return route.fulfill({ status: 400, json: {} })
        body = { results: month === '3' ? [{ id: 42, title: 'March statement' }] : month === 'unknown' ? [{ id: 43, title: 'Unsorted statement' }] : [], has_more: false }
      } else {
        body = { months: Array(12).fill(0), unknown: statements ? 1 : 0 }
        if (statements) body.months[service ? 2 : 3] = 1
      }
    }
    return route.fulfill({ json: body })
  })
  await page.goto('/#/views')
  const toggle = page.getByRole('button', { name: 'Monthly coverage' })
  await expect(toggle).toBeVisible()
  expect(requests).toEqual([])
  await toggle.click()
  const panel = page.getByRole('region', { name: 'Monthly coverage' })
  await panel.getByLabel('Saved view').selectOption({ label: 'Statements' })
  await panel.getByLabel('Year').fill('2024')
  await expect(panel.getByRole('button', { name: 'Apr 1' })).toBeEnabled()
  await panel.getByLabel('Date basis').selectOption('service')
  await expect(panel.getByRole('button', { name: 'Apr 0' })).toBeDisabled()
  await panel.getByRole('button', { name: 'Mar 1' }).click()
  await expect(panel.getByRole('link', { name: 'March statement' })).toHaveAttribute('href', '#/doc/42')
  await panel.getByRole('button', { name: 'Unknown month: 1' }).click()
  await expect(panel.getByRole('link', { name: 'Unsorted statement' })).toHaveAttribute('href', '#/doc/43')
  expect(await panel.evaluate(node => node.scrollWidth <= node.clientWidth)).toBe(true)
  await panel.getByLabel('Saved view').selectOption({ label: 'Bills' })
  await expect(panel.getByRole('button', { name: 'Unknown month: 0' })).toBeDisabled()
  await expect(panel.getByRole('link')).toHaveCount(0)
  await toggle.click()
  await expect(panel).toBeHidden()
})
