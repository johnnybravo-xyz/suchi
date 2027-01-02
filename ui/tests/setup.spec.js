import { readdirSync } from 'node:fs'
import { expect, test } from '@playwright/test'

test('shows password-unlocked status in lists, grids and detail', async ({ page }) => {
  await mockAPI(page, {
    documents: [
      { id: 42, title: 'Unlocked statement', encryption_state: 'decrypted' },
      { id: 43, title: 'Ordinary document' },
      { id: 44, title: 'Locked document', encryption_state: 'encrypted' },
    ],
    documentDetails: { 42: { document: { encryption_state: 'decrypted' } } },
  })
  await page.goto('/#/documents')
  const status = page.getByRole('img', { name: 'Password unlocked', exact: true })
  await expect(status).toHaveCount(1)
  await expect(status).toHaveAttribute('title', /original remains password-protected/)
  await page.getByRole('button', { name: 'Grid', exact: true }).click()
  await expect(status).toHaveCount(1)
  await page.getByRole('link').filter({ hasText: 'Unlocked statement' }).click()
  await expect(status).toBeVisible()
  await expect(page.getByText('Password unlocked', { exact: true })).toBeVisible()
})

test('grid thumbnail size changes density without losing selections or reloading results', async ({ page }, testInfo) => {
  const apiRequests = []
  const documents = Array.from({ length: 12 }, (_, i) => ({ id: i + 1, title: `Receipt ${i + 1}`, thumb_sha: 'preview' }))
  await mockAPI(page, { apiRequests, documents, thumbnailFailures: [] })
  await page.goto('/#/documents?q=receipt')
  const size = page.getByRole('combobox', { name: 'Thumbnail size' })
  const selected = page.getByLabel('Select Receipt 1', { exact: true })
  await selected.check()
  await expect(size).toHaveCount(0)
  const grid = page.getByRole('button', { name: 'Grid', exact: true })
  await grid.click()
  const width = async () => (await page.locator('.gthumb').first().boundingBox()).width
  const medium = await width()
  const listReads = () => apiRequests.filter(r => r.path === '/api/documents/').length
  const reads = listReads()
  await size.selectOption('small')
  expect(await width()).toBeLessThan(medium)
  await size.selectOption('large')
  expect(await width()).toBeGreaterThan(medium)
  await expect(selected).toBeChecked()
  expect(listReads()).toBe(reads)
  await page.getByRole('button', { name: 'List', exact: true }).click()
  await expect(size).toHaveCount(0)
  await page.reload()
  await grid.click()
  await expect(size).toHaveValue('large')
  await size.selectOption('medium')
  expect(await width()).toBe(medium)

  await page.setViewportSize({ width: testInfo.project.name === 'mobile' ? 320 : 900, height: 740 })
  const options = page.getByRole('group', { name: 'Document options' })
  expect(await options.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  expect(await size.evaluate(el => el.parentElement.scrollWidth <= el.parentElement.clientWidth)).toBe(true)
})

test('grid keeps long titles and Vision review labels readable at every thumbnail size', async ({ page }, testInfo) => {
  const title = 'Quarterly statement for the international investment portfolio'
  await mockAPI(page, { documents: [{ id: 61, title, ocr_review_id: 7, archive_serial_number: 1234 }] })
  await page.setViewportSize({ width: testInfo.project.name === 'mobile' ? 320 : 900, height: 740 })
  await page.goto('/#/documents')
  await page.getByRole('button', { name: 'Grid', exact: true }).click()
  const link = page.getByRole('link', { name: title, exact: true })
  await expect(link).toHaveAccessibleDescription('Review Vision OCR')
  for (const size of ['medium', 'small', 'large']) {
    await page.getByRole('combobox', { name: 'Thumbnail size' }).selectOption(size)
    await expect(link.getByText(title)).toBeVisible()
    const review = link.getByText('Review Vision OCR')
    await expect(review).toBeVisible()
    expect(await review.evaluate(el => {
      const chip = el.getBoundingClientRect()
      const card = el.closest('article').getBoundingClientRect()
      return el.scrollWidth <= el.clientWidth && chip.right <= card.right && chip.bottom <= card.bottom
    }), size).toBe(true)
  }
})

test('keeps the document refresh control aligned without duplicating Trash navigation', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/documents')
  const toolbar = page.locator('.document-toolbar')
  await expect(toolbar.getByRole('link', { name: 'Open trash' })).toHaveCount(0)
  const refresh = await toolbar.getByRole('button', { name: 'Refresh documents' }).boundingBox()
  const viewToggle = await toolbar.locator('.seg').filter({ hasText: 'List' }).boundingBox()
  expect(Math.abs(refresh.height - viewToggle.height)).toBeLessThanOrEqual(1)
})

test('completes local sign-in with an authenticator or recovery code', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  let signedIn = false
  const attempts = []
  await page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path === '/api/whoami') {
      return signedIn
        ? route.fulfill({ json: {
          kind: 'user', user_id: 1, email: 'admin@example.test', display_name: 'Admin',
          role: 'admin', authn_by: 'local-auth', email_change_mode: 'password', capabilities: [],
        } })
        : route.fulfill({ status: 401, json: { code: 'unauthorized', error: 'auth required' } })
    }
    if (path !== '/api/login') return route.fallback()
    const body = request.postDataJSON()
    attempts.push(body)
    if (!body.two_factor_code) {
      return route.fulfill({ status: 401, json: { code: 'two_factor_required' } })
    }
    if (body.two_factor_code === '111111') {
      return route.fulfill({ status: 429, headers: { 'Retry-After': '120' }, json: { code: 'too_many_attempts' } })
    }
    if (body.two_factor_code !== '654321') {
      return route.fulfill({ status: 401, json: { code: 'invalid_credentials' } })
    }
    signedIn = true
    return route.fulfill({ json: { ok: true } })
  })

  await page.goto('/#/dashboard')
  await page.getByLabel('Email', { exact: true }).fill('admin@example.test')
  await page.getByLabel('Password', { exact: true }).fill('correct-password')
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  const factor = page.getByLabel('Authenticator or recovery code', { exact: true })
  await expect(factor).toBeFocused()

  await page.getByLabel('Email', { exact: true }).fill('other@example.test')
  await expect(page.getByLabel('Password', { exact: true })).toHaveValue('')
  await expect(factor).toHaveCount(0)

  await page.getByLabel('Email', { exact: true }).fill('admin@example.test')
  await page.getByLabel('Password', { exact: true }).fill('correct-password')
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  // Six digits submit on their own.
  await factor.fill('000000')
  await expect(page.getByText('The authenticator or recovery code did not match.', { exact: true })).toBeVisible()
  await expect(factor).toHaveValue('')
  await factor.fill('111111')
  await expect(page.getByText('Too many incorrect codes. Try again in 2 minutes.', { exact: true })).toBeVisible()
  await factor.fill('654321')
  await expect(page.getByRole('heading', { name: 'Dashboard', exact: true })).toBeVisible()

  expect(attempts).toEqual([
    { email: 'admin@example.test', password: 'correct-password' },
    { email: 'admin@example.test', password: 'correct-password' },
    { email: 'admin@example.test', password: 'correct-password', two_factor_code: '000000' },
    { email: 'admin@example.test', password: 'correct-password', two_factor_code: '111111' },
    { email: 'admin@example.test', password: 'correct-password', two_factor_code: '654321' },
  ])
})

test('failed sign-out hides the archive and offers a retry instead of claiming success', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  let attempts = 0
  await page.route('**/api/logout', route => route.fulfill({ status: ++attempts === 1 ? 503 : 204 }))
  await page.goto('/#/dashboard')
  await expect(page.getByRole('heading', { name: 'Dashboard', exact: true })).toBeVisible()
  const navigation = page.getByRole('button', { name: 'Open navigation', exact: true })
  if (await navigation.isVisible()) await navigation.click()
  await page.getByRole('button', { name: 'Sign out', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText('Your session may still be active')
  await expect(page.locator('.shell')).toHaveCount(0)
  const signIn = page.getByRole('button', { name: 'Sign in', exact: true })
  await expect(signIn).toHaveCount(0)
  await page.getByRole('button', { name: 'Retry' }).click()
  await expect(signIn).toBeVisible()
  expect(attempts).toBe(2)
})

test('clears account data and rejects late reads after signing in as another user', async ({ page }) => {
  await mockAPI(page, {
    documentsCount: 731,

    filingTreeChosen: true,
    jdCategories: [{ id: 4, code: 11, name: 'Private estate plan', area_code: 10, area_name: 'Private affairs', system: false }],
  })
  let actor = 1
  let oldRead
  let oldIdentity
  let identityReads = 0
  await page.route('**/api/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/logout') {
      actor = 0
      return route.fulfill({ status: 204 })
    }
    if (path === '/api/login') {
      actor = 2
      return route.fulfill({ json: { ok: true } })
    }
    if (path === '/api/whoami') {
      if (actor === 1 && ++identityReads > 1) {
        oldIdentity = route
        return
      }
      return route.fulfill({ json: { user_id: actor, email: 'second@example.test', display_name: 'Second user', role: 'member', capabilities: [] } })
    }
    if (path === '/api/documents/' && actor === 1) {
      oldRead = route
      return
    }
    if (actor === 2 && ['/api/documents/', '/api/jd/categories/', '/api/stats/'].includes(path)) {
      return route.fulfill({ status: 503, json: { error: path === '/api/documents/' ? 'Second account documents unavailable' : 'Second account metadata unavailable' } })
    }
    return route.fallback()
  })
  await page.goto('/#/dashboard')
  await expect(page.getByText('Private affairs', { exact: true })).toHaveCount(1)
  await expect(page.getByText('731', { exact: true })).toBeVisible()
  await expect.poll(() => !!oldRead).toBe(true)
  const navigation = page.getByRole('button', { name: 'Open navigation', exact: true })
  if (await navigation.isVisible()) await navigation.click()
  await page.getByRole('link', { name: 'Profile & settings', exact: true }).click()
  await page.getByLabel('Display name', { exact: true }).fill('Profile edit')
  await page.getByRole('button', { name: 'Save profile', exact: true }).click()
  await expect.poll(() => !!oldIdentity).toBe(true)
  if (await navigation.isVisible()) await navigation.click()
  await page.getByRole('button', { name: 'Sign out', exact: true }).click()
  const loginForm = page.locator('form').filter({ has: page.getByRole('button', { name: 'Sign in', exact: true }) })
  await loginForm.getByLabel('Email', { exact: true }).fill('second@example.test')
  await loginForm.getByLabel('Password', { exact: true }).fill('test-password')
  await loginForm.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.getByText('Second account documents unavailable', { exact: true })).toBeVisible()
  const finished = page.waitForEvent('requestfinished', request => request === oldRead.request())
  await oldRead.fulfill({ json: { count: 1, results: [{ id: 41, title: 'First account confidential title', created_at: 1780000000 }] } })
  await finished
  const identityFinished = page.waitForEvent('requestfinished', request => request === oldIdentity.request())
  await oldIdentity.fulfill({ json: { user_id: 1, email: 'first@example.test', display_name: 'First user', role: 'admin' } })
  await identityFinished
  await page.waitForTimeout(50)
  await expect(page.getByText('First user', { exact: true })).toHaveCount(0)
  await expect(page.getByText('First account confidential title', { exact: true })).toHaveCount(0)
  await expect(page.getByText('Private affairs', { exact: true })).toHaveCount(0)
  await expect(page.getByText('731', { exact: true })).toHaveCount(0)
  await expect(page.getByText('Second account documents unavailable', { exact: true })).toBeVisible()
})

for (const switchAccount of [false, true]) {
  test(`demo upgrade ${switchAccount ? 'cannot restore a signed-out session' : 'retries the original visitor upload'}`, async ({ page }) => {
    await mockAPI(page, { demoMode: true, demoSession: 'anon' })
    await page.addInitScript(() => {
      sessionStorage.setItem('suchi.demo.landed', '1')
    })
    let signedIn = false
    let upgrade
    const uploadCredentials = []
    await page.route('**/api/**', async route => {
      const request = route.request()
      const path = new URL(request.url()).pathname
      if (path === '/api/logout') return route.fulfill({ status: 204 })
      if (path === '/api/login') {
        signedIn = true
        return route.fulfill({ json: { ok: true } })
      }
      if (path === '/api/whoami' && signedIn) {
        return route.fulfill({ json: { user_id: 2, email: 'second@example.test', role: 'member', capabilities: [] } })
      }
      if (path === '/api/documents/' && request.method() === 'POST') {
        uploadCredentials.push(request.headers()['authorization'] || request.headers()['x-suchi-demo-token'] || 'cookie')
        if (uploadCredentials.length === 1) {
          return route.fulfill({ status: 403, json: { code: 'demo_upgrade_required' } })
        }
        return route.fulfill({ json: { id: 41, deduplicated: true } })
      }
      if (path === '/api/demo/session/upgrade') {
        upgrade = route
        return
      }
      return route.fallback()
    })
    await page.goto('/#/upload')
    await page.locator('input[type=file]').setInputFiles({
      name: 'first.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-test-one'),
    })
    await expect.poll(() => !!upgrade).toBe(true)
    if (switchAccount) {
      const navigation = page.getByRole('button', { name: 'Open navigation', exact: true })
      if (await navigation.isVisible()) await navigation.click()
      await page.getByRole('button', { name: 'Sign out', exact: true }).click()
      await page.getByLabel('Email', { exact: true }).fill('second@example.test')
      await page.getByLabel('Password', { exact: true }).fill('test-password')
      await page.getByRole('button', { name: 'Sign in', exact: true }).click()
      await expect(page.getByRole('heading', { name: 'Dashboard', exact: true })).toBeVisible()
    }
    await upgrade.fulfill({ json: { kind: 'scratch' } })
    if (switchAccount) {
      await page.waitForTimeout(50)
      expect(await page.evaluate(() => localStorage.getItem('suchi.token'))).toBeNull()
      expect(uploadCredentials).toEqual(['cookie'])
      await expect(page.getByRole('heading', { name: 'Dashboard', exact: true })).toBeVisible()
    } else {
      await expect(page.getByText(/^Already in the archive/)).toBeVisible()
      expect(uploadCredentials).toEqual(['cookie', 'cookie'])
      expect(await page.evaluate(() => localStorage.getItem('suchi.token'))).toBeNull()
    }
  })
}

test('uploads a dropped file once on the upload page and refreshes the document list', async ({ page }) => {
  const options = { filingTreeChosen: true, documents: [] }
  await mockAPI(page, options)
  let uploads = 0
  await page.route('**/api/documents/', async route => {
    if (route.request().method() !== 'POST') return route.fallback()
    uploads++
    options.documents = [{ id: 41, title: 'Dropped receipt.pdf', created_at: 1780000000 }]
    return route.fulfill({ json: { id: 41, deduplicated: true } })
  })
  await page.goto('/#/documents')
  await expect(page.getByText('No documents match.', { exact: true })).toBeVisible()
  await page.evaluate(() => {
    const transfer = new DataTransfer()
    transfer.items.add(new File(['%PDF-test-one'], 'receipt.pdf', { type: 'application/pdf' }))
    window.dispatchEvent(new DragEvent('dragenter', { dataTransfer: transfer, bubbles: true, cancelable: true }))
    window.dispatchEvent(new DragEvent('drop', { dataTransfer: transfer, bubbles: true, cancelable: true }))
  })
  await expect(page).toHaveURL(/#\/upload$/)
  await expect(page.getByText(/^Already in the archive/)).toBeVisible()
  await expect(page.locator('.dropveil')).toHaveCount(0)
  await page.goto('/#/documents')
  await expect(page.getByRole('link', { name: /Dropped receipt.pdf/ })).toBeVisible()
  expect(uploads).toBe(1)
})

for (const input of ['drop', 'picker']) {
  test('stops queued ' + input + ' uploads when the account changes', async ({ page }) => {
    await mockAPI(page, { filingTreeChosen: true })
    let actor = 1
    let firstUpload
    const uploadActors = []
    await page.route('**/api/**', async route => {
      const path = new URL(route.request().url()).pathname
      if (path === '/api/logout') {
        actor = 0
        return route.fulfill({ status: 204 })
      }
      if (path === '/api/login') {
        actor = 2
        return route.fulfill({ json: { ok: true } })
      }
      if (path === '/api/whoami') {
        return route.fulfill({ json: { user_id: actor, email: 'second@example.test', display_name: 'Second user', role: 'member', capabilities: [] } })
      }
      if (path === '/api/documents/' && route.request().method() === 'POST') {
        uploadActors.push(actor)
        if (!firstUpload) {
          firstUpload = route
          return
        }
        return route.fulfill({ json: { id: 42, deduplicated: true } })
      }
      return route.fallback()
    })
    await page.goto(input === 'picker' ? '/#/upload' : '/#/dashboard')
    if (input === 'picker') {
      await page.locator('input[type=file]').setInputFiles([
        { name: 'first.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-test-one') },
        { name: 'second.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-test-two') },
      ])
    } else {
      await expect(page.getByRole('heading', { name: 'Dashboard', exact: true })).toBeVisible()
      await page.evaluate(() => {
        const transfer = new DataTransfer()
        transfer.items.add(new File(['%PDF-test-one'], 'first.pdf', { type: 'application/pdf' }))
        transfer.items.add(new File(['%PDF-test-two'], 'second.pdf', { type: 'application/pdf' }))
        window.dispatchEvent(new DragEvent('drop', { dataTransfer: transfer }))
      })
    }
    await expect.poll(() => !!firstUpload).toBe(true)
    const navigation = page.getByRole('button', { name: 'Open navigation', exact: true })
    if (await navigation.isVisible()) await navigation.click()
    await page.getByRole('button', { name: 'Sign out', exact: true }).click()
    await page.getByLabel('Email', { exact: true }).fill('second@example.test')
    await page.getByLabel('Password', { exact: true }).fill('test-password')
    await page.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Dashboard', exact: true })).toBeVisible()
    const finished = page.waitForEvent('requestfinished', request => request === firstUpload.request())
    await firstUpload.fulfill({ json: { id: 41, deduplicated: true } })
    await finished
    await page.waitForTimeout(50)
    expect(uploadActors).toEqual([1])
  })
}


const presets = [
  { id: 'solo', name: 'Solo', description: 'One person', set_ids: ['life-admin', 'finance', 'health', 'home'], areas: [{ code: 10, name: 'Life admin', category_count: 2, categories: [{ code: 11, name: 'Identity' }, { code: 14, name: 'Education & memberships' }] }] },
  { id: 'household', name: 'Household', description: 'A family', set_ids: ['family-admin', 'finance', 'health', 'home'], areas: [{ code: 10, name: 'Family admin', category_count: 2, categories: [{ code: 11, name: 'Family IDs' }, { code: 14, name: 'Memberships' }] }] },
  { id: 'freelance', name: 'Freelance', description: 'Client work', set_ids: ['clients', 'projects', 'business-finance', 'compliance', 'portfolio-marketing'], areas: [] },
  { id: 'smb_billing', name: 'Small business', description: 'Billing', set_ids: ['customers', 'vendors', 'finance-payroll', 'compliance', 'portfolio-marketing'], areas: [] },
  { id: 'blank', name: 'Blank', description: 'Build your own', blank: true, set_ids: [], areas: [] },
]

const filingSetCatalog = {
  max_sets: 5,
  sets: [
    { id: 'life-admin', name: 'Life admin', description: 'Identity, insurance, vehicles, education, and memberships', lane: 10, categories: [{ code: 11, name: 'Identity' }, { code: 14, name: 'Education & memberships' }] },
    { id: 'finance', name: 'Money', description: 'Investments, tax, credit, and receipts', lane: 20, categories: [{ code: 22, name: 'Investments' }] },
    { id: 'health', name: 'Health', description: 'Medical records', lane: 30, categories: [{ code: 31, name: 'Medical records' }] },
    { id: 'home', name: 'Home', description: 'Utilities, housing, and warranties', lane: 50, categories: [{ code: 51, name: 'Utilities' }, { code: 52, name: 'Housing' }] },
  ],
  recipes: Object.fromEntries(presets.map(preset => [preset.id, preset.set_ids])),
}

const taxonomyContent = `format = "suchi-taxonomy/v1"
id = "personal-records"
version = 2
name = "Personal records"
market = "global"
language = "en"
story = "Keep identity paperwork together."
[[areas]]
code = 10
name = "Life admin"
[[areas.categories]]
code = 11
name = "Identity"
description = "Passports and identity cards."
`

const taxonomyHumlContent = `format: "suchi-taxonomy/v1"
id: "personal-records"
version: 1
name: "Personal records"
market: "global"
language: "en"
story: "Keep identity paperwork together."
areas: []
`

function taxonomyPreview(overrides = {}) {
  return {
    format: 'suchi-taxonomy/v1', preset_id: 'personal-records', preset_version: 2,
    name: 'Personal records', story: 'Keep identity paperwork together.',
    content_sha256: 'a'.repeat(64), state_hash: 'preview-state',
    mode: 'merge', areas_incoming: 1, categories_incoming: 1,
    categories_to_add: [11], collisions: [],
    user_areas: [{ code: 10, name: 'Life admin', categories: [{ code: 11, name: 'Identity', description: 'Passports and identity cards.' }] }],
    generated_areas: [{ code: 40, name: 'System', categories: [{ code: 49, name: 'Inbox' }] }],
    applied: false, index_refresh_pending: false,
    ...overrides,
  }
}

function presetChangePreview(payload, overrides = {}) {
  const preset = presets.find(candidate => candidate.id === payload.preset_id)
  const setIDs = payload.set_ids ?? preset?.set_ids ?? []
  const areas = payload.set_ids
    ? filingSetCatalog.sets.filter(set => setIDs.includes(set.id)).map(set => ({ code: set.lane, name: set.name, categories: set.categories }))
    : (preset?.areas || []).map(area => ({ code: area.code, name: area.name, categories: area.categories }))
  const collisions = (overrides.collisions || []).map(collision => ({
    ...collision,
    resolved: collision.resolved || !!payload.replacements?.[collision.code] ||
      Object.prototype.hasOwnProperty.call(payload.remaps || {}, collision.code),
    replace: collision.replace || !!payload.replacements?.[collision.code],
  }))
  return taxonomyPreview({
    ...overrides,
    preset_id: preset?.id || 'composed-v1-test',
    name: preset?.name || 'Custom filing tree',
    story: preset?.description || 'A filing tree composed from focused sets.',
    set_ids: setIDs,
    current_set_ids: overrides.current_set_ids || [],
    user_areas: areas,
    collisions,
  })
}

async function openTaxonomyImport(page) {
  await page.goto('/#/settings?tab=archive&section=filing-tree')
  await page.getByRole('button', { name: 'Import or export' }).click()
  await page.getByRole('button', { name: 'Import file' }).click()
  return page.getByRole('region', { name: 'Import taxonomy', exact: true })
}

test('taxonomy import previews a named tree and refreshes setup and sidebar after apply', async ({ page }) => {
  const requests = []
  await mockAPI(page, {
    jdCategoriesAfterPreset: [
      { id: 11, code: 11, name: 'Identity', area_code: 10, area_name: 'Life admin' },
      { id: 49, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true },
    ],
    taxonomyImport: async payload => {
      requests.push(payload)
      return taxonomyPreview({ applied: payload.apply, index_refresh_pending: payload.apply })
    },
  })
  const importer = await openTaxonomyImport(page)
  await expect(importer.getByRole('button', { name: 'Choose taxonomy file', exact: true })).toBeVisible()
  await importer.locator('input[type=file]').setInputFiles({
    name: 'personal.toml', mimeType: 'text/plain', buffer: Buffer.from(taxonomyContent),
  })
  await expect(importer.getByRole('combobox', { name: 'File format', exact: true })).toHaveValue('toml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(importer.getByRole('heading', { name: /Personal records.*version 2/ })).toBeVisible()
  await expect(importer.getByText('Passports and identity cards.')).toBeVisible()
  await expect(importer.getByText('00–09 System index', { exact: true })).toBeVisible()
  await expect(importer.getByText('49 Inbox', { exact: true })).toBeVisible()
  await expect(page.locator('.setup-reminder-settings')).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  await importer.getByRole('button', { name: 'Apply import', exact: true }).click()
  await expect(page.locator('.setup-reminder-settings')).toHaveCount(0)
  expect(requests[0]).toMatchObject({ content: taxonomyContent, format: 'toml', apply: false, remaps: {} })
  expect(requests[1]).toMatchObject({ expected_state_hash: 'preview-state', apply: true, format: 'toml' })
  await page.goto('/#/dashboard')
  if ((page.viewportSize()?.width || 0) <= 860) await page.getByRole('button', { name: 'Open navigation' }).click()
  await page.locator('.area-toggle').filter({ hasText: 'Life admin' }).click()
  await expect(page.getByRole('link', { name: '11 Identity', exact: true })).toBeVisible()
})

test('taxonomy import detects pasted formats and never applies invalid input', async ({ page }) => {
  const requests = []
  await mockAPI(page, {
    taxonomyImport: async (payload, route) => {
      requests.push(payload)
      await route.fulfill({ status: 400, json: { code: 'invalid_taxonomy', error: 'areas[0].code: area 40 is reserved' } })
    },
  })
  const importer = await openTaxonomyImport(page)
  const format = importer.getByRole('combobox', { name: 'File format', exact: true })
  await expect(format).toHaveValue('toml')
  await expect(format.locator('option')).toHaveText(['TOML', 'HuML'])
  await importer.getByLabel('Paste content').fill(taxonomyContent)
  await expect(format).toHaveValue('toml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(importer.getByRole('alert')).toHaveText('areas[0].code: area 40 is reserved')
  await expect(importer.getByLabel('Paste content')).toHaveValue(taxonomyContent)

  await importer.getByLabel('Paste content').fill(taxonomyHumlContent)
  await expect(format).toHaveValue('huml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
  expect(requests.map(request => ({ format: request.format, apply: request.apply }))).toEqual([
    { format: 'toml', apply: false },
    { format: 'huml', apply: false },
  ])
})

test('taxonomy import requires explicit previewed collision choices and retains them after invalidation', async ({ page }) => {
  const requests = []
  await mockAPI(page, {
    taxonomyImport: async payload => {
      requests.push(payload)
      const resolved = Object.hasOwn(payload.remaps, '11')
      return taxonomyPreview({
        collisions: [{ code: 11, existing: 'Old identity', incoming: 'Identity', proposed_code: 12, resolved }],
        categories_to_add: payload.remaps['11'] === 12 ? [12] : [],
        state_hash: `collision-${requests.length}`,
      })
    },
  })
  const importer = await openTaxonomyImport(page)
  await importer.getByLabel('Paste content').fill(taxonomyContent)
  await importer.getByRole('combobox', { name: 'File format', exact: true }).selectOption('toml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(importer.getByLabel('Choice for 11')).toHaveValue('')
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
  expect(requests[0].remaps).toEqual({})
  await importer.getByLabel('Choice for 11').selectOption('12')
  await expect(importer.getByLabel('Choice for 11')).toHaveValue('12')
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeEnabled()
  expect(requests[1].remaps).toEqual({ 11: 12 })
  await importer.getByLabel('Choice for 11').selectOption('0')
  await expect(importer.getByLabel('Choice for 11')).toHaveValue('0')
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  expect(requests[2]).toMatchObject({ remaps: { 11: 0 } })
  await importer.getByRole('combobox', { name: 'File format', exact: true }).selectOption('huml')
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
  await importer.getByLabel('Paste content').fill(taxonomyContent + '\n')
  await expect(importer.getByLabel('Choice for 11')).toHaveCount(0)
})

test('taxonomy import preserves input after stale preview and binds apply to a fresh preview', async ({ page }) => {
  const requests = []
  let stale = true
  await mockAPI(page, {
    taxonomyImport: async (payload, route) => {
      requests.push(payload)
      if (payload.apply && stale) {
        stale = false
        await route.fulfill({ status: 409, json: { code: 'stale_preview', error: 'State changed' } })
        return
      }
      return taxonomyPreview({ state_hash: stale ? 'old-state' : 'new-state' })
    },
  })
  const importer = await openTaxonomyImport(page)
  await importer.getByLabel('Paste content').fill(taxonomyContent)
  await importer.getByRole('combobox', { name: 'File format', exact: true }).selectOption('toml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await importer.getByRole('button', { name: 'Apply import', exact: true }).click()
  await expect(importer.getByRole('alert')).toContainText('Preview again before applying')
  await expect(importer.getByLabel('Paste content')).toHaveValue(taxonomyContent)
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await importer.getByRole('button', { name: 'Apply import', exact: true }).click()
  await expect.poll(() => requests.length).toBe(4)
  expect(requests[1].expected_state_hash).toBe('old-state')
  expect(requests[3].expected_state_hash).toBe('new-state')
})

test('taxonomy import confirms blank trees in a native modal before applying', async ({ page }) => {
  const requests = []
  await mockAPI(page, {
    taxonomyImport: async payload => {
      requests.push(payload)
      return taxonomyPreview({ categories_incoming: 0, categories_to_add: [], user_areas: [] })
    },
  })
  const importer = await openTaxonomyImport(page)
  await importer.getByLabel('Paste content').fill(taxonomyContent.split('[[areas]]')[0] + 'areas = []\n')
  await importer.getByRole('combobox', { name: 'File format', exact: true }).selectOption('toml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await importer.getByRole('button', { name: 'Apply import', exact: true }).click()
  const confirmation = page.getByRole('alertdialog', { name: 'Import a blank filing tree?' })
  await expect(confirmation).toBeVisible()
  expect(await confirmation.evaluate(element => element.matches(':modal'))).toBe(true)
  await page.keyboard.press('Escape')
  await expect(confirmation).toHaveCount(0)
  expect(requests).toHaveLength(1)
  await importer.getByRole('button', { name: 'Apply import', exact: true }).click()
  await confirmation.getByRole('button', { name: 'Apply blank import' }).click()
  await expect.poll(() => requests.length).toBe(2)
  expect(requests[1].apply).toBe(true)
})

test('taxonomy import ignores late file reads and reports unreadable or unsupported files', async ({ page }) => {
  await mockAPI(page)
  await page.addInitScript(() => {
    window.taxonomyReaders = []
    window.FileReader = class {
      readAsText() { window.taxonomyReaders.push(this) }
      abort() {}
    }
  })
  const importer = await openTaxonomyImport(page)
  const file = importer.locator('input[type=file]')
  await file.setInputFiles({ name: 'old.toml', mimeType: 'text/plain', buffer: Buffer.from('old') })
  await expect(importer.getByRole('status')).toHaveText('Reading file…')
  await importer.getByLabel('Paste content').fill('new pasted content')
  await page.evaluate(() => {
    const reader = window.taxonomyReaders[0]
    reader.result = 'late old content'
    reader.onload()
  })
  await expect(importer.getByLabel('Paste content')).toHaveValue('new pasted content')
  await file.setInputFiles({ name: 'broken.huml', mimeType: 'text/plain', buffer: Buffer.from('broken') })
  await page.evaluate(() => window.taxonomyReaders[1].onerror())
  await expect(importer.getByRole('alert')).toContainText('Could not read broken.huml')
  await expect(importer.getByRole('button', { name: 'Preview', exact: true })).toBeDisabled()
  await file.setInputFiles({ name: 'unsupported.yaml', mimeType: 'text/plain', buffer: Buffer.from('x') })
  await expect(importer.getByRole('alert')).toContainText('Choose a .toml or .huml file')
})

test('taxonomy import disables conflicting requests and discards a preview after navigation', async ({ page }) => {
  let pending
  await mockAPI(page, { taxonomyImport: async (_, route) => { pending = route } })
  const importer = await openTaxonomyImport(page)
  await importer.getByLabel('Paste content').fill(taxonomyContent)
  await importer.getByRole('combobox', { name: 'File format', exact: true }).selectOption('toml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect.poll(() => !!pending).toBe(true)
  await expect(importer.getByLabel('Paste content')).toBeDisabled()
  await expect(importer.getByRole('combobox', { name: 'File format', exact: true })).toBeDisabled()
  await expect(page.getByRole('button', { name: 'Close', exact: true })).toBeDisabled()
  await page.goto('/#/dashboard')
  await pending.fulfill({ json: taxonomyPreview() }).catch(() => {})
  const nextImporter = await openTaxonomyImport(page)
  await expect(nextImporter.getByLabel('Paste content')).toHaveValue('')
  await expect(nextImporter.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
})

test('taxonomy settings exports the filing tree', async ({ page }) => {
  const exports = []
  await mockAPI(page, { filingTreeChosen: true })
  await page.route('**/api/admin/taxonomy/export?**', async route => {
    exports.push(Object.fromEntries(new URL(route.request().url()).searchParams))
    await route.fulfill({ contentType: 'text/plain', body: taxonomyContent })
  })
  await page.goto('/#/settings?tab=archive&section=filing-tree')
  await page.getByRole('button', { name: 'Import or export' }).click()
  const format = page.getByRole('combobox', { name: 'File format', exact: true })
  await expect(format).toHaveValue('toml')
  await expect(format.locator('option')).toHaveText(['TOML', 'HuML'])
  const download = page.waitForEvent('download')
  await page.getByRole('button', { name: 'Export tree' }).click()
  expect((await download).suggestedFilename()).toBe('archive.toml')
  expect(exports).toEqual([{ format: 'toml' }])
  await page.getByRole('button', { name: 'Import file' }).click()
  await expect(page.getByRole('region', { name: 'Import taxonomy', exact: true })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
})

// Mirror the server's strict decoder so payload drift fails in the browser suite.
const llmInputFields = [
  'subscription_provider', 'enabled', 'endpoint_url', 'model', 'api_key', 'clear_api_key', 'egress_ack',
  'confidence_threshold', 'archive_enabled', 'archive_review_threshold', 'archive_auto_threshold',
]

function unexpectedFields(payload, allowed) {
  return Object.keys(payload).filter(key => !allowed.includes(key))
}

async function mockAPI(page, options = {}) {
  let taxonomyApplied = false
  let researchContextMode = options.researchContextMode || 'balanced'
  let autoApply = options.autoApply
  let llmSettings = {
    suggestions_enabled: options.llmActive ?? false,
    enabled: options.llmEnabled ?? false,
    active: options.llmActive ?? false,
    endpoint_url: options.llmEndpoint ?? (options.subscriptionConnected ? '' : 'http://host.suchi.local:11434/v1'),
    model: options.llmModel || 'qwen2.5:7b',
    has_api_key: options.llmHasAPIKey ?? false,
    mode: options.subscriptionConnected ? 'subscription' : 'local',
    subscription_provider: 'openai_chatgpt',
    subscription_connected: options.subscriptionConnected ?? false,
    subscription_model: options.subscriptionModel || '',
    egress_ack: options.llmEgressAck ?? false,
    confidence_threshold: 0.7,
    archive_enabled: true,
    archive_review_threshold: 0.5,
    archive_auto_threshold: 0.9,
  }
  let scanSettings = {
    scan_asn_mode: options.scanASNMode || 'off',
    scan_asn_prefix: options.scanASNPrefix || 'ASN',
    scan_split_dpi: options.scanSplitDPI ?? 150,
    ...(options.scanManaged ? { managed: options.scanManaged } : {}),
  }
  let trashDocuments = [...(options.trashDocuments || [])]
  let renderedLayouts = (options.renderedLayouts || []).map(layout => ({ ...layout }))
  let mailboxErrors = options.mailboxErrors ?? 0
  let emailAccounts = options.emailAccounts?.map(account => ({ ...account }))
  const restoredDocuments = new Set()
  await page.route('**/preview/**', async route => {
    await route.fulfill({
      contentType: 'text/html',
      body: options.previewHTML || '<p>Document preview</p>',
    })
  })
  await page.route('**/api/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    options.apiRequests?.push({ method: request.method(), path })
    if (options.demoSession && /^\/api\/(tokens|decryption-passwords|email-accounts|mobile\/pairing|users\/me)(\/|$)/.test(path)) {
      if (options.demoSession === 'scratch') {
        return route.fulfill({ status: 403, json: { code: 'token_route_forbidden', error: 'API tokens are not allowed on this route' } })
      }
      if (!['GET', 'HEAD', 'OPTIONS'].includes(request.method())) {
        return route.fulfill({ status: 403, json: { code: 'demo_upgrade_required', message: 'Anonymous demo sessions are read-only' } })
      }
      if (path.startsWith('/api/tokens')) {
        return route.fulfill({ status: 401, json: { code: 'unauthorized', error: 'auth required' } })
      }
      if (path.startsWith('/api/email-accounts')) {
        return route.fulfill({ status: 403, json: { code: 'forbidden', error: 'mailboxes not enabled for this user' } })
      }
      return route.fulfill({ json: { results: [] } })
    }
    const thumb = path.match(/^\/api\/documents\/(\d+)\/thumb\/?$/)
    const documentDetail = path.match(/^\/api\/documents\/(\d+)$/)
    const documentVersions = path.match(/^\/api\/documents\/(\d+)\/versions\/$/)
    const similarDocuments = path.match(/^\/api\/documents\/(\d+)\/similar$/)
    const documentAccess = path.match(/^\/api\/acls\/document\/(\d+)$/)
    const trashDocument = path.match(/^\/api\/trash\/(\d+)$/)
    const restoreDocument = path.match(/^\/api\/documents\/(\d+)\/restore$/)
    const savedView = path.match(/^\/api\/saved_views\/(\d+)$/)
    const renderedLayout = path.match(/^\/api\/rendered_layouts\/(\d+)$/)
    const emailAccountTest = path.match(/^\/api\/email-accounts\/(\d+)\/test$/)
    if (thumb && options.thumbnailFailures) {
      if (options.thumbnailFailures.includes(Number(thumb[1]))) {
        if (options.thumbnailDelay) {
          await new Promise(resolve => setTimeout(resolve, options.thumbnailDelay))
        }
        await route.fulfill({ status: 404, json: { code: 'no_thumb', error: 'no thumbnail' } })
      } else {
        await route.fulfill({
          contentType: 'image/svg+xml',
          body: '<svg xmlns="http://www.w3.org/2000/svg" width="30" height="38"><rect width="30" height="38" fill="#ddd"/></svg>',
        })
      }
      return
    }
    if (path === '/api/jd/categories/' && options.taxonomyFailure) {
      await route.fulfill({ status: 503, json: { error: 'taxonomy unavailable' } })
      return
    }
    if (path === '/api/admin/settings/llm' && request.method() === 'PATCH' &&
        (request.postDataJSON().auto_apply !== undefined ? options.applicationModeSaveFailure : options.researchContextSaveFailure)) {
      await route.fulfill({
        status: 503,
        json: { code: 'save_failed', error: options.failureMessage || 'reading amount unavailable' },
      })
      return
    }
    if (options.failPaths?.includes(path)) {
      await route.fulfill({
        // 500 and 502 bodies are generic; a 503 carries the server's reason.
        status: options.failureStatus || 503,
        json: {
          code: options.failureCode,
          error: options.failureMessage || 'forced request failure',
        },
      })
      return
    }
    let body = { results: [], count: 0 }

    if (path === '/api/demo/mode') body = { enabled: !!options.demoMode }
    else if (path === '/api/whoami') body = {
      user_id: options.userID ?? (options.demoSession === 'anon' ? 0 : 1),
      locale: options.locale,
      email: options.userEmail || (options.demoSession ? 'visitor@demo.local' : 'admin@example.test'),
      display_name: options.demoSession ? 'Demo visitor' : 'Admin',
      role: options.userRole || (options.demoSession ? 'member' : 'admin'),
      authn_by: options.authnBy || (options.demoSession ? 'demo' : options.emailChangeMode === 'oidc' ? 'oidc' : 'local-auth'),
      email_change_mode: options.emailChangeMode || (options.demoSession ? 'disabled' : 'password'),
      build_version: options.buildVersion,
      build_revision: options.buildRevision,
      instance_host: options.instanceHost || 'archive.example.test',
      public_share_available: options.publicShareAvailable ?? false,
      capabilities: options.capabilities ?? (options.demoSession ? [] : ['mailboxes']),
      kind: options.demoSession ? `demo-${options.demoSession}` : 'user',
    }
    else if (path === '/api/jd/systems') body = options.systems || { introduced: false, default_system_code: '', results: [] }
    else if (path === '/api/stats/') body = {
      documents_total: options.documentsCount ?? options.documents?.length ?? 0,
      inbox_count: options.inboxCount ?? 0,
      pending_approvals: options.pendingApprovals ?? 0,
      pending_intelligence: options.pendingIntelligence ?? 0,
      dead_jobs: options.deadJobsCount ?? options.deadJobs?.length ?? 0,
      mailbox_errors: mailboxErrors,
      processing_reading: options.processingReading ?? 0,
      processing_classifying: options.processingClassifying ?? 0,
      ingested_7d: options.ingested7d ?? 0,
    }
    else if (path === '/api/jd/categories/') body = {
      results: taxonomyApplied && options.jdCategoriesAfterPreset
        ? options.jdCategoriesAfterPreset
        : (options.jdCategories || []),
    }
    else if (path === '/api/custom_fields/') body = { results: options.customFields || [] }
    else if (path === '/api/tags/') body = { results: options.tags || [] }
    else if (path === '/api/correspondents/') body = { results: options.correspondents || [] }
    else if (path === '/api/rendered_layouts/preview' && request.method() === 'POST') {
      const template = request.postDataJSON().template
      const lastVariable = template.lastIndexOf('}}')
      const trailingLiteral = template.slice(lastVariable < 0 ? template.lastIndexOf('/') + 1 : lastVariable + 2).trim()
      if (/\.[^./\s]+$/.test(trailingLiteral)) {
        await route.fulfill({
          status: 400,
          json: {
            code: 'bad_template',
            error: 'folder layout must not include file extension ".pdf"; Suchi appends the linked file\'s extension',
          },
        })
        return
      }
      const usesASN = template.includes('{{ asn }}')
      body = {
        path: usesASN ? 'Legacy/4021/March electricity bill.pdf' : '10-19 Home/13 Utilities.pdf',
        uses_asn: usesASN,
      }
    }
    else if (path === '/api/rendered_layouts/' && request.method() === 'POST') {
      const input = request.postDataJSON()
      const id = Math.max(0, ...renderedLayouts.map(layout => layout.id)) + 1
      renderedLayouts.push({ id, name: input.name, path: input.path, uses_asn: input.path.includes('{{ asn }}') })
      body = { id }
    }
    else if (path === '/api/rendered_layouts/') body = { count: renderedLayouts.length, results: renderedLayouts }
    else if (renderedLayout && request.method() === 'PATCH') {
      const input = request.postDataJSON()
      renderedLayouts = renderedLayouts.map(layout => Number(layout.id) === Number(renderedLayout[1])
        ? { ...layout, ...input, uses_asn: (input.path ?? layout.path).includes('{{ asn }}') }
        : layout)
      body = { id: Number(renderedLayout[1]) }
    }
    else if (renderedLayout && request.method() === 'DELETE') {
      if (options.renderedLayoutDeleteConflict) {
        await route.fulfill({
          status: 409,
          json: {
            code: 'rendered_layout_in_use',
            error: options.renderedLayoutDeleteConflict,
          },
        })
        return
      }
      renderedLayouts = renderedLayouts.filter(layout => Number(layout.id) !== Number(renderedLayout[1]))
      await route.fulfill({ status: 204, body: '' })
      return
    }
    else if (path === '/api/presets/') body = { results: presets }
    else if (path === '/api/filing-sets/') body = filingSetCatalog
    else if (path === '/api/admin/taxonomy/import' && options.taxonomyImport) {
      const payload = request.postDataJSON()
      const result = await options.taxonomyImport(payload, route)
      if (!result) return
      if (result.applied) taxonomyApplied = true
      await route.fulfill({ json: result })
      return
    }
    else if (path === '/api/admin/setup/preset/preview' && request.method() === 'POST') {
      body = presetChangePreview(request.postDataJSON(), {
        collisions: options.presetCollisions || [],
        current_set_ids: options.currentSetIDs || [],
      })
    }
    else if (path === '/api/admin/setup/preset/apply' && request.method() === 'POST') {
      taxonomyApplied = true
      body = presetChangePreview(request.postDataJSON(), {
        collisions: options.presetCollisions || [], applied: true, index_refresh_pending: true,
      })
    }
    else if (path === '/api/admin/setup/state') body = {
      current_preset: options.currentPreset || '',
      current_preset_builtin: options.currentPresetBuiltIn ??
        Object.hasOwn(filingSetCatalog.recipes, options.currentPreset),
      current_set_ids: options.currentSetIDs || filingSetCatalog.recipes[options.currentPreset] || [],
      filing_tree_chosen: taxonomyApplied || (options.filingTreeChosen ?? false),
      started_at: options.setupStartedAt ?? Math.floor(Date.now() / 1000),
    }
    else if (path === '/api/admin/users' && new URL(request.url()).searchParams.get('counts') === '1') body = { count: 2 }
    else if (path === '/api/admin/users') body = {
      results: [
        { id: 1, email: 'admin@example.test', display_name: 'Admin', role: 'admin', capabilities: [] },
        { id: 2, email: 'member@example.test', display_name: 'Member', role: 'member', disabled: false, capabilities: ['mailboxes'] },
      ],
    }
    else if (path === '/api/automations/' && request.method() === 'POST') {
      const payload = request.postDataJSON()
      options.automationRequests?.push(payload)
      body = { ...payload, id: 99 }
    }
    else if (path === '/api/automations/' && new URL(request.url()).searchParams.get('counts') === '1') body = {
      enabled_count: options.automations?.filter(rule => rule.enabled).length ?? 1,
    }
    else if (path === '/api/automations/') body = {
      results: options.automations ?? [{
        id: 7, name: 'Tag utility bills', enabled: true, order: 0,
        triggers: [{ type: 2 }],
        actions: [{ id: 1, type: 'assign_tags', params: { tag_ids: [] } }],
      }],
    }
    else if (path === '/api/automations/schema') body = {
      triggers: [{ code: 2, type: 'document_added', name: 'After a new document lands' }],
      actions: options.automationActions || [{ kind: 'assign_tags', name: 'Add tags', params: [{ name: 'tag_ids' }] }],
      ask: {
        max_enabled: 5,
        trigger_type: 'document_added',
        answers: [{ type: 'yes_no', name: 'Yes / No' }, { type: 'choice', name: 'Multiple choice', min_choices: 2, max_choices: 10 }],
        action_kinds: ['assign_tags', 'assign_correspondent', 'assign_jd_category', 'assign_custom_field'],
      },
    }
    else if (path === '/api/admin/settings/llm') {
      if (request.method() === 'PATCH') {
        const payload = request.postDataJSON()
        const unexpected = unexpectedFields(payload, ['suggestions_enabled', 'research_context_mode', 'auto_apply', 'subscription_model', 'subscription_provider', 'archive_enabled', 'archive_auto_threshold', 'archive_review_threshold'])
        const archivePatch = Object.keys(payload).some(key => key.startsWith('archive_'))
        const valid = archivePatch || typeof payload.suggestions_enabled === 'boolean' || typeof payload.auto_apply === 'boolean' ||
          ['focused', 'balanced', 'detailed'].includes(payload.research_context_mode) || typeof payload.subscription_model === 'string'
        if (unexpected.length || (!archivePatch && Object.keys(payload).length !== (payload.subscription_model ? 2 : 1)) || !valid) {
          await route.fulfill({
            status: 400,
            json: { code: 'bad_json', error: unexpected.length ? `unknown field ${unexpected[0]}` : 'invalid reading amount' },
          })
          return
        }
        if (typeof payload.suggestions_enabled === 'boolean') {
          options.suggestionsRequests?.push(payload)
          llmSettings.suggestions_enabled = payload.suggestions_enabled
          body = payload
        } else if (archivePatch) {
          options.archiveMatchingRequests?.push(payload)
          llmSettings = { ...llmSettings, ...payload }
          body = { archive_enabled: llmSettings.archive_enabled, archive_auto_threshold: llmSettings.archive_auto_threshold, archive_review_threshold: llmSettings.archive_review_threshold }
        } else if (typeof payload.auto_apply === 'boolean') {
          options.applicationModeRequests?.push(payload)
          autoApply = payload.auto_apply
          body = { auto_apply: autoApply }
        } else if (typeof payload.subscription_model === 'string') {
          options.subscriptionModelRequests?.push(payload)
          llmSettings.subscription_model = payload.subscription_model
          body = { subscription_provider: payload.subscription_provider, subscription_model: payload.subscription_model }
        } else {
          options.researchContextRequests?.push(payload)
          researchContextMode = payload.research_context_mode
          body = { research_context_mode: researchContextMode }
        }
      } else if (request.method() === 'POST') {
        const payload = request.postDataJSON()
        const unexpected = unexpectedFields(payload, llmInputFields)
        if (unexpected.length) {
          await route.fulfill({
            status: 400,
            json: { code: 'bad_json', error: `unknown field ${unexpected[0]}` },
          })
          return
        }
        options.llmSettingsRequests?.push(payload)
        const { api_key, clear_api_key, ...saved } = payload
        llmSettings = {
          ...llmSettings, ...saved, active: saved.enabled,
          has_api_key: clear_api_key ? false : !!api_key || llmSettings.has_api_key,
        }
        body = { saved: true, active: payload.enabled }
      } else {
        body = {
          ...llmSettings,
          auto_apply: autoApply,
          research_context_mode: researchContextMode,
        }
      }
    }
    else if (path === '/api/admin/settings/llm/test') {
      const payload = request.postDataJSON()
      const unexpected = unexpectedFields(payload, llmInputFields)
      if (unexpected.length) {
        await route.fulfill({
          status: 400,
          json: { code: 'bad_json', error: `unknown field ${unexpected[0]}` },
        })
        return
      }
      options.llmTestRequests?.push(payload)
      body = {
        message: 'Classifier connection passed',
        result: { title: 'Connection test', confidence: 0.91, elapsed_ms: 12, tags: [] },
      }
    }
    else if (path === '/api/admin/settings/vision-ocr') body = {
      model: 'reader', target: 'reader-target', hosted: false, enabled: false, auto_empty: false, subscription: false,
    }
    else if (path === '/api/admin/settings/preferences') body = {
      backup_interval_hours: 24,
      ocr_languages: ['eng'],
    }
    else if (path === '/api/admin/settings/scan') {
      if (request.method() === 'POST') {
        const payload = request.postDataJSON()
        options.scanSettingsRequests?.push(payload)
        scanSettings = { ...payload }
        body = {}
      } else {
        body = scanSettings
      }
    }
    else if (path === '/api/admin/settings/ingest') body = {
      fs_watch_dir: '',
      fs_watch_owner_email: '',
      fs_watch_recursive: options.fsWatchRecursive ?? true,
    }
    else if (path === '/api/documents/') {
      const query = new URL(request.url()).searchParams.get('q') || ''
      const response = options.documentsByQuery?.[query]
      if (response?.delay) await new Promise(resolve => setTimeout(resolve, response.delay))
      const documents = response?.documents ?? options.documents ?? []
      body = {
        count: response?.count ?? options.documentsCount ?? documents.length,
        results: documents,
      }
    }
    else if (path === '/api/search/') {
      const query = new URL(request.url()).searchParams.get('q') || ''
      const response = options.searchByQuery?.[query]
      if (response?.delay) await new Promise(resolve => setTimeout(resolve, response.delay))
      const results = response?.results || []
      body = { count: response?.count ?? results.length, results }
    }
    else if (path === '/api/autocomplete/') {
      const query = new URL(request.url()).searchParams.get('q') || ''
      options.autocompleteQueries?.push(query)
      const response = options.autocompleteByQuery?.[query]
      if (response?.delay) await new Promise(resolve => setTimeout(resolve, response.delay))
      body = { results: response?.results || [] }
    }
    else if (path === '/api/chat/status') body = {
      enabled: !!options.chatEnabled,
      provider: options.chatProvider || 'local.test',
      local: options.chatLocal ?? true,
    }
    else if (path === '/api/chat' && request.method() === 'POST') {
      const payload = request.postDataJSON()
      options.chatRequests?.push(payload)
      const response = typeof options.chatResponse === 'function'
        ? options.chatResponse(payload, options.chatRequests?.length || 1)
        : options.chatResponse
      if (response?.delay) await new Promise(resolve => setTimeout(resolve, response.delay))
      body = response || {
        answer: 'The archive supports this answer [1].',
        sources: [{ id: 17, title: 'Archive evidence.pdf', snippet: 'Supporting document text', sensitivity: 'internal' }],
        citations: [1],
        grounded: true,
        intelligence: { accepted: {}, pending: {} },
      }
    }
    else if (path === '/api/intelligence/schema') body = {
      types: [{ type: 'date', label: 'Dates', roles: ['issued', 'due', 'start', 'end', 'expiry', 'renewal', 'service', 'other'] }],
    }
    else if (path === '/api/intelligence/' && request.method() === 'GET') {
      const query = Object.fromEntries(new URL(request.url()).searchParams)
      options.intelligenceQueries?.push(query)
      body = typeof options.intelligence === 'function'
        ? options.intelligence(query)
        : { results: options.intelligence || [], count: options.intelligenceCount ?? options.intelligence?.length ?? 0 }
    }
    else if (path === '/api/intelligence/extract' && request.method() === 'POST') {
      const payload = request.postDataJSON()
      options.intelligenceRequests?.push({ action: 'extract', ...payload })
      body = {
        total: payload.document_ids?.length || 0,
        applied: payload.document_ids?.length || 0,
        results: (payload.document_ids || []).map(id => ({ id, ok: true })),
      }
    }
    else if (path === '/api/intelligence/resolve' && request.method() === 'POST') {
      const payload = request.postDataJSON()
      options.intelligenceRequests?.push({ action: 'resolve', ...payload })
      body = {
        total: payload.candidate_ids?.length || 0,
        applied: payload.candidate_ids?.length || 0,
        results: (payload.candidate_ids || []).map(id => ({ id, ok: true })),
      }
    }
    else if (path === '/api/languages/') body = { languages: options.languages || [] }
    else if (path === '/api/saved_views/' && request.method() === 'POST' && options.savedViewCreateError) {
      await route.fulfill({
        status: 400,
        json: { code: 'invalid_filter', error: options.savedViewCreateError },
      })
      return
    }
    else if (path === '/api/saved_views/') body = { results: options.savedViews || [] }
    else if (savedView && request.method() === 'PATCH') {
      const view = options.savedViews?.find(view => view.id === Number(savedView[1]))
      if (!view || view.owner_id) {
        await route.fulfill({ status: 404, json: { error: 'no such saved view' } })
        return
      }
      Object.assign(view, request.postDataJSON())
      body = { id: view.id }
    }
    else if (path === '/api/trash/' && request.method() === 'DELETE') {
      options.emptyTrashRequests?.push({ count: trashDocuments.length })
      body = { purged: trashDocuments.length }
      trashDocuments = []
    }
    else if (path === '/api/trash/') {
      const params = new URL(request.url()).searchParams
      const size = Number(params.get('page_size')) || 50
      const start = ((Number(params.get('page')) || 1) - 1) * size
      body = { count: trashDocuments.length, results: trashDocuments.slice(start, start + size) }
    }
    else if (trashDocument && request.method() === 'DELETE') {
      const documentID = Number(trashDocument[1])
      options.permanentDeleteRequests?.push(documentID)
      trashDocuments = trashDocuments.filter(document => document.id !== documentID)
      await route.fulfill({ status: 204 })
      return
    }
    else if (restoreDocument && request.method() === 'POST') {
      const documentID = Number(restoreDocument[1])
      options.restoreRequests?.push(documentID)
      restoredDocuments.add(documentID)
      trashDocuments = trashDocuments.filter(document => document.id !== documentID)
      await route.fulfill({ status: 204 })
      return
    }
    else if (emailAccountTest && request.method() === 'POST' && options.mailboxTestResult) {
      const accountID = Number(emailAccountTest[1])
      options.mailboxTestRequests?.push(accountID)
      if (options.mailboxTestResult.ok) {
        const account = emailAccounts?.find(item => item.id === accountID)
        if (account) delete account.last_error
        mailboxErrors = 0
      }
      body = options.mailboxTestResult
    }
    else if (path === '/api/email-accounts' && new URL(request.url()).searchParams.get('counts') === '1') body = {
      count: emailAccounts?.length ?? 3,
      enabled_count: emailAccounts?.filter(account => account.enabled).length ?? 3,
    }
    else if (path === '/api/email-accounts') body = {
      accounts: emailAccounts || [
        {
          id: 1, owner_id: 1, name: 'Personal Outlook archive', provider: 'microsoft',
          username: 'admin@example.test', enabled: true, last_sync_at: Math.floor(Date.now() / 1000) - 240,
        },
        {
          id: 2, owner_id: 1, name: 'johnnybravo.xyz@protonmail.com via homelab bridge', provider: 'proton',
          username: 'johnnybravo.xyz@protonmail.com', enabled: true, last_sync_at: Math.floor(Date.now() / 1000) - 300,
        },
        {
          id: 3, owner_id: 1, name: 'Receipts and statements from Gmail', provider: 'gmail',
          host: 'imap.gmail.com', port: 993, use_tls: true, folder: 'INBOX',
          username: 'admin.archive@gmail.com', enabled: true, last_sync_at: Math.floor(Date.now() / 1000) - 60,
          intake_policy: options.mailboxIntakePolicy || { rules: [{ selection: 'all', content: 'email_and_files' }] },
        },
      ],
      capabilities: { microsoft_oauth: { ready: true, reason: '' } },
    }
    else if (path === '/api/email-accounts/3/preview') body = {
      inspected: 10,
      accepted: 2,
      excluded: 3,
      accepted_samples: [{ from: 'billing@example.com', subject: 'August invoice', attachments: ['invoice-august.pdf'] }],
      excluded_samples: [{ from: 'noreply@example.com', subject: 'Application rejected', attachments: [] }],
    }
    else if (path === '/api/decryption-passwords/') body = {
      results: [
        {
          id: 1, label: 'Hathway broadband invoice password', last_used_at: 1780100000,
          last_used_doc_id: 31, last_used_doc_title: 'Hathway Broadband Internet Tax Invoice - August 2026.pdf',
        },
        {
          id: 2, label: 'Axis Bank card statement', last_used_at: 1780000000,
          last_used_doc_id: 32, last_used_doc_title: 'Axis Bank Atlas Credit Card Statement ending 0194.pdf',
        },
      ],
    }
    else if (path === '/api/tokens/') body = request.method() === 'POST'
      ? { id: 2, token: 'new-token-secret', ...request.postDataJSON() }
      : { results: [{ id: 1, name: 'Archive search', scopes: 'documents:read', created_at: 1780100000 }] }
    else if (path === '/api/tasks/') {
      const taskQuery = new URL(request.url()).searchParams
      const include = taskQuery.get('include')
      options.taskIncludes?.push(include)
      options.taskLimits?.push(taskQuery.get('limit'))
      body = include === 'approvals' ? {
        counts: { approvals_open: options.approvalTasks?.length || 2 },
        results: [],
        approval_tasks: options.approvalTasks || [
          {
            id: 9, run_id: 3, approval_id: 1, approval_name: 'document-change',
            doc_id: 17, doc_title: 'HDFC receipt.pdf', doc_jd_category_id: 8,
            doc_jd_category_code: 24, doc_jd_category_name: 'Receipts',
            doc_has_thumbnail: false, state_key: 'review', assignee: 'user:1',
            prompt: 'Review suggested document metadata', choices: ['apply', 'reject'],
            status: 'open', created_at: 1780100000,
            vars: { field: 'tag', proposed_value: 'banking', current_value: 'receipt', confidence: 0.63, source: 'archive', sources: [{ document_id: 14, title: 'Bank statement' }], reason: 'review_first', policy_version: 'review-first-v1', source_current: true, review_conflict: false },
          },
          {
            id: 10, run_id: 4, approval_id: 1, approval_name: 'document-change',
            doc_id: 17, doc_title: 'HDFC receipt.pdf', doc_jd_category_id: 8,
            doc_jd_category_code: 24, doc_jd_category_name: 'Receipts',
            doc_has_thumbnail: false, state_key: 'review', assignee: 'user:1',
            prompt: 'Review suggested document metadata', choices: ['apply', 'reject'],
            status: 'open', created_at: 1780100000,
            vars: { field: 'correspondent', proposed_value: 'HDFC Bank', current_value: '', confidence: 0.63, source: 'archive', sources: [{ document_id: 14, title: 'Bank statement' }], reason: 'review_first', policy_version: 'review-first-v1', source_current: true, review_conflict: false },
          },
        ],
      } : { counts: { dead: options.deadJobs?.length || 0 }, results: options.deadJobs || [] }
    }
    else if (documentDetail) {
      const documentID = Number(documentDetail[1])
      const response = options.documentDetails?.[documentID]
      if (response?.delay) await new Promise(resolve => setTimeout(resolve, response.delay))
      body = {
        id: documentID,
        title: documentID === 42 ? 'Electricity bill' : `Document ${documentID}`,
        content: options.documentContent || '',
        original_blob: 'abc',
        original_size: 2048,
        mime_type: options.documentMime || 'application/pdf',
        sensitivity: options.documentSensitivity || '',
        jd_category_id: 1,
        created_at: 1780000000,
        added_at: 1780100000,
        updated_at: 1780100000,
        source_mtime: 1779900000,
        sources: [
          { kind: 'mailbox', label: 'user@example.test', detail: 'user@example.test / INBOX', observed_at: 1780100000 },
          { kind: 'mailbox', label: 'Personal Outlook', detail: 'archive@example.test / Receipts', observed_at: 1780150000 },
          { kind: 'upload', label: 'Admin', detail: 'bill.pdf', observed_at: 1780200000 },
        ],
        tags: [],
        correspondents: [],
        ...options.trashDocuments?.find(document => document.id === documentID),
        ...response?.document,
        ...(restoredDocuments.has(documentID) ? { trashed_at: null, deletes_at: null } : {}),
      }
    }
    else if (documentVersions) body = { results: [] }
    else if (similarDocuments) body = { results: [] }
    else if (documentAccess) body = { results: [], principals: [] }

    await route.fulfill({ json: body })
  })
}

test('guides first-time demo visitors and keeps the help launcher available', async ({ page }) => {
  await mockAPI(page, {
    demoMode: true,
    demoSession: 'anon',
    capabilities: [],
    chatEnabled: true,

    filingTreeChosen: true,
  })
  await page.goto('/#/dashboard')

  await expect(page).toHaveURL(/#\/demo$/)
  await expect(page.getByRole('heading', { name: "From a precise search to a contract's paper trail" })).toBeVisible()
  await expect(page.getByText('Rich query language', { exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: /Trace the paper trail/ }))
    .toHaveAttribute('href', '#/search?q=from%3A%22Northstar%20Cloud%22%20version%3Aall')
  await expect(page.getByText('Ask your documents · Available on your own installation', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Ask your documents' })).toHaveCount(0)
  const queryLink = page.getByRole('link', { name: /Run the guided query/ })
  await expect(queryLink).toHaveAttribute('href', '#/search?q=from%3A%22Northstar%20Cloud%22%20tag%3Arenewal')

  await queryLink.click()
  await expect(page).toHaveURL(/#\/search\?q=from%3A%22Northstar%20Cloud%22%20tag%3Arenewal$/)
  await page.getByRole('link', { name: 'Open demo guide' }).click()
  await expect(page).toHaveURL(/#\/demo$/)

  await page.goto('/#/dashboard')
  await expect(page).toHaveURL(/#\/dashboard$/)
  await page.getByRole('link', { name: 'Open demo guide' }).click()
  await expect(page).toHaveURL(/#\/demo$/)
})

for (const demoSession of ['anon', 'scratch']) {
  test(`demo Calendar is browsable without model access (${demoSession})`, async ({ page }) => {
    const intelligenceQueries = []
    await mockAPI(page, {
      demoMode: true, demoSession, capabilities: [], chatEnabled: true,
      filingTreeChosen: true, intelligenceQueries,
      intelligence: ['2026-10-31', '2027-11-30'].map((date, index) => ({
        id: index + 1, document_id: 42, document_title: 'Northstar renewal',
        type: 'date', role: 'renewal', status: 'accepted', extractor: 'demo-corpus',
        value: { date, precision: 'day' }, sort_value: date, evidence_text: `Renews on ${date}`,
      })),
    })
    await page.goto('/#/demo')
    await page.getByRole('link', { name: 'Browse document dates' }).click()
    await expect(page.getByRole('heading', { name: '2 dates', exact: true })).toBeVisible()
    await expect(page.getByText('Demo example', { exact: true })).toHaveCount(2)
    await expect(page.getByText(/Model confidence/)).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Ask your documents' })).toHaveCount(0)
    expect(intelligenceQueries.at(-1)).not.toHaveProperty('sort_from')
    expect(intelligenceQueries.at(-1)).not.toHaveProperty('sort_to')
    await page.reload()
    await expect(page.getByRole('heading', { name: '2 dates', exact: true })).toBeVisible()
    await page.getByRole('link', { name: 'Northstar renewal', exact: true }).first().click()
    await expect(page).toHaveURL(/#\/doc\/42$/)
  })
}

test('keeps incomplete archive setup visible across navigation and reloads', async ({ page }) => {
  await mockAPI(page, { setupStartedAt: Math.floor(Date.now() / 1000) })
  await page.goto('/#/dashboard')

  const reminder = page.locator('.onboarding-card')
  await expect(reminder.getByText('Choose your filing tree')).toBeVisible()
  await expect(reminder.getByText('Choose how documents will be organized before adding your first one.')).toBeVisible()
  await expect(reminder.getByRole('link', { name: 'Continue setup' })).toHaveAttribute('href', '#/settings?tab=archive&section=filing-tree')
  await expect(page.locator('.metrics .metric')).toHaveCount(4)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)

  const reminderBox = await reminder.boundingBox()
  const topbarBox = await page.locator('.topbar').boundingBox()
  expect(reminderBox.y).toBeGreaterThanOrEqual(topbarBox.y + topbarBox.height - 1)

  await page.goto('/#/settings')
  const setupRow = page.locator('.settings-body .setup-reminder-settings')
  await expect(setupRow.getByText('Choose your filing tree')).toBeVisible()
  await expect(setupRow.getByRole('button', { name: 'Continue setup' })).toHaveAttribute('href', '#/settings?tab=archive&section=filing-tree')
  const setupActionClearance = await setupRow.evaluate(element => {
    const body = element.closest('.settings-body').getBoundingClientRect()
    const action = element.querySelector('[role="button"]').getBoundingClientRect()
    return body.right - action.right
  })
  expect(setupActionClearance).toBeGreaterThanOrEqual(20)
  await setupRow.getByRole('button', { name: 'Continue setup' }).click()
  await expect(page.getByRole('heading', { name: 'Filing tree', exact: true })).toBeVisible()
  const archiveLayout = await page.locator('.settings-body').evaluate(element => {
    const body = element.getBoundingClientRect()
    const slot = element.querySelector('.archive-slot').getBoundingClientRect()
    return { overflowY: getComputedStyle(element).overflowY, bodyBottom: body.bottom, slotBottom: slot.bottom }
  })
  expect(archiveLayout.overflowY).toBe('hidden')
  expect(archiveLayout.slotBottom).toBeLessThanOrEqual(archiveLayout.bodyBottom + 1)
  await page.goto('/#/dashboard')

  await expect(reminder).toBeVisible()
  await page.reload()
  await expect(reminder).toBeVisible()

  await page.goto('/#/settings')
  await expect(setupRow).toBeVisible()
  await page.getByRole('link', { name: 'Archive configuration', exact: true }).click()
  await expect(page.getByRole('region', { name: 'Archive configuration' })).toBeVisible()
})

test('shows the filing-tree setup step only to incomplete admins', async ({ browser }) => {
  const cases = [
    { filingTreeChosen: true },
    { userRole: 'member' },
  ]
  for (const options of cases) {
    const context = await browser.newContext()
    const page = await context.newPage()
    await mockAPI(page, options)
    await page.goto('/#/dashboard')
    await expect(page.getByText('Choose your filing tree', { exact: true })).toHaveCount(0)
    await context.close()
  }
})

test('keeps setup-state failures visible and retries them', async ({ page }) => {
  const options = { failPaths: ['/api/admin/setup/state'], failureMessage: 'Setup status unavailable.' }
  await mockAPI(page, options)
  await page.goto('/#/dashboard')

  const reminder = page.locator('.onboarding-card')
  await expect(reminder.getByText('Check archive setup')).toBeVisible()
  await expect(reminder.getByRole('link', { name: 'Continue setup' })).toBeVisible()

  options.failPaths.length = 0
  await reminder.getByRole('button', { name: 'Retry setup status' }).click()
  await expect(reminder.getByText('Choose your filing tree')).toBeVisible()
})

test('advances first-document onboarding from upload through filing', async ({ page }) => {
  const options = { filingTreeChosen: true, documentsCount: 0, inboxCount: 0 }
  await mockAPI(page, options)
  await page.goto('/#/dashboard')

  const onboarding = page.locator('.onboarding-card')
  await expect(onboarding.getByText('Getting started · Step 2 of 3')).toBeVisible()
  await expect(onboarding.getByRole('heading', { name: 'Add your first document' })).toBeVisible()
  await expect(onboarding.getByRole('link', { name: 'Upload a document' })).toHaveAttribute('href', '#/upload')
  await expect(page.locator('.metrics .metric')).toHaveCount(4)

  options.documentsCount = 1
  options.inboxCount = 1
  await page.reload()
  await expect(onboarding.getByText('Getting started · Step 3 of 3')).toBeVisible()
  await expect(onboarding.getByRole('heading', { name: 'Finish filing your first document' })).toBeVisible()
  await expect(onboarding.getByRole('link', { name: 'Open Inbox' })).toHaveAttribute('href', '#/inbox')

  options.documentsCount = 2
  await page.reload()
  await expect(onboarding).toHaveCount(0)
  await expect(page.locator('.metrics .metric')).toHaveCount(4)
})


test('does not recognize the removed setup route', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/setup')

  await expect(page.getByText('Page not found.', { exact: true })).toBeVisible()
  await expect(page.getByRole('region', { name: 'Archive configuration' })).toHaveCount(0)
})

test('opens Archive configuration after choosing a filing tree', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    currentPreset: 'solo',
    emailAccounts: [{ enabled: true }, { enabled: false }],
    automations: [{ enabled: true }, { enabled: true }, { enabled: false }],
  })
  await page.goto('/#/settings?tab=archive')

  await expect(page.locator('.setup-reminder')).toHaveCount(0)
  const configuration = page.getByRole('region', { name: 'Archive configuration' })
  await expect(configuration).toBeVisible()
  await expect(configuration.getByRole('link', { name: /Filing tree/ }).last()).toBeVisible()
  await expect(configuration.getByRole('link', { name: /Email intake/ }).last()).toBeVisible()
  await expect(configuration.getByRole('link', { name: /Classification/ }).last()).toBeVisible()
  await expect(configuration.getByRole('link', { name: /Folder layouts/ }).last()).toBeVisible()
  await expect(configuration.getByRole('link', { name: /Scan processing/ }).last()).toBeVisible()
  await expect(configuration.getByRole('link', { name: /^OCR/ }).last()).toBeVisible()
  const overview = configuration.getByLabel('Configuration content', { exact: true })
  await expect(overview.getByRole('link', { name: /People/ })).toContainText('2 users')
  await expect(configuration.getByRole('link', { name: /Automations/ })).toHaveCount(0)
  const processing = configuration.locator('.archive-rail .rail-group').filter({ hasText: 'Processing' })
  await expect(processing.getByRole('link')).toHaveText(['Classification', 'OCR', 'Scan processing'])
  const intake = overview.getByRole('link', { name: /Email intake/ })
  await expect(intake).toContainText('2 connected mailboxes')
  await expect(intake).toContainText('1 active')
  const advanced = configuration.locator('.archive-rail .rail-group').filter({ hasText: 'Advanced' })
  await expect(advanced.getByRole('link')).toHaveText(['Folder layouts', 'Backups'])
})

test('Archive configuration keeps other counts visible when a badge fails', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true, automations: [], failPaths: ['/api/email-accounts'] })
  await page.goto('/#/settings?tab=archive')
  const overview = page.getByLabel('Configuration content', { exact: true })
  await expect(overview.getByRole('link', { name: /Email intake/ })).toContainText('Unavailable')
  await expect(overview.getByRole('link', { name: /^OCR/ })).toContainText('eng')
})

async function mockOCRSettings(page, preferences) {
  await mockAPI(page, { filingTreeChosen: true })
  const reads = []
  const writes = []
  await page.route('**/api/admin/settings/preferences*', async route => {
    const request = route.request()
    if (request.method() === 'POST') {
      writes.push(request.postDataJSON())
      return route.fulfill({ status: 204 })
    }
    const inspect = new URL(request.url()).searchParams.get('inspect_ocr')
    reads.push(inspect)
    const { tesseract, ...values } = preferences
    return route.fulfill({ json: { ...values, tesseract: inspect === '1' ? tesseract : undefined } })
  })
  return { reads, writes }
}

test('OCR settings inspect only on opening, search local and missing packs and save in selection order', async ({ page }, testInfo) => {
  const { reads, writes } = await mockOCRSettings(page, {
    backup_interval_hours: 24, ocr_engines: ['http', 'tesseract'], ocr_languages: ['hin', 'eng'],
    tesseract: { installed: ['eng', 'chi_sim', 'deu', 'osd'], missing: ['hin'] },
  })
  await page.goto('/#/settings?tab=archive')
  await expect.poll(() => reads).toEqual([null])
  await page.getByRole('link', { name: /^OCR/ }).last().click()
  const search = page.getByRole('searchbox', { name: 'OCR languages' })
  await expect(page.getByRole('checkbox', { name: /English.*eng.*Active locally/ })).toBeChecked()
  await expect(page.getByText('Missing locally: hin', { exact: true })).toBeVisible()
  await page.screenshot({ path: testInfo.outputPath('ocr-packs.png') })
  await expect(page.getByRole('link', { name: 'How to install language packs' })).toHaveAttribute('href', /formats#additional-ocr-languages$/)
  await expect(page.getByText(/HTTP OCR receives all selected codes/)).toBeVisible()
  await search.fill('Chinese')
  await page.getByRole('checkbox', { name: /chi_sim.*Installed/ }).check()
  await page.getByRole('checkbox', { name: /chi_tra.*Not installed/ }).check()
  await search.fill('हिन्दी')
  await page.getByRole('checkbox', { name: /Hindi/ }).uncheck()
  await search.fill('deu')
  await page.getByRole('checkbox', { name: /German/ }).check()
  await expect(page.getByText('Missing locally: chi_tra', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Save preferences' }).click()
  await expect(page.getByText('Preferences saved', { exact: true })).toBeVisible()
  expect(writes).toEqual([{ ocr_languages: ['eng', 'chi_sim', 'chi_tra', 'deu'] }])
  expect(reads).toEqual([null, '1'])
  await expect(page.getByRole('checkbox', { name: /German.*Active locally/ })).toBeChecked()
})

test('Vision OCR binds consent to the saved model and clears automatic use when disabled', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  const writes = []
  let settings = { model: 'reader', target: 'reader-target', hosted: true, enabled: false, auto_empty: false, subscription: false }
  await page.route('**/api/admin/settings/vision-ocr', route => {
    if (route.request().method() === 'PATCH') {
      const changes = route.request().postDataJSON()
      writes.push(changes)
      settings = { ...settings, ...changes }
    }
    return route.fulfill({ json: settings })
  })
  await page.goto('/#/settings?tab=archive&section=ocr')
  const panel = page.getByRole('region', { name: 'Vision OCR' })
  await expect(panel).toContainText('send page images to the hosted model provider')
  await expect(panel).toContainText('email attachments and files from watched folders')
  const consent = panel.getByLabel('Send page images to reader')
  const automatic = panel.getByLabel('Also try on new documents with no text')
  const save = panel.getByRole('button', { name: 'Save Vision OCR' })
  await expect(automatic).toBeDisabled()
  await consent.check()
  await automatic.check()
  await save.click()
  await expect.poll(() => writes).toEqual([{ target: 'reader-target', enabled: true, auto_empty: true }])
  await page.reload()
  await expect(automatic).toBeChecked()
  await consent.uncheck()
  await expect(automatic).not.toBeChecked()
  await expect(automatic).toBeDisabled()
  await save.click()
  await expect.poll(() => writes[1]).toEqual({ target: 'reader-target', enabled: false, auto_empty: false })
})

test('Vision OCR loads independently of language settings and localizes failures', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.route('**/api/admin/settings/preferences*', route => route.fulfill({ status: 500, json: { message: 'Language inspection failed' } }))
  await page.route('**/api/admin/settings/vision-ocr', route => route.fulfill({ status: 500, json: { message: 'Internal failure' } }), { times: 1 })
  await page.goto('/#/settings?tab=archive&section=ocr')
  const panel = page.getByRole('region', { name: 'Vision OCR' })
  await expect(panel.getByRole('alert')).toHaveText('Could not load Vision OCR settings.')
  await panel.getByRole('button', { name: 'Retry' }).click()
  await expect(panel).toContainText('on this server or your local network')
  await panel.getByLabel('Send page images to reader').check()
  await page.route('**/api/admin/settings/vision-ocr', route => route.fulfill({ status: 400, json: { code: 'bad_vision_ocr', message: 'Internal failure' } }))
  await panel.getByRole('button', { name: 'Save Vision OCR' }).click()
  await expect(panel.getByRole('alert')).toHaveText('Reload and check the AI model before allowing page images.')
})

test('Vision OCR explains missing and subscription connections without offering image uploads', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  let subscription = false
  await page.route('**/api/admin/settings/vision-ocr', route => route.fulfill({ json: {
    model: '', target: '', enabled: false, auto_empty: false, subscription,
  } }))
  await page.goto('/#/settings?tab=archive&section=ocr')
  const panel = page.getByRole('region', { name: 'Vision OCR' })
  await expect(panel).toContainText('Enable the model in Classification')
  await expect(panel.getByRole('checkbox')).toHaveCount(0)
  const setup = panel.getByRole('link', { name: 'Open Classification settings' })
  await setup.click()
  await expect(page.getByRole('button', { name: 'Set up model', exact: true })).toBeVisible()
  subscription = true
  await page.goBack()
  await expect(panel).toContainText('Vision OCR requires an API connection')
  await expect(setup).toBeVisible()
  await expect(panel.getByRole('checkbox')).toHaveCount(0)
})

test('OCR settings preserve pinned languages when saving backups', async ({ page }) => {
  const { writes } = await mockOCRSettings(page, {
    backup_interval_hours: 12, ocr_engines: ['auto'], ocr_languages: ['chi_tra'],
    managed: { ocr_languages: true, backup_interval_hours: false },
  })
  await page.goto('/#/settings?tab=archive&section=ocr')
  await expect(page.getByText('OCR languages are set by server configuration.')).toBeVisible()
  await expect(page.getByRole('checkbox', { name: /chi_tra/ })).toBeDisabled()
  await expect(page.getByText(/Could not check the Tesseract packs/)).toBeVisible()
  await expect(page.getByText(/Missing locally:/)).toHaveCount(0)
  await expect(page.getByText('Add a custom OCR code')).toHaveCount(0)
  await page.getByRole('link', { name: 'Backups', exact: true }).click()
  await expect(page.getByRole('searchbox', { name: 'OCR languages' })).toHaveCount(0)
  const hours = page.getByRole('spinbutton', { name: /Database snapshot interval/ })
  const save = page.getByRole('button', { name: 'Save preferences' })
  await hours.fill('')
  await expect(save).toBeDisabled()
  await hours.fill('0')
  await save.click()
  await expect.poll(() => writes).toEqual([{ backup_interval_hours: 0 }])
})

test('OCR settings keep HTTP-only codes and allow safe custom identifiers without local claims', async ({ page }) => {
  const { writes } = await mockOCRSettings(page, {
    backup_interval_hours: 24, ocr_engines: ['http'], ocr_languages: ['en_US'],
    managed: { ocr_languages: false, backup_interval_hours: true },
  })
  await page.goto('/#/settings?tab=archive&section=ocr')
  await expect(page.getByText(/HTTP OCR receives all selected codes/)).toBeVisible()
  await expect(page.getByText(/Not installed|Missing locally|Could not check the Tesseract packs/)).toHaveCount(0)

  const legacy = page.getByRole('checkbox', { name: /en_US/ })
  const save = page.getByRole('button', { name: 'Save preferences' })
  await legacy.uncheck()
  await expect(page.getByText('Select at least one OCR language.')).toBeVisible()
  await expect(save).toBeDisabled()
  await legacy.check()
  await page.getByText('Add a custom OCR code').click()
  const input = page.getByRole('textbox', { name: 'Custom OCR code' })
  await input.fill('../eng')
  await expect(page.getByRole('button', { name: 'Add code' })).toBeDisabled()
  const code = 'remote-v2-' + 'x'.repeat(54)
  await input.fill(code)
  await page.getByRole('button', { name: 'Add code' }).click()
  await expect(page.getByRole('checkbox', { name: code })).toBeChecked()
  const content = page.getByRole('region', { name: 'Configuration content' })
  expect(await content.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
  await save.click()
  await expect.poll(() => writes).toEqual([{ ocr_languages: ['en_US', code] }])
  await page.getByRole('link', { name: 'Backups', exact: true }).click()
  await expect(page.getByRole('spinbutton', { name: /Database snapshot interval/ })).toBeDisabled()
})

test('updates scan processing from Processing configuration', async ({ page }) => {
  const requests = []
  await mockAPI(page, {
    filingTreeChosen: true,
    scanASNMode: 'assign',
    scanASNPrefix: 'FILE-',
    scanSplitDPI: 200,
    scanSettingsRequests: requests,
  })
  await page.goto('/#/settings?tab=archive&section=scan-processing')

  const prefix = page.getByRole('textbox', { name: 'QR label prefix' })
  const dpi = page.getByRole('spinbutton', { name: 'Detection DPI' })
  await expect(page.getByRole('radio', { name: 'Assign', exact: true })).toBeChecked()
  await expect(prefix).toHaveValue('FILE-')
  await expect(dpi).toHaveValue('200')
  await expect(page.getByText('FILE-4021', { exact: true })).toBeVisible()

  await page.getByRole('radio', { name: 'Off', exact: true }).check()
  await expect(prefix).toBeHidden()
  await expect(dpi).toBeHidden()

  await page.getByRole('radio', { name: 'Split', exact: true }).check()
  await prefix.fill('BOX:')
  await dpi.fill('300')
  await expect(page.getByText('BOX:4021', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Save scan processing' }).click()

  await expect.poll(() => requests).toEqual([{
    scan_asn_mode: 'split',
    scan_asn_prefix: 'BOX:',
    scan_split_dpi: 300,
  }])
  await expect(page.getByText('Scan processing saved', { exact: true })).toBeVisible()
  await expect(page.getByRole('radio', { name: 'Split', exact: true })).toBeChecked()
  await expect(prefix).toHaveValue('BOX:')
  await expect(dpi).toHaveValue('300')
})

test('disables scan processing fields pinned by server configuration', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    scanASNMode: 'split',
    scanASNPrefix: 'ZRD',
    scanSplitDPI: 300,
    scanManaged: { scan_asn_mode: true, scan_asn_prefix: true, scan_split_dpi: false },
  })
  await page.goto('/#/settings?tab=archive&section=scan-processing')

  await expect(page.getByText('Mode is set by server configuration.')).toBeVisible()
  await expect(page.getByRole('radio', { name: 'Split', exact: true })).toBeChecked()
  await expect(page.getByRole('radio', { name: 'Split', exact: true })).toBeDisabled()
  await expect(page.getByRole('radio', { name: 'Assign', exact: true })).toBeDisabled()
  await expect(page.getByRole('textbox', { name: 'QR label prefix' })).toBeDisabled()
  await expect(page.getByRole('spinbutton', { name: 'Detection DPI' })).toBeEnabled()
  await expect(page.getByText('ZRD4021', { exact: true })).toBeVisible()
})

for (const userRole of ['admin', 'member']) {
  test(`shows the running build in ${userRole} settings`, async ({ page }) => {
    await mockAPI(page, {
      userRole, buildVersion: 'v0.1.0-beta.2', buildRevision: '1234567890ab',
      filingTreeChosen: true,
    })
    await page.goto('/#/settings')
    await expect(page.getByRole('contentinfo', { name: 'Suchi build' }))
      .toHaveText('Suchi v0.1.0-beta.2')
    await expect(page.getByText('1234567890ab', { exact: false })).toHaveCount(0)
    await page.route('**/api/whoami', route => route.fulfill({ json: {
      user_id: 1, email: 'admin@example.test', role: userRole, capabilities: [], build_version: 'dev',
    } }))
    await page.reload()
    await expect(page.getByRole('contentinfo', { name: 'Suchi build' })).toHaveText('Suchi dev · build details unavailable')
  })
}

test('keeps the running revision in Settings only', async ({ page }) => {
  await mockAPI(page, {
    buildVersion: 'v0.1.0-beta.2-dev', buildRevision: '1234567890ab.dirty',
    filingTreeChosen: true,
  })
  await page.goto('/#/dashboard')
  await expect(page.getByRole('heading', { name: 'Dashboard', exact: true })).toBeVisible()
  const navigation = page.getByRole('button', { name: 'Open navigation', exact: true })
  if (await navigation.isVisible()) await navigation.click()
  await expect(page.getByText('1234567890ab.dirty', { exact: false })).toHaveCount(0)
  await page.getByRole('link', { name: 'Profile & settings', exact: true }).click()
  await expect(page.getByRole('contentinfo', { name: 'Suchi build' }))
    .toHaveText('Suchi v0.1.0-beta.2-dev · 1234567890ab.dirty')
})

test('keeps archive layout and version footer fixed while scrolling', async ({ page }) => {
  await mockAPI(page, { buildVersion: 'dev', filingTreeChosen: true })
  const users = Array.from({ length: 12 }, (_, index) => ({
    id: index + 2, email: `layout-${index + 1}@example.test`,
    display_name: `Layout user ${index + 1}`, role: 'member', capabilities: [],
  }))
  await page.route('**/api/admin/users', route => route.fulfill({ json: { results: users } }))
  await page.goto('/#/settings?tab=archive&section=backups')
  const frame = page.getByRole('region', { name: 'Archive configuration' })
  const pane = frame.locator('.archive-content')
  await expect(frame.getByRole('spinbutton', { name: /Database snapshot interval/ })).toBeVisible()
  await expect(page.getByRole('contentinfo', { name: 'Suchi build' })).toBeVisible()
  await page.evaluate(() => document.fonts.ready)

  const measure = () => frame.evaluate(element => {
    const content = element.querySelector('.archive-content')
    const footer = document.querySelector('.build-info').getBoundingClientRect()
    const ancestors = []
    for (let parent = element.parentElement; parent; parent = parent.parentElement) ancestors.push(parent)
    return {
      frameHeight: element.getBoundingClientRect().height,
      footerY: footer.y,
      footerBottom: footer.bottom,
      navigationY: element.querySelector('.archive-sidebar').getBoundingClientRect().y,
      navigationScrollTop: element.querySelector('.archive-rail').scrollTop,
      paneScrollTop: content.scrollTop,
      paneOverflow: content.scrollHeight - content.clientHeight,
      outerScrollTops: ancestors.map(parent => parent.scrollTop),
      outerOverflow: Math.max(...ancestors.map(parent => parent.scrollHeight - parent.clientHeight)),
    }
  })
  const short = await measure()
  await frame.getByRole('navigation', { name: 'Archive settings sections' })
    .getByRole('link', { name: 'People', exact: true }).click()
  await expect(frame.getByText('Layout user 12', { exact: true })).toBeVisible()
  const long = await measure()
  expect(long.frameHeight).toBeCloseTo(short.frameHeight, 0)
  expect(long.footerY).toBeCloseTo(short.footerY, 0)
  expect(long.paneOverflow).toBeGreaterThan(0)
  expect(long.outerOverflow).toBeLessThanOrEqual(1)
  expect(long.outerScrollTops).toEqual(short.outerScrollTops)
  expect(long.footerBottom).toBeLessThanOrEqual(page.viewportSize().height)

  const box = await pane.boundingBox()
  await page.mouse.move(box.x + box.width - 24, box.y + box.height / 2)
  await page.mouse.wheel(0, 500)
  await expect.poll(async () => (await measure()).paneScrollTop).toBeGreaterThan(long.paneScrollTop)
  const scrolled = await measure()
  expect(scrolled.frameHeight).toBeCloseTo(short.frameHeight, 0)
  expect(scrolled.footerY).toBeCloseTo(short.footerY, 0)
  expect(scrolled.navigationY).toBeCloseTo(long.navigationY, 0)
  expect(scrolled.navigationScrollTop).toBe(long.navigationScrollTop)
  expect(scrolled.outerScrollTops).toEqual(long.outerScrollTops)
  expect(scrolled.outerOverflow).toBeLessThanOrEqual(1)
})

test('separates completed archive administration from account settings', async ({ page }) => {
  await mockAPI(page, {

    filingTreeChosen: true,
    currentPreset: 'household',
  })
  await page.goto('/#/settings')

  await expect(page.getByRole('navigation', { name: 'Settings areas' })).toBeVisible()
  await expect(page.locator('.sidebar .nav').getByRole('link', { name: 'Admin' })).toHaveCount(0)
  await expect(page.getByRole('region', { name: 'Archive configuration' })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Mailboxes' })).toHaveCount(0)
  await page.getByRole('link', { name: 'Archive configuration', exact: true }).click()

  await expect(page).toHaveURL(/#\/settings\?tab=archive$/)
  const configuration = page.getByRole('region', { name: 'Archive configuration' })
  await expect(configuration).toBeVisible()
  await expect(configuration.getByRole('heading', { name: 'Processing' })).toBeVisible()
  const filingTree = configuration.getByRole('link', { name: /Filing tree/ }).last()
  await expect(filingTree).toHaveAttribute('href', '#/settings?tab=archive&section=filing-tree')
  await filingTree.click()
  await expect(page).toHaveURL(/#\/settings\?tab=archive&section=filing-tree$/)
  await expect(configuration.getByRole('button', { name: 'Ready-made', exact: true })).toBeVisible()
  const administration = configuration.getByRole('link', { name: 'People', exact: true }).last()
  await administration.click()
  await expect(page).toHaveURL(/#\/settings\?tab=archive&section=users$/)
  await expect(configuration.getByRole('button', { name: 'Users', exact: true })).toBeVisible()
  await expect(configuration.getByRole('button', { name: 'Groups', exact: true })).toBeVisible()
  await expect(configuration.getByRole('button', { name: 'Metadata', exact: true })).toHaveCount(0)
  await expect(configuration.getByRole('link', { name: 'Metadata', exact: true }).last()).toHaveAttribute('href', '#/settings?tab=archive&section=metadata')
  await configuration.getByLabel('Configuration content', { exact: true }).getByRole('link', { name: 'Overview', exact: true }).click()
  await expect(page).toHaveURL(/#\/settings\?tab=archive$/)
  const classification = configuration.getByRole('link', { name: /Classification/ }).last()
  await expect(classification).toHaveAttribute('href', '#/settings?tab=archive&section=llm')
  await classification.click()

  await expect(page).toHaveURL(/#\/settings\?tab=archive&section=llm$/)
  await expect(page.getByRole('heading', { name: 'Suggestions', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Set up model', exact: true }).first().click()
  await expect(page.getByRole('button', { name: 'Hosted model' })).toBeVisible()
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  const overviewReload = page.waitForRequest((request) =>
    new URL(request.url()).pathname === '/api/admin/settings/preferences'
  )
  await configuration.getByLabel('Configuration content', { exact: true }).getByRole('link', { name: 'Overview', exact: true }).click()
  await overviewReload
  await expect(page).toHaveURL(/#\/settings\?tab=archive$/)
})

test('saves application mode independently and retains only saved choices after reload', async ({ page }) => {
  const applicationModeRequests = []
  const llmSettingsRequests = []
  const llmTestRequests = []
  await mockAPI(page, {
    filingTreeChosen: true,
    applicationModeRequests, llmSettingsRequests, llmTestRequests,
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  const applyAuto = page.getByRole('radio', { name: /Apply when confident/ })
  const applyReview = page.getByRole('radio', { name: /Review first/ })
  const localThreshold = page.getByLabel(/Minimum similarity to apply automatically/)
  const modelThreshold = page.getByLabel(/Minimum model confidence to apply automatically/)
  await expect(applyAuto).toBeChecked()
  await localThreshold.fill('0.95')
  await applyReview.check()
  await expect(localThreshold).toBeDisabled()
  await page.getByRole('button', { name: 'Save application mode' }).click()
  await expect.poll(() => applicationModeRequests.length).toBe(1)
  await expect(localThreshold).toHaveValue('0.95')
  expect(llmSettingsRequests).toEqual([])
  expect(llmTestRequests).toEqual([])

  await page.reload()
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  await expect(applyReview).toBeChecked()
  await expect(localThreshold).toBeDisabled()
  await expect(localThreshold).toHaveValue('0.9')
  await page.getByRole('button', { name: 'Change', exact: true }).click()
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(modelThreshold).toBeDisabled()
  await page.getByLabel('Model', { exact: true }).fill('unsaved-model')
  await page.getByLabel('API key (optional for local models)').fill('unsaved-key')
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.getByRole('radio', { name: /Detailed/ }).check()
  if (!await page.getByRole('dialog').count()) await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(page.getByLabel('Model', { exact: true })).toHaveValue('unsaved-model')
  await expect(page.getByLabel('API key (optional for local models)')).toHaveValue('unsaved-key')
  await expect(page.getByRole('radio', { name: /Detailed/ })).toBeChecked()
  await expect(modelThreshold).toHaveValue('0.7')
  await page.reload()
  await page.getByRole('button', { name: 'Change', exact: true }).click()
  if (!await page.getByRole('dialog').count()) await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(modelThreshold).toHaveValue('0.7')
  await expect(page.getByLabel('Model', { exact: true })).toHaveValue('qwen2.5:7b')
  await expect(page.getByRole('radio', { name: /Balanced/ })).toBeChecked()
  if (await page.getByRole('dialog').count()) await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.goto('/#/settings?tab=archive&section=llm')
  await applyAuto.check()
  await page.getByRole('button', { name: 'Save application mode' }).click()
  await expect.poll(() => applicationModeRequests.length).toBe(2)
  await page.reload()
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  await expect(applyAuto).toBeChecked()
  await expect(localThreshold).toBeEnabled()
})

test('keeps application mode editable after a failed save without changing persisted behavior', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 800 })
  await mockAPI(page, {
    filingTreeChosen: true, autoApply: false,
    applicationModeSaveFailure: true, failureMessage: 'application mode unavailable',
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  const applyAuto = page.getByRole('radio', { name: /Apply when confident/ })
  const applyReview = page.getByRole('radio', { name: /Review first/ })
  await expect(applyReview).toBeChecked()
  await applyAuto.check()
  await page.getByRole('button', { name: 'Save application mode' }).click()
  await expect(page.getByText('application mode unavailable')).toBeVisible()
  await expect(applyAuto).toBeChecked()
  await expect(applyAuto).toBeEnabled()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  await page.reload()
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  await expect(applyReview).toBeChecked()
})

test('model and matching saves preserve independent drafts and the persisted application mode', async ({ page }) => {
  const llmSettingsRequests = []
  const archiveMatchingRequests = []
  await mockAPI(page, { filingTreeChosen: true, llmSettingsRequests, archiveMatchingRequests })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  const applyAuto = page.getByRole('radio', { name: /Apply when confident/ })
  const applyReview = page.getByRole('radio', { name: /Review first/ })
  const localThreshold = page.getByLabel(/Minimum similarity to apply automatically/)
  const modelThreshold = page.getByLabel(/Minimum model confidence to apply automatically/)
  await localThreshold.fill('0.95')
  await applyReview.check()
  await page.getByRole('button', { name: 'Save matching options' }).click()
  await expect.poll(() => archiveMatchingRequests.length).toBe(1)
  await expect(applyReview).toBeChecked()
  await applyAuto.check()
  await page.getByRole('button', { name: 'Change', exact: true }).click()
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await modelThreshold.fill('0.8')
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.getByRole('radio', { name: /Detailed/ }).check()
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await page.getByRole('button', { name: 'Test connection' }).click()
  await page.getByRole('button', { name: 'Enable model' }).click()
  await expect(page.getByRole('switch', { name: 'AI filing suggestions' })).toBeVisible()
  await expect(page.getByText('Model enabled', { exact: true })).toBeVisible()
  await expect(page.getByRole('radio', { name: /Detailed/ })).toBeChecked()

  await page.getByRole('button', { name: 'Manage' }).click()
  await page.getByLabel('Model', { exact: true }).fill('unsaved-model')
  if (await page.getByRole('dialog').count()) await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  expect(llmSettingsRequests).toHaveLength(1)
  expect(Object.keys(llmSettingsRequests[0]).filter(key => key.startsWith('archive_'))).toEqual([])
  await page.getByRole('button', { name: 'Save reading amount' }).click()
  await expect(page.getByText('Reading amount saved', { exact: true })).toBeVisible()
  if (!await page.getByRole('dialog').count()) await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(page.getByLabel('Model', { exact: true })).toHaveValue('unsaved-model')
  if (await page.getByRole('dialog').count()) await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.reload()
  await page.getByRole('button', { name: 'Change', exact: true }).click()
  if (!await page.getByRole('dialog').count()) await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(modelThreshold).toHaveValue('0.8')
  await expect(page.getByRole('radio', { name: /Detailed/ })).toBeChecked()
  await expect(page.getByLabel('Model', { exact: true })).toHaveValue('qwen2.5:7b')
  await expect(page.getByRole('switch', { name: 'AI filing suggestions' })).toBeVisible()
  if (await page.getByRole('dialog').count()) await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  await expect(applyAuto).toBeChecked()
  await expect(localThreshold).toHaveValue('0.95')
})

test('keeps the model dialog and draft after a rejected save', async ({ page }) => {
  const suggestionsRequests = []
  await mockAPI(page, { filingTreeChosen: true, suggestionsRequests })
  await page.route('**/api/admin/settings/llm', route => route.request().method() === 'POST'
    ? route.fulfill({ status: 503, json: { error: 'Model settings unavailable' } })
    : route.fallback())
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Set up model' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Model', { exact: true }).fill('draft-model')
  await dialog.getByRole('button', { name: 'Test connection' }).click()
  await dialog.getByRole('button', { name: 'Enable model' }).click()
  await expect(dialog.getByRole('alert')).toContainText('Model settings unavailable')
  await expect(dialog.getByLabel('Model', { exact: true })).toHaveValue('draft-model')
  expect(suggestionsRequests).toEqual([])
})

test('saves AI suggestions independently of model setup and local matching', async ({ page }) => {
  const suggestionsRequests = []
  const llmSettingsRequests = []
  await mockAPI(page, { filingTreeChosen: true, suggestionsRequests, llmSettingsRequests })
  await page.goto('/#/settings?tab=archive&section=llm')
  const suggestions = page.getByRole('switch', { name: 'AI filing suggestions' })
  const local = page.getByRole('switch', { name: 'Offer filing suggestions from similar documents' })
  await expect(local).toBeChecked()
  await expect(suggestions).toHaveCount(0)
  await page.getByRole('button', { name: 'Set up model' }).click()
  await page.getByRole('button', { name: 'Test connection' }).click()
  await page.getByRole('button', { name: 'Enable model' }).click()
  await expect(page.getByText('Model enabled', { exact: true })).toBeVisible()
  expect(llmSettingsRequests[0]).not.toHaveProperty('suggestions_enabled')
  await expect(suggestions).not.toBeChecked()
  await expect(local).toBeChecked()
  await suggestions.click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Cancel' }).click()
  expect(suggestionsRequests).toEqual([])
  await suggestions.click()
  await page.getByRole('button', { name: 'Enable suggestions' }).click()
  await expect(suggestions).toBeChecked()
  expect(suggestionsRequests).toEqual([{ suggestions_enabled: true }])
  expect(llmSettingsRequests).toHaveLength(1)
})

test('keeps the saved AI suggestion choice when the server rejects a change', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true, llmEnabled: true, llmActive: true })
  await page.route('**/api/admin/settings/llm', route => route.request().method() === 'PATCH'
    ? route.fulfill({ status: 503, json: { error: 'Suggestions unavailable' } })
    : route.fallback())
  await page.goto('/#/settings?tab=archive&section=llm')
  const suggestions = page.getByRole('switch', { name: 'AI filing suggestions' })
  await suggestions.click()
  await expect(page.getByRole('alert')).toContainText('Suggestions unavailable')
  await expect(suggestions).toBeChecked()
  await expect(suggestions).toBeEnabled()
})

test('keeps the similar-document switch contained and interactive', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()

  const toggle = page.getByRole('switch', { name: 'Offer filing suggestions from similar documents' })
  await expect(toggle).toBeChecked()
  const box = await toggle.boundingBox()
  expect(Math.round(box.width)).toBe(38)
  expect(Math.round(box.height)).toBe(22)
  await toggle.click()
  await expect(toggle).not.toBeChecked()
})

test('separates model-free matching saves from validated model settings', async ({ page }) => {
  const llmSettingsRequests = []
  const archiveMatchingRequests = []
  await mockAPI(page, {

    filingTreeChosen: true,
    llmSettingsRequests, archiveMatchingRequests,
    llmHasAPIKey: true,
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()

  const saveMatching = page.getByRole('button', { name: 'Save matching options' })
  await page.getByRole('switch', { name: 'Offer filing suggestions from similar documents' }).click()
  await saveMatching.click()
  await expect.poll(() => archiveMatchingRequests.length).toBe(1)
  expect(llmSettingsRequests).toEqual([])
  expect(archiveMatchingRequests[0]).toEqual({ archive_enabled: false, archive_review_threshold: 0.5, archive_auto_threshold: 0.9 })

  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  const saveModel = page.getByRole('button', { name: 'Enable model' })
  const testConnection = page.getByRole('button', { name: 'Test connection' })
  await expect(saveModel).toBeDisabled()
  await testConnection.click()
  await expect(saveModel).toBeEnabled()

  await page.getByLabel('Model service URL').fill('http://localhost:11435/v1')
  await expect(saveModel).toBeDisabled()
  await testConnection.click()
  await expect(saveModel).toBeEnabled()
  await page.getByLabel('Model', { exact: true }).fill('qwen2.5:14b')
  await expect(saveModel).toBeDisabled()
  await testConnection.click()
  await expect(saveModel).toBeEnabled()
  await page.getByLabel('API key (optional for local models)').fill('replacement-key')
  await expect(saveModel).toBeDisabled()
  await testConnection.click()
  await expect(saveModel).toBeEnabled()
  await page.getByLabel('Clear the saved API key when saving. Config-file and environment keys are unchanged.').check()
  await expect(saveModel).toBeDisabled()
  await page.getByRole('button', { name: 'Hosted model' }).click()
  await page.getByLabel('Model service URL').fill('https://models.example.test/v1')
  await page.getByLabel('Model', { exact: true }).fill('hosted-model')
  const egress = page.getByLabel('This model runs outside this machine. I understand document text will be sent to it.')
  await egress.check()
  await testConnection.click()
  await expect(saveModel).toBeEnabled()
  await egress.uncheck()
  await expect(saveModel).toBeDisabled()
})

test('preserves an enabled model when saving archive matching', async ({ page }) => {
  const llmSettingsRequests = []
  const archiveMatchingRequests = []
  await mockAPI(page, {

    filingTreeChosen: true,
    llmSettingsRequests, archiveMatchingRequests,
    llmEnabled: true,
    llmActive: true,
    llmEndpoint: 'https://models.example.test/v1',
    llmModel: 'archive-model',
    llmEgressAck: true,
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()

  await page.getByLabel(/Minimum similarity to suggest for review/).fill('0.9')
  await expect(page.getByRole('button', { name: 'Save matching options' })).toBeDisabled()
  await expect(page.getByRole('alert')).toBeVisible()
  await page.getByLabel(/Minimum similarity to suggest for review/).fill('0.85')
  if (await page.getByRole('dialog').count()) await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.getByRole('button', { name: 'Save matching options' }).click()
  await expect.poll(() => archiveMatchingRequests.length).toBe(1)
  expect(llmSettingsRequests).toEqual([])
  await page.reload()
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  await expect(page.getByLabel(/Minimum similarity to suggest for review/)).toHaveValue('0.85')
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Manage', exact: true }).click()
  await expect(page.getByLabel('Model service URL')).toHaveValue('https://models.example.test/v1')
  if (!await page.getByRole('dialog').count()) await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(page.getByLabel('Model', { exact: true })).toHaveValue('archive-model')
  await expect(page.getByLabel('This model runs outside this machine. I understand document text will be sent to it.')).toBeChecked()
  await expect(page.getByRole('switch', { name: 'AI filing suggestions' })).toBeVisible()
})

test('scrolls to reading controls when Change reveals them', async ({ page }) => {
  await page.setViewportSize({ width: 1100, height: 500 })
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/settings?tab=archive&section=llm')

  const research = page.getByRole('region', { name: 'Ask your documents settings' })
  const change = research.getByRole('button', { name: 'Change', exact: true })
  await change.scrollIntoViewIfNeeded()
  const content = page.locator('.archive-content')
  const before = await content.evaluate(node => node.scrollTop)

  await change.click()

  await expect(research.getByRole('radiogroup', { name: 'How much to read' })).toBeVisible()
  await expect.poll(() => content.evaluate(node => node.scrollTop)).toBeGreaterThan(before)
  await expect(research.locator('.cls-disc')).toBeFocused()
})

test('persists the reading amount independently without enabling the model', async ({ page }) => {
  const researchContextRequests = []
  const llmSettingsRequests = []
  await mockAPI(page, {

    filingTreeChosen: true,
    researchContextRequests,
    llmSettingsRequests,
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Change', exact: true }).click()

  const research = page.getByRole('region', { name: 'Ask your documents settings' })
  await expect(research.getByRole('radio', { name: /Balanced/ })).toBeChecked()

  await research.getByRole('radio', { name: /Detailed/ }).check()
  await research.getByRole('button', { name: 'Save reading amount' }).click()
  await expect.poll(() => researchContextRequests.length).toBe(1)
  await page.reload()
  await page.getByRole('button', { name: 'Change', exact: true }).click()
  await expect(research.getByRole('radio', { name: /Detailed/ })).toBeChecked()
  await expect(page.getByRole('button', { name: 'Set up model', exact: true })).toBeVisible()
  await expect(page.getByRole('switch', { name: 'AI filing suggestions' })).toHaveCount(0)
  expect(llmSettingsRequests).toEqual([])
})

test('keeps the reading amount out of model test, save, and disable payloads', async ({ page }) => {
  const llmSettingsRequests = []
  const llmTestRequests = []
  await mockAPI(page, {

    filingTreeChosen: true,
    llmSettingsRequests,
    llmTestRequests,
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Change', exact: true }).click()

  await page.getByRole('radio', { name: /Detailed/ }).check()
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await page.getByRole('button', { name: 'Test connection' }).click()
  await expect.poll(() => llmTestRequests.length).toBe(1)


  await page.getByRole('button', { name: 'Enable model' }).click()
  await expect.poll(() => llmSettingsRequests.length).toBe(1)
  expect(llmSettingsRequests[0].enabled).toBe(true)
  await expect(page.getByRole('radio', { name: /Detailed/ })).toBeChecked()
  await expect(page.getByRole('switch', { name: 'AI filing suggestions' })).toBeVisible()

  await page.getByRole('button', { name: 'Manage', exact: true }).click()
  await page.getByRole('button', { name: 'Disable model' }).click()
  await expect.poll(() => llmSettingsRequests.length).toBe(2)
  expect(llmSettingsRequests[1].enabled).toBe(false)
  expect(llmSettingsRequests[1]).not.toHaveProperty('suggestions_enabled')
  await expect(page.getByRole('radio', { name: /Detailed/ })).toBeChecked()
  await expect(page.getByRole('button', { name: 'Set up model', exact: true })).toBeVisible()
  await expect(page.getByRole('switch', { name: 'AI filing suggestions' })).toHaveCount(0)
  for (const payload of [...llmTestRequests, ...llmSettingsRequests]) {
    expect(payload).not.toHaveProperty('research_context_mode')
  }
  await page.reload()
  await page.getByRole('button', { name: 'Change', exact: true }).click()
  await expect(page.getByRole('radio', { name: /Balanced/ })).toBeChecked()
})

test('keeps the reading amount editable when its standalone save fails', async ({ page }) => {
  await mockAPI(page, {

    filingTreeChosen: true,
    researchContextMode: 'unexpected',
    researchContextSaveFailure: true,
    failureMessage: 'reading amount unavailable',
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Change', exact: true }).click()

  const research = page.getByRole('region', { name: 'Ask your documents settings' })
  await expect(research.getByRole('radio', { name: /Balanced/ })).toBeChecked()
  await research.getByRole('radio', { name: /Detailed/ }).check()
  await research.getByRole('button', { name: 'Save reading amount' }).click()
  await expect(page.getByText('reading amount unavailable')).toBeVisible()
  await expect(research.getByRole('radio', { name: /Detailed/ })).toBeChecked()
})

test('archive status and section search work while another badge is pending', async ({ page }) => {
  const apiRequests = []
  await mockAPI(page, { filingTreeChosen: true, apiRequests })
  let pending
  await page.route('**/api/admin/settings/preferences', route => { pending = route })
  await page.goto('/#/dashboard')
  await expect(page.locator('.metrics .metric')).toHaveCount(4)
  await page.goto('/#/settings?tab=archive')
  await expect.poll(() => !!pending).toBe(true)
  await expect(page.locator('.filing-row .status')).toHaveText('Configured')
  expect(apiRequests.filter(r => r.path === '/api/admin/setup/state')).toHaveLength(1)
  await expect(page.locator('.configuration-row[href*="preferences"] .status')).toHaveCount(0)
  const omni = page.getByRole('searchbox', { name: 'Search or run a command' })
  await omni.fill('scan processing')
  await page.getByRole('option', { name: 'Scan processing' }).click()
  await expect(page).toHaveURL(/section=scan-processing/)
  await pending.fulfill({ status: 503, json: { error: 'Not available' } })
  await expect(page.getByRole('radiogroup', { name: 'Archive serial number mode' })).toBeVisible()
})

test('connected apps are ready before watched folders arrive', async ({ page }) => {
  await mockAPI(page)
  let folders
  await page.route('**/api/watched-folders', route => { folders = route })
  await page.route('**/api/tokens/', route => route.fulfill({ json: { results: [
    { id: 2, user_id: 1, name: 'Test phone', source: 'mobile_pairing', scopes: 'documents:read' },
  ] } }))
  await page.goto('/#/settings')
  await expect(page.getByText('Test phone', { exact: true })).toBeVisible()
  await folders.fulfill({ status: 503, json: { error: 'Folders unavailable' } })
  await expect(page.getByRole('region', { name: 'Watched folders' })).toContainText('Folders unavailable')
  await expect(page.getByText('Test phone', { exact: true })).toBeVisible()
})

test('mounts only the selected settings surface', async ({ page }) => {
  const requestedPaths = []
  page.on('request', request => requestedPaths.push(new URL(request.url()).pathname))
  await mockAPI(page, {

    filingTreeChosen: true,
  })
  await page.goto('/#/settings?tab=archive&section=users')

  await expect(page.getByRole('button', { name: 'Users', exact: true })).toBeVisible()
  expect(requestedPaths).not.toContain('/api/tokens/')
  expect(requestedPaths).not.toContain('/api/decryption-passwords/')
  expect(requestedPaths).not.toContain('/api/groups/')
  expect(requestedPaths).not.toContain('/api/custom_fields/')
  expect(requestedPaths).not.toContain('/api/tags/')

  const groupsRequest = page.waitForRequest(request => new URL(request.url()).pathname === '/api/groups/')
  await page.getByRole('button', { name: 'Groups', exact: true }).click()
  await groupsRequest
  await expect(page.getByText(/No groups yet/)).toBeVisible()
  expect(requestedPaths).not.toContain('/api/custom_fields/')
  expect(requestedPaths).not.toContain('/api/tags/')
})

for (const recursive of [true, false]) {
  test(`describes watched-folder source safety with recursion ${recursive ? 'enabled' : 'disabled'}`, async ({ page }) => {
    await mockAPI(page, { filingTreeChosen: true, fsWatchRecursive: recursive })
    await page.goto('/#/settings?tab=archive&section=sources')
    await expect(page.getByText(/without moving, renaming or deleting the source/)).toBeVisible()
    await expect(page.getByText(recursive
      ? 'Subfolders are included.'
      : /Only files directly inside the folder are included/)).toBeVisible()
  })
}

test('refreshes intake owners after user creation in Archive configuration', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  const users = [{ id: 1, email: 'admin@example.test', display_name: 'Admin', role: 'admin' }]
  await page.route('**/api/admin/users', async route => {
    if (route.request().method() === 'POST') {
      users.push({ ...route.request().postDataJSON(), id: 2 })
      return route.fulfill({ json: { id: 2 } })
    }
    return route.fulfill({ json: { results: users } })
  })
  await page.goto('/#/settings?tab=archive&section=sources')
  const owner = page.getByRole('combobox', { name: 'Documents from it belong to', exact: true })
  await expect(owner).toHaveValue('admin@example.test')
  await page.getByRole('link', { name: 'People', exact: true }).click()
  const form = page.getByRole('form', { name: 'Create a user', exact: true })
  await form.getByLabel('Email', { exact: true }).fill('morgan@example.test')
  await form.getByLabel('Display name', { exact: true }).fill('Morgan')
  await form.getByLabel('Password', { exact: true }).fill('safe-test-password')
  await form.getByRole('button', { name: 'Create user', exact: true }).click()
  await page.getByRole('link', { name: 'Watched folder', exact: true }).click()
  await expect(owner.locator('option[value="morgan@example.test"]')).toHaveCount(1)
  await expect(owner).toHaveValue('admin@example.test')
})

test('keeps failed configuration reads out of editable forms', async ({ page }) => {
  await mockAPI(page, {

    filingTreeChosen: true,
    failPaths: ['/api/admin/settings/llm'],
    failureMessage: 'classification settings unavailable',
  })
  await page.goto('/#/settings?tab=archive&section=llm')

  await expect(page.getByText('classification settings unavailable')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Retry' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Enable model' })).toHaveCount(0)
  await expect(page.getByRole('radio', { name: /Apply when confident/ })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Save application mode' })).toHaveCount(0)
})

test('distinguishes mailbox and saved-view failures from empty data', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    failPaths: ['/api/email-accounts', '/api/saved_views/'],
    failureMessage: 'archive data unavailable',
  })
  await page.goto('/#/settings?tab=archive&section=mail')
  await expect(page.getByText('archive data unavailable')).toBeVisible()
  await expect(page.getByText('No mailboxes connected.')).toHaveCount(0)

  await page.evaluate(() => { location.hash = '#/views' })
  await expect(page.getByText('Could not load saved views', { exact: true })).toBeVisible()
  await expect(page.getByText('No saved views yet')).toHaveCount(0)
})

test('distinguishes a recent-document failure from an empty archive', async ({ page }) => {
  await mockAPI(page, {
    failPaths: ['/api/documents/'],
    failureMessage: 'recent documents unavailable',
  })
  await page.goto('/#/dashboard')

  await expect(page.getByText('recent documents unavailable')).toBeVisible()
  await expect(page.getByText('Nothing here yet.')).toHaveCount(0)
})

test('does not report healthy pipeline metrics when status fails', async ({ page }) => {
  await mockAPI(page, {
    failPaths: ['/api/stats/'],
    failureMessage: 'archive status unavailable',
  })
  await page.goto('/#/dashboard')

  await expect(page.locator('.metrics').getByText('archive status unavailable')).toHaveCount(2)
  await expect(page.getByText('pipeline healthy')).toHaveCount(0)
  await expect(page.getByText('none pending')).toHaveCount(0)
})

test('keeps capable member mailboxes in account settings', async ({ page }) => {
  await mockAPI(page, { userRole: 'member', capabilities: ['mailboxes'] })
  await page.goto('/#/settings')
  await expect(page.getByRole('heading', { name: 'Mailboxes' })).toBeVisible()
})

test('offers ready-made trees, focused sets, and file tools without blocking other settings', async ({ page }) => {
  await mockAPI(page)
  await page.goto('/#/settings?tab=archive&section=filing-tree')

  await expect(page.getByRole('heading', { name: 'Filing tree', exact: true })).toBeVisible()
  const filingTrees = page.locator('.preset-grid')
  await expect(filingTrees.getByText('Household', { exact: true })).toBeVisible()
  await expect(filingTrees.getByRole('radio', { name: /Solo/ })).toBeChecked()
  await expect(page.getByRole('button', { name: 'Review change' })).toBeEnabled()
  await expect(filingTrees.getByText('Blank', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Build your own' }).click()
  await expect(page.getByRole('button', { name: /Life admin/ })).toBeVisible()
  await expect(page.getByText('Choose at most one set in each numbered lane.')).toBeVisible()
  await page.getByRole('button', { name: 'Import or export' }).click()
  await expect(page.getByRole('button', { name: 'Folder layouts' })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Import a taxonomy file' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Export this filing tree' })).toBeVisible()
  await page.getByRole('link', { name: 'Classification', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'Suggestions' })).toBeVisible()
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(page.getByRole('button', { name: 'Local model', exact: true })).toBeVisible()
})

test('leaves ready-made choices unselected for an imported custom tree', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    currentPreset: 'solo',
    currentPresetBuiltIn: false,
    currentSetIDs: [],
    jdCategories: [
      { id: 11, code: 11, name: 'Imported identity', area_code: 10, area_name: 'Custom records' },
      { id: 49, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true },
    ],
  })
  await page.goto('/#/settings?tab=archive&section=filing-tree')

  await expect(page.locator('.current-tree')).toContainText('10–19 Custom records')
  await expect(page.locator('.current-tree')).toContainText('11 Imported identity')
  const readyMade = page.locator('.preset-grid')
  await expect(readyMade.locator('input[type="radio"]:checked')).toHaveCount(0)
  await expect(readyMade.locator('.preset-card.on')).toHaveCount(0)
  const review = page.getByRole('button', { name: 'Review change' })
  await expect(review).toBeDisabled()
  await readyMade.getByText('Household', { exact: true }).click()
  await expect(review).toBeEnabled()
})

test('creates, previews, and deletes Advanced folder layouts', async ({ page }) => {
  await mockAPI(page, {
    renderedLayouts: [{
      id: 4, name: 'Bills by year',
      path: 'Bills/{{ created_year }}/{{ title }}', uses_asn: false,
    }],
  })
  await page.goto('/#/settings?tab=archive&section=folder-layouts')

  await expect(page.getByRole('heading', { name: 'Folder layouts' })).toBeVisible()
  await expect(page.getByText('Bills by year', { exact: true })).toBeVisible()
  await expect(page.getByText('10-19 Home/13 Utilities.pdf', { exact: true })).toBeVisible()

  await page.getByLabel('Layout name').fill('Imported folders')
  await page.getByLabel('Path template').fill('Legacy/{{ asn }}/{{ title }}.pdf')
  await expect(page.getByRole('alert').getByText(/must not include file extension/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Create layout' })).toBeDisabled()
  await page.getByLabel('Path template').fill('Legacy/{{ asn }}/{{ title }}')
  await expect(page.getByText('Legacy/4021/March electricity bill.pdf', { exact: true })).toBeVisible()
  await expect(page.getByText('Uses archive serial number', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Create layout' }).click()

  const saved = page.getByRole('region', { name: 'Saved layouts' })
  await expect(saved.getByText('Imported folders', { exact: true })).toBeVisible()
  const imported = saved.locator('.layout-row').filter({ hasText: 'Imported folders' })
  await imported.getByRole('button', { name: 'Delete' }).click()
  const confirmation = page.getByRole('alertdialog', { name: 'Delete folder layout?' })
  await expect(confirmation).toBeVisible()
  await confirmation.getByRole('button', { name: 'Delete layout' }).click()
  await expect(saved.getByText('Imported folders', { exact: true })).toHaveCount(0)
})

test('keeps a folder layout when an automation blocks deletion', async ({ page }) => {
  await mockAPI(page, {
    renderedLayouts: [{
      id: 4, name: 'Bills by year',
      path: 'Bills/{{ created_year }}/{{ title }}', uses_asn: false,
    }],
    renderedLayoutDeleteConflict: 'folder layout is used by automations: File utility bills; remove those assignments first',
  })
  await page.goto('/#/settings?tab=archive&section=folder-layouts')

  const saved = page.getByRole('region', { name: 'Saved layouts' })
  const bills = saved.locator('.layout-row').filter({ hasText: 'Bills by year' })
  await bills.getByRole('button', { name: 'Delete' }).click()
  await page.getByRole('alertdialog', { name: 'Delete folder layout?' })
    .getByRole('button', { name: 'Delete layout' }).click()

  await expect(saved.getByRole('alert')).toContainText('File utility bills')
  await expect(saved.getByText('Bills by year', { exact: true })).toBeVisible()
})

test('lists every automation in run order', async ({ page }) => {
  await mockAPI(page, {
    automations: [
      {
        id: 18, name: 'Route tax records', enabled: true, order: 0,
        triggers: [{ type: 2 }],
        actions: [{ id: 1, type: 'assign_tags', params: { tag_ids: [] } }],
      },
      {
        id: 19, name: 'File utility bills', enabled: true, order: 1,
        triggers: [{ type: 2 }],
        actions: [{ id: 2, type: 'assign_tags', params: { tag_ids: [] } }],
      },
    ],
  })
  await page.goto('/#/automations')

  await expect(page.getByRole('button', { name: 'New automation' })).toBeVisible()
  await expect(page.locator('.automations-card').getByRole('heading', { name: 'Automations', exact: true })).toBeVisible()
  await expect(page.locator('.automation-list .rule-title')).toHaveText(['Route tax records', 'File utility bills'])
})

test('automation review links open the requested draft, test its edits and keep the filing system', async ({ page }) => {
  const { requests } = await mockFilingSystems(page, {
    automations: [
      { id: 7, name: 'Other rule', enabled: true, triggers: [{ type: 2 }], actions: [] },
      { id: 9, name: 'Bank statements', enabled: false, triggers: [{ type: 2, filter_title_matching: 'bank' }], actions: [] },
    ],
  })
  const tests = []
  await page.route('**/api/automations/test?system=S02', route => {
    tests.push({ method: route.request().method(), body: route.request().postDataJSON() })
    return route.fulfill({ json: { checked: 12, matches: [{ id: 148, title: 'June statement' }], untestable: 0 } })
  })
  await page.goto('/#/automations?edit=9&system=S02')
  const name = page.getByLabel('Automation name')
  await expect(name).toHaveValue('Bank statements')
  await expect(page.getByText(/Disabled\. You can enable this rule/)).toBeVisible()
  await page.getByLabel('Title filter 1').fill('statement')
  await page.getByRole('button', { name: 'Test rule' }).click()
  await expect(page.getByText('Matched 1 of 12 documents checked.')).toBeVisible()
  expect(tests).toEqual([{ method: 'POST', body: { triggers: [{ type: 2, filter_title_matching: 'statement' }] } }])
  const link = page.getByRole('link', { name: /June statement/ })
  await expect(link).toHaveAttribute('href', '#/doc/148?system=S02')
  await expect(link).toHaveAttribute('target', '_blank')
  await page.getByLabel('Title filter 1').fill('tax')
  await expect(link).toHaveCount(0)
  await page.evaluate(() => { location.hash = '#/automations?edit=7&system=S02' })
  await expect(name).toHaveValue('Other rule')
  await page.getByRole('button', { name: 'Cancel' }).click()
  await expect(page).toHaveURL(/#\/automations\?system=S02$/)
  await expect(page.getByRole('switch', { name: 'Bank statements enabled' })).toHaveAttribute('aria-checked', 'false')
  expect(requests.filter(r => r.path.startsWith('/api/automations') && r.method !== 'GET')).toEqual([])
})

test('automation review links never open a new editor for missing rules or read-only users', async ({ page }) => {
  const apiRequests = []
  const options = { apiRequests, userRole: 'admin' }
  await mockAPI(page, options)
  await page.goto('/#/automations?edit=99')
  await expect(page.getByRole('alert').filter({ hasText: 'unavailable in this filing system' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Save automation' })).toHaveCount(0)
  await page.getByRole('button', { name: 'Back to automations' }).click()
  await expect(page).toHaveURL(/#\/automations$/)
  options.userRole = 'member'
  await page.reload()
  await expect(page.getByRole('button', { name: 'View JSON' })).toBeVisible()
  await page.evaluate(() => { location.hash = '#/automations?edit=7' })
  await expect(page.getByRole('alert').filter({ hasText: 'Only an administrator' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Test rule' })).toHaveCount(0)
  expect(apiRequests.filter(r => r.path.startsWith('/api/automations') && r.method !== 'GET')).toEqual([])
})

test('automation rule tests use unsaved JSON filters only and distinguish untestable triggers', async ({ page }) => {
  const tests = []
  const writes = []
  await mockAPI(page, { automations: [], automationRequests: writes })
  await page.route('**/api/automations/test', route => {
    const body = route.request().postDataJSON()
    tests.push(body)
    const checked = body.triggers.some(t => t.type === 3) ? 10 : 0
    return route.fulfill({ json: { matches: [], checked, untestable: 1 } })
  })
  await page.goto('/#/automations')
  await page.getByRole('button', { name: 'New automation' }).click()
  await page.getByRole('button', { name: 'Edit as JSON' }).click()
  const json = page.getByLabel('Automation JSON')
  const run = page.getByRole('button', { name: 'Test rule' })
  await json.fill('{}')
  await run.click()
  await expect(page.getByText('Add at least one trigger.')).toBeVisible()
  const draft = { triggers: [{ type: '1' }], ask: { question: 'Classify?' }, actions: [{ type: 'assign_tags' }] }
  await json.fill(JSON.stringify(draft))
  await run.click()
  await expect(page.getByText(/Triggers skipped: 1/)).toBeVisible()
  await expect(page.getByText(/Matched 0/)).toHaveCount(0)
  draft.triggers.push({ type: '3', filter_has_tag: '5', filter_has_correspondent: '4' })
  await json.fill(JSON.stringify(draft))
  await expect(page.getByText(/Triggers skipped/)).toHaveCount(0)
  await run.click()
  await expect(page.getByText('Matched 0 of 10 documents checked.')).toBeVisible()
  await expect(page.getByText(/Triggers skipped: 1/)).toBeVisible()
  expect(tests).toEqual([
    { triggers: [{ type: 1 }] },
    { triggers: [{ type: 1 }, { type: 3, filter_has_tag: 5, filter_has_correspondent: 4 }] },
  ])
  expect(writes).toEqual([])
})

test('automation rule tests discard late matches after a builder change', async ({ page }) => {
  await mockAPI(page)
  let release
  const held = new Promise(resolve => { release = resolve })
  await page.route('**/api/automations/test', async route => {
    await held
    await route.fulfill({ json: { checked: 2, matches: [{ id: 9, title: 'Stale match' }], untestable: 0 } })
  })
  await page.goto('/#/automations?edit=7')
  const pending = page.waitForRequest('**/api/automations/test')
  await page.getByRole('button', { name: 'Test rule' }).click()
  await pending
  await page.getByRole('button', { name: 'Add another trigger' }).click()
  release()
  await expect(page.getByRole('button', { name: 'Test rule' })).toBeEnabled()
  await paintSettled(page)
  await expect(page.getByRole('link', { name: /Stale match/ })).toHaveCount(0)
})

test('opens the sentence builder from a starter pattern', async ({ page }) => {
  await mockAPI(page, {
    automations: [],
    correspondents: [{ id: 4, name: 'BESCOM' }],
  })
  await page.goto('/#/automations')

  await expect(page.getByRole('heading', { name: 'No automations yet' })).toBeVisible()
  await page.getByRole('button', { name: 'Tag by correspondent' }).click()

  await expect(page.getByRole('heading', { name: 'New automation' })).toBeVisible()
  await expect(page.getByLabel('Automation name')).toHaveValue('Tag by correspondent')
  await expect(page.getByLabel('Correspondent filter 1')).toBeVisible()
  await expect(page.getByLabel('Action 1', { exact: true })).toHaveValue('assign_tags')
  await expect(page.getByRole('switch', { name: 'Ask the AI model' })).toHaveAttribute('aria-checked', 'false')
  await expect(page.locator('.automations-card')).toHaveCount(0)
  await page.getByRole('button', { name: 'Cancel' }).click()
  await expect(page.getByRole('heading', { name: 'No automations yet' })).toBeVisible()
})

test('reorders custom automations with the keyboard drag handle', async ({ page }) => {
  const orderPatches = []
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (request.method() === 'PATCH' && /^\/api\/automations\/\d+$/.test(path)) {
      orderPatches.push({ path, body: request.postDataJSON() })
    }
  })
  await mockAPI(page, {
    automations: [
      { id: 18, name: 'First rule', enabled: true, order: 0, triggers: [{ type: 2 }], actions: [{ type: 'assign_tags', params: { tag_ids: [] } }] },
      { id: 20, name: 'Second rule', enabled: true, order: 1, triggers: [{ type: 2 }], actions: [{ type: 'assign_tags', params: { tag_ids: [] } }] },
    ],
  })
  await page.goto('/#/automations')

  await page.getByRole('button', { name: 'Move Second rule' }).press('ArrowUp')
  const titles = page.locator('.automations-card .automation-row .rule-title strong')
  await expect(titles.nth(0)).toHaveText('Second rule')
  await expect.poll(() => orderPatches).toEqual([
    { path: '/api/automations/20', body: { order: 0 } },
    { path: '/api/automations/18', body: { order: 1 } },
  ])
})

test('uses named folder-layout and typed custom-field automation controls', async ({ page }) => {
  await mockAPI(page, {
    renderedLayouts: [{ id: 4, name: 'Bills by year', path: 'Bills/{{ created_year }}/{{ title }}', uses_asn: false }],
    customFields: [
      { id: 12, name: 'Review status', data_type: 'select', extra_data: JSON.stringify({ choices: ['Needs review', 'Approved'] }) },
      { id: 13, name: 'invoice_total_gross', data_type: 'monetary', extra_data: '{}', managed_by: 'zugferd' },
    ],
    automationActions: [
      { kind: 'assign_storage_path', name: 'Assign folder layout', params: [{ name: 'storage_path_id', type: 'id', target_kind: 'rendered_layout' }] },
      { kind: 'assign_owner', name: 'Assign owner', params: [{ name: 'owner_id', type: 'id', target_kind: 'user' }] },
      { kind: 'assign_custom_field', name: 'Set custom field', params: [{ name: 'field_id', type: 'id', target_kind: 'custom_field' }, { name: 'value', type: 'value' }] },
    ],
    automations: [{
      id: 19, name: 'Prepare imported bills', enabled: true, order: 0,
      triggers: [{ type: 2 }],
      actions: [
        { id: 1, type: 'assign_storage_path', params: { storage_path_id: 4 } },
        { id: 2, type: 'assign_custom_field', params: { field_id: 12, value: 'Needs review' } },
        { id: 3, type: 'assign_owner', params: { owner_id: 2 } },
      ],
    }],
  })
  await page.goto('/#/automations')

  const row = page.locator('#automation-19')
  await expect(row.locator('.rule-sentence')).toContainText('use folder layout Bills by year')
  await expect(row.locator('.rule-sentence')).toContainText('set Review status to Needs review')
  await expect(row.locator('.rule-sentence')).toContainText('set owner Member · member@example.test')
  await row.getByRole('button', { name: 'Edit' }).click()

  await expect(page.getByRole('combobox', { name: 'Folder layout' })).toHaveValue('4')
  await expect(page.getByRole('combobox', { name: 'Owner' })).toHaveValue('2')
  const fields = page.getByRole('combobox', { name: 'Custom field', exact: true })
  await expect(fields).toHaveValue('12')
  await expect(page.getByRole('combobox', { name: 'Custom field value' })).toHaveValue('Needs review')
  await expect(fields.getByRole('option', { name: 'Invoice total (gross) · monetary' })).toHaveCount(1)
  await fields.selectOption('13')
  await expect(page.getByRole('spinbutton', { name: 'Custom field value' })).toBeVisible()
})

test('authors a bounded classifier question with answer branches', async ({ page }) => {
  const writes = []
  await mockAPI(page, {
    automations: [],
    automationRequests: writes,
    tags: [{ id: 12, name: 'Warranty', slug: 'warranty' }],
  })
  await page.goto('/#/automations')
  await page.getByRole('button', { name: 'New automation' }).click()

  await page.getByPlaceholder('Name, e.g. Tag utility bills').fill('Classify warranty proof')
  await page.getByLabel('Add filter to trigger 1').selectOption('filename')
  await page.getByLabel('Filename filter 1').fill('*.pdf')
  await page.getByRole('switch', { name: 'Ask the AI model' }).click()
  await page.getByLabel('Model question').fill('Is this valid warranty proof?')
  await page.getByLabel('Answer type').selectOption('choice')
  await page.getByLabel('Answer choice 1').fill('Warranty')
  await page.getByLabel('Answer choice 2').fill('Not warranty')
  await page.getByLabel('Answer for action 1').selectOption('Warranty')
  await page.getByLabel('Tags for action 1').selectOption('12')
  await page.getByRole('button', { name: 'Save automation' }).click()

  await expect.poll(() => writes.length).toBe(1)
  expect(writes[0].ask).toEqual({
    question: 'Is this valid warranty proof?',
    answer: { type: 'choice', choices: ['Warranty', 'Not warranty'] },
  })
  expect(writes[0].triggers).toEqual([expect.objectContaining({
    type: 2,
    filter_filename: '',
    filter_path: '',
  })])
  expect(writes[0].actions[0]).toEqual(expect.objectContaining({
    type: 'assign_tags',
    when: 'Warranty',
    params: { tag_ids: [12] },
  }))
})

test('reviews category mappings and applies the operator choice', async ({ page }) => {
  const requests = []
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (path.startsWith('/api/admin/setup/preset/')) requests.push({ path, body: request.postDataJSON() })
  })
  await mockAPI(page, {
    filingTreeChosen: true,
    currentPreset: 'freelance',
    currentSetIDs: presets.find(preset => preset.id === 'freelance').set_ids,
    presetCollisions: [{
      code: 22, existing: 'Briefs & plans', incoming: 'Orders & contracts',
      proposed_code: 26, resolved: false, suggested_replace: true,
      live_documents: 4, trashed_documents: 1,
    }],
  })
  await page.goto('/#/settings?tab=archive&section=filing-tree')
  await page.locator('.preset-grid').getByText('Small business', { exact: true }).click()
  await page.getByRole('button', { name: 'Review change' }).click()

  const review = page.locator('.review')
  await expect(review).toBeFocused()
  await expect(review.locator('.hash')).toHaveCount(0)
  await expect.poll(() => review.evaluate(element => {
    const top = element.getBoundingClientRect().top
    return top >= 0 && top < window.innerHeight
  })).toBe(true)

  const mapping = page.getByRole('group', { name: /22.*Briefs & plans.*Orders & contracts/ })
  await expect(mapping.getByText('4 live · 1 in Trash')).toBeVisible()
  await expect(mapping.getByRole('radio', { name: /Replace meaning in place.*recommended/ })).toBeChecked()
  await mapping.getByRole('radio', { name: /Add as 26/ }).check()
  await page.getByRole('button', { name: 'Apply reviewed change' }).click()
  await expect(page.getByText('Filing tree updated.', { exact: false })).toBeVisible()

  const apply = requests.find(request => request.path.endsWith('/apply'))
  expect(apply.body.remaps).toEqual({ 22: 26 })
})

test('requires review and a successful apply before Blank satisfies archive setup', async ({ page }) => {
  const options = {
    failPaths: ['/api/admin/setup/preset/apply'],
    failureMessage: 'Could not apply the filing tree.',
  }
  await mockAPI(page, options)
  const openBlankReview = async () => {
    await page.goto('/#/settings?tab=archive&section=filing-tree')
    await page.locator('.preset-grid').getByText('Blank', { exact: true }).click()
    const review = page.getByRole('button', { name: 'Review change' })
    await expect(review).toBeDisabled()
    await page.getByLabel('I understand that documents will remain in Inbox until I add categories.').check()
    await review.click()
    return page.getByRole('button', { name: 'Apply reviewed change' })
  }

  await (await openBlankReview()).click()
  await expect(page.getByText(options.failureMessage, { exact: true })).toBeVisible()
  await page.goto('/#/dashboard')
  await expect(page.getByText('Choose your filing tree', { exact: true })).toBeVisible()

  options.failPaths.length = 0
  await (await openBlankReview()).click()
  await expect(page.locator('.setup-reminder-settings')).toHaveCount(0)
  await expect(page.getByText('Current · blank', { exact: true })).toBeVisible()
  await expect(page.getByText('Filing tree updated.', { exact: false })).toBeVisible()
  await page.goto('/#/dashboard')
  await expect(page.getByRole('heading', { name: 'Add your first document' })).toBeVisible()
  await expect(page.getByText('Choose your filing tree', { exact: true })).toHaveCount(0)
})

test('retries filing-tree workspace loading without hiding other sections', async ({ page }) => {
  const options = {
    failPaths: ['/api/admin/setup/state'],
    failureMessage: 'Filing-tree settings unavailable.',
  }
  await mockAPI(page, options)
  await page.goto('/#/settings?tab=archive&section=filing-tree')
  await expect(page.getByText(options.failureMessage, { exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: 'People', exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Metadata', exact: true })).toBeVisible()

  options.failPaths.length = 0
  await page.getByRole('region', { name: 'Configuration content' })
    .getByRole('button', { name: 'Retry', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Ready-made', exact: true })).toBeVisible()
})

test('keeps the filing index neutral until a preset is applied', async ({ page }) => {
  const inbox = {
    id: 49, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true,
  }
  await mockAPI(page, {
    jdCategories: [inbox],
    jdCategoriesAfterPreset: [
      { id: 11, code: 11, name: 'Identity', area_code: 10, area_name: 'Life admin' },
      inbox,
    ],
  })
  await page.goto('/#/dashboard')

  const indexHeading = page.locator('.sidebar').getByText('Index', { exact: true })
  await expect(page.locator('.nav a[href="#/inbox"]')).toHaveCount(1)
  await expect(indexHeading).toHaveCount(0)

  await page.goto('/#/settings?tab=archive&section=filing-tree')
  await page.getByRole('button', { name: 'Review change' }).click()
  await page.getByRole('button', { name: 'Apply reviewed change' }).click()
  await expect(page.getByText('Current · solo', { exact: true })).toBeVisible()

  await page.goto('/#/dashboard')
  await expect(page.locator('.setup-reminder')).toHaveCount(0)
  await expect(indexHeading).toHaveCount(1)
  if ((page.viewportSize()?.width || 0) <= 860) {
    await page.getByRole('button', { name: 'Open navigation' }).click()
  }
  await page.locator('.area-toggle').filter({ hasText: 'Life admin' }).click()
  await expect(page.locator('a[href="#/documents?jd=11"]')).toContainText('Identity')
  await expect(page.locator('.jd-tree a[href="#/documents?jd=49"]')).toHaveCount(0)

  await page.goto('/#/settings')
  await expect(page.locator('.setup-reminder')).toHaveCount(0)
  await page.getByRole('link', { name: 'Archive configuration', exact: true }).click()
  await expect(page.getByRole('region', { name: 'Archive configuration' })).toBeVisible()
})

test('uses the demo category database id in document links', async ({ page }) => {
  await mockAPI(page, {
    jdCategories: [{
      id: 6, code: 21, name: 'Bank & card statements', area_code: 20, area_name: 'Money',
    }],
  })
  await page.goto('/#/demo')

  const link = page.getByRole('link', { name: /Browse the filing tree/ })
  await expect(link).toHaveAttribute('href', '#/documents?jd=6')
})

test('does not request a document for an invalid detail route', async ({ page }) => {
  const invalidRequests = []
  page.on('request', request => {
    if (new URL(request.url()).pathname.includes('/api/documents/not-a-number')) {
      invalidRequests.push(request.url())
    }
  })
  await mockAPI(page)
  await page.goto('/#/doc/not-a-number')

  await expect(page.getByText('Page not found.')).toBeVisible()
  expect(invalidRequests).toEqual([])
})

test('does not show all documents when the inbox category is unavailable', async ({ page }) => {
  const documentRequests = []
  page.on('request', request => {
    if (new URL(request.url()).pathname === '/api/documents/') documentRequests.push(request.url())
  })
  await mockAPI(page, { taxonomyFailure: true })
  await page.goto('/#/inbox')

  await expect(page.getByText('The inbox is unavailable.')).toBeVisible()
  expect(documentRequests).toEqual([])
})

test('loads the filing tree once for every archive screen', async ({ page }) => {
  let taxonomyRequests = 0
  page.on('request', request => {
    if (new URL(request.url()).pathname === '/api/jd/categories/') taxonomyRequests++
  })
  await mockAPI(page, {
    jdCategories: [{ id: 6, area_code: 20, area_name: 'Money', code: 22, name: 'Investments' }],
  })

  await page.goto('/#/documents')
  await expect(page.getByText('No documents match.')).toBeVisible()
  await page.evaluate(() => { location.hash = '#/views' })
  await expect(page.locator('.views-panel').getByRole('heading', { name: 'Views', exact: true })).toBeVisible()
  await page.evaluate(() => { location.hash = '#/automations' })
  await expect(page.getByText('Tag utility bills')).toBeVisible()
  await page.evaluate(() => { location.hash = '#/upload' })
  await expect(page.getByText('Drop documents here')).toBeVisible()
  await page.evaluate(() => { location.hash = '#/doc/42' })
  await expect(page.getByRole('heading', { name: 'Electricity bill' })).toBeVisible()

  expect(taxonomyRequests).toBe(1)
})

for (const screen of ['documents', 'search']) {
  test(`${screen} keeps prior results visible but inactive while replacing a query`, async ({ page }) => {
    const documents = [{ id: 42, title: 'Old receipt', created_at: 1780000000 }]
    await mockAPI(page, { documents, searchByQuery: { receipt: { results: documents } } })
    await page.goto(`/#/${screen}?q=receipt`)
    const previous = page.getByText('Old receipt', { exact: true })
    await expect(previous).toBeVisible()
    let pending
    await page.route(`**/api/${screen}/?*`, route => { pending = route })
    await page.evaluate(screen => { location.hash = `#/${screen}?q=invoice` }, screen)
    await expect.poll(() => !!pending).toBe(true)
    await expect(previous).toBeVisible()
    expect(await previous.evaluate(node => !!node.closest('[inert]'))).toBe(true)
    if (screen === 'documents') {
      await page.keyboard.press('j')
      await page.keyboard.press('Enter')
      await expect(page).toHaveURL(/documents\?q=invoice$/)
    }
    await pending.fulfill({ status: 403, json: { error: 'Cannot read these results' } })
    await expect(page.getByText('Cannot read these results')).toBeVisible()
    await expect(previous).toHaveCount(0)
  })
}

test('keeps the newest document filter response', async ({ page }) => {
  await mockAPI(page, {
    documentsByQuery: {
      slow: {
        delay: 300,
        documents: [{ id: 41, title: 'Old response', created_at: 1780000000, tags: [] }],
      },
      fast: {
        documents: [{ id: 42, title: 'Current response', created_at: 1780000000, tags: [] }],
      },
    },
  })

  const slowRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' && url.searchParams.get('q') === 'slow'
  })
  await page.goto('/#/documents?q=slow')
  await slowRequest
  await page.evaluate(() => { location.hash = '#/documents?q=fast' })

  await expect(page.getByText('Current response')).toBeVisible()
  await page.waitForTimeout(350)
  await expect(page.getByText('Old response')).toHaveCount(0)
})

test('keeps the newest document detail response', async ({ page }) => {
  await mockAPI(page, {
    documentDetails: {
      42: { delay: 300, document: { title: 'Old detail' } },
      43: { document: { title: 'Current detail' } },
    },
  })

  const oldRequest = page.waitForRequest(request => new URL(request.url()).pathname === '/api/documents/42')
  await page.goto('/#/doc/42')
  await oldRequest
  await page.evaluate(() => { location.hash = '#/doc/43' })

  await expect(page.getByRole('heading', { name: 'Current detail' })).toBeVisible()
  await page.waitForTimeout(350)
  await expect(page.getByRole('heading', { name: 'Old detail' })).toHaveCount(0)
})

test('searches by language alone and clears the active language', async ({ page }) => {
  await mockAPI(page, {
    languages: [{ code: 'hi', count: 1 }, { code: 'de', count: 1 }],
    searchByQuery: { '': { results: [{ id: 42, title: 'बिजली बिल', created_at: 1780000000 }] } },
  })
  const searches = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === '/api/search/') searches.push(url.searchParams.get('lang'))
  })
  await page.goto('/#/search?lang=hin')
  const hindi = page.getByRole('button', { name: 'Hindi (1)' })
  await expect(hindi).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByText('बिजली बिल')).toBeVisible()
  await page.getByRole('button', { name: 'German (1)' }).click()
  await expect.poll(() => searches).toEqual(['hin', 'de'])
  await page.getByRole('button', { name: 'all', exact: true }).click()
  await expect(page).toHaveURL(/#\/search$/)
  await expect(page.getByText('बिजली बिल')).toHaveCount(0)
})

test('runs a changed search once and keeps its newest response', async ({ page }) => {
  const queries = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === '/api/search/') queries.push(url.searchParams.get('q'))
  })
  await mockAPI(page, {
    searchByQuery: {
      paris: {
        delay: 300,
        results: [{ id: 41, title: 'Old Paris result', created_at: 1780000000 }],
      },
      london: {
        results: [{ id: 42, title: 'Current London result', created_at: 1780000000 }],
      },
    },
  })

  const firstRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/search/' && url.searchParams.get('q') === 'paris'
  })
  await page.goto('/#/search?q=paris')
  await firstRequest
  await page.getByPlaceholder('Search text or use jd:, tag:, from:…').fill('london')
  await page.getByRole('button', { name: 'Search', exact: true }).click()

  await expect(page.getByText('Current London result')).toBeVisible()
  await page.waitForTimeout(350)
  await expect(page.getByText('Old Paris result')).toHaveCount(0)
  expect(queries).toEqual(['paris', 'london'])
})

test('clearing an applied search cancels the request and leaves search usable', async ({ page }) => {
  await mockAPI(page, {
    searchByQuery: {
      paris: {
        delay: 1000,
        results: [{ id: 41, title: 'Canceled Paris result', created_at: 1780000000 }],
      },
      london: {
        results: [{ id: 42, title: 'Current London result', created_at: 1780000000 }],
      },
    },
  })
  const firstRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/search/' && url.searchParams.get('q') === 'paris'
  })
  await page.goto('/#/search?q=paris')
  const request = await firstRequest
  const canceled = page.waitForEvent('requestfailed', failed => failed === request)
  const input = page.getByPlaceholder('Search text or use jd:, tag:, from:…')
  const submit = page.getByRole('button', { name: 'Search', exact: true })
  await input.fill('')
  await submit.click()
  await canceled
  await expect(page).toHaveURL(/#\/search$/)
  await expect(page.getByText('Canceled Paris result')).toHaveCount(0)

  await submit.click()
  await input.fill('london')
  await submit.click()
  await expect(page.getByText('Current London result')).toBeVisible()
})


test('resets document pagination when route filters change', async ({ page }) => {
  await mockAPI(page, {
    documentsCount: 100,
    documents: [{ id: 42, title: 'Electricity bill', created_at: 1780000000, tags: [] }],
  })
  await page.goto('/#/documents')

  const secondPage = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' && url.searchParams.get('page') === '2'
  })
  await page.getByRole('button', { name: /Next/ }).click()
  await secondPage

  const filteredFirstPage = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' &&
      url.searchParams.get('page') === '1' && url.searchParams.get('jd_category_id') === '6'
  })
  await page.evaluate(() => { location.hash = '#/documents?jd=6' })
  await filteredFirstPage
  await expect(page.getByText(/Page 1 of 2/)).toBeVisible()
})

test('omits the shared filing address in a single-category Documents view', async ({ page }) => {
  await mockAPI(page, {
    documents: [{ id: 42, title: 'Electricity bill', jd_category_code: 16, created_at: 1780000000, tags: [] }],
  })
  await page.goto('/#/documents')
  await expect(page.locator('.document-row .filing-code')).toHaveText('16')

  await page.evaluate(() => { location.hash = '#/documents?jd=6' })
  await expect(page.locator('.document-row').getByText('Electricity bill')).toBeVisible()
  await expect(page.locator('.document-row .filing-code')).toHaveCount(0)
})

test('filters Documents by active share links', async ({ page }, testInfo) => {
  await mockAPI(page, {
    documents: [{ id: 42, title: 'Shared receipt', created_at: 1780000000, tags: [] }],
  })
  await page.goto('/#/documents?q=receipt&page=2')
  if (testInfo.project.name === 'mobile') {
    await page.getByRole('button', { name: 'Filters', exact: true }).click()
  }

  const filtered = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' &&
      url.searchParams.get('q') === 'receipt' &&
      url.searchParams.get('share_link') === 'active'
  })
  await page.getByRole('button', { name: 'Shared by me' }).click()
  await filtered
  await expect(page).toHaveURL(/#\/documents\?q=receipt&share_link=active$/)

  await page.getByRole('button', { name: 'Shared by me', exact: true }).click()
  await expect(page).toHaveURL(/#\/documents\?q=receipt$/)
})

for (const destination of ['changing filters', 'leaving the list']) {
  test(`offers Undo for a late Trash move after ${destination}`, async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop', 'Row Trash is a desktop action')
    const options = { restoreRequests: [], documents: [{ id: 42, title: 'Electricity bill' }] }
    await mockAPI(page, options)
    let pending
    await page.route('**/api/documents/42', route => { pending = route })
    await page.goto('/#/documents')
    await page.locator('.document-row').hover()
    await page.getByRole('button', { name: 'Trash Electricity bill', exact: true }).click()
    await page.getByRole('alertdialog').getByRole('button', { name: 'Move to trash' }).click()
    await expect.poll(() => pending?.request().method()).toBe('DELETE')

    const filtering = destination === 'changing filters'
    options.documents = [{ id: 43, title: 'Water bill' }]
    await page.evaluate(hash => { location.hash = hash }, filtering ? '#/documents?q=Water' : '#/doc/43')
    const current = filtering ? page.getByLabel('Select Water bill', { exact: true })
      : page.getByRole('heading', { name: 'Document 43', exact: true })
    await expect(current).toBeVisible()
    if (filtering) await current.check()
    await pending.fulfill({ status: 204 })
    if (filtering) options.documents.push({ id: 44, title: 'Water meter' })
    await page.locator('.notice').getByRole('button', { name: /Undo/ }).click()
    await expect(page.locator('.notice')).toContainText('Undone')
    expect(options.restoreRequests).toEqual([42])
    await expect(current).toBeVisible()
    if (filtering) {
      await expect(current).toBeChecked()
      await expect(page.getByLabel('Select Water meter', { exact: true })).toBeVisible()
    }
  })
}

test('Undo restores pagination after trashing the last row on a page', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop', 'Row Trash is a desktop action')
  const last = { id: 51, title: 'Last receipt' }
  const options = { documentsCount: 51, documents: [last], restoreRequests: [] }
  await mockAPI(page, options)
  await page.route('**/api/documents/51', route => {
    options.documentsCount = 50
    options.documents = [{ id: 50, title: 'Previous receipt' }]
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/documents?page=2')
  await page.locator('.document-row').hover()
  await page.getByRole('button', { name: 'Trash Last receipt' }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Move to trash' }).click()
  await expect(page).toHaveURL(/#\/documents$/)
  await expect(page.getByLabel('Select Previous receipt', { exact: true })).toBeVisible()
  options.documentsCount = 51
  await page.locator('.notice').getByRole('button', { name: /Undo/ }).click()
  const pager = page.getByRole('navigation', { name: 'Document pages' })
  await expect(pager).toContainText('Page 1 of 2')
  expect(options.restoreRequests).toEqual([51])
  options.documents = [last]
  await pager.getByRole('link', { name: 'Page 2', exact: true }).click()
  await expect(page.getByLabel('Select Last receipt', { exact: true })).toBeVisible()
})

test('keeps document controls outside named document links and labels filters', async ({ page }, testInfo) => {
  const restoreRequests = []
  await mockAPI(page, {
    tags: [{ id: 7, name: 'Tax' }],
    correspondents: [{ id: 8, name: 'Power company' }],
    restoreRequests,
    documentsCount: 51,
    documents: [{
      id: 42, title: 'Electricity bill', created_at: 1780000000, tags: ['Tax'],
      jd_category_code: 13, jd_category_name: 'Utilities', jd_area_name: 'Home',
    }, { id: 43, title: 'Water bill', created_at: 1780000000 }],
  })
  await page.goto('/#/documents')
  if (testInfo.project.name === 'mobile') {
    await page.getByRole('button', { name: 'Filters', exact: true }).click()
  }

  await expect(page.getByLabel('Filter by tag')).toBeVisible()
  await expect(page.getByLabel('Filter by correspondent')).toBeVisible()
  await expect(page.getByLabel('Filter by sensitivity')).toBeVisible()

  let row = page.locator('.document-row').filter({ hasText: 'Electricity bill' })
  let link = row.getByRole('link', { name: 'Electricity bill', exact: true })
  await expect(link).toBeVisible()
  await expect(link.locator('input, select, button')).toHaveCount(0)
  await expect(row.getByLabel('Select Electricity bill', { exact: true })).toBeVisible()
  await expect(row.getByLabel('Refile Electricity bill', { exact: true })).toHaveCount(1)
  if (testInfo.project.name === 'desktop') {
    await page.locator('body').press('j')
    await row.hover()
    const trash = row.getByRole('button', { name: 'Trash Electricity bill', exact: true })
    await trash.focus()
    await trash.press('Enter')
    await expect(page.getByRole('alertdialog', { name: 'Move document to trash?' })).toBeVisible()
    await page.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(page).toHaveURL(/#\/documents$/)

    await page.route('**/api/documents/42', route => route.request().method() === 'DELETE'
      ? route.fulfill({ status: 204 }) : route.fallback())
    let refresh
    await page.route('**/api/documents/?*', route => { refresh = route }, { times: 1 })
    const pager = page.getByRole('navigation', { name: 'Document pages' })
    await expect(pager).toBeVisible()
    await row.getByRole('checkbox').check()
    await row.hover()
    await trash.click()
    const dialog = page.getByRole('alertdialog')
    await dialog.getByRole('button', { name: 'Move to trash' }).click()
    await expect.poll(() => !!refresh).toBe(true)
    await expect(dialog).toHaveCount(0)
    await expect(row).toHaveCount(0)
    await expect(page.locator('.bulkbar')).toHaveCount(0)
    await expect(pager).toHaveCount(0)
    await page.getByLabel('Select Water bill', { exact: true }).check()
    await page.locator('.notice').getByRole('button', { name: /Undo/ }).click()
    await expect(link).toBeVisible()
    expect(restoreRequests).toEqual([42])
    await refresh.fulfill({ json: { count: 50, results: [{ id: 43, title: 'Water bill' }] } })
    await expect(pager).toBeVisible()
    await expect(page.getByLabel('Select Water bill', { exact: true })).toBeChecked()
  }

  await page.getByRole('button', { name: 'Grid', exact: true }).click()
  row = page.locator('.document-card').filter({ hasText: 'Electricity bill' })
  link = row.getByRole('link', { name: 'Electricity bill', exact: true })
  await expect(link).toBeVisible()
  await expect(link.locator('input, select, button')).toHaveCount(0)
  await expect(row.getByLabel('Select Electricity bill', { exact: true })).toBeVisible()
})

test('filters Documents to items without a correspondent', async ({ page }, testInfo) => {
  await mockAPI(page, {
    correspondents: [{ id: 8, name: 'Power company' }],
    documents: [{ id: 42, title: 'Unassigned bill', created_at: 1780000000, tags: [] }],
  })
  await page.goto('/#/documents')
  if (testInfo.project.name === 'mobile') {
    await page.getByRole('button', { name: 'Filters', exact: true }).click()
  }

  const filtered = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' &&
      url.searchParams.get('correspondents__isnull') === 'true' &&
      !url.searchParams.has('correspondents__id__in')
  })
  await page.getByLabel('Filter by correspondent').selectOption('__missing__')
  await filtered
  await expect(page).toHaveURL(/#\/documents\?correspondents__isnull=true$/)
  await expect(page.locator('.mobile-filter-chips')).toContainText('Correspondent: None')
})

test('collapses mobile document filters while retaining active chips and Clear all', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'mobile', 'mobile disclosure regression')
  await mockAPI(page, {
    tags: [{ id: 7, name: 'Tax' }],
    correspondents: [{ id: 8, name: 'Power company' }],
    documents: [{ id: 42, title: 'Electricity bill', created_at: 1780000000, tags: [] }],
  })
  await page.goto('/#/documents?tags__id__in=7&correspondents__id__in=8&sensitivity=restricted&share_link=active&created_at__gte=1780000000')

  const disclosure = page.getByRole('button', { name: 'Filters (5)', exact: true })
  await expect(disclosure).toBeVisible()
  await expect(disclosure).toHaveAttribute('aria-expanded', 'false')
  await expect(page.getByLabel('Filter by tag')).toBeHidden()
  const chips = page.getByRole('group', { name: 'Active document filters' })
  await expect(chips).toContainText('Tag: Tax')
  await expect(chips).toContainText('Correspondent: Power company')
  await expect(chips).toContainText('Restricted')
  await expect(chips).toContainText('Shared by me')

  await disclosure.click()
  await expect(page.getByLabel('Filter by tag')).toBeVisible()
  await expect(page.getByLabel('Filter by tag')).toHaveValue('7')
  await expect(page.getByLabel('Filter by correspondent')).toHaveValue('8')
  await chips.getByRole('button', { name: 'Clear all', exact: true }).click()
  await expect(page).toHaveURL(/#\/documents$/)
  await expect(chips).toHaveCount(0)
})

test('keeps full-width search above one wide-screen options row', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop', 'wide-screen layout regression')
  await page.setViewportSize({ width: 1568, height: 720 })
  await mockAPI(page)
  await page.goto('/#/documents')

  const searchRow = page.getByRole('group', { name: 'Document search' })
  const optionsRow = page.getByRole('group', { name: 'Document options' })
  const displayActions = optionsRow.getByRole('group', { name: 'Document display' })
  const search = searchRow.locator('input[type="search"]')
  const sort = displayActions.getByRole('combobox', { name: 'Sort documents' })
  const viewToggle = displayActions.locator('.seg')
  const refresh = displayActions.getByRole('button', { name: 'Refresh documents' })
  const sharedByMe = optionsRow.getByRole('button', { name: 'Shared by me' })
  const dateRange = optionsRow.getByRole('button', { name: 'Any date', exact: true })
  const heights = await Promise.all([search, sort, viewToggle, refresh, sharedByMe, dateRange]
    .map(async selector => Math.round((await selector.boundingBox()).height)))
  expect(new Set(heights).size).toBe(1)
  await expect(page.getByRole('link', { name: 'Manage tags' })).toHaveCount(0)

  const [searchBox, searchRowBox, firstFilter, dateBox, viewBox, refreshBox, sortBox] = await Promise.all([
    search.boundingBox(),
    searchRow.boundingBox(),
    optionsRow.getByRole('combobox').first().boundingBox(),
    dateRange.boundingBox(),
    viewToggle.boundingBox(),
    refresh.boundingBox(),
    sort.boundingBox(),
  ])
  expect(Math.abs(searchBox.width - searchRowBox.width)).toBeLessThanOrEqual(1)
  const centers = [firstFilter, dateBox, viewBox, refreshBox, sortBox]
    .map(box => box.y + box.height / 2)
  expect(Math.max(...centers) - Math.min(...centers)).toBeLessThanOrEqual(1)
  expect(viewBox.x - dateBox.x - dateBox.width).toBeGreaterThan(24)
  expect(refreshBox.x).toBeGreaterThan(viewBox.x)
  expect(sortBox.x).toBeGreaterThan(refreshBox.x)
  expect(firstFilter.y).toBeGreaterThan(searchBox.y)
})

test('stepping through results returns to the same filters and only still-visible selections', async ({ page }) => {
  const options = {
    filingTreeChosen: true,
    documents: [
      { id: 43, title: 'First bill', created_at: 1780000000 },
      { id: 42, title: 'Electricity bill', created_at: 1780000000 },
      { id: 18, title: 'Water bill', created_at: 1780000000 },
    ],
    documentSensitivity: 'restricted',
  }
  await mockAPI(page, options)
  await page.goto('/#/documents?q=bill&ordering=title')
  await page.getByLabel('Select First bill').check()
  await page.getByLabel('Select Water bill').check()
  await page.getByRole('link', { name: 'First bill', exact: true }).click()
  const previous = page.getByRole('button', { name: 'Previous document' })
  const next = page.getByRole('button', { name: 'Next document' })
  await expect(previous).toBeDisabled()
  const previews = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/preview/')) previews.push(url.pathname)
  })
  await page.getByRole('button', { name: 'Reveal preview', exact: true }).click()
  await expect.poll(() => previews).toEqual(['/preview/43'])
  await next.click()
  await expect(page.locator('.title-rename')).toHaveText('Electricity bill')
  await expect(page.getByRole('button', { name: 'Reveal preview', exact: true })).toBeVisible()
  await next.click()
  await expect(page).toHaveURL(/#\/doc\/18$/)
  await expect(next).toBeDisabled()
  await previous.click()
  await expect(page).toHaveURL(/#\/doc\/42$/)
  options.documents.shift()
  await page.getByRole('button', { name: 'Back to results' }).click()
  await expect(page).toHaveURL(/#\/documents\?q=bill&ordering=title$/)
  await expect(page.getByLabel('Select Water bill')).toBeChecked()
  await expect(page.locator('.bulkbar')).toContainText('1 selected')
  await expect(page.getByText('First bill')).toHaveCount(0)
  await expect(page.locator('.document-row.cursor')).toContainText('Electricity bill')
  expect(previews).toEqual(['/preview/43'])
  await page.goto('/#/doc/18')
  await expect(page.getByRole('link', { name: 'All documents' })).toBeVisible()
  await expect(previous).toHaveCount(0)
})

test('document pagination survives detail navigation, history and reload', async ({ page }, testInfo) => {
  await mockAPI(page, { documentsCount: 743 })
  await page.route('**/api/documents/?*', route => {
    const params = new URL(route.request().url()).searchParams
    const current = Number(params.get('page') || 1)
    return route.fulfill({ json: {
      count: 743,
      results: [{ id: 42, title: `Receipt on page ${current}`, created_at: 1780000000, tags: [] }],
    } })
  })
  await page.goto('/#/documents?q=receipt&ordering=title')
  const pager = page.getByRole('navigation', { name: 'Document pages' })
  await pager.getByRole('link', { name: 'Page 3', exact: true }).click()
  await expect(page).toHaveURL(/q=receipt&ordering=title&page=3$/)
  await expect(page.getByText('Receipt on page 3', { exact: true })).toBeVisible()
  const documentLink = page.getByText('Receipt on page 3', { exact: true })
  if (testInfo.project.name === 'mobile') await documentLink.tap()
  else await documentLink.click()
  await expect(page).toHaveURL(/#\/doc\/42$/)
  await page.goBack()
  await expect(page.getByText('Receipt on page 3', { exact: true })).toBeVisible()
  await expect(pager.getByRole('link', { name: 'Page 3', exact: true })).toHaveAttribute('aria-current', 'page')
  await page.reload()
  await expect(page.getByText('Receipt on page 3', { exact: true })).toBeVisible()
  await pager.getByRole('link', { name: 'Page 15', exact: true }).click()
  await expect(page.getByText('Receipt on page 15', { exact: true })).toBeVisible()
  await expect(pager.getByRole('button', { name: 'Next page' })).toBeDisabled()
  await page.goBack()
  await expect(page.getByText('Receipt on page 3', { exact: true })).toBeVisible()
  await page.goForward()
  await expect(page.getByText('Receipt on page 15', { exact: true })).toBeVisible()
  await pager.getByRole('link', { name: 'Page 1', exact: true }).click()
  await expect(page).toHaveURL(/q=receipt&ordering=title$/)
  await expect(pager.getByRole('button', { name: 'Previous page' })).toBeDisabled()
  // A middle page exercises both ellipses on narrow screens.
  if (testInfo.project.name === 'mobile') await page.setViewportSize({ width: 320, height: 740 })
  await page.goto('/#/documents?page=8')
  await expect(pager.getByRole('link', { name: 'Page 8', exact: true })).toHaveAttribute('aria-current', 'page')
  expect(await pager.getByRole('link').allTextContents()).toEqual(['1', '7', '8', '9', '15'])
  const bounds = await pager.locator('.page-links').boundingBox()
  const container = await pager.boundingBox()
  expect(bounds.x).toBeGreaterThanOrEqual(container.x)
  expect(bounds.x + bounds.width).toBeLessThanOrEqual(container.x + container.width)
  await pager.screenshot({ path: testInfo.outputPath('document-pagination.png') })
})

test('document pagination preserves dates and resets on filter or sort changes', async ({ page }, testInfo) => {
  await mockAPI(page, {
    documentsCount: 743,
    documents: [{ id: 42, title: 'Receipt', created_at: 1780000000, tags: [] }],
  })
  await page.goto('/#/documents?page=3')
  if (testInfo.project.name === 'mobile') {
    await page.getByRole('button', { name: 'Filters', exact: true }).click()
  }
  await page.getByRole('button', { name: 'Any date', exact: true }).click()
  const dateFrom = page.getByLabel('Created on or after', { exact: true })
  await expect(dateFrom).toHaveAttribute('type', 'text')
  await expect(dateFrom).toHaveAttribute('placeholder', 'yyyy-mm-dd')
  await expect(page.getByRole('button', { name: 'Choose Created on or after' })).toBeVisible()
  await dateFrom.fill('2026-09-01')
  await dateFrom.press('Tab')
  await expect(page).toHaveURL(/#\/documents\?created_at__gte=1788220800$/)
  await page.getByLabel('Created on or before', { exact: true }).fill('2026-09-30')
  await page.getByLabel('Created on or before', { exact: true }).press('Tab')
  await page.getByRole('button', { name: 'Done', exact: true }).click()
  const pager = page.getByRole('navigation', { name: 'Document pages' })
  await pager.getByRole('link', { name: 'Page 3', exact: true }).click()
  await page.reload()
  if (testInfo.project.name === 'mobile') {
    await page.getByRole('button', { name: 'Filters (1)', exact: true }).click()
  }
  const activeDateRange = page.getByRole('button', { name: '2026-09-01 – 2026-09-30', exact: true })
  await expect(activeDateRange).toBeVisible()
  await activeDateRange.click()
  await expect(page.getByLabel('Created on or after', { exact: true })).toHaveValue('2026-09-01')
  await expect(page.getByLabel('Created on or before', { exact: true })).toHaveValue('2026-09-30')
  await page.getByRole('button', { name: 'Done', exact: true }).click()
  await expect(pager).toContainText('Page 3 of 15')
  const sorted = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' && url.searchParams.get('page') === '1'
      && url.searchParams.get('ordering') === 'title'
      && url.searchParams.get('created_at__gte') === '1788220800'
      && url.searchParams.get('created_at__lte') === '1790812799'
  })
  await page.getByLabel('Sort documents').selectOption('title')
  await sorted
  await expect(pager).toContainText('Page 1 of 15')
  await page.goBack()
  await expect(pager).toContainText('Page 3 of 15')
  await page.getByRole('button', { name: '2026-09-01 – 2026-09-30', exact: true }).click()
  await page.getByRole('button', { name: 'Clear dates' }).click()
  await expect(page).not.toHaveURL(/created_at__(?:gte|lte)=/)
  await expect(page.getByRole('button', { name: 'Any date', exact: true })).toBeVisible()
})

test('document pagination corrects invalid and vanished pages without trapping history', async ({ page }) => {
  const options = { documentsCount: 101, documents: [{ id: 42, title: 'Receipt', created_at: 1780000000, tags: [] }] }
  await mockAPI(page, options)
  await page.goto('/#/documents?page=3')
  const pager = page.getByRole('navigation', { name: 'Document pages' })
  await expect(pager).toContainText('Page 3 of 3')
  options.documentsCount = 100
  await page.getByRole('button', { name: 'Refresh documents', exact: true }).click()
  await expect(page).toHaveURL(/#\/documents\?page=2$/)
  await expect(pager).toContainText('Page 2 of 2')
  await pager.getByRole('link', { name: 'Page 1', exact: true }).click()
  await page.goto('/#/documents?page=999')
  await expect(page).toHaveURL(/#\/documents\?page=2$/)
  await page.goBack()
  await expect(page).toHaveURL(/#\/documents$/)
  for (const value of ['-1', 'abc', '2.5']) {
    await page.goto(`/#/documents?page=${value}`)
    await expect(page).toHaveURL(/#\/documents$/)
    await expect(pager).toContainText('Page 1 of 2')
  }
})

test('inbox pagination keeps its scope through detail and browser Back', async ({ page }) => {
  await mockAPI(page, {
    documentsCount: 150,
    jdCategories: [{ id: 49, code: 49, name: 'Inbox', area_code: 40, system: true }],
    documents: [{ id: 42, title: 'Unfiled receipt', created_at: 1780000000, tags: [] }],
  })
  await page.goto('/#/inbox')
  const thirdPage = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' && url.searchParams.get('page') === '3'
      && !!url.searchParams.get('jd_category_id')
  })
  await page.getByRole('link', { name: 'Page 3', exact: true }).click()
  await thirdPage
  await expect(page).toHaveURL(/#\/inbox\?page=3$/)
  await page.getByText('Unfiled receipt', { exact: true }).click()
  await expect(page).toHaveURL(/#\/doc\/42$/)
  await page.goBack()
  await expect(page.getByRole('navigation', { name: 'Document pages' })).toContainText('Page 3 of 3')
})

test('opens dashboard views through user-facing document routes', async ({ page }) => {
  const filters = {
    q: 'distribution advice',
    tags__id__in: '2',
    correspondents__id__in: '3',
    jd_category_id: '6',
    sensitivity: 'confidential',
    ordering: 'title',
  }
  await mockAPI(page, {
    savedViews: [{
      id: 8,
      name: '22 Investments',
      filter_json: JSON.stringify(filters),
      position: 0,
      shared: false,
    }],
  })
  await page.goto('/#/dashboard')

  await expect(page.getByRole('link', { name: 'New view' })).toHaveAttribute('href', '#/views?new=1')
  const view = page.locator('.views a.view').filter({ hasText: '22 Investments' })
  await expect(view).toHaveCount(1)
  const href = await view.getAttribute('href')
  const linkParams = new URLSearchParams(href.split('?')[1])
  for (const [key, value] of Object.entries(filters)) {
    if (key === 'jd_category_id') continue
    expect(linkParams.get(key)).toBe(value)
  }
  expect(linkParams.get('jd')).toBe(filters.jd_category_id)
  expect(linkParams.has('jd_category_id')).toBe(false)

  const documentRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' &&
      url.searchParams.get('jd_category_id') === filters.jd_category_id &&
      url.searchParams.get('q') === filters.q
  })
  await view.click()
  const requestParams = new URL((await documentRequest).url()).searchParams
  for (const [key, value] of Object.entries(filters)) {
    expect(requestParams.get(key)).toBe(value)
  }
  await expect(page).toHaveURL(/#\/documents\?.*jd=6/)
  expect(page.url()).not.toContain('jd_category_id')
})

test('starts view creation from the dashboard action', async ({ page }) => {
  await mockAPI(page)
  await page.goto('/#/dashboard')

  await expect(page.getByText('No saved views yet.')).toBeVisible()
  await page.getByRole('link', { name: 'New view' }).click()
  await expect(page).toHaveURL(/#\/views\?new=1$/)
  await expect(page.locator('.view-builder').getByRole('heading', { name: 'New view' })).toBeVisible()
  await expect(page.getByLabel('View name')).toBeFocused()
})

test('stores new saved views as one canonical query', async ({ page }) => {
  await mockAPI(page, {
    jdCategories: [{ id: 6, code: 22, name: 'Investments', area_code: 20, area_name: 'Money', is_area: false }],
    customFields: [
      { id: 12, name: 'Payment receipt', data_type: 'documentlink' },
      { id: 13, name: 'invoice_number', data_type: 'text', managed_by: 'zugferd' },
    ],
  })
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'New view' }).click()
  const dialog = page.locator('.view-builder')
  for (const filter of ['q', 'jd', 'sens', 'fieldPresence', 'dates']) {
    await dialog.getByLabel('Add view filter').selectOption(filter)
  }
  await dialog.getByLabel('View name').fill('Private investments')
  await dialog.getByLabel('Query').fill('"distribution advice"')
  await dialog.getByLabel('Filing category', { exact: true }).selectOption('6')
  await dialog.getByLabel('Sensitivity', { exact: true }).selectOption('confidential')
  await expect(dialog.getByLabel('Custom field value').getByRole('option', { name: 'Has value — Invoice number' })).toHaveCount(1)
  await dialog.getByLabel('Custom field value').selectOption({ label: 'Missing value — Payment receipt' })
  await expect(dialog.getByLabel('Document date from', { exact: true })).toHaveAttribute('placeholder', 'yyyy-mm-dd')
  await dialog.getByLabel('Document date from', { exact: true }).fill('2026-01-01')
  await dialog.getByLabel('Document date from', { exact: true }).press('Tab')
  await dialog.getByLabel('Document date to', { exact: true }).fill('2026-12-31')
  await dialog.getByLabel('Document date to', { exact: true }).press('Tab')
  await expect(dialog.getByText('Matches 0 documents', { exact: false })).toBeVisible()

  const saveRequest = page.waitForRequest(request => {
    return new URL(request.url()).pathname === '/api/saved_views/' && request.method() === 'POST'
  })
  await dialog.getByRole('button', { name: 'Save view' }).click()
  const payload = (await saveRequest).postDataJSON()
  expect(JSON.parse(payload.filter_json)).toEqual({
    q: '"distribution advice" jd:22 -has-field:"Payment receipt" sensitivity:confidential date:>=2026-01-01 date:<=2026-12-31',
  })
})

test('prepares a recurring document view before the first payslip arrives', async ({ page }) => {
  await mockAPI(page)
  for (const [path, id] of [['tags', 7], ['correspondents', 9]]) {
    await page.route(`**/api/${path}/`, route => {
      if (route.request().method() !== 'POST') return route.fallback()
      if (route.request().postDataJSON().name === 'Taken') {
        return route.fulfill({ status: 409, json: { code: 'conflict', error: 'Name already in use' } })
      }
      return route.fulfill({ status: 201, json: { id } })
    })
  }
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'New recurring view' }).click()
  await page.getByLabel('View name').fill('Loan application')
  await page.getByLabel('First month').fill('2031-01')
  await page.getByLabel('Last month').fill('2031-06')
  const save = page.getByRole('button', { name: 'Save view' })
  const tag = page.getByLabel('Document type or tag')
  await tag.selectOption({ label: 'Create tag' })
  const name = page.getByLabel('New tag name')
  await expect(name).toBeFocused()
  await name.fill('Taken')
  await name.press('Enter')
  await expect(page.getByRole('alert')).toContainText('Name already in use')
  await expect(save).toBeDisabled()
  await name.fill(' Payslip ')
  await page.getByRole('button', { name: 'Create', exact: true }).click()
  await expect(tag).toHaveValue('7')
  await tag.selectOption({ label: 'Create tag' })
  await page.keyboard.press('Escape')
  await expect(tag).toBeFocused()
  await expect(tag).toHaveValue('7')

  const sender = page.getByLabel('Sender', { exact: true })
  await sender.selectOption({ label: 'Create correspondent' })
  const employer = page.getByLabel('New correspondent name')
  await employer.fill('Orchard Works')
  await employer.press('Enter')
  await expect(sender).toHaveValue('Orchard Works')
  await expect(page.getByText('Matches 0 documents', { exact: false })).toBeVisible()
  const request = page.waitForRequest(req => req.method() === 'POST' && new URL(req.url()).pathname === '/api/saved_views/')
  await save.click()
  expect(JSON.parse((await request).postDataJSON().filter_json)).toEqual({
    tags__id__in: [7], q: 'sender:"Orchard Works"',
    coverage: { from: '2031-01', to: '2031-06', basis: 'issued' },
  })
})

test('checks missing documents by sender, type and month range across years', async ({ page }) => {
  await page.clock.setFixedTime(new Date(2026, 5, 12))
  const savedViews = []
  await mockAPI(page, { savedViews, userRole: 'member', capabilities: ['share_views'],
    tags: [{ id: 7, name: 'Invoice' }], correspondents: [{ id: 9, name: 'Acme "East"' }] })
  await page.route('**/api/saved_views/', route => {
    if (route.request().method() !== 'POST') return route.fallback()
    savedViews.push({ ...route.request().postDataJSON(), id: 31 })
    return route.fulfill({ json: { id: 31 }, status: 201 })
  })
  await page.route('**/api/saved_views/31/coverage?*', route => {
    const params = new URL(route.request().url()).searchParams
    const months = Array(12).fill(0)
    if (params.get('year') === '2025' && params.get('basis') === 'service') months[12 - Number(params.get('start_month') || 1)] = 2
    return route.fulfill({ json: { months, unknown: 1 } })
  })
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'New recurring view' }).click()
  await page.getByLabel('View name').fill('Quarterly audit')
  await expect(page.getByRole('option', { name: /^Create (tag|correspondent)$/ })).toHaveCount(0)
  await page.getByLabel('Document type or tag').selectOption('7')
  await page.getByLabel('Sender', { exact: true }).selectOption({ label: 'Acme "East"' })
  await page.getByLabel('First month').fill('2025-12')
  await page.getByLabel('Last month').fill('2025-11')
  const save = page.getByRole('button', { name: 'Save view' })
  await expect(save).toBeDisabled()
  await page.getByLabel('Last month').fill('2026-02')
  await page.getByLabel('Date basis').selectOption('service')
  await save.click()
  await expect(page.getByRole('button', { name: 'December 2025 2 documents' })).toBeVisible()
  expect(JSON.parse(savedViews[0].filter_json)).toEqual({
    q: 'sender:"Acme \\"East\\""',
    tags__id__in: [7],
    coverage: { from: '2025-12', to: '2026-02', basis: 'service' },
  })
  await expect(page.getByRole('button', { name: /November 2025/ })).toHaveCount(0)
  await page.getByRole('button', { name: 'Next year' }).click()
  await expect(page.getByRole('button', { name: 'January 2026 No match' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'February 2026 No match' })).toBeVisible()
  await expect(page.getByRole('button', { name: /March 2026/ })).toHaveCount(0)
  await page.reload()
  await expect(page.getByRole('button', { name: 'December 2025 2 documents' })).toBeVisible()
  await page.getByRole('button', { name: 'Edit Quarterly audit' }).click()
  await expect(page.getByLabel('Sender', { exact: true })).toHaveValue('Acme "East"')
  await expect(page.getByLabel('Document type or tag')).toHaveValue('7')
  await expect(page.getByLabel('Last month')).toHaveValue('2026-02')
  const original = JSON.parse(savedViews[0].filter_json)
  await page.getByLabel('Year starts in').selectOption('4')
  await page.locator('button[form="view-editor-form"]').click()
  await expect(page.getByRole('button', { name: 'February 2026 No match' })).toBeVisible()
  expect(JSON.parse(savedViews[0].filter_json)).toEqual({
    ...original, coverage: { ...original.coverage, start_month: 4 },
  })
  await page.reload()
  await expect(page.getByRole('button', { name: 'January 2026 No match' })).toBeVisible()
  await page.getByText('Matched months (1)').click()
  await expect(page.getByRole('button', { name: 'December 2025 2 documents' })).toBeVisible()
})

test('reopens custom-field presence views and keeps browser navigation stable', async ({ page }) => {
  const query = 'type:invoice -has-field:"Payment receipt"'
  await mockAPI(page, {
    customFields: [{ id: 12, name: 'Payment receipt', data_type: 'documentlink' }],
    savedViews: [{ id: 9, name: 'Invoices missing receipts', filter_json: JSON.stringify({ q: query }), shared: false }],
  })
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'Edit Invoices missing receipts' }).click()
  const dialog = page.locator('.view-builder')
  await expect(dialog.getByLabel('Query')).toHaveValue('type:invoice')
  await expect(dialog.getByLabel('Custom field value')).toHaveValue(
    JSON.stringify({ name: 'Payment receipt', missing: true }),
  )
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()

  const documentRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' && url.searchParams.get('q') === query
  })
  await page.getByRole('link', { name: /Invoices missing receipts/ }).click()
  await documentRequest
  await expect(page).toHaveURL(/#\/documents\?q=/)
  await page.goBack()
  await expect(page).toHaveURL(/#\/views$/)
  await page.goForward()
  await expect(page).toHaveURL(/#\/documents\?q=/)
})

test('keeps an invalid saved view open with the server error', async ({ page }) => {
  await mockAPI(page, {
    savedViewCreateError: 'filter key q: no tag value matches "missing" at byte 0',
  })
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'New view' }).click()
  const dialog = page.locator('.view-builder')
  await dialog.getByLabel('Add view filter').selectOption('q')
  await dialog.getByLabel('View name').fill('Missing tag')
  await dialog.getByLabel('Query').fill('tag:missing')
  await dialog.getByRole('button', { name: 'Save view' }).click()

  await expect(dialog).toBeVisible()
  await expect(dialog.getByRole('alert')).toHaveText('filter key q: no tag value matches "missing" at byte 0')
  await expect(dialog.getByRole('button', { name: 'Save view' })).toBeEnabled()
})

test('edits saved views in place and keeps drafts after a rejected save', async ({ page }) => {
  const options = {
    savedViews: [{ id: 8, name: 'Investments', filter_json: '{"q":"jd:22"}', shared: true }],
    failPaths: ['/api/saved_views/8'],
    failureStatus: 409,
    failureMessage: 'a saved view with that name already exists',
  }
  await mockAPI(page, options)
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'Edit Investments', exact: true }).click()
  const dialog = page.locator('.view-builder')
  await expect(dialog.getByLabel('View name')).toBeFocused()
  await expect(dialog.getByLabel('Query')).toHaveValue('jd:22')
  await expect(dialog.getByRole('switch', { name: 'Share this view' })).toHaveAttribute('aria-checked', 'true')
  await dialog.getByLabel('View name').fill('Unsaved name')
  await dialog.getByLabel('Query').fill('discarded')
  await dialog.getByRole('button', { name: 'Delete view' }).click()
  await expect(page.getByRole('alertdialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  await expect(dialog.getByLabel('View name')).toHaveValue('Unsaved name')
  await page.keyboard.press('Escape')
  await expect(page.getByRole('link', { name: /Investments/ })).toBeVisible()
  await page.getByRole('button', { name: 'New view' }).click()
  await expect(page.locator('.view-builder').getByLabel('View name')).toHaveValue('')
  await expect(page.locator('.view-builder').getByLabel('Query')).toHaveCount(0)
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()

  await page.getByRole('button', { name: 'Edit Investments', exact: true }).click()
  await expect(dialog.getByLabel('View name')).toHaveValue('Investments')
  await expect(dialog.getByLabel('Query')).toHaveValue('jd:22')
  await dialog.getByLabel('View name').fill('Private investments')
  await dialog.getByLabel('Query').fill('jd:22 -is:trash')
  await dialog.getByRole('switch', { name: 'Share this view' }).click()
  await dialog.getByRole('button', { name: 'Save changes' }).click()
  await expect(dialog.getByRole('alert')).toHaveText(options.failureMessage)
  await expect(dialog.getByLabel('View name')).toHaveValue('Private investments')
  await expect(dialog.getByLabel('Query')).toHaveValue('jd:22 -is:trash')
  options.failPaths.length = 0
  await dialog.getByRole('button', { name: 'Save changes' }).click()
  await expect(dialog).toHaveCount(0)
  await page.reload()
  await expect(page.getByRole('button', { name: 'Edit Investments', exact: true })).toHaveCount(0)
  const view = page.getByRole('link', { name: /Private investments/ })
  await expect(view).not.toContainText('Shared')
  await view.click()
  expect(new URLSearchParams(page.url().split('?')[1]).get('q')).toBe('jd:22 -is:trash')
})

test('editing legacy saved views preserves multi-value scopes and ordering without vocabularies', async ({ page }) => {
  const filters = {
    q: 'invoice', tags__id__in: [2, 7], correspondents__id__in: [3, 9],
    jd_category_id: 6, sensitivity: 'internal', ordering: 'title',
  }
  await mockAPI(page, {
    userRole: 'member', capabilities: [],
    savedViews: [{ id: 8, name: 'Legacy scope', filter_json: JSON.stringify(filters) }],
    failPaths: ['/api/tags/', '/api/correspondents/'],
  })
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'Edit Legacy scope' }).click()
  const dialog = page.locator('.view-builder')
  await expect(dialog.getByLabel('Tag', { exact: true })).toHaveValue('2,7')
  await expect(dialog.getByLabel('Correspondent', { exact: true })).toHaveValue('3,9')
  await expect(dialog.getByLabel('Filing category', { exact: true })).toHaveValue('6')
  await expect(dialog.getByLabel('Share this view')).toHaveCount(0)
  await dialog.getByLabel('View name').fill('Retained scope')
  await dialog.getByRole('button', { name: 'Save changes' }).click()
  const view = page.getByRole('link', { name: /Retained scope/ })
  await expect(view).toBeVisible()
  const params = new URLSearchParams((await view.getAttribute('href')).split('?')[1])
  for (const [key, value] of Object.entries(filters)) {
    expect(params.get(key === 'jd_category_id' ? 'jd' : key)).toBe(String(value))
  }

  await page.getByRole('button', { name: 'Edit Retained scope' }).click()
  await dialog.getByLabel('Filing category', { exact: true }).selectOption('')
  await dialog.getByLabel('Sensitivity', { exact: true }).selectOption('restricted')
  await dialog.getByRole('button', { name: 'Save changes' }).click()
  await expect(dialog).toHaveCount(0)
  await view.click()
  const updated = new URLSearchParams(page.url().split('?')[1])
  expect(updated.has('jd')).toBe(false)
  expect(updated.has('sensitivity')).toBe(false)
  expect(updated.get('q')).toBe('invoice sensitivity:restricted')
  expect(updated.get('tags__id__in')).toBe('2,7')
  expect(updated.get('correspondents__id__in')).toBe('3,9')
  expect(updated.get('ordering')).toBe('title')
})

test('renaming a saved view snapshot retains its exact document scope', async ({ page }) => {
  await mockAPI(page, {
    savedViews: [{ id: 8, name: 'Research snapshot', filter_json: '{"document_ids":[17,42],"ordering":"title"}' }],
  })
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'Edit Research snapshot' }).click()
  const dialog = page.locator('.view-builder')
  await expect(dialog.getByText('Exact document set')).toBeVisible()
  await expect(dialog.getByLabel('Query')).toHaveCount(0)
  await dialog.getByLabel('View name').fill('Renewal evidence')
  await dialog.getByRole('button', { name: 'Save changes' }).click()
  await page.getByRole('link', { name: /Renewal evidence/ }).click()
  const params = new URLSearchParams(page.url().split('?')[1])
  expect(params.get('document_ids')).toBe('17,42')
  expect(params.get('ordering')).toBe('title')
})

test('loads recent dashboard documents once per navigation', async ({ page }) => {
  let recentRequests = 0
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === '/api/documents/' && url.searchParams.get('page_size') === '7') {
      expect(url.searchParams.get('ordering')).toBe('-added_at')
      recentRequests++
    }
  })
  await mockAPI(page)
  await page.goto('/#/dashboard')
  await expect(page.getByText('Nothing here yet.')).toBeVisible()
  await expect.poll(() => recentRequests).toBe(1)
  await page.waitForTimeout(150)
  expect(recentRequests).toBe(1)

  await page.goto('/#/views')
  await page.goto('/#/dashboard')
  await expect.poll(() => recentRequests).toBe(2)
  await page.waitForTimeout(150)
  expect(recentRequests).toBe(2)
})

test('keeps recent dashboard documents inside the mobile content column', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'mobile', 'mobile layout regression')
  await mockAPI(page, {

    filingTreeChosen: true,
    documents: [{
      id: 42,
      title: 'A deliberately long example document title that must shrink inside the recent list',
      jd_category_code: 22,
      jd_category_name: 'Example category',
      sensitivity: 'internal',
      created_at: 1780000000,
      tags: [],
    }],
  })
  await page.goto('/#/dashboard')
  await expect(page.locator('.dash-grid a.irow').filter({ hasText: 'A deliberately long example' })).toBeVisible()

  const widths = await page.locator('.content').evaluate((content) => ({
    client: content.clientWidth,
    scroll: content.scrollWidth,
  }))
  expect(widths.scroll).toBeLessThanOrEqual(widths.client)
})

test('avoids saved-view count requests and defers facets until editing', async ({ page }) => {
  const countRequests = []
  const facetRequests = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === '/api/documents/' && url.searchParams.get('page_size') === '1') {
      countRequests.push(url.toString())
    }
    if (['/api/tags/', '/api/correspondents/'].includes(url.pathname)) {
      facetRequests.push(url.pathname)
    }
  })

  await mockAPI(page, {
    savedViews: Array.from({ length: 6 }, (_, index) => ({
      id: index + 1,
      name: `View ${index + 1}`,
      filter_json: JSON.stringify({ q: `query ${index + 1}` }),
      position: index,
      shared: false,
    })),
  })
  await page.goto('/#/dashboard')
  await expect(page.getByRole('link', { name: 'View all 6 saved views' })).toBeVisible()
  await expect(page.locator('.views').getByText('0', { exact: true })).toHaveCount(0)
  await page.waitForTimeout(100)
  expect(countRequests).toEqual([])
  expect(facetRequests).toEqual([])

  await page.goto('/#/views')
  await expect(page.getByRole('link', { name: /View 1/ })).toBeVisible()
  await page.waitForTimeout(100)
  expect(countRequests).toEqual([])
  expect(facetRequests).toEqual([])

  const facets = page.waitForRequest(request => new URL(request.url()).pathname === '/api/tags/')
  await page.getByRole('button', { name: 'New view' }).click()
  await facets
})

test('defers automation facets until an empty workspace is edited', async ({ page }) => {
  const facetRequests = []
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (['/api/tags/', '/api/correspondents/'].includes(path)) facetRequests.push(path)
  })
  await mockAPI(page, { automations: [] })
  await page.goto('/#/automations')

  await expect(page.getByRole('heading', { name: 'No automations yet' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Tag by correspondent' })).toBeVisible()
  expect(facetRequests).toEqual([])
  await page.getByRole('button', { name: 'New automation' }).click()
  await expect.poll(() => new Set(facetRequests).size).toBe(2)
})

test('keeps saved views ahead of the creation form', async ({ page }) => {
  await mockAPI(page, {
    documentsCount: 47,
    savedViews: [{
      id: 8,
      name: 'Private investments',
      filter_json: JSON.stringify({ q: 'distribution advice', sensitivity: 'confidential' }),
      position: 0,
      shared: false,
    }],
  })
  await page.goto('/#/views')

  await expect(page.getByRole('link', { name: /Private investments/ })).toBeVisible()
  await expect(page.getByText('distribution advice · Confidential', { exact: true })).toBeVisible()
  await expect(page.locator('.view-builder')).toHaveCount(0)

  await page.getByRole('button', { name: 'New view' }).click()
  const dialog = page.locator('.view-builder')
  await expect(dialog).toBeVisible()
  await expect(dialog.getByLabel('View name')).toBeFocused()
  await expect(dialog.getByLabel('Share this view')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
})

test('prefills empty-state View starters from the active filing tree with generic fallbacks', async ({ page }) => {
  const options = {
    jdCategories: [
      { id: 6, code: 22, name: 'Investments', area_code: 20, area_name: 'Money' },
      { id: 7, code: 23, name: 'Banking', area_code: 20, area_name: 'Money' },
      { id: 8, code: 31, name: 'Medical records', area_code: 30, area_name: 'Health' },
      { id: 9, code: 51, name: 'Property', area_code: 50, area_name: 'Home' },
      { id: 1, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true },
    ],
  }
  await mockAPI(page, options)
  await page.goto('/#/views')

  await expect(page.getByRole('heading', { name: 'No views yet' })).toBeVisible()
  await expect(page.getByRole('button', { name: '22 Investments' })).toBeVisible()
  await expect(page.getByRole('button', { name: '31 Medical records' })).toBeVisible()
  await expect(page.getByRole('button', { name: '51 Property' })).toBeVisible()
  await expect(page.getByRole('button', { name: '49 Inbox' })).toHaveCount(0)
  await page.getByRole('button', { name: '22 Investments' }).click()

  const builder = page.locator('.view-builder')
  await expect(builder.getByRole('heading', { name: 'New view' })).toBeVisible()
  await expect(builder.getByLabel('View name')).toHaveValue('22 Investments')
  await expect(builder.getByLabel('Filing category', { exact: true })).toHaveValue('6')
  await expect(builder.getByLabel('Query')).toHaveCount(0)
  await expect(page.locator('.views-panel')).toHaveCount(0)
  await builder.getByRole('button', { name: 'Cancel' }).click()

  options.jdCategories = []
  await page.reload()
  await expect(page.getByRole('button', { name: 'Waiting to file' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'This year’s taxes' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'From one correspondent' })).toBeVisible()
})

test('gates saved-view sharing for members by capability', async ({ page }) => {
  const options = { userRole: 'member', capabilities: [] }
  await mockAPI(page, options)
  await page.goto('/#/views')
  await page.getByRole('button', { name: 'New view' }).click()
  await expect(page.locator('.view-builder').getByRole('switch', { name: 'Share this view' })).toHaveCount(0)

  options.capabilities = ['share_views']
  await page.reload()
  await page.getByRole('button', { name: 'New view' }).click()
  await expect(page.locator('.view-builder').getByRole('switch', { name: 'Share this view' })).toBeVisible()
})

test('shows shared views without offering to change another users view', async ({ page }) => {
  await mockAPI(page, {
    userRole: 'member',
    capabilities: [],
    savedViews: [{
      id: 8,
      owner_id: 2,
      name: 'Shared tax review',
      filter_json: JSON.stringify({ q: 'tax' }),
      position: 0,
      shared: true,
    }],
  })

  const sharedRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/saved_views/' && url.searchParams.get('include') === 'shared'
  })
  await page.goto('/#/dashboard')
  await sharedRequest
  await expect(page.locator('.views').getByRole('link', { name: /Shared tax review/ })).toBeVisible()

  await page.goto('/#/views')
  await expect(page.getByRole('link', { name: /Shared tax review/ })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Delete Shared tax review' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Edit Shared tax review' })).toHaveCount(0)
})

test('guides an admin from household accounts to groups and document access', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/settings?tab=archive&section=users')
  const guide = page.locator('.sharing-guide')
  await guide.getByText('Share documents with family or a team').click()
  await guide.getByRole('link', { name: 'Groups' }).click()
  await expect(page.getByRole('heading', { name: 'Create a group' })).toBeVisible()
  await expect(guide).toContainText('choose Access')
  await guide.getByRole('link', { name: 'Documents' }).click()
  await expect(page).toHaveURL(/#\/documents$/)
})

test('lets admins grant saved-view sharing to members without showing failed grants', async ({ page }) => {
  await mockAPI(page, {

    filingTreeChosen: true,
  })
  let rejectGrant = true
  await page.route('**/api/admin/users/2', route => route.fulfill(rejectGrant
    ? { status: 403, json: { error: 'Capability change denied' } }
    : { json: { capabilities: ['mailboxes', 'share_views'] } }))
  await page.goto('/#/settings?tab=archive&section=users')
  const member = page.locator('.user-entry').filter({ hasText: 'member@example.test' })
  await member.locator('summary').click()
  const sharing = member.getByRole('switch', { name: 'Share saved views capability for member@example.test' })
  await expect(sharing).toBeVisible()
  await expect(sharing).not.toBeChecked()
  await sharing.click()
  await expect(page.getByText('Capability change denied', { exact: true })).toBeVisible()
  await expect(sharing).not.toBeChecked()
  rejectGrant = false
  await sharing.click()
  await expect(sharing).toBeChecked()
})

test('prevents self-disable while allowing other users to be disabled and enabled', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  const changes = []
  await page.route('**/api/admin/users/*', route => {
    changes.push({ path: new URL(route.request().url()).pathname, body: route.request().postDataJSON() })
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/settings?tab=archive&section=users')
  const self = page.getByRole('switch', { name: 'User admin@example.test active', exact: true })
  const member = page.getByRole('switch', { name: 'User member@example.test active', exact: true })
  await expect(self).toBeChecked()
  await expect(self).toBeDisabled()
  await member.click()
  const confirm = page.getByRole('alertdialog', { name: 'Disable member@example.test?' })
  await expect(confirm).toContainText('Re-enabling this account will not restore them.')
  await confirm.getByRole('button', { name: 'Cancel' }).click()
  await expect(member).toBeChecked()
  await member.click()
  await confirm.getByRole('button', { name: 'Disable account' }).click()
  await expect(member).not.toBeChecked()
  await expect(self).toBeChecked()
  await member.click()
  await expect(member).toBeChecked()
  expect(changes).toEqual([
    { path: '/api/admin/users/2', body: { disabled: true } },
    { path: '/api/admin/users/2', body: { disabled: false } },
  ])
})

test('identity provider administrators do not see local password controls', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true, emailChangeMode: 'oidc' })
  await page.route('**/api/admin/users', route => route.fulfill({ json: {
    results: [{ id: 2, email: 'member@example.test', display_name: 'Member', role: 'member',
      disabled: false, capabilities: [], two_factor_enabled: true }],
  } }))
  await page.goto('/#/settings?tab=archive&section=users')
  await expect(page.locator('.user-entry').filter({ hasText: 'member@example.test' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Reset 2FA', exact: true })).toHaveCount(0)
  await expect(page.getByLabel('Password', { exact: true })).toHaveCount(0)
})

test('lets an administrator reset another users two-factor authentication', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  const requests = []
  let attempts = 0
  await page.route('**/api/admin/users', route => route.fulfill({ json: {
    results: [
      { id: 1, email: 'admin@example.test', display_name: 'Admin', role: 'admin', capabilities: [] },
      { id: 2, email: 'member@example.test', display_name: 'Member', role: 'member',
        disabled: false, capabilities: [], two_factor_enabled: true },
    ],
  } }))
  await page.route('**/api/admin/users/2/two-factor/reset', route => {
    requests.push(route.request().postDataJSON())
    attempts++
    return attempts === 1
      ? route.fulfill({ status: 401, json: { code: 'invalid_credentials' } })
      : route.fulfill({ status: 204 })
  })

  await page.goto('/#/settings?tab=archive&section=users')
  const member = page.locator('.user-entry').filter({ hasText: 'member@example.test' })
  await expect(member.getByText('2FA', { exact: true })).toBeVisible()
  await member.getByRole('button', { name: 'Reset 2FA', exact: true }).click()
  let dialog = page.getByRole('dialog', { name: 'Reset 2FA', exact: true })
  await dialog.getByLabel('Your current password', { exact: true }).fill('wrong-password')
  await dialog.getByLabel('Your authenticator or recovery code', { exact: true }).fill('111111')
  await dialog.getByRole('button', { name: 'Reset 2FA', exact: true }).click()
  await expect(dialog.getByRole('alert')).toHaveText('The password or code did not match.')
  await expect(dialog.getByLabel('Your current password', { exact: true })).toHaveValue('')
  await expect(dialog.getByLabel('Your authenticator or recovery code', { exact: true })).toHaveValue('')

  await dialog.getByLabel('Your current password', { exact: true }).fill('admin-password')
  await dialog.getByLabel('Your authenticator or recovery code', { exact: true }).fill('222222')
  await dialog.getByRole('button', { name: 'Reset 2FA', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(member.getByText('2FA', { exact: true })).toHaveCount(0)
  await expect(member.getByRole('button', { name: 'Reset 2FA', exact: true })).toHaveCount(0)
  await expect(page.locator('.notice[role="status"]')).toHaveText('Reset two-factor authentication for member@example.test')
  expect(requests).toEqual([
    { current_password: 'wrong-password', two_factor_code: '111111' },
    { current_password: 'admin-password', two_factor_code: '222222' },
  ])
})

test('does not store hidden member grants when creating an administrator', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/settings?tab=archive&section=users')
  const form = page.getByRole('form', { name: 'Create a user', exact: true })
  await form.getByLabel('Email', { exact: true }).fill('new-admin@example.test')
  await form.getByLabel('Display name', { exact: true }).fill('New admin')
  await form.getByLabel('Password', { exact: true }).fill('safe-test-password')
  await form.locator('summary').click()
  await expect(form.getByRole('checkbox', { name: /^Browse/ })).toHaveCount(0)
  const sharing = form.getByRole('checkbox', { name: /^Share saved views/ })
  await sharing.check()
  await expect(sharing).toBeChecked()
  await form.getByRole('combobox', { name: 'Role', exact: true }).selectOption('admin')
  await expect(sharing).toHaveCount(0)
  const creation = page.waitForRequest(request =>
    request.method() === 'POST' && new URL(request.url()).pathname === '/api/admin/users')
  await form.getByRole('button', { name: 'Create user', exact: true }).click()
  expect((await creation).postDataJSON()).toMatchObject({ role: 'admin', capabilities: [] })
})


test('offers Microsoft sign-in without exposing registration controls', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/settings?tab=archive&section=mail')

  await page.getByRole('button', { name: 'Add mailbox' }).click()
  await expect(page.getByLabel('Sync mail from', { exact: true })).toHaveAttribute('placeholder', 'yyyy-mm-ddThh:mm')
  await page.locator('#ma-provider').selectOption('microsoft')
  await expect(page.getByText('Auth method', { exact: true })).toHaveCount(0)
  await expect(page.getByLabel('Password')).toHaveCount(0)
  const microsoftSignIn = page.getByRole('button', { name: 'Microsoft sign-in', exact: true })
  await expect(microsoftSignIn).toBeVisible()
  await expect(microsoftSignIn).toContainText('Sign in with Microsoft')

  await page.locator('#ma-provider').selectOption('gmail')
  await expect(page.getByLabel('App password')).toBeVisible()
  await expect(page.getByText('Use a Google app password, not your regular Google password.')).toBeVisible()
  await expect(page.getByRole('link', { name: 'Google App Passwords' })).toHaveAttribute('href', 'https://myaccount.google.com/apppasswords')
  await expect(page.getByRole('button', { name: 'Microsoft sign-in', exact: true })).toHaveCount(0)

  await page.locator('#ma-provider').selectOption('icloud')
  await expect(page.getByText('Use an Apple app-specific password, not your Apple Account password.')).toBeVisible()
  await expect(page.getByRole('link', { name: 'Apple Account' })).toHaveAttribute('href', 'https://account.apple.com/')

  await page.goto('/#/settings')
  await expect(page.getByTitle('Microsoft sign-in settings')).toHaveCount(0)
})

test('surfaces mailbox failures globally and clears them after a successful test', async ({ page }) => {
  const mailboxTestRequests = []
  const failure = 'Login failed: User is authenticated but not connected.'
  await mockAPI(page, {
    filingTreeChosen: true,
    mailboxErrors: 1,
    mailboxTestRequests,
    mailboxTestResult: { ok: true, message: 'Connected — mailbox reachable.' },
    emailAccounts: [{
      id: 1,
      owner_id: 1,
      name: 'Outlook archive',
      provider: 'microsoft',
      host: 'outlook.office365.com',
      port: 993,
      use_tls: true,
      folder: 'INBOX',
      poll_interval_min: 10,
      auth_method: 'xoauth2',
      username: 'user@example.test',
      enabled: true,
      last_sync_at: Math.floor(Date.now() / 1000) - 300,
      last_error: failure,
      intake_policy: { rules: [{ selection: 'all', content: 'email_and_files' }] },
    }],
  })

  await page.goto('/#/dashboard')
  const attention = page.getByRole('button', { name: 'Mail error', exact: true })
  await attention.click()
  const queue = page.getByRole('dialog', { name: 'Document queue' })
  const mailboxStatus = queue.getByRole('link', { name: '1 mailbox needs attention' })
  await expect(mailboxStatus).toBeVisible()
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(mailboxStatus).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  await mailboxStatus.click()
  await expect(queue).toHaveCount(0)
  await expect(page).toHaveURL(/#\/settings\?tab=archive&section=mail/)
  await expect(attention).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Email intake' })).toBeVisible()
  await expect(page.getByText(`Mailbox error: ${failure}`, { exact: true })).toBeVisible()
  await expect(page.locator('.mailbox-dot.danger')).toHaveCount(1)

  await page.getByRole('button', { name: 'Edit', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Edit mailbox', exact: true })
  await dialog.getByRole('button', { name: 'Test connection', exact: true }).click()
  await expect.poll(() => mailboxTestRequests).toEqual([1])
  await expect(page.getByText(`Mailbox error: ${failure}`, { exact: true })).toHaveCount(0)
  await expect(page.locator('.mailbox-dot.ok')).toHaveCount(1)
  await expect(attention).toHaveCount(0, { timeout: 7_000 })
  await expect(page.getByRole('button', { name: 'Document queue', exact: true })).toBeVisible()

  await page.reload()
  await expect(page.getByRole('heading', { name: 'Email intake' })).toBeVisible()
  await expect(page.locator('.mailbox-dot.ok')).toHaveCount(1)
  await expect(attention).toHaveCount(0)
})

test('shows every acquisition place and groups the original file facts', async ({ page }) => {
  await mockAPI(page)
  await page.goto('/#/doc/42')

  await expect(page.getByText('Added from', { exact: true })).toBeVisible()
  await expect(page.getByText('user@example.test', { exact: true })).toBeVisible()
  await expect(page.getByText(/· INBOX/)).toBeVisible()
  await expect(page.getByText(/user@example\.test.*user@example\.test/)).toHaveCount(0)
  await expect(page.getByText('Personal Outlook', { exact: true })).toBeVisible()
  await expect(page.getByText(/archive@example\.test \/ Receipts/)).toBeVisible()
  await expect(page.getByText('Uploaded by Admin', { exact: true })).toBeVisible()
  await expect(page.getByText('bill.pdf', { exact: true })).toBeVisible()
  await expect(page.getByText(/PDF · .* · file dated/)).toBeVisible()
  await expect(page.getByText('first added', { exact: true })).toBeVisible()
  await expect(page.getByText('Original file date', { exact: true })).toHaveCount(0)
  await expect(page.getByText('Created', { exact: true })).toHaveCount(0)
})

test('keeps wide document detail within one viewport-height row', async ({ page }) => {
  test.skip((page.viewportSize()?.width || 0) <= 1000, 'wide layout only')
  await mockAPI(page, { documentContent: 'Extracted document text. '.repeat(400) })
  await page.goto('/#/doc/42')
  await expect(page.getByRole('heading', { name: 'Electricity bill' })).toBeVisible()

  const layout = await page.locator('.document-detail-grid').evaluate(element => {
    const preview = element.querySelector('.preview').getBoundingClientRect()
    const sidebar = element.querySelector('.detail-sidebar')
    const sidebarBox = sidebar.getBoundingClientRect()
    return {
      bottom: element.getBoundingClientRect().bottom,
      previewBottom: preview.bottom,
      sidebarBottom: sidebarBox.bottom,
      sidebarClientHeight: sidebar.clientHeight,
      sidebarScrollHeight: sidebar.scrollHeight,
    }
  })
  expect(layout.bottom).toBeLessThanOrEqual((page.viewportSize()?.height || 0) + 1)
  expect(Math.abs(layout.previewBottom - layout.sidebarBottom)).toBeLessThan(1)
  expect(layout.sidebarScrollHeight).toBeGreaterThan(layout.sidebarClientHeight)
})

test('document detail keeps a thumbnail until the full preview loads', async ({ page }) => {
  await mockAPI(page, {
    thumbnailFailures: [],
    documentDetails: { 42: { document: { thumb_sha: 'page-one' } } },
  })
  let pending
  await page.route('**/preview/42', route => { pending = route })
  await page.goto('/#/doc/42')
  const preview = page.locator('.preview')
  const loading = preview.getByRole('progressbar', { name: 'Loading document' })
  await expect(preview.locator('img')).toHaveAttribute('src', '/api/documents/42/thumb')
  await expect(loading).toBeVisible()
  await expect.poll(() => !!pending).toBe(true)
  await pending.fulfill({ contentType: 'text/html', body: '<p>Full receipt</p>' })
  await expect(preview.locator('iframe').contentFrame().getByText('Full receipt')).toBeVisible()
  await expect(preview.locator('img')).toHaveCount(0)
  await expect(loading).toHaveCount(0)
})

test('protects restricted previews like confidential documents', async ({ page }) => {
  await mockAPI(page, {
    documentSensitivity: 'restricted',
    documentContent: 'Account number 1234',
    documentDetails: { 42: { document: { thumb_sha: 'private' } } },
  })
  await page.goto('/#/doc/42')

  const preview = page.locator('.preview')
  await expect(preview.getByText('Restricted')).toBeVisible()
  await expect(preview.locator('iframe, img')).toHaveCount(0)
  await expect(preview.getByRole('progressbar')).toHaveCount(0)
  await expect(page.locator('.extracted')).toHaveAttribute('aria-hidden', 'true')
  await expect(page.getByLabel('Sensitivity')).toHaveValue('restricted')

  await preview.getByRole('button', { name: 'Reveal preview' }).click()
  await expect(preview.locator('iframe')).toHaveAttribute('src', '/preview/42?reveal=1')
  await expect(page.locator('.extracted')).toHaveAttribute('aria-hidden', 'false')
})

for (const outcome of ['copied', 'denied', 'hidden', 'navigated']) {
  test(`starts copying before full text arrives: ${outcome}`, async ({ page }) => {
    await mockAPI(page, { documentDetails: {
      42: { document: { content: 'Preview', content_truncated: true } },
    } })
    await page.addInitScript(deny => {
      window.copyEvents = []
      Object.defineProperty(navigator, 'clipboard', { value: {
        async write([item]) {
          window.copyEvents.push('started')
          if (deny) throw new DOMException('Denied', 'NotAllowedError')
          try {
            const blob = await item.getType('text/plain')
            window.copyEvents.push(await blob.text())
          } catch (error) {
            window.copyEvents.push('cancelled')
            throw error
          }
        },
      } })
    }, outcome === 'denied')
    let pending
    await page.route('**/api/documents/42', route => { pending = route })
    await page.goto('/#/doc/42')
    const text = page.getByRole('region', { name: 'Extracted text', exact: true })
    await text.getByRole('button', { name: 'Copy text', exact: true }).click()
    await expect.poll(() => !!pending).toBe(true)
    const events = () => page.evaluate(() => window.copyEvents)
    expect(await events()).toEqual(['started'])
    if (outcome === 'navigated') {
      await page.evaluate(() => { location.hash = '#/doc/43' })
      await expect(page.getByRole('heading', { name: 'Document 43', exact: true })).toBeVisible()
    }
    const content = 'Preview and the complete document'
    await pending.fulfill({ json: { id: 42, content, sensitivity: outcome === 'hidden' ? 'restricted' : '' } })
    if (outcome === 'copied') {
      await expect(text.getByRole('status')).toHaveText('Text copied')
      expect(await events()).toEqual(['started', content])
    } else if (outcome === 'denied') {
      await expect(text.getByLabel('Full extracted text for copying')).toHaveValue(content)
    } else {
      await expect.poll(events).toEqual(['started', 'cancelled'])
      await expect(page.getByText(content, { exact: true })).toHaveCount(0)
      if (outcome === 'hidden') await expect(text.getByRole('button', { name: 'Reveal' })).toBeVisible()
    }
  })
}

for (const clipboard of ['available', 'rejected']) {
  test(`reads and copies full extracted text with ${clipboard} clipboard`, async ({ page }) => {
    const content = 'First line\n' + 'A clear line of text. '.repeat(180) + '\nFinal line beyond preview'
    await mockAPI(page, { documentContent: content, documentSensitivity: 'confidential' })
    await page.addInitScript(clipboard => {
      window.copiedText = []
      Object.defineProperty(navigator, 'clipboard', {
        configurable: true,
        value: { async writeText(value) {
          if (clipboard === 'rejected') throw new DOMException('Denied', 'NotAllowedError')
          window.copiedText.push(value)
        } },
      })
    }, clipboard)
    await page.goto('/#/doc/42')
    const text = page.getByRole('region', { name: 'Extracted text', exact: true })
    await expect(text.getByRole('button', { name: 'Copy text', exact: true })).toHaveCount(0)
    await expect(text).not.toContainText('Final line beyond preview')
    await text.getByRole('button', { name: 'Reveal', exact: true }).click()
    await expect(text).not.toContainText('Final line beyond preview')
    await text.getByRole('button', { name: 'Read all', exact: true }).click()
    await expect(text.getByText(content, { exact: true })).toBeVisible()
    await text.getByRole('button', { name: 'Show less', exact: true }).click()
    await expect(text).not.toContainText('Final line beyond preview')
    await text.getByRole('button', { name: 'Copy text', exact: true }).click()
    if (clipboard === 'available') {
      await expect(text.getByRole('status')).toHaveText('Text copied')
      expect(await page.evaluate(() => window.copiedText)).toEqual([content])
    } else {
      const field = text.getByLabel('Full extracted text for copying', { exact: true })
      await expect(field).toHaveValue(content)
      await field.click()
      expect(await field.evaluate(input => input.value.slice(input.selectionStart, input.selectionEnd))).toBe(content)
      await expect(text.getByRole('status')).toHaveText('Select the text below and copy it manually.')
    }
    await page.getByRole('button', { name: 'Hide', exact: true }).click()
    await expect(text.getByRole('button', { name: 'Copy text', exact: true })).toHaveCount(0)
    await expect(text.getByRole('textbox')).toHaveCount(0)
    await expect(text).not.toContainText('Final line beyond preview')
    await page.evaluate(() => { location.hash = '#/doc/41' })
    await expect(text.getByRole('button', { name: 'Reveal', exact: true })).toBeVisible()
    await expect(text.getByRole('status')).toHaveCount(0)
  })
}

test('opens a private document QR without creating a share or copying automatically', async ({ page }, testInfo) => {
  await mockAPI(page, { userRole: 'member', capabilities: [] })
  await page.addInitScript(() => {
    window.copiedLinks = []
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { async writeText(value) { window.copiedLinks.push(value) } },
    })
  })
  const shareRequests = []
  await page.route('**/api/share_links/**', route => {
    shareRequests.push(route.request().url())
    return route.fulfill({ status: 403, json: { error: 'Not allowed' } })
  })
  await page.goto('/#/doc/42')
  const open = page.getByRole('button', { name: 'Open on my phone', exact: true })
  await open.click()
  const dialog = page.getByRole('dialog', { name: 'Open on my phone', exact: true })
  await expect(dialog).toBeVisible()
  await expect(dialog).toContainText('This does not create a public share link.')
  await expect(dialog).toContainText('This address only works on this computer.')
  const link = dialog.getByLabel('Document link', { exact: true })
  await expect(link).toHaveValue('http://127.0.0.1:5173/app/#/doc/42')
  const qr = dialog.getByRole('img', { name: 'QR code for the displayed link' })
  await expect(qr).toBeVisible()
  await qr.screenshot({ path: testInfo.outputPath('document-qr.png') })
  expect(await page.evaluate(() => window.copiedLinks)).toEqual([])
  expect(shareRequests).toEqual([])
  await dialog.getByRole('button', { name: 'Copy link', exact: true }).click()
  await expect(dialog.getByRole('status')).toHaveText('Link copied')
  expect(await page.evaluate(() => window.copiedLinks)).toEqual(['http://127.0.0.1:5173/app/#/doc/42'])
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(open).toBeFocused()
  await open.click()
  await page.evaluate(() => { location.hash = '#/doc/41' })
  await expect(dialog).toHaveCount(0)
})

test('keeps a private document link selectable when clipboard access fails', async ({ page }) => {
  await mockAPI(page)
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: undefined })
  })
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Open on my phone', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Open on my phone', exact: true })
  await dialog.getByRole('button', { name: 'Copy link', exact: true }).click()
  await expect(dialog.getByRole('status')).toHaveText('Select the link and copy it manually.')
  const link = dialog.getByLabel('Document link', { exact: true })
  await link.click()
  expect(await link.evaluate(input => input.selectionEnd - input.selectionStart)).toBe((await link.inputValue()).length)
})

test('reopens an existing password-protected share QR and clears it on revocation', async ({ page }) => {
  await mockAPI(page)
  let deleted = false
  const writes = []
  await page.route('**/api/share_links/**', route => {
    const request = route.request()
    if (request.method() === 'DELETE') {
      deleted = true
      return route.fulfill({ status: 204 })
    }
    if (request.method() !== 'GET') writes.push(request.method())
    return route.fulfill({ json: { results: deleted ? [] : [{
      id: 7, doc_ids: [42], visibility: 'network', expires_at: 1780604800,
      public_url: 'https://archive.example.test/s/protected', has_password: true,
    }] } })
  })
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Share', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Share document' })
  await expect(dialog.getByText('Password', { exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: 'Show', exact: true }).click()
  await expect(dialog.getByLabel('Share link', { exact: true })).toHaveValue('https://archive.example.test/s/protected')
  await dialog.getByRole('button', { name: 'Show QR code', exact: true }).click()
  await expect(dialog.getByRole('img', { name: 'QR code for the displayed link' })).toBeVisible()
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: 'Revoke', exact: true }).click()
  const confirmation = page.getByRole('alertdialog')
  await expect(confirmation).toContainText('cannot retract files already downloaded')
  await confirmation.getByRole('button', { name: 'Revoke link', exact: true }).click()
  await expect(dialog.getByLabel('Share link', { exact: true })).toHaveCount(0)
  await expect(dialog.getByRole('img', { name: 'QR code for the displayed link' })).toHaveCount(0)
  expect(deleted).toBe(true)
})

test('rescans one document from its detail toolbar without duplicate enqueue', async ({ page }, testInfo) => {
  const documentDetails = {}
  await mockAPI(page, { documentDetails })
  await page.route('**/api/documents/rescan-languages?documents=42', route => route.fulfill({ json: { available: ['eng'] } }))
  const writes = []
  let pending
  await page.route('**/api/documents/bulk_edit', route => {
    writes.push(route.request().postDataJSON())
    pending = route
  })

  await page.goto('/#/doc/42')
  const rescan = page.getByRole('button', { name: 'Rescan', exact: true })
  await expect(rescan).toHaveAttribute('title', 'Read and process this document again')
  await page.screenshot({ path: testInfo.outputPath('document-detail-rescan.png'), fullPage: true })
  await rescan.click()
  await expect(page.getByRole('button', { name: 'Working…', exact: true })).toBeDisabled()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(writes).toEqual([{ documents: [42], method: 'rescan_enqueue', parameters: {} }])

  // The enqueued job makes the server report the document as processing.
  documentDetails[42] = { document: { processing: true } }
  const statusPoll = page.waitForRequest(request => new URL(request.url()).pathname === '/api/stats/')
  await pending.fulfill({ json: { applied: 1, results: [{ id: 42, ok: true }] } })
  await statusPoll
  await expect(page.locator('.notice')).toContainText('Rescan started')
  await expect(rescan).toBeDisabled()
  await expect(rescan).toHaveAttribute('title', /Still processing/)
  await expect(page.getByText('Still processing. Text, filing and suggestions appear here when it finishes.')).toBeVisible()
  expect(writes).toHaveLength(1)
})

test('offers Rescan only for a document that is not waiting for its password', async ({ page }) => {
  await mockAPI(page, {
    documentDetails: {
      43: { document: { encryption_state: 'encrypted' } },
      44: { document: {} },
    },
  })
  for (const [id, visible] of [[43, false], [44, true]]) {
    await page.goto(`/#/doc/${id}`)
    await expect(page.getByRole('button', { name: 'Download' }).or(page.getByRole('link', { name: 'Download' }))).toBeVisible()
    await expect(page.getByRole('button', { name: 'Rescan', exact: true })).toHaveCount(visible ? 1 : 0)
  }
})

test('edits document languages by native name or code and unlocks only on explicit removal', async ({ page }, testInfo) => {
  await mockAPI(page, { documentDetails: { 42: { document: { languages: 'de', languages_locked: true } } } })
  const writes = []
  await page.route('**/api/documents/42', route => {
    if (route.request().method() !== 'PATCH') return route.fallback()
    writes.push(route.request().postDataJSON())
    return route.fulfill({ json: { id: 42 } })
  })
  await page.goto('/#/doc/42')
  const edit = page.getByRole('button', { name: 'Edit languages' })
  await edit.click()
  const picker = page.getByRole('combobox', { name: 'Add a language' })
  const save = page.getByRole('button', { name: 'Save', exact: true })
  await picker.fill('हिन्दी')
  await expect(save).toBeDisabled()
  await page.getByRole('option', { name: /Hindi/ }).click()
  await picker.fill('hin')
  await expect(page.locator('#document-language-options').getByRole('option', { name: /Hindi/ })).toHaveCount(0)
  await picker.fill('kok')
  await page.getByRole('option', { name: /Konkani/ }).click()
  await page.getByRole('button', { name: 'Remove German' }).click()
  await save.click()
  await expect(edit).toBeVisible()
  await expect(page.getByText('Konkani', { exact: true })).toBeVisible()
  await edit.click()
  await picker.fill('nonsense')
  await expect(save).toBeDisabled()
  await picker.clear()
  await picker.press('Escape')
  await picker.scrollIntoViewIfNeeded()
  await page.screenshot({ path: testInfo.outputPath('languages.png') })
  await page.getByRole('button', { name: 'Remove Hindi' }).click()
  await page.getByRole('button', { name: 'Remove Konkani' }).click()
  await save.click()
  await expect(page.getByText('not detected', { exact: true })).toBeVisible()
  expect(writes).toEqual([{ languages: 'hi,kok' }, { languages: '' }])
})

test('edits document tags inline and preserves tags when a change is refused', async ({ page }, testInfo) => {
  await mockAPI(page)
  const tags = [
    { id: 1, slug: 'airtel', name: 'Airtel' },
    { id: 2, slug: 'receipt', name: 'Receipt' },
    { id: 3, slug: 'payment', name: 'Payment' },
  ]
  const writes = []
  const pages = []
  let assigned = ['airtel', 'receipt']
  let refuse = false
  await page.route('**/api/tags/**', route => {
    const pageNumber = Number(new URL(route.request().url()).searchParams.get('page') || 1)
    pages.push(pageNumber)
    return route.fulfill({ json: { results: pageNumber === 1 ? tags.slice(0, 2) : tags.slice(2), next: pageNumber === 1 ? '/api/tags/?page=2' : null } })
  })
  await page.route('**/api/documents/42*', route => route.fulfill({ json: {
    id: 42, title: 'Airtel payment receipt', mime_type: 'application/pdf', tags: assigned, languages: 'en',
    tag_names: Object.fromEntries(tags.filter(tag => assigned.includes(tag.slug)).map(tag => [tag.slug, tag.name])),
  } }))
  await page.route('**/api/documents/bulk_edit', route => {
    const body = route.request().postDataJSON()
    writes.push(body)
    const tag = tags.find(tag => tag.id === body.parameters.tag_id)
    if (!refuse) assigned = body.method === 'add_tag' ? [...assigned, tag.slug] : assigned.filter(slug => slug !== tag.slug)
    return route.fulfill({ json: { results: [{ id: 42, ok: !refuse, ...(refuse ? { code: 'forbidden' } : {}) }] } })
  })
  await page.goto('/#/doc/42')
  const row = page.locator('.document-tags')
  await expect(row.getByRole('button', { name: 'Edit tags' })).toBeVisible()
  await expect(row.getByRole('link', { name: 'Manage tags' })).toHaveCount(0)
  await row.getByRole('button', { name: 'Edit tags' }).click()
  await expect(row.getByRole('link', { name: 'Manage tags' })).toBeVisible()
  await expect(row.getByRole('button', { name: 'Remove tag Airtel' })).toBeEnabled()
  expect(pages).toEqual([1, 2])
  const picker = row.getByRole('combobox', { name: 'Tag to add' })
  await picker.fill('pay')
  await expect(row.getByRole('listbox', { name: 'Tag to add' }).getByRole('option')).toHaveCount(1)
  await picker.press('ArrowDown')
  await expect(picker).toHaveAttribute('aria-activedescendant', 'document-tag-options-0')
  await picker.press('Enter')
  await expect(row.getByRole('button', { name: 'Remove tag Payment' })).toBeEnabled()
  await row.getByRole('button', { name: 'Remove tag Receipt' }).click()
  await expect(row.getByRole('button', { name: 'Remove tag Receipt' })).toHaveCount(0)
  await expect(picker).toBeEnabled()
  expect(writes).toEqual([
    { documents: [42], method: 'add_tag', parameters: { tag_id: 3 } },
    { documents: [42], method: 'remove_tag', parameters: { tag_id: 2 } },
  ])
  await row.scrollIntoViewIfNeeded()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.screenshot({ path: testInfo.outputPath('document-tag-editor.png'), fullPage: true })
  refuse = true
  await row.getByRole('button', { name: 'Remove tag Airtel' }).click()
  await expect(row.getByRole('alert')).toHaveText('You do not have permission to edit this document.')
  await expect(row.getByRole('button', { name: 'Remove tag Airtel' })).toBeEnabled()
  await row.getByRole('button', { name: 'Done', exact: true }).click()
  await page.reload()
  await expect(row.locator('.pill')).toHaveText(['Airtel', 'Payment'])
})

test('sets and clears a document correspondent from the detail view', async ({ page }) => {
  await mockAPI(page, {
    correspondents: [{ id: 4, name: 'HSBC Amanah' }],
    documentDetails: { 42: { document: { correspondents: [] } } },
  })
  const writes = []
  await page.route('**/api/documents/bulk_edit', route => {
    writes.push(route.request().postDataJSON())
    return route.fulfill({ json: { applied: 1, results: [{ id: 42, ok: true }] } })
  })

  await page.goto('/#/doc/42')
  const row = page.locator('.document-correspondents')
  await expect(row).toContainText('No correspondent')
  await row.getByRole('button', { name: 'Edit correspondent' }).click()
  const correspondentPicker = row.getByRole('combobox', { name: 'Primary correspondent' })
  await correspondentPicker.fill('aman')
  await expect(row.getByRole('option', { name: 'HSBC Amanah' })).toBeVisible()
  await correspondentPicker.press('ArrowDown')
  await expect(correspondentPicker).toHaveAttribute('aria-activedescendant', 'document-correspondent-options-0')
  await correspondentPicker.press('Enter')
  await expect(correspondentPicker).toHaveValue('HSBC Amanah')
  await row.getByRole('button', { name: 'Save', exact: true }).click()
  await expect(row).toContainText('HSBC Amanah · sender')

  await row.getByRole('button', { name: 'Edit correspondent' }).click()
  const clearPicker = row.getByRole('combobox', { name: 'Primary correspondent' })
  await clearPicker.fill('no sender')
  await clearPicker.press('ArrowDown')
  await clearPicker.press('Enter')
  await expect(clearPicker).toHaveValue('No sender')
  await row.getByRole('button', { name: 'Save', exact: true }).click()
  await expect(row).toContainText('No correspondent')
  expect(writes).toEqual([
    { documents: [42], method: 'set_correspondent', parameters: { correspondent_id: 4 } },
    { documents: [42], method: 'set_correspondent', parameters: { correspondent_id: 0 } },
  ])
})

test('keeps human titles pinned until the owner unpins them', async ({ page }) => {
  const writes = []
  await mockAPI(page, { documentDetails: {
    42: { document: { title: 'Carefully named bill', title_owner: 'human' } },
  } })
  await page.route('**/api/documents/42', route => {
    if (route.request().method() !== 'PATCH') return route.fallback()
    writes.push(route.request().postDataJSON())
    return route.fulfill({ status: 204 })
  })

  await page.goto('/#/doc/42')
  const pinned = page.getByText('Title pinned', { exact: true })
  await expect(pinned).toBeVisible()
  await expect(pinned).toHaveAttribute('title', "Suggestions and rules won't change this title.")

  await page.getByRole('button', { name: 'Unpin', exact: true }).click()
  await expect.poll(() => writes).toEqual([{ title_owner: 'auto' }])
  await expect(page.locator('.notice')).toContainText('Suchi may rename this the next time it analyses the document.')
  await expect(pinned).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Unpin', exact: true })).toHaveCount(0)

  await page.getByTitle('Rename', { exact: true }).click()
  await page.getByRole('textbox', { name: 'Document title', exact: true }).fill('Pinned bill title')
  await page.getByRole('textbox', { name: 'Document title', exact: true }).press('Enter')
  await expect.poll(() => writes).toEqual([{ title_owner: 'auto' }, { title: 'Pinned bill title' }])
  await expect(page.getByTitle('Rename', { exact: true })).toContainText('Pinned bill title')
  await expect(page.locator('.notice')).toContainText('Title saved and pinned')
  await expect(pinned).toBeVisible()
})

test('Recent forgets the title when an open document becomes confidential', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true, documentDetails: { 42: { document: { title: 'Annual review', sensitivity: 'internal' } } },
  })
  await page.goto('/#/doc/42')
  await expect(page.locator('.title-rename')).toHaveText('Annual review')
  const omni = page.getByRole('searchbox', { name: 'Search or run a command' })
  await omni.focus()
  await expect(page.getByRole('option', { name: 'Annual review', exact: true })).toBeVisible()
  await omni.press('Escape')
  await page.getByRole('combobox', { name: 'Sensitivity', exact: true }).selectOption('confidential')
  await expect(page.locator('.notice')).toContainText('Sensitivity saved')
  await omni.focus()
  await expect(page.getByRole('option', { name: 'Document #42', exact: true })).toBeVisible()
  await expect(page.getByRole('listbox')).not.toContainText('Annual review')
})

test('keeps a new document behind Reveal when an earlier sensitivity save finishes', async ({ page }) => {
  await mockAPI(page, { documentDetails: {
    42: { document: { sensitivity: 'internal', title: 'Earlier document' } },
    43: { document: { sensitivity: 'restricted', title: 'Restricted document', content: 'Restricted extracted text' } },
  } })
  let pending
  await page.route('**/api/documents/42', route => route.request().method() === 'PATCH'
    ? (pending = route)
    : route.fallback())
  await page.goto('/#/doc/42')
  await page.getByRole('combobox', { name: 'Sensitivity', exact: true }).selectOption('public')
  await expect.poll(() => !!pending).toBe(true)
  await page.evaluate(() => { location.hash = '#/doc/43' })
  await expect(page.getByRole('combobox', { name: 'Sensitivity', exact: true })).toHaveValue('restricted')
  const finished = page.waitForEvent('requestfinished', request => request === pending.request())
  await pending.fulfill({ json: { ok: true } })
  await finished
  await paintSettled(page)
  await expect(page.getByRole('combobox', { name: 'Sensitivity', exact: true })).toHaveValue('restricted')
  await expect(page.locator('.extracted')).toHaveAttribute('aria-hidden', 'true')
  await expect(page.locator('.preview iframe')).toHaveCount(0)
})

test('undoes a detail refile on its original document after same-system navigation', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    systems: {
      introduced: true,
      default_system_code: 'S01',
      results: [{ code: 'S01', name: 'Records', is_default: true }],
    },
    jdCategories: [
      { id: 101, code: 11, name: 'Receipts', area_code: 10, area_name: 'Money' },
      { id: 202, code: 12, name: 'Statements', area_code: 10, area_name: 'Money' },
    ],
    documentDetails: {
      42: { document: { title: 'Original receipt', jd_category_id: 101 } },
      43: { document: { title: 'Current statement', jd_category_id: 202 } },
    },
  })
  const writes = []
  await page.route('**/api/documents/*', route => {
    if (route.request().method() !== 'PATCH') return route.fallback()
    const url = new URL(route.request().url())
    writes.push({
      documentID: Number(url.pathname.split('/').at(-1)),
      system: url.searchParams.get('system'),
      body: route.request().postDataJSON(),
    })
    return route.fulfill({ status: 204 })
  })

  await page.goto('/#/doc/42?system=S01')
  await page.locator('select:has(option[value="202"])').selectOption('202')
  await expect(page.locator('.notice')).toContainText('Refiled')
  await page.evaluate(() => { location.hash = '#/doc/43?system=S01' })
  await expect(page.getByRole('heading', { name: 'Current statement', exact: true })).toBeVisible()

  await page.locator('.notice').getByRole('button', { name: /Undo/ }).click()
  await expect.poll(() => writes).toEqual([
    { documentID: 42, system: 'S01', body: { jd_category_id: 202 } },
    { documentID: 42, system: 'S01', body: { jd_category_id: 101 } },
  ])
  await expect(page.getByRole('heading', { name: 'Current statement', exact: true })).toBeVisible()
})

test('shows the original category after undoing a refile on a revisited document', async ({ page }) => {
  const documentDetails = {
    42: { document: { title: 'Original receipt', jd_category_id: 101 } },
    43: { document: { title: 'Current statement', jd_category_id: 202 } },
  }
  await mockAPI(page, {
    filingTreeChosen: true,
    jdCategories: [
      { id: 101, code: 11, name: 'Receipts', area_code: 10, area_name: 'Money' },
      { id: 202, code: 12, name: 'Statements', area_code: 10, area_name: 'Money' },
    ],
    documentDetails,
  })
  await page.route('**/api/documents/42*', route => {
    if (route.request().method() !== 'PATCH') return route.fallback()
    Object.assign(documentDetails[42].document, route.request().postDataJSON())
    return route.fulfill({ status: 204 })
  })

  await page.goto('/#/doc/42')
  const filing = page.locator('select:has(option[value="202"])')
  await filing.selectOption('202')
  await expect(page.locator('.notice')).toContainText('Refiled')
  await page.evaluate(() => { location.hash = '#/doc/43' })
  await expect(page.getByRole('heading', { name: 'Current statement', exact: true })).toBeVisible()
  await page.evaluate(() => { location.hash = '#/doc/42' })
  await expect(page.getByRole('heading', { name: 'Original receipt', exact: true })).toBeVisible()
  await expect(filing).toHaveValue('202')

  await page.locator('.notice').getByRole('button', { name: /Undo/ }).click()
  await expect(page.locator('.notice')).toContainText('Undone')
  await expect(filing).toHaveValue('101')
})

test('a refused detail refile restores the original category', async ({ page }) => {
  await mockAPI(page, {
    jdCategories: [
      { id: 1, code: 11, name: 'Receipts', area_code: 10, area_name: 'Money' },
      { id: 2, code: 12, name: 'Statements', area_code: 10, area_name: 'Money' },
    ],
  })
  let pending
  await page.route('**/api/documents/42', route => {
    if (route.request().method() === 'PATCH') pending = route
    else return route.fallback()
  })
  await page.goto('/#/doc/42')
  const filing = page.getByRole('combobox', { name: 'Filed under' })
  await expect(filing).toHaveValue('1')
  await filing.selectOption('2')
  await expect.poll(() => !!pending).toBe(true)
  await expect(filing).toBeDisabled()
  await expect(filing).toHaveValue('2')
  await pending.fulfill({ status: 403, json: { error: 'Cannot refile here' } })
  await expect(page.locator('.notice')).toContainText('Cannot refile here')
  await expect(filing).toBeEnabled()
  await expect(filing).toHaveValue('1')
})

test('a refile refreshes filing and review tags in one read without replacing extracted text', async ({ page }) => {
  await mockAPI(page, {
    jdCategories: [
      { id: 1, code: 11, name: 'Receipts', area_code: 10, area_name: 'Money' },
      { id: 2, code: 12, name: 'Statements', area_code: 10, area_name: 'Money' },
    ],
  })
  let category = 1
  const reads = []
  await page.route('**/api/documents/42*', route => {
    const request = route.request()
    if (request.method() === 'PATCH') {
      category = request.postDataJSON().jd_category_id
      return route.fulfill({ status: 204 })
    }
    const include = new URL(request.url()).searchParams.get('include_content')
    reads.push(include)
    return route.fulfill({ json: {
      id: 42, title: 'Receipt', mime_type: 'application/pdf', original_size: 20, created_at: 1780000000,
      content: include === '0' ? '' : 'Total paid', jd_category_id: category, jd_category_code: 10 + category,
      tags: category === 1 ? ['needs-review'] : ['paid'], tag_names: { paid: 'Paid in full' },
    } })
  })
  await page.goto('/#/doc/42')
  const tags = page.locator('.document-tags .pill')
  await expect(tags).toHaveText(['needs-review'])
  await page.getByRole('combobox', { name: 'Filed under' }).selectOption('2')
  await expect(page.locator('.notice')).toContainText('Refiled')
  await expect(page.locator('.title-address')).toHaveText('12')
  await expect(tags).toHaveText(['Paid in full'])
  await expect(page.locator('.extracted')).toHaveText('Total paid')
  expect(reads).toEqual(['preview', '0'])
})

test('a delayed refile refresh keeps a newer tag removal and updates the filing chip', async ({ page }) => {
  await mockAPI(page, {
    jdCategories: [
      { id: 1, code: 11, name: 'Receipts', area_code: 10, area_name: 'Money' },
      { id: 2, code: 12, name: 'Statements', area_code: 10, area_name: 'Money' },
    ],
    documentDetails: { 42: { document: { jd_category_id: 1, jd_category_code: 11, tags: ['needs-review'] } } },
  })
  let pending
  await page.route('**/api/documents/42*', route => {
    if (route.request().method() === 'PATCH') return route.fulfill({ status: 204 })
    if (new URL(route.request().url()).searchParams.get('include_content') === '0') pending = route
    else return route.fallback()
  })
  await page.route('**/api/tags/**', route => route.fulfill({ json: {
    results: [{ id: 9, name: 'Needs review', slug: 'needs-review' }], next: null,
  } }))
  await page.route('**/api/documents/bulk_edit', route => route.fulfill({ json: { results: [{ id: 42, ok: true }] } }))
  await page.goto('/#/doc/42')
  await page.getByRole('combobox', { name: 'Filed under' }).selectOption('2')
  await expect.poll(() => !!pending).toBe(true)
  await page.getByRole('button', { name: 'Edit tags' }).click()
  await page.getByRole('button', { name: 'Remove tag Needs review' }).click()
  await expect(page.locator('.notice')).toContainText('Tag removed')
  await pending.fulfill({ json: { id: 42, jd_category_id: 2, jd_category_code: 12, tags: ['needs-review'] } })
  await expect(page.locator('.title-address')).toHaveText('12')
  await expect(page.locator('.document-tags .pill')).toHaveCount(0)
})

test('reports a refile as saved and undoable when the filing refresh fails', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    jdCategories: [
      { id: 101, code: 11, name: 'Receipts', area_code: 10, area_name: 'Money' },
      { id: 202, code: 12, name: 'Statements', area_code: 10, area_name: 'Money' },
    ],
    documentDetails: { 42: { document: { title: 'Original receipt', jd_category_id: 101 } } },
  })
  const writes = []
  await page.route('**/api/documents/42*', async route => {
    const method = route.request().method()
    if (method === 'GET' && writes.length) {
      return route.fulfill({ status: 500, json: { error: 'refresh unavailable' } })
    }
    if (method !== 'PATCH') return route.fallback()
    writes.push(route.request().postDataJSON())
    return route.fulfill({ status: 204 })
  })

  await page.goto('/#/doc/42')
  const filing = page.locator('select:has(option[value="202"])')
  await filing.selectOption('202')
  await expect(page.locator('.notice')).toContainText('Refiled')
  await expect(filing).toHaveValue('202')

  await page.locator('.notice').getByRole('button', { name: /Undo/ }).click()
  await expect(page.locator('.notice')).toContainText('Undone')
  expect(writes).toEqual([{ jd_category_id: 202 }, { jd_category_id: 101 }])
  await expect(filing).toHaveValue('101')
})

for (const action of [
  { name: 'trash', method: 'DELETE', path: '/api/documents/42', button: 'Trash', confirm: 'Move to trash' },
  { name: 'restore', method: 'POST', path: '/api/documents/42/restore', button: 'Restore', trashed: true },
  { name: 'permanent deletion', method: 'DELETE', path: '/api/trash/42', button: 'Delete permanently', confirm: 'Delete permanently', trashed: true },
]) {
  test(`preserves the current document after late ${action.name} completion`, async ({ page }) => {
    const apiRequests = []
    const now = Math.floor(Date.now() / 1000)
    await mockAPI(page, { apiRequests, documentDetails: {
      42: { document: { title: 'Earlier document', owner_id: 1,
        ...(action.trashed ? { trashed_at: now - 86400, deletes_at: now + 86400 } : {}) } },
      43: { document: { title: 'Current document' } },
    } })
    let pending
    await page.route(`**${action.path}`, route => route.request().method() === action.method
      ? (pending = route)
      : route.fallback())
    await page.goto('/#/doc/42')
    await page.getByRole('button', { name: action.button, exact: true }).click()
    if (action.confirm) await page.getByRole('alertdialog').getByRole('button', { name: action.confirm, exact: true }).click()
    await expect.poll(() => !!pending).toBe(true)

    await page.evaluate(() => { location.hash = '#/doc/43' })
    await expect(page.getByRole('heading', { name: 'Current document', exact: true })).toBeVisible()
    await page.getByTitle('Rename', { exact: true }).click()
    const draft = page.locator('.detail form input')
    await draft.fill('Unsaved current title')
    const finished = page.waitForEvent('requestfinished', request => request === pending.request())
    await pending.fulfill({ status: 204 })
    await finished
    await paintSettled(page)

    if (action.name === 'trash') {
      await page.locator('.notice').getByRole('button', { name: /Undo/ }).click()
      await expect(page.locator('.notice')).toContainText('Undone')
      expect(apiRequests.filter(request => request.method === 'POST' && request.path.endsWith('/restore')))
        .toEqual([{ method: 'POST', path: '/api/documents/42/restore' }])
    }
    await expect(page).toHaveURL(/#\/doc\/43$/)
    await expect(draft).toHaveValue('Unsaved current title')
    expect(apiRequests.filter(request => request.method === 'GET' && request.path === '/api/documents/43')).toHaveLength(1)
  })
}

test('adds the first document tag and recovers from a tag-list error', async ({ page }) => {
  await mockAPI(page)
  let fail = true
  const writes = []
  await page.route('**/api/tags/**', route => fail
    ? route.fulfill({ status: 503, json: { error: 'Tags temporarily unavailable' } })
    : route.fulfill({ json: { results: [{ id: 3, slug: 'payment', name: 'Payment' }], next: null } }))
  await page.route('**/api/documents/bulk_edit', route => {
    writes.push(route.request().postDataJSON())
    return route.fulfill({ json: { results: [{ id: 42, ok: true }] } })
  })
  await page.goto('/#/doc/42')
  const row = page.locator('.document-tags')
  await expect(row).toContainText('No tags')
  await row.getByRole('button', { name: 'Edit tags' }).click()
  await expect(row.getByRole('alert')).toHaveText('Tags temporarily unavailable')
  fail = false
  await row.getByRole('button', { name: 'Reload tags' }).click()
  const picker = row.getByRole('combobox', { name: 'Tag to add' })
  await picker.fill('payment')
  await row.getByRole('option', { name: /Payment/ }).click()
  await expect(row.locator('.pill')).toHaveText(['Payment'])
  await expect(picker).toBeEnabled()
  await expect(row.getByText('No tags', { exact: true })).toHaveCount(0)
  expect(writes).toEqual([{ documents: [42], method: 'add_tag', parameters: { tag_id: 3 } }])
})

test('ignores a late document tag save after navigating to another document', async ({ page }) => {
  await mockAPI(page)
  let pending
  await page.route('**/api/tags/**', route => route.fulfill({ json: {
    results: [{ id: 3, slug: 'payment', name: 'Payment' }], next: null,
  } }))
  await page.route('**/api/documents/bulk_edit', route => { pending = route })
  await page.goto('/#/doc/42')
  const row = page.locator('.document-tags')
  await row.getByRole('button', { name: 'Edit tags' }).click()
  const picker = row.getByRole('combobox', { name: 'Tag to add' })
  await picker.fill('payment')
  await picker.press('ArrowDown')
  await picker.press('Enter')
  await expect.poll(() => !!pending).toBe(true)
  await expect(picker).toBeDisabled()
  await page.evaluate(() => { location.hash = '#/doc/41' })
  await expect(page.getByTitle('Rename')).toContainText('Document 41')
  const finished = page.waitForEvent('requestfinished', request => request === pending.request())
  await pending.fulfill({ json: { results: [{ id: 42, ok: true }] } })
  await finished
  await row.getByRole('button', { name: 'Edit tags' }).click()
  await expect(row.getByRole('combobox', { name: 'Tag to add' })).toBeEnabled()
  await expect(row).toContainText('No tags')
  await expect(row.locator('.pill')).toHaveCount(0)
})

test('document tag picker preserves a refused add for retry and closes without a write', async ({ page }) => {
  await mockAPI(page)
  await page.route('**/api/tags/**', route => route.fulfill({ json: {
    results: [{ id: 3, name: 'Payment', slug: 'payment' }], next: null,
  } }))
  const writes = []
  let pending
  await page.route('**/api/documents/bulk_edit', route => {
    writes.push(route.request().postDataJSON())
    if (writes.length === 1) { pending = route; return }
    return route.fulfill({ json: { results: [{ id: 42, ok: true }] } })
  })
  await page.goto('/#/doc/42')
  const row = page.locator('.document-tags')
  await row.getByRole('button', { name: 'Edit tags' }).click()
  const picker = row.getByRole('combobox', { name: 'Tag to add' })
  await picker.fill('pay')
  await picker.press('Escape')
  await expect(picker).toHaveAttribute('aria-expanded', 'false')
  expect(writes).toHaveLength(0)
  await picker.click()
  await picker.press('ArrowDown')
  await picker.press('Enter')
  await expect.poll(() => !!pending).toBe(true)
  await expect(row.locator('.pill')).toHaveText(['Payment'])
  await expect(row.getByRole('status')).toHaveText('Saving…')
  await pending.fulfill({ json: { results: [{ id: 42, ok: false, code: 'forbidden' }] } })
  await expect(row.getByRole('alert')).toContainText('permission')
  await expect(picker).toHaveValue('pay')
  await expect(row.locator('.pill')).toHaveCount(0)
  await picker.press('ArrowDown')
  await picker.press('Enter')
  await expect(row.locator('.pill')).toHaveText(['Payment'])
  await expect(picker).toBeEnabled()
  expect(writes).toHaveLength(2)
})

test('document edit refreshes a classifier review tag after metadata and tag writes', async ({ page }) => {
  await mockAPI(page)
  let tags = ['needs-review']
  const edits = []
  const reads = []
  await page.route('**/api/documents/42*', route => {
    if (route.request().method() === 'PATCH') {
      edits.push(route.request().postDataJSON())
      tags = []
      return route.fulfill({ json: { id: 42 } })
    }
    reads.push([new URL(route.request().url()).searchParams.get('include_content'), tags.slice()])
    return route.fulfill({ json: {
      id: 42, title: 'Review document', tags, mime_type: 'application/pdf', original_size: 20,
      tag_names: tags.includes('other') ? { other: 'Other label' } : undefined,
      created_at: 1780000000,
    } })
  })
  await page.route('**/api/tags/**', route => route.fulfill({ json: {
    results: [{ id: 9, name: 'Other label', slug: 'other' }], next: null,
  } }))
  const writes = []
  await page.route('**/api/documents/bulk_edit', route => {
    writes.push(route.request().postDataJSON())
    tags = ['other']
    return route.fulfill({ json: { results: [{ id: 42, ok: true }] } })
  })
  await page.goto('/#/doc/42')
  const row = page.locator('.document-tags')
  await expect(row.locator('.pill')).toHaveText(['needs-review'])
  await page.getByRole('combobox', { name: 'Sensitivity' }).selectOption('internal')
  await expect(row.locator('.pill')).toHaveCount(0)
  expect(edits).toEqual([{ sensitivity: 'internal' }])
  expect(reads).toEqual([['preview', ['needs-review']], ['0', []]])

  tags = ['needs-review']
  await page.reload()
  await row.getByRole('button', { name: 'Edit tags' }).click()
  const picker = row.getByRole('combobox', { name: 'Tag to add' })
  await picker.fill('other')
  await picker.press('ArrowDown')
  await picker.press('Enter')
  await expect(row.locator('.pill')).toHaveText(['Other label'])
  expect(writes).toEqual([{ documents: [42], method: 'add_tag', parameters: { tag_id: 9 } }])
  expect(reads.slice(2)).toEqual([['preview', ['needs-review']], ['0', ['other']]])
})

test('bulk tag assignment retries partial failure without dropping the selection', async ({ page }) => {
  const documents = [
    { id: 42, title: 'First invoice', created_at: 1780000000, tags: [] },
    { id: 43, title: 'Second invoice', created_at: 1780000000, tags: [] },
  ]
  await mockAPI(page, { documents })
  const pages = []
  await page.route('**/api/tags/**', route => {
    const number = Number(new URL(route.request().url()).searchParams.get('page') || 1)
    pages.push(number)
    return route.fulfill({ json: { results: number === 1
      ? [{ id: 1, name: 'First', slug: 'first' }]
      : [{ id: 9, name: 'Later Page Tag', slug: 'later' }],
    next: number === 1 ? '/api/tags/?page=2' : null } })
  })
  const writes = []
  await page.route('**/api/documents/bulk_edit', route => {
    writes.push(route.request().postDataJSON())
    if (writes.length === 1) {
      documents[0].tags = ['later']
      return route.fulfill({ json: { applied: 1, results: [{ id: 42, ok: true }, { id: 43, ok: false, code: 'forbidden' }] } })
    }
    documents[1].tags = ['later']
    return route.fulfill({ json: { applied: 2, results: [{ id: 42, ok: true }, { id: 43, ok: true }] } })
  })
  await page.goto('/#/documents')
  await page.getByLabel('Select First invoice').check()
  await page.getByLabel('Select Second invoice').check()
  const bar = page.locator('.bulkbar')
  await bar.getByRole('button', { name: 'Add tags' }).click()
  const picker = bar.getByRole('combobox', { name: 'Tag for selection' })
  await picker.fill('later')
  await expect(picker).toHaveAttribute('aria-expanded', 'true')
  await expect(bar.getByRole('option', { name: /Later Page Tag/ })).toBeVisible()
  await picker.press('ArrowDown')
  await picker.press('Enter')
  await expect(bar).toContainText(/1.*failed/)
  await expect(picker).toHaveValue('later')
  await expect(bar).toContainText('2 selected')
  expect(writes[0]).toEqual({ documents: [42, 43], method: 'add_tag', parameters: { tag_id: 9 } })
  expect(pages).toContain(2)
  await expect(page.getByText('later', { exact: true }).first()).toBeVisible()
  await picker.press('ArrowDown')
  await picker.press('Enter')
  await expect(bar).toHaveCount(0)
  expect(writes).toHaveLength(2)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
})

test('explains why date extraction is off and keeps the selection', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    capabilities: ['archive_intelligence'],
    documents: [{ id: 42, title: 'First invoice', created_at: 1780000000, tags: [] }],
  })
  await page.route('**/api/intelligence/extract', route =>
    route.fulfill({ status: 409, json: { code: 'suggestions_disabled', error: 'disabled' } }))
  await page.goto('/#/documents')
  const selection = page.getByLabel('Select First invoice')
  await selection.check()
  await page.getByRole('button', { name: 'Extract dates' }).click()
  await expect(page.getByText(/Extracting dates requires AI filing suggestions/)).toBeVisible()
  await expect(selection).toBeChecked()
})

test('sets a correspondent for selected documents', async ({ page }) => {
  const documents = [
    { id: 42, title: 'First invoice', created_at: 1780000000, tags: [] },
    { id: 43, title: 'Second invoice', created_at: 1780000000, tags: [] },
  ]
  await mockAPI(page, {
    documents,
    correspondents: [{ id: 4, name: 'HSBC Amanah' }],
  })
  const writes = []
  await page.route('**/api/documents/bulk_edit', route => {
    writes.push(route.request().postDataJSON())
    return route.fulfill({ json: {
      applied: 2,
      results: [{ id: 42, ok: true }, { id: 43, ok: true }],
    } })
  })

  await page.goto('/#/documents')
  await page.getByLabel('Select First invoice').check()
  await page.getByLabel('Select Second invoice').check()
  await page.getByLabel('Set correspondent for selection').selectOption('4')
  await expect(page.locator('.bulkbar')).toHaveCount(0)
  expect(writes).toEqual([{
    documents: [42, 43],
    method: 'set_correspondent',
    parameters: { correspondent_id: 4 },
  }])
})

test('bulk tag assignment is available to members but not in Inbox', async ({ page }) => {
  await mockAPI(page, { userRole: 'member', documents: [{ id: 42, title: 'Member document', created_at: 1780000000 }] })
  await page.goto('/#/documents')
  await page.getByLabel('Select Member document').check()
  await expect(page.locator('.bulkbar').getByRole('button', { name: 'Add tags' })).toBeVisible()
  await page.goto('/#/inbox')
  await expect(page.locator('.bulkbar').getByRole('button', { name: 'Add tags' })).toHaveCount(0)
})

test('tag management link navigates to the searchable Settings catalog', async ({ page }) => {
  await mockAPI(page)
  await page.route('**/api/tags/**', route => route.fulfill({ json: {
    results: [{ id: 5, name: 'Receipt', slug: 'receipt' }], next: null,
  } }))
  await page.goto('/#/doc/42')
  const documentTags = page.locator('.document-tags')
  await expect(documentTags.getByRole('link', { name: 'Manage tags' })).toHaveCount(0)
  await documentTags.getByRole('button', { name: 'Edit tags' }).click()
  await documentTags.getByRole('link', { name: 'Manage tags' }).click()
  await expect(page).toHaveURL(/#\/settings\?tab=archive&section=metadata&metadata=tags$/)
  await expect(page.getByRole('combobox', { name: 'Metadata type' })).toHaveValue('tags')
  await expect(page.getByRole('textbox', { name: 'Rename Receipt' })).toBeVisible()
  await page.reload()
  await expect(page.getByRole('combobox', { name: 'Metadata type' })).toHaveValue('tags')
  const archiveNavigation = page.getByRole('navigation', { name: 'Archive settings sections' })
  await archiveNavigation.getByRole('link', { name: 'People', exact: true }).click()
  await expect(page).toHaveURL(/section=users$/)
  const peopleNav = page.getByRole('navigation', { name: 'People' })
  await expect(peopleNav.getByRole('button', { name: 'Users' })).toBeVisible()
  await expect(peopleNav.getByRole('button', { name: 'Groups' })).toBeVisible()
  await archiveNavigation.getByRole('link', { name: 'Metadata', exact: true }).click()
  await page.getByRole('combobox', { name: 'Metadata type' }).selectOption('correspondents')
  await expect(page).toHaveURL(/section=metadata&metadata=correspondents$/)
  await page.goBack()
  await expect(page.getByRole('combobox', { name: 'Metadata type' })).toHaveValue('tags')
})

test('settings tag management confirms atomic selection across searches', async ({ page }) => {
  await mockAPI(page)
  let tags = Array.from({ length: 501 }, (_, index) => ({
    id: index + 1, name: `Generic tag ${index + 1}`, slug: `generic-${index + 1}`,
  }))
  tags[0] = { id: 1, name: 'Parent Filing Tag', slug: 'parent-filing', child_count: 1 }
  tags[500] = { id: 501, name: 'Child Later Tag', slug: 'archived-later', parent_id: 1 }
  const pages = []
  const deletes = []
  let fail = true
  await page.route('**/api/tags/**', route => {
    const request = route.request()
    if (request.method() === 'DELETE') {
      deletes.push(request.postDataJSON())
      if (fail) return route.fulfill({ status: 503, json: { error: 'Catalog temporarily unavailable' } })
      tags = tags.filter(tag => !request.postDataJSON().ids.includes(tag.id))
      return route.fulfill({ status: 204 })
    }
    const number = Number(new URL(request.url()).searchParams.get('page') || 1)
    pages.push(number)
    return route.fulfill({ json: {
      results: tags.slice((number - 1) * 500, number * 500),
      next: number * 500 < tags.length ? `/api/tags/?page=${number + 1}` : null,
    } })
  })
  await page.goto('/#/settings?tab=archive&section=metadata&metadata=tags')
  await expect(page.getByRole('textbox', { name: 'Rename Child Later Tag' })).toBeVisible()
  expect(pages).toContain(2)
  const search = page.getByRole('searchbox', { name: 'Search tags' })
  await expect(page.getByRole('button', { name: 'Select matching' })).toBeDisabled()
  await search.fill('Parent Filing')
  await page.getByRole('button', { name: 'Select matching' }).click()
  await search.fill('archived-later')
  await page.getByRole('button', { name: 'Select matching' }).click()
  await expect(page.getByRole('button', { name: 'Delete selected' })).toBeEnabled()
  await page.getByRole('button', { name: 'Delete selected' }).click()
  let dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText(/2 tags/)
  await expect(dialog).toContainText(/child tags/)
  await expect(dialog).toContainText(/cannot be undone/)
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  expect(deletes).toHaveLength(0)
  await page.getByRole('button', { name: 'Delete selected' }).click()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  expect(deletes).toHaveLength(0)
  await page.getByRole('button', { name: 'Delete selected' }).click()
  dialog = page.getByRole('alertdialog')
  await dialog.getByRole('button', { name: 'Delete tags' }).click()
  await expect(page.getByRole('alert')).toContainText('Catalog temporarily unavailable')
  await expect(page.getByRole('textbox', { name: 'Rename Child Later Tag' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Delete selected' })).toBeEnabled()
  expect(deletes).toEqual([{ ids: [1, 501] }])
  fail = false
  await page.getByRole('button', { name: 'Delete selected' }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Delete tags' }).click()
  await expect(page.getByRole('textbox', { name: 'Rename Child Later Tag' })).toHaveCount(0)
  await search.fill('parent-filing')
  await expect(page.getByRole('textbox', { name: 'Rename Parent Filing Tag' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Delete selected' })).toBeDisabled()
  expect(deletes).toEqual([{ ids: [1, 501] }, { ids: [1, 501] }])
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.getByRole('combobox', { name: 'Metadata type' }).selectOption('correspondents')
  await expect(page.getByRole('button', { name: 'Delete selected' })).toHaveCount(0)
})

test('managed custom fields are locked and user fields use an application delete dialog', async ({ page }) => {
  await mockAPI(page)
  let fields = [
    { id: 50, name: 'invoice_number', data_type: 'text', extra_data: '{}', managed_by: 'zugferd' },
    { id: 51, name: 'Warranty end', data_type: 'date', extra_data: '{}' },
  ]
  const deletes = []
  await page.route('**/api/custom_fields/**', route => {
    const request = route.request()
    if (request.method() === 'DELETE') {
      deletes.push(Number(new URL(request.url()).pathname.split('/').filter(Boolean).at(-1)))
      fields = fields.filter(field => field.id !== 51)
      return route.fulfill({ status: 204, body: '' })
    }
    return route.fulfill({ json: { count: fields.length, results: fields, next: null } })
  })

  await page.goto('/#/settings?tab=archive&section=metadata&metadata=custom_fields')
  const managed = page.getByRole('textbox', { name: 'Invoice number (managed)' })
  await expect(managed).toHaveAttribute('readonly', '')
  await expect(managed).toHaveValue('Invoice number')
  await expect(page.getByText('Managed', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Delete Invoice number' })).toHaveCount(0)

  await page.getByRole('button', { name: 'Delete Warranty end' }).click()
  let dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText(/values will be removed/i)
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  expect(deletes).toEqual([])
  await page.getByRole('button', { name: 'Delete Warranty end' }).click()
  dialog = page.getByRole('alertdialog')
  await dialog.getByRole('button', { name: 'Delete field' }).click()
  await expect(page.getByRole('textbox', { name: 'Rename Warranty end' })).toHaveCount(0)
  await expect(managed).toBeVisible()
  expect(deletes).toEqual([51])
})

test('settings tag row deletion uses the confirmed catalog endpoint', async ({ page }) => {
  await mockAPI(page)
  const deletes = []
  let exists = true
  await page.route('**/api/tags/**', route => {
    if (route.request().method() === 'DELETE') {
      deletes.push(route.request().postDataJSON())
      exists = false
      return route.fulfill({ status: 204 })
    }
    return route.fulfill({ json: {
      results: exists ? [{ id: 9, name: 'Individual tag', slug: 'individual' }] : [], next: null,
    } })
  })
  await page.goto('/#/settings?tab=archive&section=metadata&metadata=tags')
  await page.getByRole('button', { name: 'Delete Individual tag' }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText('document')
  await dialog.getByRole('button', { name: 'Delete tags' }).click()
  await expect(page.getByRole('textbox', { name: 'Rename Individual tag' })).toHaveCount(0)
  expect(deletes).toEqual([{ ids: [9] }])
})

test('settings tag management ignores a late delete after switching metadata', async ({ page }) => {
  await mockAPI(page)
  let pending
  await page.route('**/api/tags/**', route => route.request().method() === 'DELETE'
    ? (pending = route)
    : route.fulfill({ json: { results: [{ id: 7, name: 'Old tag', slug: 'old' }], next: null } }))
  await page.goto('/#/settings?tab=archive&section=metadata&metadata=tags')
  await page.getByRole('button', { name: 'Delete Old tag' }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Delete tags' }).click()
  await expect.poll(() => !!pending).toBe(true)
  await page.evaluate(() => { location.hash = '#/settings?tab=archive&section=metadata&metadata=correspondents' })
  await expect(page.getByRole('combobox', { name: 'Metadata type' })).toHaveValue('correspondents')
  const finished = page.waitForEvent('requestfinished', request => request === pending.request())
  await pending.fulfill({ status: 204 })
  await finished
  await paintSettled(page)
  await expect(page.getByRole('combobox', { name: 'Metadata type' })).toHaveValue('correspondents')
  await expect(page.getByText(/1 tag deleted/)).toHaveCount(0)
})

test('shows share controls only with the share-links capability', async ({ page }) => {
  const documents = [{
    id: 42, title: 'Electricity bill', mime_type: 'application/pdf',
    created_at: 1780000000, sensitivity: '', tags: [],
  }]
  await mockAPI(page, { userRole: 'member', capabilities: [], documents })
  await page.goto('/#/documents')

  await page.getByLabel('Select Electricity bill').check()
  await expect(page.locator('.bulkbar').getByRole('button', { name: 'Share' })).toHaveCount(0)
  await page.goto('/#/doc/42')
  await expect(page.locator('.toolbar').getByRole('button', { name: 'Share' })).toHaveCount(0)

  await page.unrouteAll({ behavior: 'wait' })
  await mockAPI(page, { userRole: 'member', capabilities: ['share_links'], documents })
  await page.reload()
  await expect(page.locator('.toolbar').getByRole('button', { name: 'Share' })).toBeVisible()
})

test('creates a public share with a bounded expiry and sensitivity guidance', async ({ page }) => {
  const documents = [{
    id: 42, title: 'Restricted policy', created_at: 1780000000,
    sensitivity: 'restricted', tags: [],
  }]
  await mockAPI(page, {
    userRole: 'member', capabilities: ['share_links'], publicShareAvailable: true,
    documentSensitivity: 'restricted', documents,
  })
  let created
  await page.route('**/api/share_links/**', route => {
    if (route.request().method() === 'POST') {
      created = route.request().postDataJSON()
      return route.fulfill({ status: 201, json: {
        id: 8, visibility: 'public', expires_at: 1780604800,
        public_url: 'https://share.example.test/s/public-token',
      } })
    }
    return route.fulfill({ json: { count: 0, results: [] } })
  })
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Share', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Share document' })
  await expect(dialog.getByText('Uses your normal Suchi address. It is private only if that address is private.', { exact: true })).toBeVisible()
  await expect(dialog.getByText('Anyone with the link can download from the internet until it expires.', { exact: true })).toBeVisible()
  await dialog.getByRole('radio', { name: /Public internet/ }).click()
  await expect(dialog.getByLabel('Link expiry')).toHaveValue('604800')
  await expect(dialog.getByLabel('Link expiry').locator('option', { hasText: 'Never expires' })).toHaveCount(0)
  await expect(dialog.getByText('Add a password for confidential or restricted documents, and send it separately.', { exact: true })).toBeVisible()
  await dialog.getByLabel('Share password').fill('send-separately')
  await dialog.getByRole('button', { name: 'Create & copy' }).click()
  await expect.poll(() => created).toEqual({
    doc_ids: [42],
    label: 'Electricity bill',
    visibility: 'public',
    expires_in_sec: 604800,
    password: 'send-separately',
  })
  await expect(dialog.getByLabel('Share link', { exact: true }))
    .toHaveValue('https://share.example.test/s/public-token')
})

test('loads active share links and paginated history from server filters', async ({ page }) => {
  await mockAPI(page, {
    userRole: 'member', capabilities: ['share_links'],
    documents: [{ id: 42, title: 'Electricity bill', created_at: 1780000000, tags: [] }],
  })
  const reads = []
  await page.route('**/api/share_links/?*', route => {
    const url = new URL(route.request().url())
    reads.push(url.search)
    if (url.searchParams.get('status') === 'active') {
      return route.fulfill({ json: { count: 1, results: [{
        id: 7, doc_ids: [42], visibility: 'public', expires_at: 1780604800,
        has_password: false, public_url: 'https://share.example.test/s/active',
      }] } })
    }
    const pageNumber = Number(url.searchParams.get('page') || 1)
    return route.fulfill({ json: { count: 6, results: [{
      id: 20 + pageNumber, doc_ids: [42], visibility: 'network',
      expires_at: 1780000000, revoked_at: pageNumber === 1 ? 1780000100 : 0,
      has_password: true, public_url: `https://archive.example.test/s/history-${pageNumber}`,
    }] } })
  })
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Share', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Share document' })
  await expect(dialog.getByText('https://share.example.test/s/active', { exact: true })).toBeVisible()
  await expect(dialog.getByRole('button', { name: 'Copy', exact: true })).toBeVisible()
  await expect(dialog.getByRole('button', { name: 'Show', exact: true })).toBeVisible()
  expect(reads[0]).toContain('doc_id=42')
  expect(reads[0]).toContain('status=active')

  await dialog.getByRole('button', { name: 'History', exact: true }).click()
  await expect(dialog.getByText('Revoked', { exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: 'Next', exact: true }).click()
  await expect(dialog.getByText('Expired', { exact: true })).toBeVisible()
  expect(reads.some(query => query.includes('status=inactive') && query.includes('page=2'))).toBe(true)
})

test('keeps a newly created link when the active links refresh stalls and fails', async ({ page }) => {
  await mockAPI(page, { userRole: 'member', capabilities: ['share_links'] })
  const url = 'https://archive.example.test/s/created'
  await page.route('**/api/share_links/', route => route.fulfill({ json: { id: 7, public_url: url } }))
  await page.route('**/api/share_links/?*', route => route.fulfill({ json: { results: [] } }))
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Share', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Share document' })
  await expect(dialog.getByText('No active links.')).toBeVisible()
  let refresh
  await page.route('**/api/share_links/?*', route => { refresh = route })
  await dialog.getByRole('button', { name: 'Create & copy' }).click()
  await expect(page.locator('.notice')).toContainText(/Share link (copied|ready)/)
  await expect.poll(() => !!refresh).toBe(true)
  await refresh.fulfill({ status: 503, json: { error: 'Link list unavailable' } })
  await expect(dialog.getByRole('alert')).toBeVisible()
  await expect(dialog.getByText('No active links.')).toHaveCount(0)
  await expect(dialog.getByLabel('Share link', { exact: true })).toHaveValue(url)
  await expect(dialog.getByRole('button', { name: 'Copy link', exact: true })).toBeEnabled()
})

test('does not show a previous document share link while the next list is loading', async ({ page }) => {
  await mockAPI(page)
  let reads = 0
  let pending
  await page.route('**/api/share_links/?*', route => {
    if (++reads === 1) return route.fulfill({ json: { results: [{
      id: 7, doc_ids: [42], visibility: 'network', public_url: 'https://archive.example.test/s/first-document-bearer',
    }] } })
    pending = route
  })
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Share', exact: true }).click()
  await expect(page.getByText('https://archive.example.test/s/first-document-bearer', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Close sharing', exact: true }).click()
  await page.evaluate(() => { location.hash = '#/doc/41' })
  await expect(page.getByTitle('Rename', { exact: true })).toContainText('Document 41')
  await page.getByRole('button', { name: 'Share', exact: true }).click()
  await expect.poll(() => !!pending).toBe(true)
  await expect(page.getByText('https://archive.example.test/s/first-document-bearer', { exact: true })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Show', exact: true })).toHaveCount(0)
  await pending.fulfill({ json: { results: [] } })
})

for (const screen of ['list', 'detail']) {
  for (const clipboard of ['unavailable', 'rejected', 'available']) {
    test(`keeps ${screen} share links usable when clipboard is ${clipboard}`, async ({ page }) => {
      const documents = [{ id: 42, title: 'Electricity bill', created_at: 1780000000, tags: [] }]
      await mockAPI(page, { userRole: 'member', capabilities: ['share_links'], documents })
      await page.addInitScript(clipboard => {
        window.copiedLinks = []
        Object.defineProperty(navigator, 'clipboard', {
          configurable: true,
          value: clipboard === 'unavailable' ? undefined : {
            async writeText(text) {
              if (clipboard === 'rejected') throw new DOMException('Clipboard denied', 'NotAllowedError')
              window.copiedLinks.push(text)
            },
          },
        })
      }, clipboard)
      const url = 'https://archive.example.test/s/shared-token'
      const creations = []
      await page.route('**/api/share_links/', async route => {
        if (route.request().method() === 'POST') {
          creations.push(route.request().postDataJSON())
          return route.fulfill({ json: { id: 7, doc_ids: [42], public_url: url } })
        }
        return route.fulfill({ json: { results: creations.length ? [{ id: 7, doc_ids: [42], public_url: url }] : [] } })
      })
      await page.goto(screen === 'list' ? '/#/documents' : '/#/doc/42')
      if (screen === 'list') {
        await page.getByLabel('Select Electricity bill').check()
        await page.locator('.bulkbar').getByRole('button', { name: 'Share', exact: true }).click()
        await page.getByRole('dialog', { name: 'Share selected documents' })
          .getByRole('button', { name: 'Create & copy' }).click()
      } else {
        await page.locator('.toolbar').getByRole('button', { name: 'Share', exact: true }).click()
        await page.getByRole('button', { name: 'Create & copy' }).click()
      }
      const panel = screen === 'list'
        ? page.getByRole('group', { name: 'Created share link' })
        : page.getByRole('dialog', { name: 'Share document' })
      const link = panel.getByRole('textbox', { name: 'Share link', exact: true })
      await expect(link).toHaveValue(url)
      await expect(page.locator('.notice[role="status"][aria-live="polite"][aria-atomic="true"]')).toHaveText(clipboard === 'available'
        ? 'Share link copied'
        : 'Share link ready. Select the link and copy it manually.')
      expect(creations).toHaveLength(1)
      expect(creations[0].doc_ids).toEqual([42])
      expect(creations[0].visibility).toBe('network')
      expect(creations[0].expires_in_sec).toBe(0)
      await panel.getByRole('button', { name: 'Show QR code', exact: true }).click()
      await expect(panel.getByRole('img', { name: 'QR code for the displayed link' })).toBeVisible()
      expect(creations).toHaveLength(1)
      await link.click()
      expect(await link.evaluate(input => input.value.slice(input.selectionStart, input.selectionEnd))).toBe(url)
      await page.evaluate(() => {
        Object.defineProperty(navigator, 'clipboard', {
          configurable: true,
          value: { async writeText(text) { window.copiedLinks.push(text) } },
        })
      })
      await panel.getByRole('button', { name: 'Copy link', exact: true }).click()
      await expect(page.locator('.notice[role="status"][aria-live="polite"][aria-atomic="true"]')).toHaveText('Share link copied')
      expect(await page.evaluate(() => window.copiedLinks)).toEqual(clipboard === 'available' ? [url, url] : [url])
      expect(creations).toHaveLength(1)
    })
  }
}

for (const screen of ['list', 'detail']) {
  test(`ignores late ${screen} share creation after leaving its account or document`, async ({ page }) => {
    await mockAPI(page, {
      userRole: 'member', capabilities: ['share_links'],
      documents: [{ id: 42, title: 'Electricity bill', created_at: 1780000000, tags: [] }],
    })
    await page.addInitScript(() => {
      window.copiedLinks = []
      Object.defineProperty(navigator, 'clipboard', {
        value: { async writeText(text) { window.copiedLinks.push(text) } },
      })
    })
    let pendingShare
    await page.route('**/api/share_links/', async route => {
      if (route.request().method() !== 'POST') return route.fallback()
      pendingShare = route
    })
    await page.goto(screen === 'list' ? '/#/documents' : '/#/doc/42')
    if (screen === 'list') {
      await page.getByLabel('Select Electricity bill').check()
      await page.locator('.bulkbar').getByRole('button', { name: 'Share', exact: true }).click()
      await page.getByRole('dialog', { name: 'Share selected documents' })
        .getByRole('button', { name: 'Create & copy' }).click()
    } else {
      await page.locator('.toolbar').getByRole('button', { name: 'Share', exact: true }).click()
      await page.getByRole('button', { name: 'Create & copy' }).click()
    }
    await expect.poll(() => !!pendingShare).toBe(true)
    if (screen === 'list') await page.getByRole('button', { name: 'Close sharing', exact: true }).click()
    if (screen === 'list') {
      const navigation = page.getByRole('button', { name: 'Open navigation', exact: true })
      if (await navigation.isVisible()) await navigation.click()
      await page.getByRole('button', { name: 'Sign out', exact: true }).click()
      await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible()
    } else {
      await page.evaluate(() => { location.hash = '#/doc/43' })
      await expect(page.getByText('Document 43', { exact: true })).toBeVisible()
    }
    const finished = page.waitForEvent('requestfinished', request => request === pendingShare.request())
    await pendingShare.fulfill({ json: { public_url: 'https://archive.example.test/s/late-link' } })
    await finished
    expect(await page.evaluate(() => window.copiedLinks)).toEqual([])
    await expect(page.getByRole('textbox', { name: 'Share link', exact: true })).toHaveCount(0)
    await expect(page.getByRole('dialog', { name: 'Share document' })).toHaveCount(0)
  })
}

test('keeps list rows stable when a thumbnail is missing', async ({ page }) => {
  const document = {
    title: 'Stable document row', created_at: 1780000000, sensitivity: '',
    jd_category_code: 49, jd_category_name: 'Inbox', jd_area_name: 'System', tags: [],
  }
  await mockAPI(page, {
    documents: [{ ...document, id: 2, thumb_sha: 'unavailable' }],
    thumbnailFailures: [2], thumbnailDelay: 1000,
  })
  await page.goto('/#/documents')

  const row = page.locator('.irow.hoverable')
  const thumb = row.locator('.rthumb')
  await expect(row).toHaveCount(1)
  await expect(thumb).not.toHaveClass(/none/)
  const [rowBefore, thumbBefore] = await Promise.all([row.boundingBox(), thumb.boundingBox()])
  await expect(thumb).toHaveClass(/none/)
  const [rowAfter, thumbAfter] = await Promise.all([row.boundingBox(), thumb.boundingBox()])
  expect(rowAfter).toEqual(rowBefore)
  expect(thumbAfter).toEqual(thumbBefore)
})

test('mixed scripts keep their reading direction, tag names and combining marks', async ({ page }, testInfo) => {
  const bill = {
    id: 42, title: 'فاتورة 2026 (PDF)', tags: ['invoice-42'], tag_names: { 'invoice-42': 'बिजली बिल' },
    created_at: 1780000000,
  }
  const filename = 'وثيقة 2026.pdf'
  await mockAPI(page, {
    filingTreeChosen: true,
    documents: [bill, { id: 43, title: 'e\u0301cole', created_at: 1780000000 }],
    documentDetails: { 42: { document: {
      ...bill, content: 'שלום 2026\nReference A-42',
      sources: [{ kind: 'upload', detail: filename, label: 'Admin', observed_at: 1780200000 }],
      notes: [{ id: 9, note: 'عدد الصفحات: 12', author: 'Admin', created_at: 1780200000 }],
    } } },
    searchByQuery: { bill: { results: [{ ...bill, snippet: '<mark>שלום</mark> 2026' }] } },
  })
  await page.goto('/#/documents')
  const row = page.getByRole('link', { name: bill.title, exact: true })
  await expect(row.locator('.title')).toHaveCSS('direction', 'rtl')
  await expect(row.locator('.pill')).toHaveText('बिजली बिल')
  await expect(page.locator('.rthumb').last()).toHaveAttribute('data-initial', 'E\u0301')
  await row.click()
  await expect(page.locator('.title-rename bdi')).toHaveCSS('direction', 'rtl')
  await expect(page.locator('.document-tags .pill')).toHaveText('बिजली बिल')
  await expect(page.getByText(filename, { exact: true })).toHaveCSS('direction', 'rtl')
  await expect(page.locator('.extracted')).toHaveCSS('direction', 'rtl')
  await page.locator('.document-tags').scrollIntoViewIfNeeded()
  await page.screenshot({ path: testInfo.outputPath('mixed.png') })
  await page.getByRole('tab', { name: /Notes/ }).click()
  await expect(page.locator('.note-body')).toHaveCSS('direction', 'rtl')
  const draft = page.getByLabel('Add a note', { exact: true })
  await draft.fill('תאריך 2026')
  await expect(draft).toHaveCSS('direction', 'rtl')
  await page.goto('/#/search?q=bill')
  const snippet = page.locator('.filing-row .grow .sub')
  await expect(snippet).toHaveCSS('direction', 'rtl')
  await expect(snippet.locator('mark')).toHaveText('שלום')
})

test.describe('regional formats', () => {
  test.use({ locale: 'de-DE', timezoneId: 'UTC' })

  test('use the browser region even with English messages', async ({ page }) => {
    await mockAPI(page, {
      locale: 'en',
      searchByQuery: { bill: { count: 1234, results: [
        { id: 42, title: 'Rechnung', created_at: Date.UTC(2026, 8, 14, 12) / 1000 },
      ] } },
    })
    await page.goto('/#/search?q=bill')
    await expect(page.getByText('1.234 results', { exact: true })).toBeVisible()
    await expect(page.locator('.filing-row')).toContainText(/14\. Sept?\.? 2026/)
  })
})

test('IME composition waits for committed text before searching or sending a question', async ({ page }) => {
  const autocompleteQueries = []
  const chatRequests = []
  await mockAPI(page, { filingTreeChosen: true, chatEnabled: true, chatRequests, autocompleteQueries })
  await page.clock.install()
  await page.goto('/#/documents')
  const cdp = await page.context().newCDPSession(page)
  const enter = { key: 'Enter', isComposing: true, bubbles: true, cancelable: true }
  const input = page.locator('.document-search-toolbar input')
  await input.focus()
  await cdp.send('Input.imeSetComposition', { text: 'とう', selectionStart: 2, selectionEnd: 2 })
  await input.dispatchEvent('keydown', enter)
  await page.clock.fastForward(300)
  await expect(page).toHaveURL(/#\/documents$/)
  expect(autocompleteQueries).toEqual([])
  await cdp.send('Input.insertText', { text: '東京' })
  await expect.poll(() => autocompleteQueries).toEqual(['東京'])
  await input.press('Enter')
  const results = `#/documents?q=${encodeURIComponent('東京')}`
  await expect(page).toHaveURL(`/${results}`)
  const omni = page.getByLabel('Search or run a command')
  await omni.fill('東京')
  await omni.dispatchEvent('keydown', enter)
  await expect(page).toHaveURL(`/${results}`)
  await omni.press('Escape')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  const question = page.getByRole('textbox', { name: 'Question', exact: true })
  await question.fill('東京の請求書')
  await question.dispatchEvent('keydown', enter)
  await question.dispatchEvent('keydown', { ...enter, key: 'Escape' })
  await expect(question).toBeVisible()
  expect(chatRequests).toEqual([])
  await question.press('Enter')
  await expect.poll(() => chatRequests.map(request => request.question)).toEqual(['東京の請求書'])
})

test('shows an initial without a thumbnail request when no thumbnail exists', async ({ page }) => {
  const apiRequests = []
  await mockAPI(page, { apiRequests, documents: [{ id: 53, title: 'Receipt.txt' }] })
  await page.goto('/#/documents')
  await expect(page.locator('.rthumb')).toHaveAttribute('data-initial', 'R')
  await page.getByRole('button', { name: 'Grid', exact: true }).click()
  await expect(page.locator('.gthumb')).toHaveAttribute('data-initial', 'R')
  expect(apiRequests.filter(request => request.path.includes('/thumb'))).toEqual([])
})

test('Quick Look steps through visible results, keeping focus, selection and sensitive previews separate', async ({ page }) => {
  const previews = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/preview/')) previews.push(url.pathname + url.search)
  })
  await mockAPI(page, { thumbnailFailures: [], documents: [
    { id: 8, title: 'First receipt', mime_type: 'application/pdf', thumb_sha: 'first' },
    { id: 9, title: 'Private receipt', mime_type: 'application/pdf', thumb_sha: 'private', sensitivity: 'restricted' },
    { id: 10, title: 'Locked receipt', mime_type: 'application/pdf', encryption_state: 'encrypted' },
  ] })
  let pending
  await page.route('**/preview/8', route => { pending = route }, { times: 1 })
  await page.goto('/#/documents?q=receipt')
  const first = page.getByRole('link', { name: 'First receipt', exact: true })
  await expect(first).toBeVisible()
  await page.keyboard.press('j')
  await page.keyboard.press('x')
  await page.keyboard.press('Space')
  const dialog = page.getByRole('dialog')
  await expect(dialog).toHaveAccessibleName('First receipt')
  await expect(dialog.getByRole('button', { name: 'Previous document' })).toBeDisabled()
  await expect.poll(() => previews).toEqual(['/preview/8'])
  await expect(dialog.locator('img')).toBeVisible()
  const loading = dialog.getByRole('progressbar', { name: 'Loading document' })
  await expect(loading).toBeVisible()
  await pending.fulfill({ contentType: 'text/html', body: '<p>Receipt</p>' })
  await expect(dialog.locator('img')).toHaveCount(0)
  await expect(loading).toHaveCount(0)
  await page.keyboard.press('ArrowRight')
  await expect(dialog).toHaveAccessibleName('Private receipt')
  await expect(dialog.locator('iframe, img')).toHaveCount(0)
  await expect(loading).toHaveCount(0)
  const reveal = dialog.getByRole('button', { name: 'Reveal preview' })
  await reveal.click()
  await expect.poll(() => previews).toEqual(['/preview/8', '/preview/9?reveal=1'])
  await page.keyboard.press('ArrowRight')
  await expect(dialog).toContainText('encrypted')
  await page.keyboard.press('ArrowRight')
  await expect(dialog.getByRole('button', { name: 'Next document' })).toBeDisabled()
  await page.keyboard.press('ArrowLeft')
  await expect(reveal).toBeVisible()
  await page.keyboard.press('Space')
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL('/#/documents?q=receipt')
  await expect(page.getByLabel('Select First receipt')).toBeChecked()
  await expect(page.locator('.document-row.cursor')).toContainText('Private receipt')
  await first.press('Space')
  await expect(dialog).toHaveAccessibleName('First receipt')
  await page.keyboard.press('Escape')
  await expect(first).toBeFocused()
  expect(previews.filter(url => url !== '/preview/8')).toEqual(['/preview/9?reveal=1'])
})

test('Quick Look respects input controls and opens full details from grid thumbnails', async ({ page }) => {
  await mockAPI(page, { documents: [
    { id: 41, title: 'Workbook', mime_type: 'application/vnd.ms-excel' },
    { id: 42, title: 'Statement', mime_type: 'message/rfc822' },
  ] })
  await page.goto('/#/documents')
  const selected = page.getByLabel('Select Statement')
  await selected.press('Space')
  await expect(selected).toBeChecked()
  const search = page.getByRole('group', { name: 'Document search' }).getByRole('combobox')
  await search.press('Space')
  await expect(search).toHaveValue(' ')
  const dialog = page.getByRole('dialog')
  await expect(dialog).toHaveCount(0)
  await page.getByRole('button', { name: 'Grid', exact: true }).click()
  await page.getByRole('button', { name: 'Preview Workbook' }).click()
  await expect(dialog).toContainText('No inline preview for this format')
  await dialog.getByRole('button', { name: 'Next document' }).click()
  await expect(dialog.locator('iframe')).toHaveAttribute('src', '/preview/42')
  await dialog.getByRole('button', { name: 'Open document' }).click()
  await expect(page).toHaveURL('/#/doc/42')
  await page.getByRole('button', { name: 'Back to results' }).click()
  await expect(selected).toBeChecked()
  await expect(dialog).toHaveCount(0)
})

test('previews archived email bodies inline', async ({ page }) => {
  await mockAPI(page, {
    documentMime: 'message/rfc822',
    previewHTML: '<!doctype html><html><body><h1>Distribution advice</h1></body></html>',
  })
  await page.goto('/#/doc/42')

  const preview = page.getByTitle('Document preview')
  await expect(preview).toBeVisible()
  await expect(page.getByText('No inline preview for this format')).toHaveCount(0)
  await expect(preview.contentFrame().getByRole('heading', { name: 'Distribution advice' })).toBeVisible()
})

test('saves the display name through supported profile fields and keeps email read-only', async ({ page }) => {
  const pageErrors = []
  page.on('pageerror', error => pageErrors.push(error.message))
  page.on('console', message => {
    if (message.text().includes('derived_inert')) pageErrors.push(message.text())
  })
  await mockAPI(page)
  const changes = []
  await page.route('**/api/users/me', route => {
    const body = route.request().postDataJSON()
    changes.push(body)
    if ('email' in body) return route.fulfill({ status: 400, json: {
      code: 'email_change_unsupported', error: 'Email changes require a dedicated flow.',
    } })
    return route.fulfill({ json: { display_name: body.display_name } })
  })
  await page.route('**/api/whoami', route => changes.length
    ? route.fulfill({ json: { kind: 'user', user_id: 1, email: 'admin@example.test',
      display_name: changes.at(-1).display_name, role: 'admin', capabilities: [] } })
    : route.fallback())
  await page.goto('/#/settings')
  const profile = page.getByRole('region', { name: 'Profile', exact: true })
  await profile.getByLabel('Display name', { exact: true }).fill('  Updated name  ')
  await profile.getByRole('button', { name: 'Save profile', exact: true }).click()
  await expect(profile.getByLabel('Display name', { exact: true })).toHaveValue('Updated name')
  await expect(profile.getByLabel('Email', { exact: true })).toHaveValue('admin@example.test')
  await expect(profile.getByLabel('Email', { exact: true })).toHaveAttribute('readonly', '')
  expect(changes).toEqual([{ display_name: 'Updated name' }])
  await expect(page.getByRole('status').filter({ hasText: 'Profile saved' })).toBeVisible()
  expect(pageErrors).toEqual([])
})

test('saves the profile language without requiring a display name', async ({ page }) => {
  await mockAPI(page)
  const user = { kind: 'user', user_id: 1, email: 'member@example.test', role: 'member', capabilities: [] }
  await page.route('**/api/whoami', route => route.fulfill({ json: user }))
  const changes = []
  await page.route('**/api/users/me', route => {
    const change = route.request().postDataJSON()
    changes.push(change)
    Object.assign(user, change)
    return route.fulfill({ json: user })
  })
  await page.goto('/#/settings')
  const save = page.getByRole('button', { name: 'Save profile', exact: true })
  await expect(save).toBeDisabled()
  const language = page.getByLabel('Language', { exact: true })
  const catalogs = readdirSync(new URL('../src/i18n/locales/', import.meta.url))
    .filter(file => file.endsWith('.json')).map(file => file.slice(0, -5))
  expect(await language.locator('option').evaluateAll(options => options.map(o => o.value).sort()))
    .toEqual(['', ...catalogs.sort()])
  await language.selectOption('en')
  await save.click()
  await expect(page.getByRole('status').filter({ hasText: 'Profile saved' })).toBeVisible()
  await expect(save).toBeDisabled()
  await page.reload()
  await expect(language).toHaveValue('en')
  await language.selectOption('')
  await save.click()
  await expect(page.getByRole('status').filter({ hasText: 'Profile saved' })).toBeVisible()
  await expect(language).toHaveValue('')
  expect(changes).toEqual([{ locale: 'en' }, { locale: '' }])
})

test('changes a password-managed sign-in email through focused reauthentication', async ({ page }) => {
  const options = {
    userEmail: 'admin@example.test',
    emailChangeMode: 'password',
  }
  await mockAPI(page, options)
  const requests = []
  let pendingChange
  await page.route('**/api/users/me/email', route => {
    const body = route.request().postDataJSON()
    requests.push(body)
    if (requests.length === 1) {
      return route.fulfill({
        status: 401,
        json: { code: 'reauthentication_failed', error: 'Current password is incorrect.' },
      })
    }
    options.userEmail = body.email
    pendingChange = route
  })

  await page.goto('/#/settings')
  const profile = page.getByRole('region', { name: 'Profile', exact: true })
  await expect(profile.getByText('Sign-in: Password', { exact: true })).toBeVisible()
  await profile.getByRole('button', { name: 'Change email', exact: true }).click()
  let dialog = page.getByRole('dialog', { name: 'Change sign-in email', exact: true })
  await expect(dialog).toContainText('does not send a confirmation or recovery email')
  await expect(dialog).toContainText('Your account, documents, and permissions stay the same.')
  await expect(dialog).toContainText('Every other browser session will be signed out.')

  await dialog.getByLabel('New email', { exact: true }).fill('not-an-email')
  await dialog.getByLabel('Confirm new email', { exact: true }).fill('not-an-email')
  await dialog.getByLabel('Current password', { exact: true }).fill('invalid-email-secret')
  await dialog.getByRole('button', { name: 'Change sign-in email', exact: true }).click()
  await expect(dialog.getByRole('alert')).toHaveText('Enter a valid email address in both fields.')
  await expect(dialog.getByLabel('Current password', { exact: true })).toHaveValue('')
  expect(requests).toEqual([])

  await dialog.getByLabel('New email', { exact: true }).fill('changed@example.test')
  await dialog.getByLabel('Confirm new email', { exact: true }).fill('different@example.test')
  await dialog.getByLabel('Current password', { exact: true }).fill('secret that must clear')
  await dialog.getByRole('button', { name: 'Change sign-in email', exact: true }).click()
  await expect(dialog.getByRole('alert')).toHaveText('The email addresses must match exactly.')
  await expect(dialog.getByLabel('Current password', { exact: true })).toHaveValue('')
  expect(requests).toEqual([])

  await dialog.getByLabel('Confirm new email', { exact: true }).fill('changed@example.test')
  await dialog.getByLabel('Current password', { exact: true }).fill('wrong password')
  await dialog.getByRole('button', { name: 'Change sign-in email', exact: true }).click()
  await expect(dialog.getByRole('alert')).toHaveText('Current password is incorrect.')
  await expect(dialog.getByLabel('Current password', { exact: true })).toHaveValue('')
  await expect(dialog.getByLabel('New email', { exact: true })).toHaveValue('changed@example.test')

  await dialog.getByLabel('Current password', { exact: true }).fill('close-secret')
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  await profile.getByRole('button', { name: 'Change email', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Change sign-in email', exact: true })
  await expect(dialog.getByLabel('New email', { exact: true })).toHaveValue('')
  await expect(dialog.getByLabel('Current password', { exact: true })).toHaveValue('')

  await dialog.getByLabel('New email', { exact: true }).fill('changed@example.test')
  await dialog.getByLabel('Confirm new email', { exact: true }).fill('changed@example.test')
  await dialog.getByLabel('Current password', { exact: true }).fill('correct password')
  await dialog.getByRole('button', { name: 'Change sign-in email', exact: true }).click()
  await expect.poll(() => !!pendingChange).toBe(true)
  await expect(dialog.getByLabel('New email', { exact: true })).toBeDisabled()
  await expect(dialog.getByRole('button', { name: 'Close email change', exact: true })).toBeDisabled()
  await pendingChange.fulfill({ status: 204 })

  await expect(dialog).toHaveCount(0)
  await expect(profile.getByLabel('Email', { exact: true })).toHaveValue('changed@example.test')
  await expect(page.locator('.notice[role="status"]')).toHaveText('Sign-in email changed')
  expect(requests).toEqual([
    { email: 'changed@example.test', current_password: 'wrong password' },
    { email: 'changed@example.test', current_password: 'correct password' },
  ])
})

test('asks for the second factor when an enrolled account changes its email', async ({ page }) => {
  const options = { userEmail: 'admin@example.test', emailChangeMode: 'password' }
  await mockAPI(page, options)
  const requests = []
  await page.route('**/api/users/me/email', route => {
    const body = route.request().postDataJSON()
    requests.push(body)
    if (!body.two_factor_code) return route.fulfill({ status: 401, json: { code: 'two_factor_required' } })
    if (body.two_factor_code !== '654321') return route.fulfill({ status: 401, json: { code: 'invalid_credentials' } })
    options.userEmail = body.email
    return route.fulfill({ status: 204 })
  })

  await page.goto('/#/settings')
  const profile = page.getByRole('region', { name: 'Profile', exact: true })
  await profile.getByRole('button', { name: 'Change email', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Change sign-in email', exact: true })
  await dialog.getByLabel('New email', { exact: true }).fill('changed@example.test')
  await dialog.getByLabel('Confirm new email', { exact: true }).fill('changed@example.test')
  await dialog.getByLabel('Current password', { exact: true }).fill('correct password')
  await dialog.getByRole('button', { name: 'Change sign-in email', exact: true }).click()

  const code = dialog.getByLabel('Authenticator or recovery code', { exact: true })
  await expect(code).toBeFocused()
  await expect(dialog.getByLabel('Current password', { exact: true })).toHaveValue('correct password')
  await code.fill('000000')
  await dialog.getByRole('button', { name: 'Change sign-in email', exact: true }).click()
  await expect(dialog.getByRole('alert')).toHaveText('The password or code did not match.')

  await dialog.getByLabel('Current password', { exact: true }).fill('correct password')
  await code.fill('654321')
  await dialog.getByRole('button', { name: 'Change sign-in email', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  expect(requests).toEqual([
    { email: 'changed@example.test', current_password: 'correct password' },
    { email: 'changed@example.test', current_password: 'correct password', two_factor_code: '000000' },
    { email: 'changed@example.test', current_password: 'correct password', two_factor_code: '654321' },
  ])
})

test('clears an open email-change secret when the account changes', async ({ page }) => {
  await mockAPI(page, { emailChangeMode: 'password' })
  let identityReads = 0
  let pendingIdentity
  await page.route('**/api/whoami', route => {
    if (++identityReads === 1) return route.fallback()
    pendingIdentity = route
  })
  await page.goto('/#/settings')
  await page.getByLabel('Display name', { exact: true }).fill('Profile edit')
  await page.getByRole('button', { name: 'Save profile', exact: true }).click()
  await expect.poll(() => !!pendingIdentity).toBe(true)
  await page.getByRole('button', { name: 'Change email', exact: true }).click()
  let dialog = page.getByRole('dialog', { name: 'Change sign-in email', exact: true })
  await dialog.getByLabel('New email', { exact: true }).fill('private@example.test')
  await dialog.getByLabel('Confirm new email', { exact: true }).fill('private@example.test')
  await dialog.getByLabel('Current password', { exact: true }).fill('account-one-secret')
  await pendingIdentity.fulfill({ json: {
    kind: 'user', user_id: 2, email: 'second@example.test', display_name: 'Second user',
    role: 'member', capabilities: [], email_change_mode: 'password',
  } })
  await expect(dialog).toHaveCount(0)
  await page.getByRole('button', { name: 'Change email', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Change sign-in email', exact: true })
  await expect(dialog.getByLabel('New email', { exact: true })).toHaveValue('')
  await expect(dialog.getByLabel('Current password', { exact: true })).toHaveValue('')
})

test('uses provider reauthentication for OIDC-managed email and consumes fixed notices', async ({ page }) => {
  await mockAPI(page, { emailChangeMode: 'oidc' })
  const syncRequests = []
  await page.route('**/oidc/email-change', route => {
    syncRequests.push({
      method: route.request().method(),
      origin: route.request().headers().origin,
    })
    return route.fulfill({
      status: 302,
      headers: { location: '/?account_notice=email_changed#/settings' },
    })
  })
  await page.goto('/#/settings')
  const profile = page.getByRole('region', { name: 'Profile', exact: true })
  await expect(profile.getByText('Sign-in: Identity provider', { exact: true })).toBeVisible()
  await expect(profile.getByText(/identity provider manages this address/i)).toBeVisible()
  await expect(profile.getByRole('button', { name: 'Change email', exact: true })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Security', exact: true })).toHaveCount(0)
  await profile.getByRole('button', { name: 'Sync from identity provider', exact: true }).click()
  await expect(page.locator('.notice[role="status"]')).toHaveText('Sign-in email changed')
  await expect(page).toHaveURL(/\/#\/settings$/)
  expect(new URL(page.url()).searchParams.has('account_notice')).toBe(false)
  expect(syncRequests).toEqual([{ method: 'POST', origin: 'http://127.0.0.1:5173' }])

  for (const [notice, message] of [
    ['identity_bound', 'Identity provider connected'],
    ['email_checked', 'Sign-in email is up to date'],
  ]) {
    await page.goto(`/?account_notice=${notice}#/settings`)
    await expect(page.locator('.notice[role="status"]')).toHaveText(message)
    expect(new URL(page.url()).searchParams.has('account_notice')).toBe(false)
    expect(new URL(page.url()).hash).toBe('#/settings')
  }

  await page.goto('/?account_notice=untrusted-detail#/settings')
  // Wait for the app to consume the notice before checking no toast appeared.
  await expect.poll(() => new URL(page.url()).searchParams.has('account_notice')).toBe(false)
  await expect(page.locator('.notice[role="status"]')).toHaveCount(0)
  expect(new URL(page.url()).hash).toBe('#/settings')
})

test('keeps disabled account email read-only without a mutation path', async ({ page }) => {
  await mockAPI(page, { emailChangeMode: 'disabled' })
  await page.goto('/#/settings')
  const profile = page.getByRole('region', { name: 'Profile', exact: true })
  await expect(profile.getByText('Sign-in: Managed account', { exact: true })).toBeVisible()
  await expect(profile.getByText('Sign-in email changes are not available for this account.')).toBeVisible()
  await expect(profile.getByRole('button', { name: 'Change email', exact: true })).toHaveCount(0)
  await expect(profile.getByRole('button', { name: 'Sync from identity provider', exact: true })).toHaveCount(0)
})

test('sets up, regenerates, and disables two-factor authentication', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  let enabled = false
  let recoveryCount = 0
  let enrollments = 0
  const mutations = []
  const firstCodes = Array.from({ length: 10 }, (_, index) => `AAAA-BBBB-CCCC-${String(index).padStart(4, '0')}`)
  const secondCodes = Array.from({ length: 10 }, (_, index) => `DDDD-EEEE-FFFF-${String(index).padStart(4, '0')}`)
  await page.route('**/api/account/two-factor**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (request.method() === 'GET' && path === '/api/account/two-factor') {
      return route.fulfill({ json: { enabled, recovery_codes_remaining: recoveryCount } })
    }
    const body = request.postDataJSON()
    mutations.push({ path, body })
    if (path === '/api/account/two-factor/enrollment') {
      enrollments++
      return route.fulfill({ json: {
        secret: 'JBSWY3DPEHPK3PXP',
        provisioning_uri: 'otpauth://totp/suchi%3Aadmin%40example.test?secret=JBSWY3DPEHPK3PXP&issuer=suchi&digits=6&period=30',
        enrollment_token: `enrollment-${enrollments}`,
        expires_at: 1893456000,
      } })
    }
    if (path === '/api/account/two-factor/recovery-codes') {
      recoveryCount = secondCodes.length
      return route.fulfill({ json: { recovery_codes: secondCodes } })
    }
    if (path === '/api/account/two-factor/disable') {
      enabled = false
      recoveryCount = 0
      return route.fulfill({ status: 204 })
    }
    enabled = true
    recoveryCount = firstCodes.length
    return route.fulfill({ json: { recovery_codes: firstCodes, active_api_tokens: 2 } })
  })

  await page.goto('/#/settings')
  const security = page.getByRole('region', { name: 'Security', exact: true })
  await expect(security.getByText('Two-factor authentication is off', { exact: true })).toBeVisible()
  await security.getByRole('button', { name: 'Set up authenticator', exact: true }).click()
  let dialog = page.getByRole('dialog', { name: 'Set up authenticator', exact: true })
  await dialog.getByLabel('Current password', { exact: true }).fill('account-password')
  await dialog.getByRole('button', { name: 'Continue', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Connect authenticator', exact: true })
  await expect(dialog.getByLabel('Manual setup secret', { exact: true })).toHaveValue('JBSWY3DPEHPK3PXP')
  await dialog.getByRole('button', { name: 'Show authenticator QR code', exact: true }).click()
  await expect(dialog.getByRole('img', { name: 'QR code for the displayed link', exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(dialog).toHaveCount(0)

  await security.getByRole('button', { name: 'Set up authenticator', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Set up authenticator', exact: true })
  await expect(dialog.getByLabel('Current password', { exact: true })).toHaveValue('')
  await dialog.getByLabel('Current password', { exact: true }).fill('account-password')
  await dialog.getByRole('button', { name: 'Continue', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Connect authenticator', exact: true })
  await dialog.getByLabel('Authenticator code', { exact: true }).fill('123456')
  await dialog.getByRole('button', { name: 'Enable two-factor authentication', exact: true }).click()

  dialog = page.getByRole('dialog', { name: 'Save recovery codes', exact: true })
  await expect(dialog.getByText(firstCodes[0], { exact: true })).toBeVisible()
  await expect(dialog.getByText(firstCodes.at(-1), { exact: true })).toBeVisible()
  await expect(dialog).toContainText('2 API tokens or paired devices created before this still work.')
  await expect(dialog.getByRole('button', { name: 'Done', exact: true })).toBeDisabled()
  const download = page.waitForEvent('download')
  await dialog.getByRole('button', { name: 'Download', exact: true }).click()
  expect((await download).suggestedFilename()).toBe('suchi-recovery-codes.txt')
  await dialog.getByLabel('I saved these recovery codes somewhere safe.', { exact: true }).check()
  await dialog.getByRole('button', { name: 'Done', exact: true }).click()
  await expect(security.getByText('Two-factor authentication is on', { exact: true })).toBeVisible()
  await expect(security.getByText('Recovery codes remaining: 10', { exact: true })).toBeVisible()

  await security.getByRole('button', { name: 'Regenerate recovery codes', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Regenerate recovery codes', exact: true })
  await dialog.getByLabel('Current password', { exact: true }).fill('account-password')
  await dialog.getByLabel('Authenticator or recovery code', { exact: true }).fill('234567')
  await dialog.getByRole('button', { name: 'Regenerate recovery codes', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Save recovery codes', exact: true })
  await expect(dialog.getByText(secondCodes[0], { exact: true })).toBeVisible()
  await dialog.getByLabel('I saved these recovery codes somewhere safe.', { exact: true }).check()
  await dialog.getByRole('button', { name: 'Done', exact: true }).click()

  await security.getByRole('button', { name: 'Disable', exact: true }).click()
  dialog = page.getByRole('dialog', { name: 'Disable two-factor authentication', exact: true })
  await dialog.getByLabel('Current password', { exact: true }).fill('account-password')
  await dialog.getByLabel('Authenticator or recovery code', { exact: true }).fill('345678')
  await dialog.getByRole('button', { name: 'Disable two-factor authentication', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(security.getByText('Two-factor authentication is off', { exact: true })).toBeVisible()

  expect(mutations).toEqual([
    { path: '/api/account/two-factor/enrollment', body: { current_password: 'account-password' } },
    { path: '/api/account/two-factor/enrollment', body: { current_password: 'account-password' } },
    { path: '/api/account/two-factor', body: { enrollment_token: 'enrollment-2', authenticator_code: '123456' } },
    { path: '/api/account/two-factor/recovery-codes', body: { current_password: 'account-password', two_factor_code: '234567' } },
    { path: '/api/account/two-factor/disable', body: { current_password: 'account-password', two_factor_code: '345678' } },
  ])
})

test('warns about low recovery codes and explains rejected codes', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.route('**/api/account/two-factor**', route => {
    const request = route.request()
    if (request.method() === 'GET') return route.fulfill({ json: { enabled: true, recovery_codes_remaining: 1 } })
    return route.fulfill({ status: 401, json: { code: 'invalid_credentials' } })
  })

  await page.goto('/#/settings')
  const security = page.getByRole('region', { name: 'Security', exact: true })
  await expect(security.getByText('Only 1 recovery code left. Make new ones so a lost phone does not lock you out.', { exact: true })).toBeVisible()
  await security.getByRole('button', { name: 'Regenerate recovery codes', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Regenerate recovery codes', exact: true })
  await dialog.getByLabel('Current password', { exact: true }).fill('account-password')
  await dialog.getByLabel('Authenticator or recovery code', { exact: true }).fill('000000')
  await dialog.getByRole('button', { name: 'Regenerate recovery codes', exact: true }).click()
  await expect(dialog.getByRole('alert')).toHaveText('The password or code did not match.')
})

test('discards a late two-factor enrollment response after the account changes', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  let actor = 1
  let enrollment
  const identity = () => ({
    kind: 'user',
    user_id: actor,
    email: actor === 1 ? 'first@example.test' : 'second@example.test',
    display_name: actor === 1 ? 'First user' : 'Second user',
    role: 'admin',
    authn_by: 'local-auth',
    email_change_mode: 'password',
    capabilities: [],
    public_share_available: false,
  })
  await page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (request.method() === 'GET' && path === '/api/whoami') {
      return route.fulfill({ json: identity() })
    }
    if (request.method() === 'PATCH' && path === '/api/users/me') {
      actor = 2
      return route.fulfill({ status: 204 })
    }
    if (request.method() === 'GET' && path === '/api/account/two-factor') {
      return route.fulfill({ json: { enabled: false, recovery_codes_remaining: 0 } })
    }
    if (request.method() === 'POST' && path === '/api/account/two-factor/enrollment') {
      enrollment = route
      return
    }
    return route.fallback()
  })

  await page.goto('/#/settings')
  await page.getByLabel('Display name', { exact: true }).fill('Profile edit')
  const security = page.getByRole('region', { name: 'Security', exact: true })
  await security.getByRole('button', { name: 'Set up authenticator', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Set up authenticator', exact: true })
  await dialog.getByLabel('Current password', { exact: true }).fill('first-password')
  await dialog.getByRole('button', { name: 'Continue', exact: true }).click()
  await expect.poll(() => !!enrollment).toBe(true)

  await page.getByRole('button', { name: 'Save profile', exact: true }).evaluate(button => button.click())
  await expect(page.getByLabel('Email', { exact: true })).toHaveValue('second@example.test')
  await expect(dialog).toHaveCount(0)
  await expect(security.getByRole('button', { name: 'Set up authenticator', exact: true })).toBeEnabled()

  const finished = page.waitForEvent('requestfinished', request => request === enrollment.request())
  await enrollment.fulfill({ json: {
    secret: 'FIRSTACCOUNTSEED',
    provisioning_uri: 'otpauth://totp/Suchi%3Afirst%40example.test?secret=FIRSTACCOUNTSEED&issuer=Suchi',
    enrollment_token: 'first-account-enrollment',
    expires_at: 1893456000,
  } })
  await finished
  await page.waitForTimeout(50)
  await expect(page.getByRole('dialog', { name: 'Connect authenticator', exact: true })).toHaveCount(0)
  await expect(page.getByLabel('Manual setup secret', { exact: true })).toHaveCount(0)
})

test('keeps the email-change dialog inside an enlarged mobile viewport', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await mockAPI(page, {
    emailChangeMode: 'password',
    userEmail: 'account-with-a-long-address@example.test',
  })
  await page.goto('/#/settings')
  await page.evaluate(() => { document.documentElement.style.fontSize = '24px' })
  await page.getByRole('button', { name: 'Change email', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Change sign-in email', exact: true })
  await expect(dialog).toBeVisible()
  const layout = await dialog.evaluate(element => {
    const box = element.getBoundingClientRect()
    return {
      documentWidth: document.documentElement.scrollWidth,
      viewportWidth: window.innerWidth,
      left: box.left,
      right: box.right,
      scrollWidth: element.scrollWidth,
      clientWidth: element.clientWidth,
    }
  })
  expect(layout.documentWidth).toBeLessThanOrEqual(layout.viewportWidth)
  expect(layout.left).toBeGreaterThanOrEqual(0)
  expect(layout.right).toBeLessThanOrEqual(layout.viewportWidth)
  expect(layout.scrollWidth).toBeLessThanOrEqual(layout.clientWidth)
})

test('refreshes the profile photo from the versioned avatar URL after upload', async ({ page }) => {
  const pageErrors = []
  page.on('pageerror', error => pageErrors.push(error.message))
  page.on('console', message => {
    if (message.text().includes('derived_inert')) pageErrors.push(message.text())
  })
  await mockAPI(page)
  let avatarVersion = 'old-pixels'
  const avatarRequests = []
  await page.route('**/api/whoami', route => route.fulfill({ json: {
    kind: 'user', user_id: 1, email: 'admin@example.test', display_name: 'Admin',
    role: 'admin', capabilities: [], avatar_url: `/api/users/1/avatar?v=${avatarVersion}`,
  } }))
  const pixels = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aD1sAAAAASUVORK5CYII=', 'base64')
  await page.route('**/api/users/1/avatar?*', route => {
    avatarRequests.push(new URL(route.request().url()).searchParams.get('v'))
    return route.fulfill({ contentType: 'image/png', body: pixels })
  })
  await page.route('**/api/users/me/avatar', route => {
    avatarVersion = 'new-pixels'
    return route.fulfill({ json: { avatar_url: `/api/users/1/avatar?v=${avatarVersion}` } })
  })
  await page.goto('/#/settings')
  const profile = page.getByRole('region', { name: 'Profile', exact: true })
  await expect(profile.locator('img')).toHaveAttribute('src', '/api/users/1/avatar?v=old-pixels')
  await expect.poll(() => avatarRequests.includes('old-pixels')).toBe(true)
  await profile.getByLabel('Display name', { exact: true }).fill('Unsaved name')
  await profile.locator('input[type=file]').setInputFiles({ name: 'avatar.png', mimeType: 'image/png', buffer: pixels })
  await expect(profile.locator('img')).toHaveAttribute('src', '/api/users/1/avatar?v=new-pixels')
  await expect.poll(() => avatarRequests.includes('new-pixels')).toBe(true)
  await expect(profile.getByLabel('Display name', { exact: true })).toHaveValue('Unsaved name')
  expect(pageErrors).toEqual([])
})

for (const demoSession of ['anon', 'scratch']) {
  test(`keeps ${demoSession} demo account settings read-only without unavailable requests`, async ({ page }) => {
    const apiRequests = []
    await mockAPI(page, { demoMode: true, demoSession, capabilities: [], apiRequests })
    await page.goto('/#/settings')
    const profile = page.getByRole('region', { name: 'Profile', exact: true })
    await expect(profile).toBeVisible()
    await expect(profile.getByLabel('Display name', { exact: true })).toHaveAttribute('readonly', '')
    await expect(profile.getByLabel('Email', { exact: true })).toHaveAttribute('readonly', '')
    for (const name of ['Save profile', 'Change photo', 'Change email', 'Sync from identity provider', 'Pair mobile app', 'Create token', 'Delete saved password']) {
      await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0)
    }
    for (const name of ['Security', 'Mobile app', 'API tokens', 'Saved decryption passwords', 'Mailboxes']) {
      await expect(page.getByRole('heading', { name, exact: true })).toHaveCount(0)
    }
    await page.evaluate(() => window.dispatchEvent(new Event('focus')))
    await paintSettled(page)
    expect(apiRequests.filter(request => /^\/api\/(tokens|decryption-passwords|email-accounts|mobile\/pairing|users\/me)(\/|$)/.test(request.path))).toEqual([])

    // The fixture must reject these operations just like the assembled server.
    const denied = await page.evaluate(async () => {
      const requests = [
        ['GET', '/api/tokens/'], ['GET', '/api/email-accounts'],
        ['PATCH', '/api/users/me'], ['POST', '/api/users/me/avatar'],
        ['POST', '/api/users/me/email'], ['POST', '/api/mobile/pairing'],
        ['POST', '/api/tokens/'], ['DELETE', '/api/decryption-passwords/1'],
      ]
      return Promise.all(requests.map(async ([method, path]) => {
        const response = await fetch(path, { method })
        return { status: response.status, code: (await response.json()).code }
      }))
    })
    expect(denied).toEqual(demoSession === 'scratch'
      ? Array(8).fill({ status: 403, code: 'token_route_forbidden' })
      : [{ status: 401, code: 'unauthorized' }, { status: 403, code: 'forbidden' },
        ...Array(6).fill({ status: 403, code: 'demo_upgrade_required' })])
  })
}

test('AI assistant starts read-only and copies a private configuration for the selected system', async ({ page }) => {
  await mockAPI(page, {
    userRole: 'member',
    systems: { introduced: true, default_system_code: 'S01', results: filingCabinets },
  })
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true, value: { async writeText(text) { window.copiedConfig = text } },
    })
  })
  await page.goto('/#/settings?system=S02')
  const tokens = page.getByRole('region', { name: 'API tokens', exact: true })
  const connect = tokens.getByRole('button', { name: 'Connect an AI assistant' })
  await tokens.getByRole('button', { name: 'Read & write' }).click()
  await connect.click()
  await expect(tokens.getByRole('button', { name: 'Read only' })).toHaveAttribute('aria-pressed', 'true')
  await expect(tokens.getByRole('button', { name: 'Automation drafts' })).toHaveCount(0)
  await expect(tokens).toContainText('S02 · Second cabinet')
  await expect(tokens).toContainText('full contents of every document')
  await expect(tokens).toContainText('For automation drafts, switch clients instead of granting document access.')
  await expect(tokens.getByRole('link', { name: 'MCP setup guide' })).toHaveAttribute('href', 'https://docs.suchi.page/guides/mcp-connect')
  await tokens.getByLabel('Token name').fill('Claude on laptop')
  const created = page.waitForRequest(request =>
    request.method() === 'POST' && new URL(request.url()).pathname === '/api/tokens/')
  await tokens.getByRole('button', { name: 'Create token' }).click()
  const request = await created
  expect(new URL(request.url()).searchParams.get('system')).toBe('S02')
  expect(request.postDataJSON()).toEqual({ name: 'Claude on laptop', scopes: 'documents:read' })
  const config = tokens.getByLabel(/Copy this configuration now/)
  await expect(config).toBeVisible()
  await expect(tokens).toContainText('private user configuration, never a project file or chat')
  await expect(tokens).toContainText('claude_desktop_config.json')
  await expect(tokens).toContainText('~/.cursor/mcp.json')
  expect(await page.evaluate(() => window.copiedConfig)).toBeUndefined()
  await tokens.getByRole('button', { name: 'Copy configuration' }).click()
  await expect(tokens.getByRole('status')).toHaveText('Configuration copied')
  const copied = await page.evaluate(() => window.copiedConfig)
  expect(copied).toBe(await config.inputValue())
  expect(JSON.parse(copied)).toEqual({
    mcpServers: { suchi: { command: 'suchi', args: ['mcp'],
      env: { SUCHI_URL: new URL(page.url()).origin, SUCHI_TOKEN: 'new-token-secret' } } },
  })
  expect(await page.evaluate(() => JSON.stringify([location.href, localStorage, sessionStorage]))).not.toContain('new-token-secret')
  await expect(page.locator('.notice').filter({ hasText: 'new-token-secret' })).toHaveCount(0)
  await tokens.getByRole('button', { name: 'Done' }).click()
  await expect(connect).toBeFocused()
  await connect.click()
  await expect(config).toHaveCount(0)
  await expect(tokens.getByRole('button', { name: 'Create token' })).toBeVisible()
})

test('revoking an older AI assistant with the same name keeps the new configuration available', async ({ page }) => {
  await mockAPI(page)
  const rows = [{ id: 1, user_id: 1, name: 'Repeat', scopes: 'documents:read', created_at: 1780100000 }]
  await page.route('**/api/tokens/*', route => {
    const request = route.request()
    if (request.method() === 'POST') {
      rows.unshift({ ...rows[0], ...request.postDataJSON(), id: 2 })
      return route.fulfill({ status: 201, json: { ...rows[0], token: 'second-secret' } })
    }
    if (request.method() === 'DELETE') {
      const id = Number(new URL(request.url()).pathname.split('/').pop())
      rows.splice(rows.findIndex(row => row.id === id), 1)
      return route.fulfill({ status: 204 })
    }
    return route.fulfill({ json: { results: rows } })
  })
  await page.goto('/#/settings')
  const tokens = page.getByRole('region', { name: 'API tokens', exact: true })
  await tokens.getByRole('button', { name: 'Connect an AI assistant' }).click()
  await tokens.getByLabel('Token name').fill('Repeat')
  await tokens.getByRole('button', { name: 'Create token' }).click()
  const revoke = tokens.getByRole('button', { name: 'Revoke', exact: true })
  await expect(revoke).toHaveCount(2)
  await revoke.last().click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Revoke token' }).click()
  await expect(revoke).toHaveCount(1)
  await expect(tokens.getByLabel(/Copy this configuration now/)).toHaveValue(/second-secret/)
  await revoke.click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Revoke token' }).click()
  await expect(tokens.getByLabel(/Copy this configuration now/)).toHaveCount(0)
})

test('AI assistant keeps automation drafts separate and selects the configuration if copying fails', async ({ page }) => {
  await mockAPI(page, { userRole: 'admin' })
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: undefined })
  })
  await page.goto('/#/settings')
  const tokens = page.getByRole('region', { name: 'API tokens', exact: true })
  await tokens.getByRole('button', { name: 'Connect an AI assistant' }).click()
  await tokens.getByRole('button', { name: 'Automation drafts' }).click()
  const reads = tokens.getByRole('checkbox', { name: /Allow reading documents/ })
  await expect(reads).not.toBeChecked()
  await expect(tokens).toContainText('full contents of every document')
  await reads.check()
  await expect(tokens.getByText('automations:draft,documents:read', { exact: true })).toBeVisible()
  await tokens.getByRole('button', { name: 'Read & write' }).click()
  await expect(tokens).toContainText('create share links')
  await tokens.getByRole('button', { name: 'Automation drafts' }).click()
  await expect(reads).not.toBeChecked()
  const created = page.waitForRequest(request =>
    request.method() === 'POST' && new URL(request.url()).pathname === '/api/tokens/')
  await tokens.getByRole('button', { name: 'Create token' }).click()
  expect((await created).postDataJSON().scopes).toBe('automations:draft')
  const config = tokens.getByLabel(/Copy this configuration now/)
  expect(Object.keys(JSON.parse(await config.inputValue()).mcpServers)).toEqual(['suchi-rules'])
  await tokens.getByRole('button', { name: 'Copy configuration' }).click()
  await expect(tokens.getByRole('status')).toContainText('Copy the selected configuration manually')
  await expect(config).toBeFocused()
  expect(await config.evaluate(el => el.value.slice(el.selectionStart, el.selectionEnd))).toBe(await config.inputValue())
})

test('admin automation drafts do not grant document access', async ({ page }) => {
  await mockAPI(page, { userRole: 'admin' })
  await page.goto('/#/settings')
  await page.getByLabel('Token name').fill('Rule assistant')
  await page.getByRole('button', { name: 'Automation drafts' }).click()
  await expect(page.getByText(/Review and enable them in Automations/)).toBeVisible()
  const created = page.waitForRequest(request =>
    request.method() === 'POST' && new URL(request.url()).pathname === '/api/tokens/')
  await page.getByRole('button', { name: 'Create token' }).click()
  expect((await created).postDataJSON()).toEqual({ name: 'Rule assistant', scopes: 'automations:draft' })
})

test('testing automation drafts requires separate document read consent', async ({ page }) => {
  await mockAPI(page, { userRole: 'admin' })
  await page.goto('/#/settings')
  await page.getByLabel('Token name').fill('Rule tester')
  await page.getByRole('button', { name: 'Automation drafts' }).click()
  const access = page.getByRole('checkbox', { name: /Allow reading documents/ })
  await expect(access).not.toBeChecked()
  await access.check()
  const created = page.waitForRequest(request =>
    request.method() === 'POST' && new URL(request.url()).pathname === '/api/tokens/')
  await page.getByRole('button', { name: 'Create token' }).click()
  expect((await created).postDataJSON()).toEqual({ name: 'Rule tester', scopes: 'automations:draft,documents:read' })
  await expect(access).not.toBeChecked()
})

test('members cannot delegate automation drafts', async ({ page }) => {
  await mockAPI(page, { userRole: 'member' })
  await page.goto('/#/settings')
  await expect(page.getByLabel('Token name')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Automation drafts' })).toHaveCount(0)
})

test('names scoped tokens and edits account vault labels', async ({ page }) => {
  await mockAPI(page)
  await page.goto('/#/settings')

  await expect(page.getByLabel('Token name')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Read only' })).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByText('Archive search')).toBeVisible()
  await expect(page.getByTitle('documents:read')).toHaveText('Read only')
  await expect(page.getByText('Authorization: Token <token>', { exact: true })).toBeVisible()
  await page.getByRole('heading', { name: 'Saved decryption passwords' }).scrollIntoViewIfNeeded()
  await expect(page.getByText('Axis Bank Atlas Credit Card Statement ending 0194.pdf')).toBeVisible()
  const vault = page.getByRole('region', { name: 'Saved decryption passwords', exact: true })
  const renameLabel = vault.getByRole('button', { name: 'Rename saved password label Hathway broadband invoice password', exact: true })
  await expect(vault.getByRole('textbox', { name: 'Saved password label', exact: true })).toHaveCount(0)
  await renameLabel.click()
  const labelEditor = vault.getByRole('textbox', { name: 'Saved password label', exact: true })
  await expect(labelEditor).toHaveValue('Hathway broadband invoice password')
  await labelEditor.fill('Discarded change')
  await labelEditor.press('Escape')
  await expect(vault.getByText('Hathway broadband invoice password', { exact: true })).toBeVisible()

  await renameLabel.click()
  await labelEditor.fill('Broadband statements')
  const renamed = page.waitForRequest(request =>
    request.method() === 'PATCH' && new URL(request.url()).pathname === '/api/decryption-passwords/1')
  await labelEditor.press('Enter')
  expect((await renamed).postDataJSON()).toEqual({ label: 'Broadband statements' })
  await expect(vault.getByText('Broadband statements', { exact: true })).toBeVisible()
  await page.getByLabel('Token name').fill('Readonly tablet')
  await page.getByRole('button', { name: 'Read & write' }).click()
  const created = page.waitForRequest(request =>
    request.method() === 'POST' && new URL(request.url()).pathname === '/api/tokens/')
  await page.getByRole('button', { name: 'Create token' }).click()
  expect((await created).postDataJSON()).toEqual({
    name: 'Readonly tablet', scopes: 'documents:read,documents:write',
  })
  await expect(page.locator('#minted')).toHaveValue('new-token-secret')
})


test('connected mobile apps refresh after pairing and remain visible on return', async ({ page }) => {
  await mockAPI(page)
  let rows = [{ id: 1, user_id: 1, name: 'Archive script', scopes: 'documents:read', created_at: 1780100000 }]
  await page.route('**/api/tokens/', route => route.fulfill({ json: { results: rows } }))
  await page.route('**/api/mobile/pairing', route => {
    if (route.request().method() === 'DELETE') return route.fulfill({ status: 204 })
    return route.fulfill({ status: 201, json: {
      name: 'My phone', code: 'a'.repeat(64), pairing_url: 'suchi://pair?pending',
      expires_at: Math.floor(Date.now() / 1000) + 300, qr_data_url: 'data:image/png;base64,',
    } })
  })
  await page.goto('/#/settings')
  const mobile = page.getByRole('region', { name: 'Mobile app', exact: true })
  const tokens = page.getByRole('region', { name: 'API tokens', exact: true })
  await expect(mobile.getByText('No connected mobile apps. Pair the app to add one here.')).toBeVisible()
  await mobile.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Pair mobile app', exact: true })
  await dialog.getByRole('button', { name: 'Generate QR code' }).click()
  await expect(dialog.locator('#pairing-link')).toHaveValue('suchi://pair?pending')
  await expect(mobile.locator('.token-row')).toHaveCount(0)
  // The phone exchanges the code in a separate client while the browser prompt remains open.
  rows = [
    { id: 2, user_id: 1, source: 'mobile_pairing', name: 'My phone', scopes: 'documents:read,documents:write', created_at: 1780100000 },
    ...rows,
  ]
  await expect(mobile.locator('.token-row')).toHaveCount(1, { timeout: 8000 })
  await dialog.getByRole('button', { name: 'Done', exact: true }).click()
  await expect(mobile.getByText('My phone', { exact: true })).toBeVisible()
  await expect(mobile.getByText('Not used yet', { exact: true })).toBeVisible()
  await expect(tokens.getByText('Archive script', { exact: true })).toBeVisible()
  await expect(tokens.getByText('My phone', { exact: true })).toHaveCount(0)
  await page.evaluate(() => { location.hash = '#/documents' })
  await expect(mobile).toHaveCount(0)
  await page.evaluate(() => { location.hash = '#/settings' })
  await expect(mobile.getByText('My phone', { exact: true })).toBeVisible()
  await page.reload()
  await expect(mobile.getByText('My phone', { exact: true })).toBeVisible()
})

test('connected mobile apps show only owned pairing entries and support retry and revoke', async ({ page }) => {
  await mockAPI(page)
  const phoneName = 'My iPhone with a long descriptive device name for this archive'
  let rows = [
    { id: 2, user_id: 1, source: 'mobile_pairing', name: phoneName, scopes: 'documents:read,documents:write', created_at: 1780100000, last_used_at: 1780200000 },
    { id: 3, user_id: 2, source: 'mobile_pairing', name: 'Other account phone', scopes: 'documents:read,documents:write', created_at: 1780100000 },
    { id: 4, user_id: 1, name: 'Suchi mobile', scopes: 'documents:read', created_at: 1780100000, last_used_at: 1780200000 },
  ]
  let reads = 0
  let revokes = 0
  await page.route('**/api/tokens/', route => ++reads === 1
    ? route.fulfill({ status: 503, json: { error: 'Connected apps unavailable' } })
    : route.fulfill({ json: { results: rows } }))
  await page.route('**/api/tokens/2', route => {
    if (++revokes === 1) return route.fulfill({ status: 503, json: { error: 'Revoke failed. Try again.' } })
    rows = rows.filter(row => row.id !== 2)
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/settings')
  const mobile = page.getByRole('region', { name: 'Mobile app', exact: true })
  const tokens = page.getByRole('region', { name: 'API tokens', exact: true })
  await expect(mobile.getByRole('alert')).toContainText('Connected apps unavailable')
  await expect(mobile.getByText('No connected mobile apps.', { exact: false })).toHaveCount(0)
  await mobile.getByRole('button', { name: 'Retry', exact: true }).click()
  await expect(mobile.getByText(phoneName, { exact: true })).toBeVisible()
  await expect(mobile.locator('.row-date')).toContainText('Connected')
  await expect(mobile.locator('.row-date')).toContainText('Last used')
  await expect(mobile.getByText('Other account phone', { exact: true })).toHaveCount(0)
  await expect(mobile.getByText('Suchi mobile', { exact: true })).toHaveCount(0)
  await expect(tokens.getByText('Other account phone', { exact: true })).toBeVisible()
  await expect(tokens.getByText('Suchi mobile', { exact: true })).toBeVisible()
  await expect(tokens.getByText(/Last used/)).toBeVisible()
  await expect(tokens.getByText('Not used yet', { exact: true })).toBeVisible()
  await page.addStyleTag({ content: 'html { font-size: 24px !important; }' })
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  await mobile.getByRole('button', { name: 'Revoke', exact: true }).click()
  let confirmation = page.getByRole('alertdialog')
  await expect(confirmation).toContainText(`Disconnect “${phoneName}”?`)
  await confirmation.getByRole('button', { name: 'Disconnect app', exact: true }).click()
  await expect(page.getByText('Revoke failed. Try again.', { exact: true })).toBeVisible()
  await expect(mobile.getByText(phoneName, { exact: true })).toBeVisible()
  await mobile.getByRole('button', { name: 'Revoke', exact: true }).click()
  confirmation = page.getByRole('alertdialog')
  await confirmation.getByRole('button', { name: 'Disconnect app', exact: true }).click()
  await expect(mobile.locator('.token-row')).toHaveCount(0)
  await expect(mobile.getByText('No connected mobile apps. Pair the app to add one here.')).toBeVisible()
  await page.reload()
  await expect(mobile.locator('.token-row')).toHaveCount(0)
})

test('watched folders list the server folder and each paired app, and drop a disconnected app', async ({ page }) => {
  await mockAPI(page)
  let tokens = [
    { id: 2, user_id: 1, source: 'mobile_pairing', name: 'Pixel', scopes: 'documents:read,documents:write', created_at: 1780100000 },
  ]
  let devices = [{
    token_id: 2, name: 'Pixel', last_used_at: 1780200000,
    folders: [
      { id: '11111111-1111-4111-8111-111111111111', name: 'Invoices', last_scan_at: 1780200000 },
      { id: '22222222-2222-4222-8222-222222222222', name: 'Receipts', last_scan_at: null },
    ],
  }]
  await page.route('**/api/tokens/', route => route.fulfill({ json: { results: tokens } }))
  await page.route('**/api/tokens/2', route => {
    tokens = []
    devices = []
    return route.fulfill({ status: 204 })
  })
  await page.route('**/api/watched-folders', route => route.fulfill({ json: {
    server: [{ path: '/srv/suchi/scans', recursive: true }], devices,
  } }))
  await page.goto('/#/settings')
  const watched = page.getByRole('region', { name: 'Watched folders', exact: true })
  await expect(watched.locator('.token-row')).toHaveCount(3)
  await expect(watched.getByText('/srv/suchi/scans', { exact: true })).toBeVisible()
  await expect(watched.getByText('Includes subfolders', { exact: true })).toBeVisible()
  await expect(watched.getByText('Invoices', { exact: true })).toBeVisible()
  await expect(watched.getByText('Not scanned yet', { exact: true })).toBeVisible()
  await expect(watched.getByText('Pixel', { exact: true })).toHaveCount(2)

  const mobile = page.getByRole('region', { name: 'Mobile app', exact: true })
  await mobile.getByRole('button', { name: 'Revoke', exact: true }).click()
  const confirmation = page.getByRole('alertdialog')
  await expect(confirmation).toContainText('its folders will leave Watched folders')
  await confirmation.getByRole('button', { name: 'Disconnect app', exact: true }).click()
  await expect(watched.locator('.token-row')).toHaveCount(1)
  await expect(watched.getByText('Invoices', { exact: true })).toHaveCount(0)
  await expect(watched.getByText('/srv/suchi/scans', { exact: true })).toBeVisible()
})

test('connected mobile apps ignore a late list from the previous account', async ({ page }) => {
  await mockAPI(page)
  let identityReads = 0
  let tokenReads = 0
  let oldRead
  await page.route('**/api/whoami', route => ++identityReads === 1 ? route.fallback() : route.fulfill({ json: {
    user_id: 2, email: 'second@example.test', display_name: 'Second user', role: 'member', capabilities: [], authn_by: 'local-auth',
  } }))
  await page.route('**/api/tokens/', route => {
    if (++tokenReads === 1) { oldRead = route; return }
    return route.fulfill({ json: { results: [
      { id: 2, user_id: 2, source: 'mobile_pairing', name: 'Second account phone', scopes: 'documents:read,documents:write', created_at: 1780100000 },
    ] } })
  })
  await page.goto('/#/settings')
  await expect.poll(() => !!oldRead).toBe(true)
  await page.getByLabel('Display name', { exact: true }).fill('Profile edit')
  await page.getByRole('button', { name: 'Save profile', exact: true }).click()
  const mobile = page.getByRole('region', { name: 'Mobile app', exact: true })
  await expect(mobile.getByText('Second account phone', { exact: true })).toBeVisible()
  await oldRead.fulfill({ json: { results: [
    { id: 1, user_id: 1, source: 'mobile_pairing', name: 'Previous private phone', scopes: 'documents:read,documents:write', created_at: 1780100000 },
  ] } })
  await expect(page.getByText('Previous private phone', { exact: true })).toHaveCount(0)
  await expect(mobile.getByText('Second account phone', { exact: true })).toBeVisible()
})

for (const clipboard of ['available', 'denied']) {
  test(`pairs mobile with a private expiring QR and ${clipboard} clipboard fallback`, async ({ page }) => {
    await mockAPI(page)
    await page.addInitScript(denied => {
      Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
        writeText: async text => {
          if (denied) throw new Error('Clipboard denied')
          window.copiedPairing = text
        },
      } })
    }, clipboard === 'denied')
    const code = 'a'.repeat(64)
    const pairingURL = `suchi://pair?v=1&server=https%3A%2F%2Farchive.example.test&code=${code}`
    const requests = []
    await page.route('**/api/mobile/pairing', async route => {
      requests.push({ method: route.request().method(), body: route.request().postDataJSON() })
      if (route.request().method() === 'DELETE') return route.fulfill({ status: 204 })
      return route.fulfill({ status: 201, json: {
        pairing_url: pairingURL, code, name: 'My phone', expires_at: Math.floor(Date.now() / 1000) + 300,
        qr_data_url: 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=',
      } })
    })
    await page.goto('/#/settings')
    await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: 'Pair mobile app', exact: true })
    await expect(dialog).toBeVisible()
    expect(requests).toEqual([])
    await dialog.getByLabel('Device name').fill('My phone')
    await dialog.getByRole('button', { name: 'Generate QR code' }).click()
    await expect(dialog.getByAltText('Scan this QR code in the Suchi app to pair with this archive')).toBeVisible()
    await expect(dialog.getByText(/Expires in .* Usable once/)).toBeVisible()
    await expect(dialog.getByText(/document read and write access/)).toBeVisible()
    await expect(dialog.getByText(/sign in manually/)).toBeVisible()
    const link = dialog.getByLabel('Can’t scan? Paste this pairing link in the app.')
    await expect(link).toHaveValue(pairingURL)
    await dialog.getByRole('button', { name: 'Copy pairing link' }).click()
    await expect(dialog.getByRole('status')).toHaveText(clipboard === 'denied'
      ? 'Select the pairing link below and copy it manually.' : 'Pairing link copied.')
    if (clipboard === 'available') expect(await page.evaluate(() => window.copiedPairing)).toBe(pairingURL)
    await link.click()
    expect(await link.evaluate(input => input.selectionEnd - input.selectionStart)).toBe(pairingURL.length)
    await dialog.getByRole('button', { name: 'Done', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    await expect.poll(() => requests).toEqual([
      { method: 'POST', body: { name: 'My phone' } },
      { method: 'DELETE', body: { code } },
    ])
  })
}

test('pinned mobile pairing shows the server and fingerprint instead of manual sign-in', async ({ page }) => {
  await mockAPI(page)
  const fingerprint = 'ab12'.repeat(16)
  const code = 'a'.repeat(64)
  const server = 'https://archive.example.test:8443'
  const pairingURL = `suchi://pair?${new URLSearchParams({ v: '2', server, cert_sha256: fingerprint, code })}`
  await page.route('**/api/mobile/pairing', route => route.request().method() === 'DELETE'
    ? route.fulfill({ status: 204 })
    : route.fulfill({ status: 201, json: {
      code, pairing_url: pairingURL, expires_at: Math.floor(Date.now() / 1000) + 300,
    } }))
  await page.goto('/#/settings')
  await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Pair mobile app', exact: true })
  await dialog.getByRole('button', { name: 'Generate QR code' }).click()
  await expect(dialog.getByText(server, { exact: true })).toBeVisible()
  await expect(dialog.getByText(fingerprint, { exact: true })).toBeVisible()
  await expect(dialog).toContainText('verify that the server address and certificate fingerprint')
  await expect(dialog).not.toContainText('sign in manually')
  await expect(dialog.locator('#pairing-link')).toHaveValue(pairingURL)
})

test('retries failed mobile pairing and removes expired QR secrets', async ({ page }) => {
  await mockAPI(page)
  let attempts = 0
  await page.route('**/api/mobile/pairing', async route => {
    if (route.request().method() === 'DELETE') return route.fulfill({ status: 204 })
    if (++attempts === 1) return route.fulfill({ status: 503, json: { message: 'Pairing unavailable. Try again.' } })
    return route.fulfill({ status: 201, json: {
      pairing_url: 'suchi://pair?expired-secret', code: 'b'.repeat(64),
      expires_at: Math.floor(Date.now() / 1000) - 1, qr_data_url: 'data:image/png;base64,',
    } })
  })
  await page.goto('/#/settings')
  await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Pair mobile app', exact: true })
  await dialog.getByRole('button', { name: 'Generate QR code' }).click()
  await expect(dialog.getByRole('alert')).toHaveText('Pairing unavailable. Try again.')
  await dialog.getByRole('button', { name: 'Generate QR code' }).click()
  await expect(dialog.getByRole('status')).toHaveText('This code has expired. Generate a new code to pair another device.')
  await expect(dialog.locator('img')).toHaveCount(0)
  await expect(dialog.locator('#pairing-link')).toHaveCount(0)
  await expect(dialog.getByRole('button', { name: 'Generate new code' })).toBeEnabled()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
})

test('cancels mobile codes that finish after closing the prompt', async ({ page }) => {
  await mockAPI(page)
  let pending
  let cancelled
  await page.route('**/api/mobile/pairing', async route => {
    if (route.request().method() === 'DELETE') {
      cancelled = route.request().postDataJSON()
      return route.fulfill({ status: 204 })
    }
    pending = route
  })
  await page.goto('/#/settings')
  await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
  await page.getByRole('button', { name: 'Generate QR code' }).click()
  await expect.poll(() => !!pending).toBe(true)
  await page.getByRole('button', { name: 'Close mobile pairing' }).click()
  const code = 'c'.repeat(64)
  await pending.fulfill({ status: 201, json: {
    code, pairing_url: 'suchi://pair?late-secret', expires_at: Math.floor(Date.now() / 1000) + 300,
  } })
  await expect.poll(() => cancelled).toEqual({ code })
  await expect(page.getByRole('dialog', { name: 'Pair mobile app', exact: true })).toHaveCount(0)
  await expect(page.getByText('suchi://pair?late-secret')).toHaveCount(0)
})

for (const refreshedUserID of [1, 2]) {
  test(`clears mobile pairing secrets when the session refreshes as user ${refreshedUserID}`, async ({ page }) => {
    await mockAPI(page)
    let identityReads = 0
    let pendingIdentity
    let creates = 0
    const code = 'd'.repeat(64)
    const pairingURL = `suchi://pair?v=1&server=https%3A%2F%2Farchive.example.test&code=${code}`
    await page.route('**/api/whoami', async route => {
      if (++identityReads === 1) return route.fallback()
      pendingIdentity = route
    })
    await page.route('**/api/mobile/pairing', async route => {
      if (route.request().method() === 'DELETE') return route.fulfill({ status: 204 })
      creates++
      return route.fulfill({ status: 201, json: {
        code, pairing_url: pairingURL, expires_at: Math.floor(Date.now() / 1000) + 300,
        qr_data_url: 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=',
      } })
    })
    await page.goto('/#/settings')
    await page.getByLabel('Display name', { exact: true }).fill('Profile edit')
    await page.getByRole('button', { name: 'Save profile', exact: true }).click()
    await expect.poll(() => !!pendingIdentity).toBe(true)
    await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: 'Pair mobile app', exact: true })
    await dialog.getByRole('button', { name: 'Generate QR code' }).click()
    await expect(dialog.locator('#pairing-link')).toHaveValue(pairingURL)

    await pendingIdentity.fulfill({ json: {
      user_id: refreshedUserID, email: 'refreshed@example.test', display_name: 'Refreshed user',
      role: 'member', capabilities: [], authn_by: 'local-auth',
    } })
    await expect(dialog).toHaveCount(0)
    await expect(page.locator('#pairing-link')).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Copy pairing link' })).toHaveCount(0)
    await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
    await expect(dialog).toBeVisible()
    await expect(dialog.locator('#pairing-link')).toHaveCount(0)
    await expect(dialog.locator('img')).toHaveCount(0)
    expect(creates).toBe(1)
  })
}

test('route changes cancel and clear an open mobile pairing code', async ({ page }) => {
  await mockAPI(page)
  const code = 'e'.repeat(64)
  let cancelled
  await page.route('**/api/mobile/pairing', async route => {
    if (route.request().method() === 'DELETE') {
      cancelled = route.request().postDataJSON()
      return route.fulfill({ status: 204 })
    }
    return route.fulfill({ status: 201, json: {
      code, pairing_url: 'suchi://pair?route-secret', expires_at: Math.floor(Date.now() / 1000) + 300,
      qr_data_url: 'data:image/png;base64,',
    } })
  })
  await page.goto('/#/settings')
  await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
  await page.getByRole('button', { name: 'Generate QR code' }).click()
  await expect(page.locator('#pairing-link')).toHaveValue('suchi://pair?route-secret')
  await page.evaluate(() => { location.hash = '#/documents' })
  await expect(page.getByRole('dialog', { name: 'Pair mobile app', exact: true })).toHaveCount(0)
  await expect.poll(() => cancelled).toEqual({ code })
  await expect(page.locator('#pairing-link')).toHaveCount(0)
})

test('starts with the document table and reveals synchronized suggestion groups inside the workspace', async ({ page }) => {
  await mockAPI(page)

  await page.goto('/#/tasks')
  const workspace = page.locator('.approvals-workspace')
  const suggestionPane = page.locator('.suggestion-review-pane')
  await expect(workspace).toBeVisible()
  await expect(page.getByRole('heading', { name: 'By document' })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'By suggestion' })).toHaveCount(0)
  await expect(page.locator('.document-review-card')).toHaveCount(1)
  await expect(page.locator('.suggestion-card')).toHaveCount(0)
  await expect(page.locator('.sync-mark')).toHaveCount(0)
  const showSuggestionGroups = page.getByRole('button', { name: 'Show suggestion groups · 2', exact: true })
  await expect(workspace.locator('.rule-workspace-header').getByRole('button', { name: 'Show suggestion groups · 2' })).toBeVisible()
  await expect(showSuggestionGroups).toHaveAttribute('aria-expanded', 'false')
  await showSuggestionGroups.click()
  await expect(page.getByRole('heading', { name: 'By document' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'By suggestion' })).toBeVisible()
  await expect(page.locator('.suggestion-card')).toHaveCount(2)
  await expect(page.getByRole('img', { name: 'The same 2 suggestions, grouped the other way. Settle a whole group at once; both sides update together.', exact: true })).toBeVisible()
  const hideSuggestionGroups = page.getByRole('button', { name: 'Hide suggestion groups', exact: true })
  await expect(hideSuggestionGroups).toBeFocused()
  await expect(workspace.locator('.rule-workspace-header').getByRole('button', { name: 'Hide suggestion groups' })).toBeVisible()
  await expect(suggestionPane.getByRole('button', { name: 'Hide suggestion groups' })).toHaveCount(0)
  await expect(page.getByRole('link', { name: 'HDFC receipt.pdf', exact: true })).toBeVisible()
  await expect(page.getByText('24 Receipts', { exact: true })).toBeVisible()
  const decisions = page.locator('.document-decision')
  await expect(decisions).toHaveCount(2)
  await expect(decisions.getByRole('button', { name: 'Add tag', exact: true })).toBeVisible()
  await expect(decisions.getByRole('button', { name: 'Set correspondent', exact: true })).toBeVisible()
  await expect(page.getByText('document-change', { exact: true })).toHaveCount(0)
  await expect(page.getByText('Details', { exact: true })).toHaveCount(0)
  await expect(page.getByText('user:1', { exact: true })).toHaveCount(0)
})

test('uses the standard capped page card and requests the queue for bounded projections', async ({ page }) => {
  const taskLimits = []
  await mockAPI(page, {
    capabilities: ['mailboxes', 'archive_intelligence'],
    pendingApprovals: 5,
    pendingIntelligence: 2,
    processingReading: 1,
    processingClassifying: 1,
    deadJobsCount: 3,
    taskLimits,
  })
  await page.goto('/#/tasks')

  const workspace = page.locator('.approvals-workspace')
  const workspaceHeader = workspace.locator('.rule-workspace-header')
  await expect(workspace).toBeVisible()
  await expect(workspaceHeader.getByRole('heading', { name: 'Approvals', exact: true })).toBeVisible()
  await expect(workspaceHeader.getByText('Suggested changes to your documents.', { exact: true })).toBeVisible()
  await expect(page.locator('.topbar .topbar-page-meta')).toHaveCount(0)
  await expect(page.locator('.review-summary')).toHaveCount(0)
  await expect(workspace.getByRole('group', { name: 'Suggestion filters' })).toBeVisible()
  await expect(workspaceHeader.getByRole('button', { name: 'Refresh', exact: true })).toBeVisible()
  const box = await workspace.boundingBox()
  expect(box.width).toBeLessThanOrEqual(1401)
  expect(taskLimits).toContain('200')

  const navigation = await page.locator('#primary-navigation .nav > a').evaluateAll(links =>
    links.map(link => link.getAttribute('href')))
  const inboxIndex = navigation.findIndex(href => href?.includes('#/inbox'))
  const approvalsIndex = navigation.findIndex(href => href?.includes('#/tasks'))
  expect(approvalsIndex).toBe(inboxIndex + 1)
})

test('shows at most 100 document and suggestion-group entries', async ({ page }, testInfo) => {
  const approvalTasks = Array.from({ length: 102 }, (_, index) => ({
    id: 300 + index,
    run_id: 600 + index,
    approval_id: 1,
    approval_name: 'document-change',
    doc_id: 1000 + index,
    doc_title: `Queued document ${index + 1}`,
    choices: ['apply', 'reject'],
    status: 'open',
    state_key: 'review',
    assignee: 'user:1',
    created_at: 1780100000 - index,
    vars: {
      field: 'tag',
      current_value: '',
      proposed_value: `queued-${index + 1}`,
      source: 'archive',
      source_current: true,
      review_conflict: false,
    },
  }))
  await mockAPI(page, { approvalTasks })
  await page.goto('/#/tasks')

  await expect(page.locator('.document-review-card')).toHaveCount(100)
  await expect(page.getByText('2 more documents below', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Show suggestion groups · 102', exact: true }).click()
  await expect(page.locator('.suggestion-card')).toHaveCount(100)
  await expect(page.getByText('2 more suggestion groups below', { exact: true })).toBeAttached()
  if (testInfo.project.name === 'desktop') {
    // Side by side, the card fits the window and each pane scrolls on its own.
    const contentBox = await page.locator('.content').boundingBox()
    for (const pane of await page.locator('.pane-scroll').all()) {
      await pane.evaluate(element => { element.scrollTop = element.scrollHeight })
      const box = await pane.boundingBox()
      expect(box.y).toBeGreaterThanOrEqual(contentBox.y - 1)
      expect(box.y + box.height).toBeLessThanOrEqual(contentBox.y + contentBox.height + 1)
    }
    await expect(page.getByText('2 more documents below', { exact: true })).toBeInViewport()
  }
})

test('keeps filing reviews compact and explains sources on demand', async ({ page }) => {
  await mockAPI(page, {
    approvalTasks: [{
      id: 11, run_id: 5, approval_id: 1, approval_name: 'document-change',
      doc_id: 233, doc_title: 'Mobile App Document Scan Queue Screen',
      doc_jd_category_id: 49, doc_jd_category_code: 49, doc_jd_category_name: 'Inbox',
      doc_has_thumbnail: false, state_key: 'review', assignee: 'user:1',
      prompt: 'Review suggested category', choices: ['apply', 'reject'],
      status: 'open', created_at: 1780100000,
      vars: {
        field: 'jd_category', current_value: 'Inbox', proposed_value: 'Receipts',
        confidence: 0.76, source: 'archive', reason: 'review_first',
        policy_version: 'review-first-v1', source_current: true, review_conflict: false,
        sources: [
          { document_id: 14, title: 'Swiggy Tax Invoice' },
          { document_id: 15, title: 'H&M Online Shopping Tax Invoice' },
        ],
      },
    }],
  })

  await page.goto('/#/tasks')
  const review = page.locator('.decision-row')
  const transition = review.locator('.metadata-transition')
  await expect(transition).toHaveText(/Inbox\s*→\s*Receipts/)
  await expect(transition.locator('span').first()).toHaveText('Inbox')
  await expect(transition.locator('strong')).toHaveText('Receipts')
  expect(await transition.locator('span').first().evaluate(node => getComputedStyle(node).textDecorationLine)).toContain('line-through')
  await expect(review.getByText('Receipts', { exact: true })).toHaveCount(1)
  await expect(review.getByText('Current', { exact: true })).toHaveCount(0)
  await expect(review.getByText('Proposed', { exact: true })).toHaveCount(0)
  await expect(review.getByText('Why this was suggested', { exact: true })).toHaveCount(0)
  await expect(review.getByText('archive match', { exact: true })).toBeVisible()
  const rationale = review.getByRole('button', { name: '2 similar', exact: true })
  await expect(rationale).toHaveAttribute('aria-expanded', 'false')
  await expect(review.getByRole('link', { name: 'Swiggy Tax Invoice' })).toHaveCount(0)
  await rationale.click()
  await expect(rationale).toHaveAttribute('aria-expanded', 'true')
  await expect(review.getByRole('link', { name: 'Swiggy Tax Invoice' })).toBeVisible()
  await expect(review.getByRole('link', { name: 'H&M Online Shopping Tax Invoice' })).toBeVisible()
  await expect(review.getByRole('button', { name: 'File document', exact: true })).toBeVisible()
  await expect(review.getByRole('button', { name: 'Dismiss', exact: true })).toBeVisible()
})

test('labels automation answer reviews without retaining the model transcript', async ({ page }) => {
  await mockAPI(page, {
    approvalTasks: [{
      id: 12, run_id: 6, approval_id: 1, approval_name: 'document-change',
      doc_id: 234, doc_title: 'Warranty receipt.pdf', doc_has_thumbnail: false,
      state_key: 'review', assignee: 'user:1',
      prompt: 'Review suggested document metadata', choices: ['apply', 'reject'],
      status: 'open', created_at: 1780100000,
      vars: {
        field: 'custom_field', field_name: 'Warranty status',
        current_value: 'No', proposed_value: 'Yes',
        confidence: 0.81, source: 'llm', reason: 'review_first',
        policy_version: 'review-first-v1', source_current: true, review_conflict: false,
        automation_id: 18, automation_name: 'Warranty proof',
      },
    }],
  })

  await page.goto('/#/tasks')
  const review = page.locator('.decision-row')
  await expect(review.getByText('No', { exact: true })).toBeVisible()
  await expect(review.getByText('Yes', { exact: true })).toBeVisible()
  await expect(review.getByText('Warranty proof proposes setting “Warranty status” to “Yes”.', { exact: true })).toHaveCount(0)
  await expect(review.getByText('Automation · Warranty proof', { exact: true })).toBeVisible()
  await expect(review.getByRole('button', { name: 'Set custom field', exact: true })).toBeVisible()
  await expect(review.getByText(/Is this valid warranty proof/)).toHaveCount(0)
})

test('keeps approval decisions usable while dates load and retries only failed dates', async ({ page }) => {
  const taskIncludes = []
  await mockAPI(page, { taskIncludes })
  let releaseDates, releaseDecision
  const dates = new Promise(resolve => { releaseDates = resolve })
  const decision = new Promise(resolve => { releaseDecision = resolve })
  await page.route('**/api/intelligence/*', async route => {
    await dates
    await route.fulfill({ status: 500, json: {} })
  }, { times: 1 })
  await page.route('**/api/approvals/tasks/*/resolve', async route => {
    await decision
    await route.fulfill({ status: 204 })
  })

  await page.goto('/#/tasks')
  const workspace = page.locator('.approvals-workspace')
  const tag = workspace.getByRole('button', { name: 'Add tag', exact: true })
  await expect(tag).toBeEnabled()
  await page.keyboard.press('Control+Enter')
  await expect(tag).toBeDisabled()
  releaseDecision()
  await expect(tag).toHaveCount(0)
  await workspace.getByRole('button', { name: 'Dismiss', exact: true }).click()
  await expect(workspace.locator('.document-decision')).toHaveCount(0)
  await expect(workspace.getByText('Nothing needs you.')).toHaveCount(0)

  releaseDates()
  const error = workspace.getByRole('alert')
  await expect(error).toContainText('Dates')
  await expect(workspace.getByText('Nothing needs you.')).toHaveCount(0)
  await error.getByRole('button', { name: 'Retry' }).click()
  await expect(workspace.getByText('Nothing needs you.')).toBeVisible()
  expect(taskIncludes.filter(include => include === 'approvals')).toHaveLength(1)
})

test('keeps a manually selected All tab when pending approvals finish empty', async ({ page }) => {
  await mockAPI(page, {
    approvalTasks: [],
    intelligence: [{
      id: 81, document_id: 17, document_title: 'Renewal notice',
      type: 'date', role: 'renewal', status: 'pending', value: { date: '2026-09-20' },
      source_current: true, reason: 'important_fact',
    }],
  })
  let releaseApprovals
  const approvals = new Promise(resolve => { releaseApprovals = resolve })
  await page.route('**/api/tasks/*', async route => {
    if (new URL(route.request().url()).searchParams.get('include') === 'approvals') await approvals
    await route.fallback()
  })
  await page.goto('/#/tasks')
  await expect(page.getByRole('link', { name: 'Renewal notice', exact: true })).toBeVisible()
  const all = page.locator('.approval-filters').getByRole('button', { name: /^All/ })
  await all.click()
  await expect(all).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByText('No suggestions match this filter.')).toHaveCount(0)
  releaseApprovals()
  await expect(page.getByText('No suggestions match this filter.')).toBeVisible()
  await expect(all).toHaveAttribute('aria-pressed', 'true')
})

test('opens processing issues before approvals finish and refreshes only jobs after dismissal', async ({ page }) => {
  const taskIncludes = []
  const intelligenceQueries = []
  const deadJobs = [{ id: 41, kind: 'post-ingest', doc_id: 17, doc_title: 'Failed scan', state: 'dead' }]
  await mockAPI(page, { deadJobs, taskIncludes, intelligenceQueries })
  let releaseApprovals
  const approvals = new Promise(resolve => { releaseApprovals = resolve })
  await page.route('**/api/tasks/*', async route => {
    if (new URL(route.request().url()).searchParams.get('include') !== 'approvals') return route.fallback()
    taskIncludes.push('approvals')
    await approvals
    await route.fulfill({ status: 500, json: {} })
  })
  await page.route('**/api/tasks/41/dismiss', route => {
    deadJobs.length = 0
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/tasks?tab=issues')
  const workspace = page.locator('.approvals-workspace')
  await expect(workspace.getByRole('link', { name: 'Failed scan' })).toBeVisible()
  await expect(workspace.getByRole('button', { name: 'Dates 0' })).toBeVisible()
  releaseApprovals()
  await expect(workspace.getByRole('alert')).toContainText('Approvals')
  await workspace.getByRole('button', { name: 'Dismiss', exact: true }).click()
  await expect(workspace.getByRole('button', { name: /^Processing issues/ })).toHaveCount(0)
  await expect(workspace.getByRole('alert')).toContainText('Approvals')
  await expect(workspace.getByText('Nothing needs you.')).toHaveCount(0)
  expect(taskIncludes.filter(include => include === 'approvals')).toHaveLength(1)
  expect(taskIncludes.filter(include => include === 'jobs')).toHaveLength(2)
  expect(intelligenceQueries).toHaveLength(1)
})

test('shows processing issue recovery only to administrators', async ({ page }) => {
  const deadJobs = [{
    id: 41, kind: 'post-ingest', doc_id: 17, state: 'dead', attempts: 4,
    last_error: 'document is unavailable', updated_at: 1780100000,
  }]
  const adminIncludes = []
  await mockAPI(page, { deadJobs, taskIncludes: adminIncludes })
  await page.goto('/#/tasks')
  const issuesTab = page.getByRole('button', { name: 'Processing issues 1', exact: true })
  await expect(issuesTab).toBeVisible()
  await expect(page.getByText('Read and file document', { exact: true })).toHaveCount(0)
  await issuesTab.click()
  await expect(page.getByText('Read and file document', { exact: true })).toBeVisible()
  await expect(page.getByText('post-ingest', { exact: true })).not.toBeVisible()
  await expect(page.getByText('document is unavailable', { exact: true })).not.toBeVisible()
  await page.getByText('Technical details', { exact: true }).click()
  await expect(page.getByText('post-ingest', { exact: true })).toBeVisible()
  await expect(page.getByText('document is unavailable', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Retry', exact: true })).toBeVisible()
  expect(adminIncludes).toContain('jobs')

  await page.unrouteAll({ behavior: 'wait' })
  const memberIncludes = []
  await mockAPI(page, { userRole: 'member', deadJobs, taskIncludes: memberIncludes })
  await page.reload()
  await expect(page.getByRole('link', { name: 'HDFC receipt.pdf', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: /^Processing issues/ })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0)
  expect(memberIncludes).toContain('approvals')
  expect(memberIncludes).not.toContain('jobs')
})

test('keeps stale metadata visible, unknown actions read-only, and queued decisions distinct from application', async ({ page }) => {
  const known = {
    id: 31, approval_name: 'document-change', doc_id: 17, doc_title: 'Original title',
    choices: ['apply', 'reject'], prompt: 'Review title',
    vars: { field: 'title', current_value: 'Original title', proposed_value: 'Reviewed title',
      source_current: true, review_conflict: false, reason: 'review_first', confidence: 0.99 },
  }
  await mockAPI(page, { approvalTasks: [known, {
    ...known, id: 32, vars: { ...known.vars, field: 'transfer_money', proposed_value: 'Unknown effect' },
  }] })
  let stale = true
  let resolutions = 0
  await page.route('**/api/approvals/tasks/31/resolve*', async route => {
    resolutions++
    return stale
      ? route.fulfill({ status: 409, json: { code: 'stale_proposal' } })
      : route.fulfill({ status: 204 })
  })
  await page.goto('/#/tasks')
  const titleReview = page.locator('.decision-row').filter({
    has: page.getByRole('button', { name: 'Change title', exact: true }),
  })
  const unknown = page.locator('.decision-row').filter({ hasText: 'Unsupported action' })
  await expect(unknown.getByRole('button')).toHaveCount(0)
  await titleReview.getByRole('button', { name: 'Change title' }).click()
  await expect(titleReview.getByRole('alert')).toContainText('Nothing was applied')
  await expect(titleReview.getByRole('button', { name: 'Change title' })).toBeDisabled()
  expect(resolutions).toBe(1)
  stale = false
  await page.getByRole('button', { name: 'Refresh', exact: true }).click()
  await titleReview.getByRole('button', { name: 'Change title' }).click()
  await expect(titleReview).toHaveCount(0)
  await expect(unknown.getByRole('button')).toHaveCount(0)
})

test('keeps document and suggestion queues synchronized and responsive', async ({ page }, testInfo) => {
  const resolutions = []
  const approvalTasks = [17, 18, 19, 20].map((docID, index) => ({
    id: 90 + index, run_id: 30 + index, approval_id: 8, approval_name: 'document-change',
    doc_id: docID, doc_title: `Review document ${index + 1}.pdf`, doc_has_thumbnail: false,
    state_key: 'review', assignee: 'user:1', prompt: 'Review suggested document metadata',
    choices: ['apply', 'reject'], status: 'open', created_at: 1780100000,
    vars: {
      field: 'tag', proposed_value: 'reviewed', current_value: '', confidence: 0.74,
      source: 'archive', sources: [{ document_id: 70, title: 'Similar review' }],
      reason: 'review_first', source_current: true, review_conflict: false,
    },
  }))
  await mockAPI(page, { approvalTasks })
  await page.route('**/api/approvals/tasks/*/resolve', async route => {
    const match = new URL(route.request().url()).pathname.match(/\/tasks\/(\d+)\/resolve$/)
    resolutions.push({ id: Number(match[1]), ...route.request().postDataJSON() })
    await route.fulfill({ status: 204 })
  })
  if (testInfo.project.name === 'desktop') await page.setViewportSize({ width: 1900, height: 900 })
  await page.goto('/#/tasks')

  const panes = page.locator('.review-panes')
  const documentPane = page.locator('.document-review-pane')
  const suggestionPane = page.locator('.suggestion-review-pane')
  const showSuggestionGroups = page.getByRole('button', { name: 'Show suggestion groups · 1', exact: true })
  await expect(panes).toBeVisible()
  await expect(documentPane.locator('.document-review-card')).toHaveCount(4)
  await expect(suggestionPane).toHaveCount(0)
  await expect(page.locator('.sync-mark')).toHaveCount(0)
  await expect(showSuggestionGroups).toHaveAttribute('aria-expanded', 'false')
  if (testInfo.project.name === 'desktop') {
    const workspaceBox = await page.locator('.approvals-workspace').boundingBox()
    expect(workspaceBox.width).toBeLessThanOrEqual(1401)
    const columnLefts = await documentPane.locator('.document-decision').evaluateAll(rows => rows.map(row =>
      ['.decision-kind', '.metadata-transition', '.decision-source', '.review-rationale-toggle', '.decision-controls']
        .map(selector => Math.round(row.querySelector(selector).getBoundingClientRect().left))))
    expect(columnLefts[0]).toEqual([...columnLefts[0]].sort((a, b) => a - b))
    expect(new Set(columnLefts[0]).size).toBe(5)
    for (const row of columnLefts.slice(1)) expect(row).toEqual(columnLefts[0])
  }
  await showSuggestionGroups.click()
  await expect(suggestionPane.locator('.suggestion-card')).toHaveCount(1)
  await expect(page.getByRole('img', { name: 'The same 4 suggestions, grouped the other way. Settle a whole group at once; both sides update together.', exact: true })).toBeVisible()
  const hideSuggestionGroups = page.getByRole('button', { name: 'Hide suggestion groups', exact: true })
  await expect(hideSuggestionGroups).toBeFocused()
  await expect(page.locator('.rule-workspace-header').getByRole('button', { name: 'Hide suggestion groups' })).toBeVisible()
  await expect(suggestionPane.getByRole('button', { name: 'Hide suggestion groups' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'All 4', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByRole('button', { name: 'Tags 4' })).toBeVisible()
  await page.getByRole('button', { name: 'Fields 0' }).click()
  await expect(page.getByText('No suggestions match this filter.')).toBeVisible()
  await page.getByRole('button', { name: 'Tags 4' }).click()

  const paneBoxes = await panes.locator(':scope > section').evaluateAll(sections => sections.map(section => {
    const box = section.getBoundingClientRect()
    return { x: Math.round(box.x), y: Math.round(box.y), width: Math.round(box.width) }
  }))
  if ((page.viewportSize()?.width || 0) > 1050) {
    expect(paneBoxes[0].x).toBeLessThan(paneBoxes[1].x)
    expect(paneBoxes[0].y).toBe(paneBoxes[1].y)
    expect(paneBoxes[1].width).toBeGreaterThanOrEqual(399)
    expect(paneBoxes[1].width).toBeLessThanOrEqual(401)
  } else {
    expect(paneBoxes[0].x).toBe(paneBoxes[1].x)
    expect(paneBoxes[1].y).toBeLessThan(paneBoxes[0].y)
  }
  if (testInfo.project.name === 'desktop') {
    await expect(documentPane.locator('.decision-source').first()).not.toBeVisible()
    await expect(documentPane.locator('.review-rationale-toggle').first()).not.toBeVisible()
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  await hideSuggestionGroups.click()
  await expect(suggestionPane).toHaveCount(0)
  await expect(page.locator('.sync-mark')).toHaveCount(0)
  await expect(showSuggestionGroups).toBeFocused()
  await showSuggestionGroups.click()
  await expect(suggestionPane).toBeVisible()
  await suggestionPane.locator('.suggestion-card').hover()
  await expect(documentPane.locator('.decision-row.linked')).toHaveCount(4)
  await documentPane.locator('.document-review-card').first().hover()
  await expect(suggestionPane.locator('.suggestion-card.linked')).toHaveCount(1)
  await expect(documentPane.locator('.decision-row.linked')).toHaveCount(0)
  await page.mouse.move(0, 0)
  await expect(suggestionPane.locator('.suggestion-card.linked')).toHaveCount(0)
  await page.screenshot({ path: `/tmp/suchi-synchronized-approvals-${testInfo.project.name}.png`, fullPage: true })
  await suggestionPane.getByRole('button', { name: '+ 1 more documents', exact: true }).click()
  await expect(suggestionPane.locator('.suggestion-documents a')).toHaveCount(4)

  await suggestionPane.getByRole('button', { name: 'Apply to all 4' }).click()
  await expect.poll(() => resolutions).toEqual([
    { id: 90, choice: 'apply' },
    { id: 91, choice: 'apply' },
    { id: 92, choice: 'apply' },
    { id: 93, choice: 'apply' },
  ])
  await expect(page.locator('.review-toolbar [role="status"]')).toHaveCount(0)
  await expect(page.getByText('Nothing needs you.')).toBeVisible()
  await expect(documentPane).toHaveCount(0)
  await expect(suggestionPane).toHaveCount(0)
})

test('keeps failed bulk suggestions while removing successful decisions from both queues', async ({ page }) => {
  const resolutions = []
  const approvalTasks = [31, 32, 33].map((docID, index) => ({
    id: 120 + index, run_id: 50 + index, approval_id: 9, approval_name: 'document-change',
    doc_id: docID, doc_title: `Bulk review ${index + 1}.pdf`, doc_has_thumbnail: false,
    state_key: 'review', assignee: 'user:1', prompt: 'Review suggested document metadata',
    choices: ['apply', 'reject'], status: 'open', created_at: 1780100000,
    vars: { field: 'tag', proposed_value: 'tax', current_value: '', confidence: 0.8, source: 'archive', reason: 'review_first', source_current: true, review_conflict: false },
  }))
  await mockAPI(page, { approvalTasks })
  await page.route('**/api/approvals/tasks/*/resolve', async route => {
    const id = Number(new URL(route.request().url()).pathname.match(/\/tasks\/(\d+)\/resolve$/)[1])
    resolutions.push(id)
    if (id === 121) {
      await route.fulfill({ status: 409, json: { code: 'stale_proposal', error: 'Nothing was applied because the document changed.' } })
      return
    }
    await route.fulfill({ status: 204 })
  })
  await page.goto('/#/tasks')

  await page.getByRole('button', { name: 'Show suggestion groups · 1', exact: true }).click()
  await page.locator('.suggestion-review-pane').getByRole('button', { name: 'Apply to all 3' }).click()
  await expect.poll(() => resolutions).toEqual([120, 121, 122])
  await expect(page.locator('.document-review-card')).toHaveCount(1)
  await expect(page.locator('.suggestion-card')).toHaveCount(1)
  await expect(page.getByRole('link', { name: 'Bulk review 1.pdf', exact: true })).toHaveCount(0)
  await expect(page.getByRole('link', { name: 'Bulk review 3.pdf', exact: true })).toHaveCount(0)
  await expect(page.locator('.document-review-card').getByRole('link', { name: 'Bulk review 2.pdf', exact: true })).toBeVisible()
  await expect(page.locator('.suggestion-card').getByText('Bulk review 2.pdf', { exact: true })).toBeVisible()
  await expect(page.locator('.document-review-card').getByRole('alert')).toContainText('Nothing was applied')
  await expect(page.locator('.suggestion-card-actions').getByRole('button', { name: 'Approve', exact: true })).toBeDisabled()
  await expect(page.getByRole('button', { name: /all 1$/ })).toHaveCount(0)
})

test('reveals the linked entry in the other review pane', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop', 'panes stack on narrow screens')
  const approvalTasks = Array.from({ length: 30 }, (_, index) => ({
    id: 300 + index, run_id: 400 + index, approval_id: 10, approval_name: 'document-change',
    doc_id: 500 + index, doc_title: `Long queue ${index + 1}.pdf`, doc_has_thumbnail: false,
    state_key: 'review', assignee: 'user:1', prompt: 'Review suggested document metadata',
    choices: ['apply', 'reject'], status: 'open', created_at: 1780100000 - index,
    vars: { field: 'tag', proposed_value: `topic-${index + 1}`, current_value: '', confidence: 0.8, source: 'archive', reason: 'review_first', source_current: true, review_conflict: false },
  }))
  await mockAPI(page, { approvalTasks })
  await page.setViewportSize({ width: 1600, height: 800 })
  await page.goto('/#/tasks')
  await page.getByRole('button', { name: /^Show suggestion groups/ }).click()
  const documentCards = page.locator('.document-review-card')
  const suggestionCards = page.locator('.suggestion-card')
  await expect(suggestionCards).toHaveCount(30)

  const group = n => page.locator('.suggestion-card', {
    has: page.locator('.suggestion-card-header strong', { hasText: new RegExp(`^\\+topic-${n}$`) }),
  })
  const centerGap = (a, b) => Promise.all([a, b].map(locator => locator.evaluate(element => {
    const box = element.getBoundingClientRect()
    return box.top + box.height / 2
  }))).then(([one, two]) => Math.abs(one - two))
  const fullyVisible = locator => locator.evaluate(element => {
    const view = element.closest('.pane-scroll').getBoundingClientRect()
    const box = element.getBoundingClientRect()
    return box.top >= view.top && box.bottom <= view.bottom
  })
  const centerInPane = locator => locator.evaluate(element => element.scrollIntoView({ block: 'center' }))
  const top = selector => page.locator(selector).evaluate(element => Math.round(element.getBoundingClientRect().top))

  // Resting on an entry levels its match beside it, so moving straight across
  // lands on it. Entries away from both ends leave room to level them exactly.
  await centerInPane(documentCards.nth(24))
  await documentCards.nth(24).hover()
  await expect(group(25)).toHaveClass(/linked/)
  await expect.poll(() => centerGap(group(25), documentCards.nth(24))).toBeLessThan(3)

  // Each pane scrolls on its own; the header, tabs and both captions stay put.
  const headerTop = await top('.approvals-workspace .rule-workspace-header')
  expect(await page.locator('.content').evaluate(element => element.scrollTop)).toBe(0)
  await expect(page.locator('.approval-filters')).toBeInViewport()
  expect(await top('.document-review-pane .pane-heading')).toBe(await top('.suggestion-review-pane .pane-heading'))

  await centerInPane(group(5))
  await group(5).hover()
  const earlierDocument = page.locator('.document-review-card.linked')
  await expect(earlierDocument).toContainText('Long queue 5.pdf')
  await expect.poll(() => centerGap(earlierDocument, group(5))).toBeLessThan(3)
  expect(await top('.approvals-workspace .rule-workspace-header')).toBe(headerTop)

  // Passing over other documents on the way across leaves the groups where
  // they were, even when those documents' groups are out of view.
  const groupsPane = page.locator('.suggestion-review-pane .pane-scroll')
  const groupsScroll = await groupsPane.evaluate(element => element.scrollTop)
  const passed = []
  for (let index = 0; index < 30; index++) {
    if (await fullyVisible(documentCards.nth(index)) && !(await fullyVisible(group(index + 1)))) passed.push(index)
  }
  expect(passed.length).toBeGreaterThan(0)
  for (const index of passed.reverse()) {
    const box = await documentCards.nth(index).boundingBox()
    await page.mouse.move(box.x + 40, box.y + box.height / 2)
  }
  await page.mouse.move(0, 0)
  await page.waitForTimeout(600)
  expect(await groupsPane.evaluate(element => element.scrollTop)).toBe(groupsScroll)
})

test('keeps processing issues in their own tab at the end of the tab bar', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop', 'tab bar scrolls on narrow screens')
  const deadJobs = [{
    id: 41, kind: 'post-ingest', doc_id: 17, state: 'dead', attempts: 4,
    last_error: 'document is unavailable', updated_at: 1780100000,
  }]
  await mockAPI(page, { deadJobs })
  await page.setViewportSize({ width: 1600, height: 800 })
  await page.goto('/#/tasks')
  const tabs = page.locator('.approval-filters button')
  await expect(tabs).toHaveText([/^All/, /^Tags/, /^Filing/, /^Fields/, /^Dates/, /^Processing issues/])
  // Right-aligned: the gap before the issues tab is far wider than between the others.
  const [datesBox, issuesBox, barBox] = await Promise.all([
    tabs.nth(4).boundingBox(), tabs.nth(5).boundingBox(), page.locator('.approval-filters').boundingBox(),
  ])
  expect(issuesBox.x - (datesBox.x + datesBox.width)).toBeGreaterThan(200)
  expect(issuesBox.x + issuesBox.width).toBeGreaterThan(barBox.x + barBox.width - 40)
  // Suggestion tabs show only the review panes.
  await expect(page.locator('.review-panes')).toBeVisible()
  await expect(page.getByText('Read and file document', { exact: true })).toHaveCount(0)
  await tabs.nth(5).click()
  await expect(page.getByText('Read and file document', { exact: true })).toBeVisible()
  await expect(page.locator('.review-panes')).toHaveCount(0)
  await expect(page.getByRole('button', { name: /^Show suggestion groups/ })).toHaveCount(0)
  // The tab bar scrolls sideways only; it never grows a vertical scrollbar.
  const bar = await page.locator('.approval-filters').evaluate(element => [element.scrollHeight, element.clientHeight])
  expect(bar[0]).toBe(bar[1])
})

test('orders suggestion groups by their first document', async ({ page }) => {
  const task = (id, docID, tag) => ({
    id, run_id: id, approval_id: 11, approval_name: 'document-change',
    doc_id: docID, doc_title: docID === 73 ? 'KYC 6911a4b27bb139d9b88cf39e6911a4b27bb139d9b88cf39e.pdf' : `Ordered ${docID}.pdf`, doc_has_thumbnail: false,
    state_key: 'review', assignee: 'user:1', prompt: 'Review suggested document metadata',
    choices: ['apply', 'reject'], status: 'open', created_at: 1780100000 - id,
    vars: { field: 'tag', proposed_value: tag, current_value: '', confidence: 0.8, source: 'archive', reason: 'review_first', source_current: true, review_conflict: false },
  })
  await mockAPI(page, { approvalTasks: [task(601, 71, 'first'), task(602, 72, 'third'), task(603, 71, 'second'), task(604, 73, 'first')] })
  await page.goto('/#/tasks')
  await page.getByRole('button', { name: /^Show suggestion groups/ }).click()
  await expect(page.locator('.document-review-card .document-title-line a')).toHaveText(['Ordered 71.pdf', 'Ordered 72.pdf', /^KYC /])
  await expect(page.locator('.suggestion-card-header strong')).toHaveText(['+first', '+second', '+third'])
  // A long unbroken name ellipsizes; its document number stays inside the card.
  const firstGroup = page.locator('.suggestion-card').first()
  const [numberRight, cardRight] = await Promise.all([
    firstGroup.getByText('#73', { exact: true }).evaluate(element => element.getBoundingClientRect().right),
    firstGroup.evaluate(element => element.getBoundingClientRect().right),
  ])
  expect(numberRight).toBeLessThanOrEqual(cardRight)
})

test('shows affected document titles in rescan details', async ({ page }) => {
  await mockAPI(page, {
    approvalTasks: [{
      id: 11, run_id: 5, approval_id: 2, approval_name: 'rescan-proposal',
      state_key: 'review', assignee: 'role:admin',
      prompt: 'Pipeline rescan available',
      choices: ['approve_all', 'approve_sample', 'dismiss'],
      status: 'open', created_at: 1780100000,
      vars: {
        kind: 'content', current_version: 2, stale_count: 5,
        target_documents: [
          { id: 18, title: 'SBI account statement August 2026.pdf' },
          { id: 20, title: 'HDFC Infinia card statement August 2026.pdf' },
        ],
      },
    }],
  })
  await page.goto('/#/tasks')

  await page.getByText('Affected documents', { exact: true }).click()
  await expect(page.getByText('Document text has improved. 5 documents can be updated.', { exact: true })).toBeVisible()
  await expect(page.getByText(/can be updated to v\d/)).toHaveCount(0)
  await expect(page.getByText('Affected documents')).toBeVisible()
  await expect(page.getByRole('link', { name: 'SBI account statement August 2026.pdf' })).toHaveAttribute('href', '#/doc/18')
  await expect(page.getByRole('link', { name: 'HDFC Infinia card statement August 2026.pdf' })).toHaveAttribute('href', '#/doc/20')
  await expect(page.getByText('and 3 more')).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
})

test('opens Browse beside Index, navigates numbered folders and returns from a document', async ({ page, isMobile }) => {
  const jdCategories = [
    { id: 6, code: 11, name: 'Identity', area_code: 10, area_name: 'Empty area' },
    { id: 7, code: 22, name: 'Utilities', area_code: 20, area_name: 'Money' },
    { id: 8, code: 23, name: 'Empty category', area_code: 20, area_name: 'Money' },
    { id: 9, code: 24, name: 'Bank statements', area_code: 20, area_name: 'Money' },
    { id: 10, code: 31, name: 'Lease', area_code: 30, area_name: 'Home' },
    { id: 11, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true },
  ]
  await mockAPI(page, { userRole: 'member', capabilities: [], jdCategories,
    documents: [{ id: 42, title: 'Electricity bill', mime_type: 'application/pdf', original_size: 2048,
      added_at: Date.UTC(2026, 10, 30, 12) / 1000, created_at: 1780000000 }] })
  let reads = 0
  await page.route('**/api/documents/folders*', route => {
    reads++
    return route.fulfill({ json: { 7: 1, 9: 2, 10: 1, 11: 4 } })
  })
  await page.goto('/#/dashboard')
  const main = page.locator('.content')
  const dashboardShortcut = main.getByRole('link', { name: 'Browse', exact: true })
  if (isMobile) {
    await expect(dashboardShortcut).toBeVisible()
    await page.getByRole('button', { name: 'Open navigation', exact: true }).click()
  } else {
    await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible()
    await expect(dashboardShortcut).toBeHidden()
  }
  const index = page.locator('.sidebar .side-head').filter({ hasText: 'Index' })
  const browse = index.getByRole('link', { name: 'Browse', exact: true })
  await expect(browse).toBeVisible()
  await expect(page.locator('.sidebar .nav a[href="#/folders"]')).toHaveCount(0)
  expect(reads).toBe(0)
  await browse.click()
  const path = main.getByRole('navigation', { name: 'Folder path' })
  await expect(path).toHaveText('All folders')
  const money = main.getByRole('link', { name: /20–29.*Money.*3 documents/ })
  await expect(money).toBeVisible()
  await expect(main.getByRole('link')).toHaveCount(2)
  await expect(main.getByRole('link').first()).toContainText('Money')
  await main.getByRole('button', { name: 'Name', exact: true }).click()
  await expect(main.getByRole('link').first()).toContainText('Home')
  const filter = main.getByRole('searchbox', { name: 'Filter this folder' })
  await filter.fill('money')
  await expect(main.getByRole('link')).toHaveCount(1)
  await money.press('Enter')
  await expect(page).toHaveURL(/#\/folders\?area=20$/)
  await expect(filter).toHaveValue('')
  const utilities = main.getByRole('link', { name: /22.*Utilities.*1 document/ })
  await utilities.press('ArrowDown')
  await expect(main.getByRole('link', { name: /24.*Bank statements/ })).toBeFocused()
  await expect(main.getByText('Empty category')).toHaveCount(0)
  await filter.fill('22')
  await expect(main.getByText('Bank statements')).toHaveCount(0)
  const query = page.waitForRequest(r => new URL(r.url()).searchParams.get('jd_category_id') === '7')
  await utilities.press('Enter')
  await query
  await expect(path).toContainText(/20–29.*Money.*22.*Utilities/)
  const bill = main.getByRole('link', { name: /Electricity bill/ })
  await expect(bill).toContainText('2 KB')
  await expect(bill).toContainText('Nov 30, 2026')
  expect(reads).toBe(1)
  expect(await main.evaluate(element => element.scrollWidth <= element.clientWidth)).toBe(true)
  await bill.click()
  await page.getByRole('button', { name: 'Back to results' }).click()
  await expect(bill).toBeVisible()
  await path.getByRole('link', { name: /20–29.*Money/ }).click()
  await expect(utilities).toBeVisible()
  await path.getByRole('link', { name: 'Up one folder' }).click()
  await expect(money).toBeVisible()
})

test('Browse sorts and filters across pages of the active category for an admin', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true, capabilities: [],
    systems: { introduced: true, default_system_code: 'S01', results: filingCabinets },
    jdCategories: [{ id: 7, code: 22, name: 'Utilities', area_code: 20, area_name: 'Money' }],
    documentsCount: 51, documents: [{ id: 42, title: 'Electricity bill' }],
    documentsByQuery: { 'title:Meter\\:\\ 317': { count: 1, documents: [{ id: 74, title: 'Meter: 317' }] } },
  })
  let reads = 0
  await page.route('**/api/documents/folders*', route => {
    reads++
    return route.fulfill({ json: { 7: 51 } })
  })
  await page.goto('/#/folders?category=7&system=S02')
  const main = page.locator('.content')
  await main.getByRole('button', { name: 'Name', exact: true }).click()
  const second = page.waitForRequest(r => new URL(r.url()).searchParams.get('page') === '2')
  await main.getByRole('link', { name: 'Next page' }).click()
  expect(Object.fromEntries(new URL((await second).url()).searchParams)).toMatchObject({
    jd_category_id: '7', ordering: '-title', page: '2', system: 'S02',
  })
  await main.getByRole('searchbox', { name: 'Filter this folder' }).fill('Meter: 317')
  await expect(main.getByRole('link', { name: /Meter: 317/ })).toHaveAttribute('href', '#/doc/74?system=S02')
  await expect(main.getByRole('link', { name: 'Previous page' })).toHaveCount(0)
  expect(reads).toBe(1)
  await main.getByRole('link', { name: 'All folders' }).click()
  await expect(main.getByRole('link', { name: /20–29.*Money.*51 documents/ })).toHaveAttribute('href', '#/folders?area=20&system=S02')
})

test('Browse keeps an empty Index shortcut navigable without listing unrelated documents', async ({ page }) => {
  await mockAPI(page, {
    capabilities: [],
    jdCategories: [{ id: 7, code: 22, name: 'Utilities', area_code: 20, area_name: 'Money' }],
  })
  await page.route('**/api/documents/folders*', route => route.fulfill({ json: {} }))
  await page.goto('/#/folders?category=7')
  const main = page.locator('.content')
  await expect(main.getByText('No documents in this folder.')).toBeVisible()
  await main.getByRole('link', { name: 'Up one folder' }).click()
  await expect(page).toHaveURL(/#\/folders\?area=20$/)
  await expect(main.getByText('No documents in this folder.')).toBeVisible()
})

test('persists user and automation switches', async ({ page }) => {
  await mockAPI(page, {

    filingTreeChosen: true,
  })

  await page.goto('/#/settings?tab=archive&section=users')
  const userSwitch = page.getByRole('switch', { name: 'User member@example.test active' })
  await expect(userSwitch).toHaveAttribute('aria-checked', 'true')
  const userPatch = page.waitForRequest(request =>
    request.method() === 'PATCH' && new URL(request.url()).pathname === '/api/admin/users/2')
  await userSwitch.click()
  await page.getByRole('button', { name: 'Disable account' }).click()
  expect((await userPatch).postDataJSON()).toEqual({ disabled: true })
  await expect(userSwitch).toHaveAttribute('aria-checked', 'false')

  await page.goto('/#/automations')
  const automationSwitch = page.getByRole('switch', { name: 'Tag utility bills enabled' })
  await expect(automationSwitch).toHaveAttribute('aria-checked', 'true')
  const automationPatch = page.waitForRequest(request =>
    request.method() === 'PATCH' && new URL(request.url()).pathname === '/api/automations/7')
  await automationSwitch.click()
  expect((await automationPatch).postDataJSON()).toEqual({ enabled: false })
  await expect(automationSwitch).toHaveAttribute('aria-checked', 'false')
})

test('edits mailbox intake on a narrow screen', async ({ page }) => {
  await mockAPI(page, {

    filingTreeChosen: true,
    mailboxIntakePolicy: {
      exclude: { subject_terms: 'rejected' },
      rules: [{ selection: 'all', content: 'email_and_files' }],
    },
  })

  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/#/settings?tab=archive&section=mail')
  await expect(page.getByRole('heading', { name: 'Email intake' })).toBeVisible()
  await page.getByRole('button', { name: 'Edit' }).nth(2).click()
  const mailboxDialog = page.getByRole('dialog', { name: 'Edit mailbox', exact: true })
  const mailboxSwitch = page.getByRole('switch', { name: 'Poll this mailbox' })
  await expect(mailboxSwitch).toHaveAttribute('aria-checked', 'true')
  await mailboxSwitch.click()
  const exclusionDetails = mailboxDialog.getByRole('group', { name: 'Never import (optional)' })
  await expect(exclusionDetails).toHaveAttribute('open', '')
  const excludedSubject = exclusionDetails.getByLabel('Subject contains')
  await expect(excludedSubject).toHaveValue('rejected')
  await mailboxDialog.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(mailboxDialog.getByText('2 of 10 will import')).toBeVisible()
  await excludedSubject.fill('rejected, declined')
  await expect(mailboxDialog.getByText('2 of 10 will import')).toHaveCount(0)
  await expect(mailboxDialog.getByText('August invoice')).toHaveCount(0)
  const firstRule = page.getByRole('group', { name: 'Rule 1' })
  await expect(firstRule.getByRole('button', { name: 'Remove rule 1' })).toBeDisabled()
  await firstRule.getByRole('button', { name: 'With files' }).click()
  await firstRule.getByRole('button', { name: 'Files only' }).click()
  await page.getByRole('button', { name: 'Add rule' }).click()
  await expect(page.getByText('OR', { exact: true })).toBeVisible()
  await expect(page.getByText('If rules overlap, Email and files wins.')).toBeVisible()
  const secondRule = page.getByRole('group', { name: 'Rule 2' })
  await expect(secondRule.getByRole('button', { name: 'Matching', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await page.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(page.getByText('Rule 2: add at least one matching condition.')).toBeVisible()
  await secondRule.getByLabel('Subject contains').fill('distribution advice')
  await secondRule.getByRole('button', { name: 'Email and files' }).click()
  const previewRequest = page.waitForRequest(request =>
    request.method() === 'POST' && new URL(request.url()).pathname === '/api/email-accounts/3/preview')
  await page.getByRole('button', { name: 'Preview', exact: true }).click()
  expect((await previewRequest).postDataJSON().intake_policy).toEqual({
    exclude: { subject_terms: 'rejected, declined' },
    rules: [
      { selection: 'files', content: 'files_only' },
      { selection: 'matching', content: 'email_and_files', subject_terms: 'distribution advice' },
    ],
  })
  await expect(page.getByText('2 of 10 will import')).toBeVisible()
  await expect(page.getByText('3 excluded', { exact: true })).toBeVisible()
  await expect(page.getByText('5 not selected by import rules', { exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Will import', exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Excluded', exact: true })).toBeVisible()
  await expect(page.getByText('August invoice')).toBeVisible()
  await expect(page.getByText('Application rejected')).toBeVisible()
  await mailboxDialog.getByText('Advanced', { exact: true }).click()
  await expect(mailboxDialog.getByLabel('Host')).toHaveValue('imap.gmail.com')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  const mailboxPatch = page.waitForRequest(request =>
    request.method() === 'PATCH' && new URL(request.url()).pathname === '/api/email-accounts/3')
  await mailboxDialog.getByRole('button', { name: 'Save changes' }).click()
  const mailboxBody = (await mailboxPatch).postDataJSON()
  expect(mailboxBody.enabled).toBe(false)
  expect(mailboxBody.intake_policy).toEqual({
    exclude: { subject_terms: 'rejected, declined' },
    rules: [
      { selection: 'files', content: 'files_only' },
      { selection: 'matching', content: 'email_and_files', subject_terms: 'distribution advice' },
    ],
  })
})

test('keeps search separate from document questions and saves the exact document set', async ({ page }, testInfo) => {
  const chatRequests = []
  const autocompleteQueries = []
  await mockAPI(page, {
    chatEnabled: true,
    chatRequests,
    autocompleteQueries,

    filingTreeChosen: true,
    chatResponse: {
      answer: 'The lease renews in September [1].',
      sources: [{ id: 17, title: 'Lease agreement.pdf', snippet: 'The renewal date is September 1.', sensitivity: 'internal' }],
      citations: [1],
      grounded: true,
      intelligence: { accepted: {}, pending: {} },
    },
  })

  await page.goto('/#/dashboard')
  const omnibox = page.getByLabel('Search or run a command')
  await expect(page.getByRole('button', { name: 'Ask your documents' })).toBeVisible()
  expect(await page.evaluate(() => performance.getEntriesByType('resource').some(entry => entry.name.includes('ArchiveChat')))).toBe(false)

  await omnibox.fill('tag:renewal')
  await page.waitForTimeout(250)
  expect(autocompleteQueries).toEqual([])
  await omnibox.fill('lease renewal')
  await omnibox.press('Enter')
  await expect(page).toHaveURL(/#\/search\?q=lease%20renewal$/)
  expect(chatRequests).toHaveLength(0)

  await page.goto('/#/dashboard')
  await omnibox.fill('When does the lease renew?')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  await expect(page.getByRole('dialog', { name: 'Ask your documents' })).toBeVisible()
  if ((page.viewportSize()?.width || 0) > 640) {
    await expect.poll(async () => Math.round((await page.getByRole('dialog', { name: 'Ask your documents' }).boundingBox()).width)).toBe(520)
    await expect.poll(async () => {
      const box = await page.getByRole('dialog', { name: 'Ask your documents' }).boundingBox()
      return Math.round(box.x + box.width)
    }).toBe(page.viewportSize().width)
  } else {
    await expect.poll(async () => Math.round((await page.getByRole('dialog', { name: 'Ask your documents' }).boundingBox()).x)).toBe(0)
    await expect.poll(async () => Math.round((await page.getByRole('dialog', { name: 'Ask your documents' }).boundingBox()).width)).toBe(page.viewportSize().width)
  }
  await page.screenshot({ path: `/tmp/suchi-archive-chat-${testInfo.project.name}.png`, fullPage: true })
  await expect(page.getByText('The lease renews in September')).toBeVisible()
  await expect(page.getByText('Ask questions and follow each answer back to your documents.')).toBeVisible()
  const citation = page.getByRole('link', { name: 'Open document used in answer 1: Lease agreement.pdf' })
  await expect(citation).toHaveAttribute('href', '#/doc/17')
  await citation.click()
  await expect(page).toHaveURL(/#\/doc\/17$/)
  await expect(page.getByRole('listbox')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Return to your document question' })).toBeVisible()
  await page.screenshot({ path: `/tmp/suchi-archive-chat-ribbon-${testInfo.project.name}.png`, fullPage: true })
  expect(chatRequests).toHaveLength(1)
  expect(chatRequests[0]).toMatchObject({
    question: 'When does the lease renew?',
    include_sensitive: false,
    history: [],
    context_source_ids: [],
    scope: { query: '', document_ids: [], jd_category_id: 0 },
  })
  expect(await page.evaluate(() => performance.getEntriesByType('resource').some(entry => entry.name.includes('ArchiveChat')))).toBe(true)

  await page.getByRole('button', { name: 'Return to your document question' }).click()
  await expect(page.getByRole('dialog', { name: 'Ask your documents' })).toBeVisible()
  await expect(page.getByText('The lease renews in September')).toBeVisible()
  await page.getByTitle('Close', { exact: true }).click()
  const resumedRibbon = page.getByRole('button', { name: 'Return to your document question' })
  await expect(resumedRibbon).toBeVisible()
  await expect(resumedRibbon).toBeFocused()
  await resumedRibbon.click()
  await page.getByRole('link', { name: /Save these documents as a view/ }).click()
  await expect(page).toHaveURL(/#\/views\?new=1&ids=17$/)
  await expect(page.locator('.view-builder').getByRole('heading', { name: 'New view' })).toBeVisible()
  await expect(page.getByText('Exact document set')).toBeVisible()
  await page.locator('.view-builder').getByRole('button', { name: 'Cancel' }).click()
  await expect(page).toHaveURL(/#\/views$/)
  await expect(page.getByRole('button', { name: 'Return to your document question' })).toBeVisible()

  await page.goto('/#/dashboard')
  await page.getByRole('button', { name: 'Return to your document question' }).click()
  await page.getByRole('link', { name: /Save these documents as a view/ }).click()
  await expect(page).toHaveURL(/#\/views\?new=1&ids=17$/)
  await expect(page.locator('.view-builder').getByRole('heading', { name: 'New view' })).toBeVisible()
  await page.locator('.view-builder').getByRole('button', { name: 'Cancel' }).click()
  await expect(page).toHaveURL(/#\/views$/)

  await page.goto('/#/dashboard')
  await page.getByRole('button', { name: 'Return to your document question' }).click()
  await expect(page.getByText('The lease renews in September')).toBeVisible()
  const source = page.getByRole('link', { name: 'Open document 1: Lease agreement.pdf' })
  await expect(source).toHaveAttribute('href', '#/doc/17')
  await source.click()
  await expect(page).toHaveURL(/#\/doc\/17$/)
  await expect(page.getByRole('listbox')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Return to your document question' })).toBeVisible()

  await page.getByRole('button', { name: 'Return to your document question' }).click()
  const sensitive = page.getByLabel('Include Confidential and Restricted')
  await sensitive.check()
  await page.getByRole('button', { name: 'Clear' }).click()
  await expect(page.getByText('Start with a question, not a search query')).toBeVisible()
  await expect(sensitive).not.toBeChecked()
})

test('supports cancellation, focus return, and the full-screen mobile question drawer', async ({ page }) => {
  await mockAPI(page, {
    chatEnabled: true,
    chatRequests: [],

    filingTreeChosen: true,
    chatResponse: { delay: 5000, answer: 'Too late', sources: [] },
  })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/#/dashboard')
  const omnibox = page.getByLabel('Search or run a command')
  await omnibox.fill('slow question')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  const dialog = page.getByRole('dialog', { name: 'Ask your documents' })
  await expect(page.getByText('Reading the documents…')).toBeVisible()
  await expect(dialog).toBeVisible()
  await expect.poll(async () => (await dialog.boundingBox()).x).toBe(0)
  await expect.poll(async () => Math.round((await dialog.boundingBox()).width)).toBe(390)
  await page.getByRole('button', { name: 'Cancel' }).click()
  await expect(page.getByText('Request canceled.')).toBeVisible()
  await expect(page.getByRole('textbox', { name: 'Question', exact: true })).toHaveValue('slow question')
  await page.getByRole('textbox', { name: 'Question', exact: true }).press('Escape')
  await expect(dialog).toBeHidden()
  await expect(omnibox).toBeFocused()
  await expect(page.getByRole('listbox')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Return to your document question' })).toHaveCount(0)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
})

test('closes document questions outside without reopening the Omnibox menu', async ({ page }) => {
  await mockAPI(page, {
    chatEnabled: true,

    filingTreeChosen: true,
  })
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/#/dashboard')
  const omnibox = page.getByLabel('Search or run a command')
  await omnibox.fill('outside close')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  const dialog = page.getByRole('dialog', { name: 'Ask your documents' })
  await expect(dialog).toBeVisible()
  await page.locator('.research-veil').click({ position: { x: 200, y: 200 } })
  await expect(dialog).toBeHidden()
  await expect(omnibox).toBeFocused()
  await expect(page.getByRole('listbox')).toHaveCount(0)
})

for (const [code, message] of Object.entries({
  invalid_provider_response: 'The model returned an answer without usable document links. Try again.',
  provider_response_truncated: 'The model reached its output limit before finishing. Try a narrower question or another model.',
})) {
  test(`explains ${code} without exposing provider details`, async ({ page }) => {
    await mockAPI(page, {
      chatEnabled: true,
      failPaths: ['/api/chat'],
      failureStatus: 502,
      failureCode: code,
      failureMessage: 'upstream service error',

      filingTreeChosen: true,
    })
    await page.goto('/#/dashboard')
    const omnibox = page.getByLabel('Search or run a command')
    await omnibox.fill('How much did I spend?')
    await page.getByRole('button', { name: 'Ask your documents' }).click()
    await expect(page.getByText(message)).toBeVisible()
    await expect(page.getByText('upstream service error')).toHaveCount(0)
  })
}

test('sends the exact Inbox, Documents, and Search context with document questions', async ({ page }, testInfo) => {
  const chatRequests = []
  const inbox = { id: 9, area_code: 10, area_name: 'Intake', code: 10, name: 'Inbox', system: true }
  await mockAPI(page, {
    chatEnabled: true,
    chatRequests,
    jdCategories: [inbox],

    filingTreeChosen: true,
  })

  async function ask(question) {
    await page.getByRole('button', { name: 'Ask your documents' }).click()
    const composer = page.getByRole('textbox', { name: 'Question', exact: true })
    await composer.fill(question)
    await composer.press('Enter')
    await expect(page.getByText('The archive supports this answer')).toBeVisible()
    await composer.press('Escape')
  }

  await page.goto('/#/inbox')
  await expect(page.getByText('Inbox zero.')).toBeVisible()
  await ask('inbox scope')
  expect(chatRequests.at(-1).scope).toMatchObject({ jd_category_id: 9, query: '' })

  await page.goto('/#/documents?q=needle&jd=6&document_ids=41,42&tags__id__in=5,8&correspondents__id__in=7&sensitivity=internal&share_link=active')
  if (testInfo.project.name === 'mobile') {
    await page.getByRole('button', { name: 'Filters (4)', exact: true }).click()
  }
  await page.getByRole('button', { name: 'Any date', exact: true }).click()
  await page.getByLabel('Created on or after', { exact: true }).fill('2026-08-01')
  const finalScope = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname === '/api/documents/' &&
      url.searchParams.get('created_at__gte') === '1785542400' &&
      url.searchParams.get('created_at__lte') === '1788134399'
  })
  await page.getByLabel('Created on or before', { exact: true }).fill('2026-08-30')
  await page.getByLabel('Created on or before', { exact: true }).press('Tab')
  await finalScope
  await ask('full scope')
  expect(chatRequests.at(-1).scope).toEqual({
    query: 'needle', document_ids: [41, 42], jd_category_id: 6,
    sensitivity: 'internal', tag_ids: [5, 8],
    correspondent_ids: [7], correspondent_missing: false,
    created_at_gte: 1785542400,
    created_at_lte: 1788134399, language: '', share_link: 'active',
  })

  await page.goto('/#/documents?correspondents__isnull=true')
  await ask('unassigned scope')
  expect(chatRequests.at(-1).scope).toMatchObject({
    correspondent_ids: [], correspondent_missing: true,
  })

  await page.goto('/#/search?q=lease&lang=de')
  await expect(page.getByText('Nothing matched.')).toBeVisible()
  await ask('search scope')
  expect(chatRequests.at(-1).scope).toMatchObject({ query: 'lease', language: 'de' })

  await page.getByLabel('Search or run a command').press('Escape')
  await page.getByPlaceholder('Search text or use jd:, tag:, from:…').fill('')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page).toHaveURL(/#\/search\?lang=de$/)
  await ask('cleared search scope')
  expect(chatRequests.at(-1).scope).toEqual({
    query: '', document_ids: [], jd_category_id: 0, sensitivity: '',
    tag_ids: [], correspondent_ids: [], correspondent_missing: false,
    created_at_gte: null, created_at_lte: null, language: 'de',
  })
})

test('keeps modified document links in the current question drawer', async ({ page }) => {
  await mockAPI(page, {
    chatEnabled: true,
    chatRequests: [],

    filingTreeChosen: true,
  })
  await page.goto('/#/dashboard')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  const composer = page.getByRole('textbox', { name: 'Question', exact: true })
  await composer.fill('show the evidence')
  await composer.press('Enter')
  const dialog = page.getByRole('dialog', { name: 'Ask your documents' })
  await expect(page.getByRole('link', { name: 'Open document used in answer 1: Archive evidence.pdf' })).toBeVisible()

  async function modifiedClick(locator, init) {
    await locator.evaluate((element, eventInit) => {
      element.addEventListener('click', event => event.preventDefault(), { once: true })
      element.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, ...eventInit }))
    }, init)
    await expect(dialog).toBeVisible()
    await expect(page).toHaveURL(/#\/dashboard$/)
    await expect(page.getByRole('button', { name: 'Return to your document question' })).toHaveCount(0)
  }

  await modifiedClick(page.getByRole('link', { name: 'Open document used in answer 1: Archive evidence.pdf' }), { button: 0, ctrlKey: true })
  await modifiedClick(page.getByRole('link', { name: 'Open document 1: Archive evidence.pdf' }), { button: 1 })
  await modifiedClick(page.getByRole('link', { name: /Save these documents as a view/ }), { button: 0, shiftKey: true })
})

test('bounds long document-question conversations', async ({ page }) => {
  const chatRequests = []
  await mockAPI(page, {
    chatEnabled: true,
    chatRequests,

    filingTreeChosen: true,
  })
  await page.goto('/#/dashboard')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  const composer = page.getByRole('textbox', { name: 'Question', exact: true })
  for (let turn = 1; turn <= 21; turn++) {
    await composer.fill(`bounded question ${turn}`)
    await composer.press('Enter')
    await expect.poll(() => chatRequests.length).toBe(turn)
    await expect(composer).toBeEnabled()
  }
  await expect(page.locator('.research-turn')).toHaveCount(20)
  await expect(page.getByText('bounded question 1', { exact: true })).toHaveCount(0)
  await expect(page.getByText('bounded question 21', { exact: true })).toBeVisible()
})

test('resets reading boundaries and carries only bounded linked-document context', async ({ page }) => {
  const chatRequests = []
  await mockAPI(page, {
    chatEnabled: true,
    chatRequests,

    filingTreeChosen: true,
    chatResponse: (_payload, call) => call === 1 ? {
      answer: `${'界'.repeat(4200)} [2]`,
      sources: [
        { id: 70, title: 'Uncited.pdf', snippet: 'extra', sensitivity: 'public' },
        { id: 71, title: 'Cited.pdf', snippet: 'evidence', sensitivity: 'internal' },
      ],
      citations: [2], grounded: true, intelligence: { accepted: {}, pending: {} },
    } : undefined,
  })

  await page.goto('/#/dashboard')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  let composer = page.getByRole('textbox', { name: 'Question', exact: true })
  await composer.fill('first question')
  await composer.press('Enter')
  await expect(page.getByRole('link', { name: 'Open document 2: Cited.pdf' })).toBeVisible()
  await composer.fill('follow up')
  await composer.press('Enter')
  await expect.poll(() => chatRequests.length).toBe(2)
  expect(chatRequests[1].history).toEqual([])
  expect(chatRequests[1].context_source_ids).toEqual([71])

  const sensitive = page.getByLabel('Include Confidential and Restricted')
  await sensitive.check()
  await sensitive.uncheck()
  await expect(page.getByText('Start with a question, not a search query')).toBeVisible()
  await expect(sensitive).not.toBeChecked()

  await composer.fill('same scope survives close')
  await composer.press('Enter')
  await expect.poll(() => chatRequests.length).toBe(3)
  await page.getByTitle('Close', { exact: true }).click()
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  await expect(page.getByText('same scope survives close')).toBeVisible()
  await page.getByTitle('Close', { exact: true }).click()

  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  await expect(page.getByText('Start with a question, not a search query')).toBeVisible()
  await expect(page.getByLabel('Include Confidential and Restricted')).not.toBeChecked()
})

test('clearing an active document question invalidates it without restoring text', async ({ page }) => {
  await mockAPI(page, {
    chatEnabled: true,
    chatRequests: [],

    filingTreeChosen: true,
    chatResponse: { delay: 1000, answer: 'late answer', sources: [], citations: [], grounded: false },
  })
  await page.goto('/#/dashboard')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  const composer = page.getByRole('textbox', { name: 'Question', exact: true })
  await composer.fill('clear this request')
  await composer.press('Enter')
  await page.getByRole('button', { name: 'Clear' }).click()
  await expect(page.getByText('Start with a question, not a search query')).toBeVisible()
  await expect(composer).toHaveValue('')
  await page.waitForTimeout(1100)
  await expect(page.getByText('late answer')).toHaveCount(0)
  await expect(page.getByText('Request canceled.')).toHaveCount(0)
})

test('shows the platform search shortcut and focuses the Omnibox', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name === 'mobile', 'desktop hint; the test resizes to check mobile hiding')
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/dashboard')

  const input = page.getByLabel('Search or run a command')
  const hint = page.locator('.omni-shortcut')
  const apple = process.platform === 'darwin'
  await expect(hint).toHaveText(apple ? '⌘ K' : 'Ctrl K')
  await expect(input).toHaveAttribute('aria-keyshortcuts', apple ? 'Meta+K' : 'Control+K')

  await page.keyboard.press(apple ? 'Meta+k' : 'Control+k')
  await expect(input).toBeFocused()
  await expect(hint).toHaveCount(0)

  await input.press('Escape')
  await expect(hint).toBeVisible()
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(hint).toBeHidden()
})

test('opens the upload page from the top bar', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.goto('/#/dashboard')
  await page.getByRole('button', { name: 'Upload documents', exact: true }).click()
  await expect(page).toHaveURL(/#\/upload$/)
  await expect(page.getByRole('button', { name: 'Add files', exact: true })).toBeVisible()
})

test('reviews dates with per-date actions and one bulk add', async ({ page }, testInfo) => {
  const intelligenceRequests = []
  await mockAPI(page, {
    intelligenceRequests,
    approvalTasks: [],

    filingTreeChosen: true,
    intelligence: [
      {
        id: 71, document_id: 17, document_title: 'Lease agreement.pdf',
        document_has_thumbnail: false, type: 'date', role: 'renewal',
        value: { date: '2026-09-01', precision: 'day' }, sort_value: '2026-09-01',
        raw_text: 'September 1, 2026', evidence_text: 'The lease renews on September 1, 2026.',
        confidence: 0.94, status: 'pending', source_current: true, reason: 'important_fact',
      },
      {
        id: 72, document_id: 17, document_title: 'Lease agreement.pdf',
        document_has_thumbnail: false, type: 'date', role: 'issued',
        value: { date: '2025-08-12', precision: 'day' }, sort_value: '2025-08-12',
        raw_text: '12 August 2025', evidence_text: 'Signed on 12 August 2025.',
        confidence: 0.62, status: 'pending', source_current: true, reason: 'low_confidence',
      },
      {
        id: 73, document_id: 18, document_title: 'Boarding pass.pdf',
        document_has_thumbnail: false, type: 'date', role: 'service',
        value: { date: '2026-08-06', precision: 'day' }, sort_value: '2026-08-06',
        raw_text: '06 Aug 2026', evidence_text: 'Date 06 Aug 2026',
        confidence: 0.95, status: 'pending', source_current: true, reason: 'important_fact',
      },
      {
        id: 74, document_id: 19, document_title: 'Restaurant receipt.pdf',
        document_has_thumbnail: false, type: 'date', role: 'issued',
        value: { date: '2025-03-01', precision: 'day' }, sort_value: '2025-03-01',
        raw_text: '3/1/25', evidence_text: 'Date: 3/1/25, 2:48 PM',
        confidence: 0.98, status: 'pending', source_current: true, reason: 'important_fact',
      },
    ],
  })
  await page.goto('/#/tasks')

  await page.locator('.approval-filters').getByRole('button', { name: /^Dates/ }).click()
  const reviewGrid = page.locator('.approval-grid[data-approval-kind="date"]')
  await expect(reviewGrid).toHaveClass(/approval-grid-many/)
  const columnCount = await reviewGrid.evaluate(element => getComputedStyle(element).gridTemplateColumns.split(' ').length)
  expect(columnCount).toBe((page.viewportSize()?.width || 0) > 1050 ? 2 : 1)
  await expect(reviewGrid.getByRole('button', { name: 'Add to Calendar' })).toHaveCount(4)
  await page.screenshot({ path: `/tmp/suchi-date-review-${testInfo.project.name}.png`, fullPage: true })

  const signed = page.locator('.intelligence-candidate').filter({ hasText: 'Signed on 12 August 2025.' })
  await signed.getByRole('button', { name: 'Reject' }).click()
  await expect(page.locator('.intelligence-candidate')).toHaveCount(3)
  expect(intelligenceRequests).toContainEqual({ action: 'resolve', candidate_ids: [72], decision: 'rejected' })

  await page.getByRole('button', { name: 'Add all 3 dates to Calendar' }).click()
  await expect(page.locator('.intelligence-candidate')).toHaveCount(0)
  await expect(page.getByText('Nothing needs you.')).toBeVisible()
  expect(intelligenceRequests).toContainEqual({
    action: 'resolve', candidate_ids: [71, 73, 74], decision: 'accepted',
  })
})

test('offers only safe date actions and preserves failed date decisions for review', async ({ page }) => {
  const candidate = {
    id: 81, document_id: 17, document_title: 'Renewal notice',
    type: 'date', role: 'renewal', status: 'pending', value: { date: '2026-09-20' },
    evidence_text: 'Renewal date: 20 September 2026', source_current: true,
    reason: 'important_fact', confidence: 1,
  }
  await mockAPI(page, {
    approvalTasks: [], filingTreeChosen: true,
    intelligence: [
      candidate,
      { ...candidate, id: 82, source_current: false, reason: 'source_changed' },
      { ...candidate, id: 83, type: 'transfer' },
    ],
  })
  await page.route('**/api/intelligence/resolve*', route => route.fulfill({
    json: { results: [{ id: 81, ok: false, code: 'stale_source' }] },
  }))
  await page.goto('/#/tasks')
  const candidates = page.locator('.intelligence-candidate')
  await expect(page.getByRole('button', { name: /^Add all/ })).toHaveCount(0)
  await expect(candidates.nth(1).getByRole('button', { name: 'Add to Calendar' })).toHaveCount(0)
  await expect(candidates.nth(1).getByRole('button', { name: 'Reject' })).toBeEnabled()
  await expect(candidates.nth(2).getByRole('button')).toHaveCount(0)
  await candidates.nth(0).getByRole('button', { name: 'Add to Calendar' }).click()
  await expect(candidates.nth(0).getByRole('alert')).toContainText('Nothing was applied')
  await expect(candidates).toHaveCount(3)
  await expect(candidates.nth(0).getByRole('button', { name: 'Add to Calendar' })).toBeDisabled()
  await expect(page.locator('.notice')).toContainText('No dates were changed')
})

test('keeps automatic dates quiet and labels reviewed and previously accepted history', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-10-10T12:00:00Z'))
  const intelligenceQueries = []
  const date = '2026-10-14'
  await mockAPI(page, {

    filingTreeChosen: true,
    intelligenceQueries,
    intelligenceCount: 650,
    intelligence: [{
      id: 81, document_id: 28, document_title: 'Home insurance renewal notice',
      document_has_thumbnail: false, type: 'date', role: 'expiry',
      value: { date, precision: 'day' }, sort_value: date,
      raw_text: date, evidence_text: `Cover expires on ${date}.`,
      confidence: 0.97, status: 'accepted', reviewed_at: 1780200000,
    }, {
      id: 82, document_id: 29, document_title: 'Legacy policy reminder',
      document_has_thumbnail: false, type: 'date', role: 'renewal',
      value: { date, precision: 'day' }, sort_value: date,
      raw_text: date, evidence_text: `Renewal starts on ${date}.`,
      confidence: 0.99, status: 'accepted', reviewed_at: null,
    }, {
      id: 83, document_id: 30, document_title: 'Automatic policy reminder',
      document_has_thumbnail: false, type: 'date', role: 'renewal',
      value: { date, precision: 'day' }, sort_value: date,
      confidence: 0.99, status: 'accepted', reviewed_at: null, reviewed_by: null,
      policy_version: 'threshold-auto-v1', reason: 'confidence_threshold',
    }],
    savedViews: [{
      id: 4, name: 'Quarterly tax review',
      filter_json: '{"q":"invoice","sensitivity":"confidential"}',
      display: 'list', position: 0, created_at: 0, updated_at: 0,
    }],
  })
  await page.goto('/#/calendar')

  await expect(page.getByText('Home insurance renewal notice', { exact: true }).first()).toBeVisible()
  await expect(page.locator('.agenda-event').getByText('Expiry', { exact: true })).toBeVisible()
  await expect(page.locator('.agenda-event').filter({ hasText: 'Home insurance renewal notice' }).getByText('Reviewed', { exact: true })).toBeVisible()
  await expect(page.locator('.agenda-event').filter({ hasText: 'Legacy policy reminder' }).getByText('Previously accepted', { exact: true })).toBeVisible()
  await expect(page.locator('.agenda-event').filter({ hasText: 'Automatic policy reminder' }).getByText('Automatic', { exact: true })).toHaveCount(0)
  await expect(page.locator('.range-title')).toHaveText('October 2026')
  await expect(page.getByRole('link', { name: 'October, current calendar month', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: '30 Days', exact: true })).not.toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: '2 Weeks', exact: true })).not.toHaveAttribute('aria-current', 'page')
  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-10-01', sort_to: '2026-10-31' })
  await expect(page.locator('.day.today').getByRole('button', { name: 'Show dates for Oct 10, 2026', exact: true })).toBeVisible()
  if ((page.viewportSize()?.width || 0) > 900) {
    const alignment = await page.evaluate(() => {
      const nav = document.querySelector('.calendar-nav').getBoundingClientRect()
      const grid = document.querySelector('.month-grid').getBoundingClientRect()
      const weekdayHeader = document.querySelector('.weekday-row').getBoundingClientRect()
      const lastFilter = document.querySelector('.calendar-filters label:last-child select').getBoundingClientRect()
      const agenda = document.querySelector('.agenda').getBoundingClientRect()
      const agendaHeader = document.querySelector('.agenda > header').getBoundingClientRect()
      return {
        navCenter: nav.left + nav.width / 2,
        gridCenter: grid.left + grid.width / 2,
        filterRight: lastFilter.right,
        agendaRight: agenda.right,
        weekdayHeaderHeight: weekdayHeader.height,
        agendaHeaderHeight: agendaHeader.height,
      }
    })
    expect(Math.abs(alignment.navCenter - alignment.gridCenter)).toBeLessThan(1)
    expect(Math.abs(alignment.filterRight - alignment.agendaRight)).toBeLessThan(1)
    expect(Math.abs(alignment.weekdayHeaderHeight - alignment.agendaHeaderHeight)).toBeLessThan(1)
  }
  await expect(page.locator('.agenda-event').filter({ hasText: 'Automatic policy reminder' }).getByText('Add to calendar', { exact: true })).toHaveCount(0)
  await expect(page.locator('.agenda-event').filter({ hasText: 'Legacy policy reminder' }).getByText('Add to calendar', { exact: true })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: '3 of 650 dates' })).toBeVisible()
  const viewSelect = page.getByLabel('Document view')
  await expect(viewSelect).toContainText('Quarterly tax review')
  await expect(viewSelect).toHaveValue('')
  expect(intelligenceQueries.some(query => !('view_id' in query))).toBe(true)

  await viewSelect.selectOption('4')
  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ view_id: '4', type: 'date', status: 'accepted' })
  expect(intelligenceQueries.at(-1)).not.toHaveProperty('q')
  expect(intelligenceQueries.at(-1)).not.toHaveProperty('sensitivity')
})

test('keeps a dense date feed scrollable without stretching the two-week grid', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop', 'wide calendar layout regression')
  await page.setViewportSize({ width: 1568, height: 708 })
  await page.clock.setFixedTime(new Date('2026-10-11T12:00:00Z'))
  const dates = Array.from({ length: 20 }, (_, index) => {
    const day = 11 + (index % 4)
    const date = `2026-10-${day}`
    return {
      id: index + 1,
      document_id: index + 100,
      document_title: `Calendar item ${index + 1}`,
      type: 'date',
      role: 'due',
      status: 'accepted',
      value: { date, precision: 'day' },
      sort_value: date,
      reviewed_at: 1780200000,
    }
  })
  await mockAPI(page, { filingTreeChosen: true, intelligence: dates, intelligenceCount: dates.length })
  await page.goto('/#/calendar?start=2026-10-11&days=14')
  await expect(page.locator('.agenda-event')).toHaveCount(dates.length)

  const layout = await page.evaluate(() => {
    const grid = document.querySelector('.month-grid').getBoundingClientRect()
    const feed = document.querySelector('.agenda').getBoundingClientRect()
    const list = document.querySelector('.agenda-list')
    return {
      gridBottom: grid.bottom,
      gridHeight: grid.height,
      feedHeight: feed.height,
      listClientHeight: list.clientHeight,
      listScrollHeight: list.scrollHeight,
      viewportHeight: window.innerHeight,
    }
  })
  expect(layout.gridBottom).toBeLessThanOrEqual(layout.viewportHeight)
  expect(Math.abs(layout.gridHeight - layout.feedHeight)).toBeLessThan(1)
  expect(layout.listScrollHeight).toBeGreaterThan(layout.listClientHeight)

  await page.locator('.agenda-list').evaluate(element => { element.scrollTop = element.scrollHeight })
  await expect.poll(() => page.locator('.agenda-list').evaluate(element => element.scrollTop)).toBeGreaterThan(0)
})

test('downloads a reviewed exact-day calendar event only after disclosing its contents', async ({ page }) => {
  const apiRequests = []
  const event = {
    id: 81, document_id: 28, document_title: 'Home insurance renewal',
    type: 'date', role: 'renewal', status: 'accepted', reviewed_at: 1780200000,
    value: { date: '2028-02-29', precision: 'day' }, evidence_text: 'Private policy quote',
  }
  await mockAPI(page, {
    filingTreeChosen: true, apiRequests,
    intelligence: [
      event,
      { ...event, id: 82, document_title: 'Automatic policy', reviewed_at: null, policy_version: 'threshold-auto-v1' },
      { ...event, id: 83, document_title: 'Month-only policy', value: { date: '2028-02-01', precision: 'month' } },
      { ...event, id: 84, document_title: 'Year-only policy', value: { date: '2028-01-01', precision: 'year' } },
      { ...event, id: 85, document_title: 'Legacy policy', reviewed_at: null },
    ],
  })
  await page.goto('/#/calendar?document_ids=28')
  const entry = page.locator('.agenda-event').filter({ hasText: 'Home insurance renewal' })
  const downloads = []
  page.on('download', download => downloads.push(download))
  await expect(page.getByText('Add to calendar', { exact: true })).toHaveCount(1)
  await expect(entry.getByRole('button', { name: 'Download .ics' })).toBeHidden()
  await entry.getByText('Add to calendar', { exact: true }).click()
  await expect(entry.getByText(/synced calendar shares those details with your calendar provider/)).toBeVisible()
  expect(downloads).toHaveLength(0)
  const requestCount = apiRequests.length
  const reminder = entry.getByRole('combobox', { name: 'Remind me' })
  await expect(reminder).toHaveValue('7')
  await reminder.selectOption({ label: '30 days before' })
  const pendingDownload = page.waitForEvent('download')
  await entry.getByRole('button', { name: 'Download .ics' }).click()
  const download = await pendingDownload
  expect(download.suggestedFilename()).toBe('suchi-date-81-2028-02-29.ics')
  const stream = await download.createReadStream()
  const chunks = []
  for await (const chunk of stream) chunks.push(chunk)
  const contents = Buffer.concat(chunks).toString('utf8').replace(/\r\n[ \t]/g, '')
  expect(contents).toContain('DTSTART;VALUE=DATE:20280229\r\nDTEND;VALUE=DATE:20280301\r\n')
  expect(contents).toContain('SUMMARY:Renewal: Home insurance renewal\r\n')
  expect(contents).toContain('TRIGGER:-P30D\r\n')
  expect(contents).toContain(`URL:${new URL(page.url()).origin}/#/doc/28\r\n`)
  expect(contents).not.toContain('Private policy quote')
  expect(apiRequests.slice(requestCount)).toEqual([])
  await expect(entry.getByRole('link', { name: 'Home insurance renewal' })).toHaveAttribute('href', '#/doc/28')
  await expect(page).toHaveURL(/#\/calendar\?document_ids=28$/)
})

test('opens research calendar links across all years and replaces stale calendar filters', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-09-15T12:00:00Z'))
  const intelligenceQueries = []
  const dates = [
    {
      document_id: 17, document_title: 'Archived lease', role: 'expiry',
      value: { date: '2024-02-14', precision: 'day' }, reviewed_at: 1708041600,
      evidence_text: 'The lease expired on 14 February 2024.',
    },
    {
      document_id: 18, document_title: 'Future policy', role: 'renewal',
      value: { date: '2028-11-03', precision: 'day' }, reviewed_at: null,
      evidence_text: 'Policy renews on 3 November 2028.',
    },
    { document_id: 19, document_title: 'Different research document', role: 'issued', value: { date: '2031-07-19' } },
    { document_id: 99, document_title: 'Unrelated current policy', role: 'expiry', value: { date: '2026-09-16' } },
  ].map((event, index) => ({
    ...event, id: index + 1, type: 'date', status: 'accepted', confidence: 0.99,
    evidence_text: event.evidence_text || `Recorded date: ${event.value.date}.`,
  }))
  await mockAPI(page, {
    chatEnabled: true, filingTreeChosen: true, intelligenceQueries,
    savedViews: [{ id: 4, name: 'Current insurance', filter_json: '{"document_ids":"99"}' }],
    intelligence: query => {
      const ids = query.document_ids?.split(',').map(Number)
      const results = dates.filter(event =>
        (!ids || ids.includes(event.document_id)) &&
        (!query.view_id || event.document_id === 99) &&
        (!query.role || event.role === query.role) &&
        (!query.sort_from || event.value.date >= query.sort_from) &&
        (!query.sort_to || event.value.date <= query.sort_to))
      return { results, count: results.length }
    },
    chatResponse: {
      answer: 'The archive has dates in separate years [1] [2].',
      sources: [{ id: 17, title: 'Archived lease' }, { id: 18, title: 'Future policy' }],
      citations: [1, 2], grounded: true, intelligence: { accepted: { date: 2 }, pending: {} },
    },
  })
  await page.goto('/#/calendar')
  await page.getByLabel('Document view').selectOption('4')
  await page.getByLabel('Date role').selectOption('expiry')
  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ view_id: '4', role: 'expiry' })
  await expect(page.locator('.agenda-event').getByText('Unrelated current policy', { exact: true })).toBeVisible()

  await page.getByLabel('Search or run a command').fill('Find the dates in these documents')
  await page.getByRole('button', { name: 'Ask your documents' }).click()
  const action = page.getByRole('link', { name: /Open 2 calendar dates/ })
  await expect(action).toHaveAttribute('href', '#/calendar?document_ids=17,18')
  await action.click()
  await expect(page).toHaveURL(/#\/calendar\?document_ids=17,18$/)
  await expect(page.getByRole('dialog', { name: 'Ask your documents' })).toBeHidden()
  await expect(page.locator('.month-grid')).toHaveCount(0)
  await expect(page.getByRole('navigation', { name: 'Calendar period' })).toHaveCount(0)
  await expect(page.getByLabel('Document view')).toHaveCount(0)
  await expect(page.getByLabel('Date role')).toHaveValue('')
  await expect(page.locator('.agenda-event')).toHaveCount(2)
  await expect(page.locator('.agenda-event').filter({ hasText: 'Archived lease' })).toContainText('2024')
  await expect(page.locator('.agenda-event').filter({ hasText: 'Future policy' })).toContainText('2028')
  await expect(page.locator('.agenda-event').filter({ hasText: 'Unrelated current policy' })).toHaveCount(0)
  expect(intelligenceQueries.at(-1)).toMatchObject({ document_ids: '17,18', status: 'accepted', type: 'date', page: '1', page_size: '500' })
  for (const key of ['view_id', 'role', 'sort_from', 'sort_to']) expect(intelligenceQueries.at(-1)).not.toHaveProperty(key)

  await page.getByLabel('Date role').selectOption('expiry')
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  const filteredResearchURL = page.url()
  await page.evaluate(() => { location.hash = '#/calendar?document_ids=19' })
  await expect(page.getByLabel('Date role')).toHaveValue('')
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  await expect(page.locator('.agenda-event')).toContainText('Different research document')
  await expect(page.locator('.agenda-event')).toContainText('2031')
  expect(intelligenceQueries.at(-1)).toMatchObject({ document_ids: '19', page: '1' })
  expect(intelligenceQueries.at(-1)).not.toHaveProperty('role')

  await page.goBack()
  await expect(page).toHaveURL(filteredResearchURL)
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  await expect(page.getByLabel('Date role')).toHaveValue('expiry')
  const fullCalendar = page.getByRole('link', { name: 'Open full calendar', exact: true })
  await expect(fullCalendar).toHaveAttribute('href', '#/calendar')
  await fullCalendar.click()
  await expect(page).toHaveURL(/#\/calendar$/)
  await expect(page.locator('.month-grid')).toBeVisible()
  await expect(page.getByLabel('Document view')).toHaveValue('')
  await expect(page.getByLabel('Date role')).toHaveValue('')
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  await expect(page.locator('.agenda-event')).toContainText('Unrelated current policy')
  expect(intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-09-01', sort_to: '2026-09-30' })
  expect(intelligenceQueries.at(-1)).not.toHaveProperty('document_ids')
})

test('keeps calendar date precision and explains model confidence without navigating', async ({ page }, testInfo) => {
  const dates = [
    {
      id: 91, document_id: 17, document_title: 'Archived lease', role: 'expiry',
      value: { date: '2024-02-14', precision: 'day' }, reviewed_at: 1708041600,
      confidence: 0.97, evidence_text: 'The lease expired on 14 February 2024.',
    },
    {
      id: 92, document_id: 18, document_title: 'Annual service schedule', role: 'service',
      value: { date: '2026-06-01', precision: 'month' }, reviewed_at: null,
      confidence: 0.92, evidence_text: 'The next service is due in June 2026; no day is specified.',
    },
    {
      id: 93, document_id: 19, document_title: 'Long-term coverage plan', role: 'renewal',
      value: { date: '2028-01-01', precision: 'year' }, reviewed_at: 1780200000,
      confidence: 0.88, evidence_text: 'Coverage renews in 2028; no month or day is specified.',
    },
  ].map(event => ({ ...event, type: 'date', status: 'accepted' }))
  await mockAPI(page, { filingTreeChosen: true, intelligence: dates })
  await page.goto('/#/calendar?document_ids=17,18,19')
  await expect(page.locator('.agenda-event')).toHaveCount(3)
  const day = page.locator('.agenda-event').filter({ hasText: 'Archived lease' })
  const month = page.locator('.agenda-event').filter({ hasText: 'Annual service schedule' })
  const year = page.locator('.agenda-event').filter({ hasText: 'Long-term coverage plan' })
  const groups = page.locator('.feed-day')
  await expect(groups).toHaveCount(3)
  await expect(groups.nth(0)).toContainText('Feb 14')
  await expect(groups.nth(1)).toHaveText('June 2026')
  await expect(groups.nth(2)).toHaveText('2028')
  await expect(month).not.toContainText(/\b0?1\b/)
  await expect(month).not.toContainText(/\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)\b/)
  await expect(year).not.toContainText(/\bJan(?:uary)?\b|\b0?1\b/)
  await expect(year).not.toContainText(/\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)\b/)
  const confidence = month.getByText('Model confidence: 92%', { exact: true })
  await expect(confidence).toBeHidden()

  const source = month.locator('.date-details summary')
  if (testInfo.project.use.hasTouch) await source.tap()
  else { await source.focus(); await page.keyboard.press('Enter') }
  await expect(month.getByText('“The next service is due in June 2026; no day is specified.”', { exact: true })).toBeVisible()
  await expect(confidence).toBeVisible()
  await expect(page).toHaveURL(/#\/calendar\?document_ids=17,18,19$/)
  await month.getByRole('link', { name: 'Annual service schedule', exact: true }).click()
  await expect(page).toHaveURL(/#\/doc\/18$/)
})

test('keeps partial dates out of exact day cells', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-01-15T12:00:00Z'))
  const intelligenceQueries = []
  await mockAPI(page, {
    filingTreeChosen: true, intelligenceQueries,
    intelligence: [
      { id: 94, document_id: 20, document_title: 'Service plan', value: { date: '2026-01-01', precision: 'day' } },
      { id: 95, document_id: 20, document_title: 'Service plan', value: { date: '2026-01-01', precision: 'month' } },
      { id: 96, document_id: 22, document_title: 'Yearly coverage plan', value: { date: '2026-01-01', precision: 'year' } },
    ].map(event => ({ ...event, type: 'date', role: 'due', status: 'accepted', confidence: 0.95 })),
  })
  await page.goto('/#/calendar?month=2026-01')
  await expect(page.locator('.agenda-event')).toHaveCount(3)
  const grid = page.locator('.month-grid')
  await expect(grid.locator('a[href="#/doc/20"]')).toBeVisible()
  await expect(grid.locator('a[href="#/doc/22"]')).toHaveCount(0)
  await expect(grid.locator('.day.has-events')).toHaveCount(1)
  await grid.getByRole('button', { name: 'Show dates for Jan 1, 2026', exact: true }).click()
  await expect(page.locator('.feed-group.focused .agenda-event')).toHaveCount(1)
  const groups = page.locator('.feed-day')
  await expect(groups).toHaveCount(3)
  await expect(groups.nth(0)).toContainText('Jan 1')
  await expect(groups.nth(1)).toHaveText('January 2026')
  await expect(groups.nth(2)).toHaveText('2026')
  expect(intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-01-01', sort_to: '2026-01-31' })
})

test('keeps Views, Automations, and Calendar workspaces the same width', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  const workspaceWidth = async (route, selector) => {
    await page.goto(route)
    const workspace = page.locator(selector)
    await expect(workspace).toBeVisible()
    const box = await workspace.boundingBox()
    return box.width
  }

  const viewsWidth = await workspaceWidth('/#/views', '.views-page > .rule-workspace')
  const automationsWidth = await workspaceWidth('/#/automations', '.automations-page > .rule-workspace')
  const calendarWidth = await workspaceWidth('/#/calendar', '.calendar-page > .rule-workspace')
  expect(Math.abs(viewsWidth - calendarWidth)).toBeLessThan(1)
  expect(Math.abs(automationsWidth - calendarWidth)).toBeLessThan(1)
})

test('keeps the current calendar month by default and offers rolling day ranges', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-10-10T12:00:00Z'))
  const intelligenceQueries = []
  const dates = ['2026-10-10', '2026-10-23', '2026-10-24', '2026-11-06', '2026-11-08', '2026-11-09'].map((date, index) => ({
    id: index + 1, document_id: index + 100, document_title: `Calendar date ${date}`,
    type: 'date', role: 'due', status: 'accepted', value: { date, precision: 'day' },
  }))
  await mockAPI(page, {
    filingTreeChosen: true, intelligenceQueries,
    intelligence: query => {
      const results = dates.filter(event =>
        (!query.sort_from || event.value.date >= query.sort_from) &&
        (!query.sort_to || event.value.date <= query.sort_to))
      return { results, count: results.length }
    },
  })
  await page.goto('/#/calendar')

  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-10-01', sort_to: '2026-10-31' })
  await expect(page.locator('.day:not(.outside) button.day-number')).toHaveCount(31)
  await expect(page.locator('.range-title')).toHaveText('October 2026')
  await expect(page.getByRole('link', { name: 'October, current calendar month', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: '30 Days', exact: true })).not.toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: '2 Weeks', exact: true })).not.toHaveAttribute('aria-current', 'page')
  await expect(page.locator('.agenda-event')).toHaveCount(3)

  await page.getByRole('link', { name: '30 Days', exact: true }).click()
  await expect(page).toHaveURL(/#\/calendar\?start=2026-10-10&days=30$/)
  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-10-10', sort_to: '2026-11-08' })
  await expect(page.locator('.day:not(.outside) button.day-number')).toHaveCount(30)
  await expect(page.locator('.range-title')).toContainText('Oct 10 – Nov 8, 2026')
  await expect(page.getByRole('link', { name: '30 Days', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: 'Return to October', exact: true })).not.toHaveAttribute('aria-current', 'page')
  await expect(page.locator('.agenda-event')).toHaveCount(5)

  await page.getByRole('link', { name: '2 Weeks', exact: true }).click()
  await expect(page).toHaveURL(/#\/calendar\?start=2026-10-10&days=14$/)
  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-10-10', sort_to: '2026-10-23' })
  await expect(page.locator('.day:not(.outside) button.day-number')).toHaveCount(14)
  const reset = page.getByRole('link', { name: 'Return to October', exact: true })
  await expect(reset).not.toHaveAttribute('aria-current', 'page')
  await expect(page.locator('.range-title')).toHaveText('Oct 10 – Oct 23, 2026')
  await expect(page.getByRole('link', { name: '2 Weeks', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.locator('.agenda-event')).toHaveCount(2)

  await page.getByRole('button', { name: 'Next 14 days', exact: true }).click()
  await expect(page).toHaveURL(/#\/calendar\?start=2026-10-24&days=14$/)
  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-10-24', sort_to: '2026-11-06' })
  await expect(page.locator('.agenda-event')).toHaveCount(2)
  await reset.click()
  await expect(page).toHaveURL(/#\/calendar$/)
  await expect.poll(() => intelligenceQueries.at(-1)).toMatchObject({ sort_from: '2026-10-01', sort_to: '2026-10-31' })
  await expect(page.locator('.range-title')).toHaveText('October 2026')
  await expect(page.locator('.day:not(.outside) button.day-number')).toHaveCount(31)
  await expect(page.getByRole('link', { name: 'October, current calendar month', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: '30 Days', exact: true })).not.toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('link', { name: '2 Weeks', exact: true })).not.toHaveAttribute('aria-current', 'page')
})

test('highlights a grid day and scrolls its complete feed group without leaving the range', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-01-15T12:00:00Z'))
  const intelligenceQueries = []
  const dates = [
    { document_id: 17, document_title: 'Home insurance renewal', reviewed_at: 1767225600 },
    { document_id: 18, document_title: 'Car insurance policy' },
    { document_id: 19, document_title: 'Storage rental agreement' },
    { document_id: 20, document_title: 'Equipment protection cover' },
    { document_id: 21, document_title: 'Next-day expiry', value: { date: '2026-01-02', precision: 'day' } },
  ].map((event, index) => ({
    id: index + 1, type: 'date', status: 'accepted', role: 'expiry', view_id: 4,
    confidence: 0.92, reviewed_at: null, value: { date: '2026-01-01', precision: 'day' }, ...event,
  }))
  await mockAPI(page, {
    filingTreeChosen: true, intelligenceQueries,
    savedViews: [{ id: 4, name: 'Household policies', filter_json: '{"q":"policy"}' }],
    intelligence: query => {
      const results = dates.filter(event =>
        (!query.view_id || String(event.view_id) === query.view_id) &&
        (!query.role || event.role === query.role) &&
        (!query.sort_from || event.value.date >= query.sort_from) &&
        (!query.sort_to || event.value.date <= query.sort_to))
      return { results, count: results.length }
    },
  })
  await page.goto('/#/calendar?start=2026-01-01&days=30')
  await page.getByLabel('Document view').selectOption('4')
  await page.getByLabel('Date role').selectOption('expiry')
  await expect(page.locator('.agenda-event')).toHaveCount(5)
  expect(intelligenceQueries.at(-1)).toMatchObject({
    view_id: '4', role: 'expiry', sort_from: '2026-01-01', sort_to: '2026-01-30',
  })

  const rangeURL = page.url()
  const requestCount = intelligenceQueries.length
  const dayButton = page.getByRole('button', { name: 'Show dates for Jan 1, 2026', exact: true })
  const dayCell = page.locator('.day').filter({ has: dayButton })
  const group = page.locator('.feed-group[data-feed-date="2026-01-01"]')
  await expect(dayCell.locator('a[href^="#/doc/"]')).toHaveCount(3)
  await expect(dayCell.getByRole('button', { name: '+1 more', exact: true })).toBeVisible()
  await expect(group.locator('.agenda-event')).toHaveCount(4)

  const agenda = page.locator('.agenda-list')
  await agenda.evaluate(element => {
    element.style.height = '140px'
    element.style.flex = 'none'
    element.scrollTop = element.scrollHeight
  })
  await expect.poll(() => agenda.evaluate(element => element.scrollTop)).toBeGreaterThan(0)
  await dayButton.click()
  await expect(dayButton).toHaveAttribute('aria-pressed', 'true')
  await expect(dayCell).toHaveClass(/selected/)
  await expect(group).toHaveClass(/focused/)
  await expect.poll(() => agenda.evaluate(element => element.scrollTop)).toBe(0)
  await agenda.evaluate(element => { element.scrollTop = element.scrollHeight })
  await dayCell.getByRole('button', { name: '+1 more', exact: true }).click()
  await expect.poll(() => agenda.evaluate(element => element.scrollTop)).toBe(0)
  await expect(page).toHaveURL(rangeURL)
  expect(intelligenceQueries).toHaveLength(requestCount)
})

test('pages a directly linked day agenda and resets its page when the role changes', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-01-15T12:00:00Z'))
  const intelligenceQueries = []
  const dates = Array.from({ length: 501 }, (_, index) => ({
    id: index + 1, document_id: index + 100, document_title: `Policy ${index + 1}`,
    type: 'date', status: 'accepted', role: index % 2 ? 'renewal' : 'expiry', confidence: 0.99,
    value: { date: '2026-01-01', precision: 'day' }, evidence_text: `Policy ${index + 1} changes on 1 January 2026.`,
  }))
  await mockAPI(page, {
    filingTreeChosen: true, intelligenceQueries,
    intelligence: query => {
      const rows = dates.filter(event => (!query.role || event.role === query.role) &&
        (!query.sort_from || event.value.date >= query.sort_from) &&
        (!query.sort_to || event.value.date <= query.sort_to))
      const offset = (Number(query.page || 1) - 1) * Number(query.page_size)
      return { count: rows.length, results: rows.slice(offset, offset + Number(query.page_size)) }
    },
  })
  await page.goto('/#/calendar?date=2026-01-01')
  await expect(page.locator('.month-grid')).toHaveCount(0)
  await expect(page.locator('.agenda-event')).toHaveCount(500)
  await expect(page.getByRole('button', { name: 'Previous', exact: true })).toBeDisabled()
  await page.getByRole('button', { name: 'Next', exact: true }).click()
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  await expect(page.locator('.agenda-event')).toContainText('Policy 501')
  await expect(page.getByRole('button', { name: 'Next', exact: true })).toBeDisabled()
  expect(intelligenceQueries.at(-1)).toMatchObject({ precision: 'day', sort_from: '2026-01-01', sort_to: '2026-01-01', page: '2', page_size: '500' })
  await page.getByLabel('Date role').selectOption('expiry')
  await expect(page.locator('.agenda-event')).toHaveCount(251)
  expect(intelligenceQueries.at(-1)).toMatchObject({ role: 'expiry', precision: 'day', sort_from: '2026-01-01', sort_to: '2026-01-01', page: '1' })
  await expect(page.getByRole('navigation', { name: 'Date pages' })).toHaveCount(0)
  await page.getByRole('link', { name: 'Back to Calendar', exact: true }).click()
  await expect(page.locator('.month-grid')).toBeVisible()
  await expect(page.getByLabel('Date role')).toHaveValue('expiry')
  await page.goto('/#/calendar?date=2026-01-02&role=expiry')
  await expect(page.getByText('No dates this day', { exact: true })).toBeVisible()
  await expect(page.locator('.month-grid')).toHaveCount(0)
  expect(intelligenceQueries.at(-1)).toMatchObject({ role: 'expiry', precision: 'day', sort_from: '2026-01-02', sort_to: '2026-01-02', page: '1' })
})

test('pages all scoped calendar dates and resets pagination when the role changes', async ({ page }) => {
  const intelligenceQueries = []
  let shrinkCount = false
  const dates = Array.from({ length: 501 }, (_, index) => ({
    id: index + 1, document_id: 17, document_title: 'Multi-year document',
    type: 'date', status: 'accepted', role: index % 2 ? 'renewal' : 'expiry', confidence: 0.99,
    value: { date: `${2024 + Math.floor(index / 336)}-${String(Math.floor(index / 28) % 12 + 1).padStart(2, '0')}-${String(index % 28 + 1).padStart(2, '0')}` },
    evidence_text: `Date occurrence ${index + 1}.`,
  }))
  await mockAPI(page, {
    filingTreeChosen: true, intelligenceQueries,
    intelligence: query => {
      let rows = dates.filter(event => !query.role || event.role === query.role)
      if (shrinkCount) rows = rows.slice(0, 1)
      const offset = (Number(query.page || 1) - 1) * Number(query.page_size)
      return { count: rows.length, results: rows.slice(offset, offset + Number(query.page_size)) }
    },
  })
  await page.goto('/#/calendar?document_ids=17')
  await expect(page.locator('.agenda-event')).toHaveCount(500)
  await expect(page.getByRole('button', { name: 'Previous', exact: true })).toBeDisabled()
  await page.getByRole('button', { name: 'Next', exact: true }).click()
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  await expect(page.locator('.agenda-event')).toContainText('Date occurrence 501.')
  expect(intelligenceQueries.at(-1)).toMatchObject({ page: '2' })
  await expect(page.getByRole('button', { name: 'Next', exact: true })).toBeDisabled()
  await page.getByRole('button', { name: 'Previous', exact: true }).click()
  await expect(page.locator('.agenda-event')).toHaveCount(500)
  await page.getByRole('button', { name: 'Next', exact: true }).click()
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  await page.getByLabel('Date role').selectOption('expiry')
  await expect(page.locator('.agenda-event')).toHaveCount(251)
  expect(intelligenceQueries.at(-1)).toMatchObject({ role: 'expiry', page: '1' })
  await page.getByLabel('Date role').selectOption('')
  await expect(page.locator('.agenda-event')).toHaveCount(500)
  const beforeShrink = intelligenceQueries.length
  shrinkCount = true
  await page.getByRole('button', { name: 'Next', exact: true }).click()
  await expect(page.locator('.agenda-event')).toHaveCount(1)
  await expect(page.locator('.agenda-event')).toContainText('Date occurrence 1.')
  expect(intelligenceQueries.slice(beforeShrink).map(query => query.page)).toEqual(['2', '1'])
  await expect(page.getByRole('navigation', { name: 'Date pages' })).toHaveCount(0)
  for (const query of intelligenceQueries) {
    expect(query).toMatchObject({ document_ids: '17', status: 'accepted', type: 'date', page_size: '500' })
    expect(query).not.toHaveProperty('sort_from')
    expect(query).not.toHaveProperty('sort_to')
  }
})

test('shows scoped calendar loading and retry before its empty state', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  let pending
  await page.route('**/api/intelligence/?*', route => { pending = route })
  await page.goto('/#/calendar?document_ids=17')
  await expect.poll(() => !!pending).toBe(true)
  await expect(page.locator('.agenda-skeleton').first()).toBeVisible()
  await expect(page.locator('.agenda-empty')).toHaveCount(0)
  await pending.fulfill({ status: 503, json: { error: 'Date service unavailable' } })
  await expect(page.getByText('Date service unavailable', { exact: true })).toBeVisible()
  await expect(page.locator('.agenda-event')).toHaveCount(0)
  pending = undefined
  await page.getByRole('button', { name: 'Retry', exact: true }).click()
  await expect.poll(() => !!pending).toBe(true)
  await pending.fulfill({ json: { results: [], count: 0 } })
  await expect(page.getByText('No matching dates', { exact: true })).toBeVisible()
  await expect(page.locator('.agenda-empty')).not.toContainText('this month')
  await expect(page.getByText('Date service unavailable', { exact: true })).toHaveCount(0)
  await expect(page.locator('.month-grid')).toHaveCount(0)
})

test('clears live document dates before showing a trashed document', async ({ page }) => {
  const now = Math.floor(Date.now() / 1000)
  const renewalDate = new Date((now + 7 * 86400) * 1000).toISOString().slice(0, 10)
  const intelligenceQueries = []
  await mockAPI(page, {
    filingTreeChosen: true,
    capabilities: ['archive_intelligence'],
    intelligenceQueries,
    documentDetails: {
      42: { document: { title: 'Live renewal notice' } },
    },
    trashDocuments: [{
      id: 31,
      title: 'Trashed renewal notice',
      mime_type: 'application/pdf',
      trashed_at: now - 86400,
      deletes_at: now + 29 * 86400,
    }],
    intelligence: query => ({
      results: query.document_ids === '42'
        ? [{
            id: 9,
            document_id: 42,
            document_title: 'Live renewal notice',
            type: 'date',
            role: 'renewal',
            status: 'accepted',
            reviewed_at: now,
            value: { date: renewalDate, precision: 'day' },
            sort_value: renewalDate,
          }]
        : [],
    }),
  })
  await page.goto('/#/doc/42')
  const dates = page.locator('.document-dates')
  await expect(dates).toContainText('Renewal')
  await expect(dates.getByRole('button', { name: 'Add to calendar', exact: true })).toBeVisible()

  await page.evaluate(() => { location.hash = '#/doc/31' })
  await expect(page.getByRole('heading', { name: 'Trashed renewal notice', exact: true })).toBeVisible()
  await expect(page.getByRole('region', { name: 'Trashed document', exact: true })).toBeVisible()
  await expect(page.locator('.document-dates')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Add to calendar', exact: true })).toHaveCount(0)
  expect(intelligenceQueries.filter(query => query.document_ids === '31')).toHaveLength(0)
})

test('does not carry an unsent access choice to the next document', async ({ page }) => {
  await mockAPI(page, {
    documentDetails: {
      42: { document: { title: 'Lease agreement' } },
      43: { document: { title: 'Insurance policy' } },
    },
  })
  await page.route('**/api/acls/document/*', route => route.fulfill({ json: {
    results: [],
    principals: [{ kind: 'user', id: 7, name: 'Member A', email: 'member@example.test' }],
  } }))
  await page.goto('/#/doc/42')
  await page.getByRole('button', { name: 'Access', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Document access' })
  await dialog.getByLabel('Person or group').selectOption('user:7')
  await dialog.getByLabel('Access level').selectOption('7')
  await dialog.getByRole('button', { name: 'Close access' }).click()

  await page.evaluate(() => { location.hash = '#/doc/43' })
  await expect(page.getByRole('heading', { name: 'Insurance policy', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Access', exact: true }).click()
  await expect(dialog.getByLabel('Person or group')).toHaveValue('')
  await expect(dialog.getByLabel('Access level')).toHaveValue('1')
  await expect(dialog.getByRole('button', { name: 'Add' })).toBeDisabled()
})

test('opens a readable Trash document without overlapping actions and restores its live controls', async ({ page }, testInfo) => {
  const now = Math.floor(Date.now() / 1000)
  const title = 'Household insurance renewal and equipment protection schedule for September 2026.pdf'
  const apiRequests = []
  const restoreRequests = []
  await mockAPI(page, {
    filingTreeChosen: true, userID: 7, userRole: 'member', capabilities: ['share_links'],
    apiRequests, restoreRequests,
    documentContent: 'Policy number 1234. Equipment and household cover renewal schedule.',
    trashDocuments: [{
      id: 31, owner_id: 7, title, mime_type: 'application/pdf', original_size: 2048,
      sensitivity: 'restricted', trashed_at: now - 86400, deletes_at: now + 29 * 86400,
      jd_category_code: 49, jd_category_name: 'Inbox',
    }],
  })
  await page.goto('/#/trash')
  const row = page.locator('.trash-row').filter({ hasText: title })
  const documentLink = row.locator('.trash-document')
  const actions = row.locator('.trash-actions')
  await expect(documentLink).toHaveAttribute('href', '#/doc/31')
  await expect(documentLink).toContainText(title)
  await expect(documentLink.getByRole('button')).toHaveCount(0)
  await expect(documentLink.locator('.filing-code')).toHaveText('49')
  await expect(documentLink.locator('.trash-meta')).toContainText('was filed under Inbox')
  await expect(actions.getByRole('button', { name: 'Restore', exact: true })).toBeVisible()
  await expect(actions.getByRole('button', { name: 'Delete permanently', exact: true })).toBeVisible()
  const linkBox = await documentLink.boundingBox()
  const actionsBox = await actions.boundingBox()
  const rowBox = await row.boundingBox()
  const viewport = page.viewportSize()
  expect(rowBox.x + rowBox.width).toBeLessThanOrEqual(viewport.width)
  if (viewport.width <= 700) expect(actionsBox.y).toBeGreaterThanOrEqual(linkBox.y + linkBox.height)
  else expect(actionsBox.x).toBeGreaterThanOrEqual(linkBox.x + linkBox.width)
  expect(await documentLink.evaluate(element => element.scrollWidth <= element.clientWidth)).toBe(true)
  // The document link covers the row's empty space; recovery controls stay on top.
  const hrefAt = (x, y) => page.evaluate(([px, py]) => document.elementFromPoint(px, py)?.closest('a, button')?.getAttribute('href') ?? 'button', [x, y])
  expect(await hrefAt(rowBox.x + rowBox.width - 4, rowBox.y + 4)).toBe('#/doc/31')
  const restoreBox = await actions.getByRole('button', { name: 'Restore', exact: true }).boundingBox()
  expect(await hrefAt(restoreBox.x + restoreBox.width / 2, restoreBox.y + restoreBox.height / 2)).toBe('button')
  await page.screenshot({ path: testInfo.outputPath('trash-list.png'), fullPage: true })
  if (testInfo.project.use.hasTouch) await documentLink.tap()
  else { await documentLink.focus(); await page.keyboard.press('Enter') }
  await expect(page).toHaveURL(/#\/doc\/31$/)
  await expect(page.getByRole('heading', { name: title, exact: true })).toBeVisible()
  const trashNotice = page.getByRole('region', { name: 'Trashed document', exact: true })
  await expect(trashNotice.getByRole('heading', { name: 'Document in Trash', exact: true })).toBeVisible()
  await expect(trashNotice).toContainText('Read-only. Deletes permanently')
  await expect(trashNotice).toContainText('Restore to make changes.')
  await expect(page.getByRole('link', { name: 'Back to Trash', exact: true })).toHaveAttribute('href', '#/trash')
  await expect(page.getByRole('link', { name: 'Download', exact: true })).toHaveAttribute('href', '/download/31')
  await expect(page.getByTitle('Rename', { exact: true })).toHaveCount(0)
  await expect(page.locator('.detail select')).toHaveCount(0)
  for (const name of ['Edit tags', 'Edit correspondent', 'Edit languages', 'Share', 'Access', 'Trash']) {
    await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0)
  }
  const preview = page.locator('.preview')
  await expect(preview.locator('iframe')).toHaveCount(0)
  await expect(page.locator('.extracted')).toHaveAttribute('aria-hidden', 'true')
  await preview.getByRole('button', { name: 'Reveal preview', exact: true }).click()
  await expect(preview.locator('iframe')).toHaveAttribute('src', '/preview/31?reveal=1')
  await expect(page.locator('.extracted')).toHaveAttribute('aria-hidden', 'false')
  const liveOnlyPaths = ['/api/documents/31/versions/', '/api/documents/31/similar', '/api/acls/document/31']
  expect(apiRequests.filter(request => liveOnlyPaths.includes(request.path))).toEqual([])
  await page.screenshot({ path: testInfo.outputPath('trashed-document.png'), fullPage: true })
  await page.getByRole('button', { name: 'Restore', exact: true }).click()
  await expect(page.getByTitle('Rename', { exact: true })).toBeVisible()
  await expect(page.getByLabel('Sensitivity')).toHaveValue('restricted')
  await expect(page.getByRole('button', { name: 'Edit languages', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Share', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Restore', exact: true })).toHaveCount(0)
  await expect(trashNotice).toHaveCount(0)
  await expect(page).toHaveURL(/#\/doc\/31$/)
  expect(restoreRequests).toEqual([31])
  expect(apiRequests.some(request => request.path === '/api/acls/document/31')).toBe(false)
  await page.getByRole('tab', { name: /^Versions/ }).click()
  await page.getByRole('tab', { name: 'Similar documents' }).click()
  await page.getByRole('button', { name: 'Access', exact: true }).click()
  await expect(page.getByRole('dialog', { name: 'Document access' })).toBeVisible()
  await expect.poll(() => apiRequests.map(request => request.path)).toEqual(expect.arrayContaining(liveOnlyPaths))
})

test('confirms permanent deletion from Trash detail and retains the document after an error', async ({ page }) => {
  const apiRequests = []
  const permanentDeleteRequests = []
  const failPaths = ['/api/trash/31']
  const now = Math.floor(Date.now() / 1000)
  await mockAPI(page, {
    filingTreeChosen: true, apiRequests, permanentDeleteRequests,
    failPaths, failureMessage: 'Storage is unavailable; try again.',
    trashDocuments: [{ id: 31, owner_id: 2, title: 'Old insurance notice', mime_type: 'application/pdf', trashed_at: now - 86400, deletes_at: now + 86400 }],
  })
  await page.goto('/#/doc/31')
  await expect(page.getByRole('button', { name: 'Restore', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Delete permanently', exact: true }).click()
  const dialog = page.getByRole('alertdialog', { name: 'Delete permanently?', exact: true })
  await expect(dialog).toContainText('Old insurance notice')
  await expect(dialog).toContainText('This cannot be undone.')
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  expect(apiRequests.filter(request => request.method === 'DELETE')).toEqual([])
  await page.getByRole('button', { name: 'Delete permanently', exact: true }).click()
  await dialog.getByRole('button', { name: 'Delete permanently', exact: true }).click()
  await expect(page.getByText('Storage is unavailable; try again.', { exact: true })).toBeVisible()
  await expect(dialog).toBeVisible()
  await expect(page).toHaveURL(/#\/doc\/31$/)
  failPaths.length = 0
  await dialog.getByRole('button', { name: 'Delete permanently', exact: true }).click()
  await expect(page).toHaveURL(/#\/trash$/)
  await expect(page.getByText('Trash is empty.', { exact: true })).toBeVisible()
  expect(permanentDeleteRequests).toEqual([31])
  expect(apiRequests.filter(request => request.path === '/api/trash/31' && request.method === 'DELETE')).toHaveLength(2)
})

for (const scenario of [
  { name: 'its retention deadline has passed', userRole: 'admin', ownerID: 7, expiresIn: -1 },
  { name: 'the reader is not its owner', userRole: 'member', ownerID: 8, expiresIn: 86400 },
]) {
  test(`does not offer Restore in Trash detail when ${scenario.name}`, async ({ page }) => {
    const now = Math.floor(Date.now() / 1000)
    await mockAPI(page, {
      filingTreeChosen: true, userID: 7, userRole: scenario.userRole,
      trashDocuments: [{ id: 31, owner_id: scenario.ownerID, title: 'Read-only trashed document', mime_type: 'application/pdf', trashed_at: now - 31 * 86400, deletes_at: now + scenario.expiresIn }],
    })
    await page.goto('/#/doc/31')
    await expect(page.getByRole('heading', { name: 'Read-only trashed document', exact: true })).toBeVisible()
    await expect(page.getByRole('button', { name: 'Restore', exact: true })).toHaveCount(0)
    await expect(page.getByRole('link', { name: 'Back to Trash', exact: true })).toBeVisible()
  })
}

test('Trash can recover a later page, return from detail and refill the previous page', async ({ page }) => {
  const now = Math.floor(Date.now() / 1000)
  const restoreRequests = []
  const trashDocuments = Array.from({ length: 52 }, (_, i) => ({
    id: i + 1, title: `Statement ${i + 1}`, trashed_at: now - 3600, deletes_at: now + 86400,
  }))
  await mockFilingSystems(page, { trashDocuments, restoreRequests })
  await page.goto('/#/trash?system=S02')
  const rows = page.locator('.trash-row')
  await expect(rows).toHaveCount(50)
  await rows.first().getByRole('button', { name: 'Restore', exact: true }).click()
  await expect(rows.last()).toContainText('Statement 51')
  await page.getByRole('button', { name: 'Next page' }).click()
  const last = page.getByRole('link', { name: 'Statement 52', exact: true })
  await last.click()
  await page.getByRole('link', { name: 'Back to Trash' }).click()
  await expect(page).toHaveURL(/#\/trash\?page=2&system=S02$/)
  await expect(last).toBeVisible()
  await page.getByRole('button', { name: 'Restore', exact: true }).click()
  await expect(page).toHaveURL(/#\/trash\?system=S02$/)
  await expect(rows).toHaveCount(50)
  await expect(rows.last()).toContainText('Statement 51')
  expect(restoreRequests).toEqual([1, 52])
})

test('Trash offers Retry instead of claiming an unreadable archive is empty', async ({ page }) => {
  const failPaths = ['/api/trash/']
  await mockAPI(page, { filingTreeChosen: true, failPaths })
  await page.goto('/#/trash')
  await expect(page.getByRole('alert')).toContainText('forced request failure')
  await expect(page.getByText('Trash is empty.', { exact: true })).toHaveCount(0)
  failPaths.length = 0
  await page.getByRole('button', { name: 'Retry', exact: true }).click()
  await expect(page.getByText('Trash is empty.', { exact: true })).toBeVisible()
})

test('confirms permanent Trash deletion before removing rows', async ({ page }) => {
  const permanentDeleteRequests = []
  const emptyTrashRequests = []
  const trashedAt = Math.floor(Date.now() / 1000) - (2 * 24 * 60 * 60)
  await mockAPI(page, {

    filingTreeChosen: true,
    permanentDeleteRequests,
    emptyTrashRequests,
    trashDocuments: [{
      id: 31,
      title: 'Old electricity bill',
      mime_type: 'application/pdf',
      original_size: 2048,
      created_at: trashedAt - 100,
      trashed_at: trashedAt - (23 * 24 * 60 * 60),
      deletes_at: Math.floor(Date.now() / 1000) + (5 * 24 * 60 * 60),
      jd_category_code: 49,
      jd_category_name: 'Inbox',
    }, {
      id: 32,
      title: 'Old insurance notice',
      mime_type: 'application/pdf',
      original_size: 4096,
      created_at: trashedAt - 200,
      trashed_at: trashedAt,
      deletes_at: trashedAt + (30 * 24 * 60 * 60),
      jd_category_code: 73,
      jd_category_name: 'Receipts',
    }, {
      id: 33,
      title: 'Expired tax notice',
      mime_type: 'application/pdf',
      original_size: 1024,
      created_at: trashedAt - (31 * 24 * 60 * 60),
      trashed_at: trashedAt - (31 * 24 * 60 * 60),
      deletes_at: trashedAt - (24 * 60 * 60),
      jd_category_code: 25,
      jd_category_name: 'Tax',
    }],
  })
  await page.goto('/#/trash')

  const retention = 'Deleted documents wait here for 30 days. Restore puts one back where it was filed.'
  const workspace = page.getByRole('region', { name: 'Trash', exact: true })
  await expect(workspace.getByText(retention)).toBeVisible()
  const emptyButton = workspace.getByRole('button', { name: /Empty trash/ })
  await expect(emptyButton).toBeEnabled()
  await expect(emptyButton.locator('.trash-count')).toHaveText('3')
  await expect(workspace.locator('.rule-workspace-header')).toContainText(retention)
  const urgentRow = workspace.locator('.trash-row').filter({ hasText: 'Old electricity bill' })
  await expect(urgentRow).toContainText(/PDF\s·\s2 KB/)
  await expect(urgentRow.getByTitle('was filed under 49 Inbox', { exact: true })).toHaveText('49')
  await expect(urgentRow.locator('.trash-meta')).toHaveText(/^PDF\s·\s2 KB\s·\strashed .+\s·\swas filed under Inbox$/)
  await expect(urgentRow.locator('.deletion-chip')).toHaveText('Deletes in 5 days')
  await expect(urgentRow.locator('.deletion-chip')).toHaveClass(/urgent/)
  await expect(urgentRow.getByRole('button', { name: 'Restore', exact: true })).toHaveClass(/restore-action/)
  await expect(urgentRow.getByRole('button', { name: 'Delete permanently', exact: true })).not.toHaveClass(/danger/)
  const neutralRow = workspace.locator('.trash-row').filter({ hasText: 'Old insurance notice' })
  await expect(neutralRow.locator('.deletion-chip')).toHaveText('Deletes in 28 days')
  await expect(neutralRow.locator('.deletion-chip')).toHaveAttribute('title', /^Deletes [A-Z][a-z]{2} \d{1,2}/)
  await expect(neutralRow.locator('.deletion-chip')).not.toHaveClass(/urgent/)
  const expiredRow = workspace.locator('.trash-row').filter({ hasText: 'Expired tax notice' })
  await expect(expiredRow.locator('.deletion-chip')).toHaveText('Deletion due')
  await expect(expiredRow.getByRole('button', { name: 'Restore' })).toHaveCount(0)

  await page.getByRole('button', { name: 'Delete permanently' }).first().click()
  let dialog = page.getByRole('alertdialog', { name: 'Delete permanently?' })
  await expect(dialog).toContainText('any share link containing it will be revoked')
  await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.locator('button').filter({ hasText: 'Empty trash' }).first().evaluate(button => button.focus())
  await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeFocused()
  for (let step = 0; step < 5; step++) {
    await page.keyboard.press('Tab')
    // Native dialogs may yield to browser chrome, but never to the inert page.
    expect(await dialog.evaluate(element => document.activeElement === document.body || element.contains(document.activeElement))).toBe(true)
  }
  await dialog.getByRole('button', { name: 'Cancel' }).focus()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Delete permanently' }).first()).toBeFocused()
  await expect(page.getByText('Old electricity bill', { exact: true })).toBeVisible()
  expect(permanentDeleteRequests).toEqual([])

  await page.getByRole('button', { name: 'Delete permanently' }).first().click()
  dialog = page.getByRole('alertdialog', { name: 'Delete permanently?' })
  await dialog.getByRole('button', { name: 'Delete permanently' }).click()
  await expect(page.getByText('Old electricity bill', { exact: true })).toHaveCount(0)
  expect(permanentDeleteRequests).toEqual([31])

  await emptyButton.click()
  dialog = page.getByRole('alertdialog', { name: 'Empty Trash?' })
  await expect(dialog).toContainText('All 2 documents you can see in Trash')
  await dialog.getByRole('button', { name: 'Empty trash' }).click()
  await expect(workspace.getByText('Trash is empty.')).toBeVisible()
  await expect(emptyButton).toBeDisabled()
  await expect(emptyButton.locator('.trash-count')).toHaveText('0')
  expect(emptyTrashRequests).toEqual([{ count: 2 }])
})

test('navigation button toggles the sidebar at each breakpoint', async ({ page }) => {
  await mockAPI(page, {

    filingTreeChosen: true,
  })
  await page.goto('/#/dashboard')

  const sidebar = page.locator('#primary-navigation')
  if ((page.viewportSize()?.width || 0) <= 860) {
    await expect(sidebar).toBeHidden()
    const open = page.getByRole('button', { name: 'Open navigation' })
    await expect(open).toHaveAttribute('aria-expanded', 'false')
    await open.click()
    await expect(sidebar).toBeVisible()
    await expect(page.getByRole('button', { name: 'Close navigation' }).last()).toHaveAttribute('aria-expanded', 'true')
    await page.locator('.mobile-nav-veil').click({ position: { x: 350, y: 100 } })
    await expect(sidebar).toBeHidden()
  } else {
    await expect(sidebar).toBeVisible()
    const collapse = page.getByRole('button', { name: 'Collapse navigation' })
    await expect(collapse).toHaveAttribute('aria-expanded', 'true')
    await collapse.click()
    await expect(sidebar).toBeHidden()
    const expand = page.getByRole('button', { name: 'Expand navigation' })
    await expect(expand).toHaveAttribute('aria-expanded', 'false')
    await expand.click()
    await expect(sidebar).toBeVisible()
  }
})

// These cases exercise compiled browser lifetimes. Mocked API responses do not
// establish server-side membership, ACL or credential isolation.
const filingCabinets = [
  { code: 'S01', name: 'First cabinet', is_default: true },
  { code: 'S02', name: 'Second cabinet', is_default: false },
]

async function mockFilingSystems(page, overrides = {}) {
  const options = {
    filingTreeChosen: true,
    systems: { introduced: true, default_system_code: 'S01', results: filingCabinets },
    documentDetails: {
      147: { document: { system_code: 'S01', jd_address: 'S01.13', title: 'First private record' } },
      148: { document: { system_code: 'S02', jd_address: 'S02.13', title: 'Second private record' } },
    },
    ...overrides,
  }
  await mockAPI(page, options)
  const requests = []
  await page.route('**/api/**', async route => {
    const request = route.request()
    const url = new URL(request.url())
    const code = url.searchParams.get('system')
    requests.push({ path: url.pathname, system: code, method: request.method() })
    if (request.method() !== 'GET') return route.fallback()
    if (url.pathname === '/api/documents/') return route.fulfill({ json: {
      count: 1, results: [code === 'S02'
        ? { id: 148, title: 'Second private record', system_code: 'S02', jd_address: 'S02.13' }
        : { id: 147, title: 'First private record', system_code: 'S01', jd_address: 'S01.13' }],
    } })
    if (url.pathname === '/api/jd/categories/') return route.fulfill({ json: {
      results: [{ id: code === 'S02' ? 213 : 113, code: 13, name: `${code || 'Original'} filing`,
        area_code: 10, area_name: `${code || 'Original'} records`, system: false }],
    } })
    if (url.pathname === '/api/stats/') return route.fulfill({ json: {
      documents_total: code === 'S02' ? 19 : 731, inbox_count: 0, pending_approvals: 0, dead_jobs: 0,
    } })
    return route.fallback()
  })
  return { options, requests }
}

async function chooseFilingSystem(page, code) {
  const select = page.getByRole('combobox', { name: 'Current filing system', exact: true })
  if (!await select.isVisible()) await page.getByRole('button', { name: 'Open navigation', exact: true }).click()
  await select.selectOption(code)
  await expect(page).toHaveURL(new RegExp(`system=${code}`))
}

async function paintSettled(page) {
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
}

test('tag management preserves the selected filing system on entry and reload', async ({ page }) => {
  await mockFilingSystems(page)
  const tagSystems = []
  await page.route('**/api/tags/**', route => {
    tagSystems.push(new URL(route.request().url()).searchParams.get('system'))
    return route.fulfill({ json: {
      results: [{ id: 7, name: 'Scoped tag', slug: 'scoped' }], next: null,
    } })
  })
  await page.goto('/#/doc/148?system=S02')
  const documentTags = page.locator('.document-tags')
  await expect(documentTags.getByRole('link', { name: 'Manage tags' })).toHaveCount(0)
  await documentTags.getByRole('button', { name: 'Edit tags' }).click()
  await documentTags.getByRole('link', { name: 'Manage tags' }).click()
  await expect(page).toHaveURL(/#\/settings\?tab=archive&section=metadata&metadata=tags&system=S02$/)
  await expect(page.getByRole('combobox', { name: 'Metadata type' })).toHaveValue('tags')
  await page.reload()
  await expect(page.getByRole('textbox', { name: 'Rename Scoped tag' })).toBeVisible()
  expect(tagSystems).toEqual(['S02', 'S02', 'S02'])
})

test('filing systems selects an S02-only member before any collection reads and retains it on reload', async ({ page }) => {
  const { requests } = await mockFilingSystems(page, {
    userRole: 'member',
    systems: { introduced: true, default_system_code: '', results: [filingCabinets[1]] },
  })
  await page.goto('/#/documents')
  await expect(page).toHaveURL(/#\/documents\?system=S02$/)
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  await expect(page.getByRole('combobox', { name: 'Current filing system' })).toHaveCount(0)
  await expect(page.getByRole('link').filter({ hasText: 'Second private record' })).toHaveAttribute('href', '#/doc/148?system=S02')
  await page.reload()
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  const scoped = requests.filter(item => ['/api/documents/', '/api/jd/categories/', '/api/stats/'].includes(item.path))
  expect(scoped.length).toBeGreaterThan(0)
  expect(scoped.every(item => item.system === 'S02')).toBe(true)
  await expect(page.getByText('First private record', { exact: true })).toHaveCount(0)
})

test('filing systems never substitutes the default for an explicit unavailable route', async ({ page }) => {
  const { requests } = await mockFilingSystems(page, {
    userRole: 'member',
    systems: { introduced: true, default_system_code: '', results: [filingCabinets[1]] },
  })
  await page.goto('/#/documents?system=S01')
  await expect(page.getByText('Filing system unavailable', { exact: true })).toBeVisible()
  await expect(page).toHaveURL(/system=S01$/)
  expect(requests.filter(item => ['/api/documents/', '/api/jd/categories/', '/api/stats/'].includes(item.path))).toEqual([])
  await expect(page.getByText('Second private record', { exact: true })).toHaveCount(0)
  await page.reload()
  await expect(page.getByText('Filing system unavailable', { exact: true })).toBeVisible()
  await expect(page).toHaveURL(/system=S01$/)
})

test('filing systems shows watched folders for the selected cabinet', async ({ page }) => {
  await mockFilingSystems(page)
  await page.route('**/api/watched-folders*', route => {
    const cabinet = new URL(route.request().url()).searchParams.get('system') || 'S01'
    return route.fulfill({ json: { server: [{ path: `/srv/${cabinet}/imports`, recursive: false }], devices: [] } })
  })
  await page.goto('/#/settings?system=S02')
  const folders = page.getByRole('region', { name: 'Watched folders', exact: true })
  await expect(folders).toContainText('/srv/S02/imports')
})

test('filing systems refuses dropped uploads until the selected system is available', async ({ page }) => {
  const { requests } = await mockFilingSystems(page)
  await page.goto('/#/documents?system=S99')
  await expect(page.getByText('Filing system unavailable', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Upload documents', exact: true })).toBeDisabled()
  await page.evaluate(() => {
    const dataTransfer = new DataTransfer()
    dataTransfer.items.add(new File(['private content'], 'private.txt', { type: 'text/plain' }))
    window.dispatchEvent(new DragEvent('dragenter', { dataTransfer, bubbles: true, cancelable: true }))
    window.dispatchEvent(new DragEvent('drop', { dataTransfer, bubbles: true, cancelable: true }))
  })
  await paintSettled(page)
  await expect(page.getByRole('dialog', { name: 'Upload documents', exact: true })).toHaveCount(0)
  expect(requests.filter(item => item.path === '/api/documents/' && item.method === 'POST')).toEqual([])
})

test('filing systems derives a legacy numeric deep link intrinsically, then scopes document and blob links', async ({ page }) => {
  const { requests } = await mockFilingSystems(page)
  const content = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === '/api/documents/148') content.push(url.searchParams.get('include_content'))
  })
  await page.goto('/#/doc/148')
  await expect(page).toHaveURL(/#\/doc\/148\?system=S02$/)
  await expect(page.getByTitle('Filing category address', { exact: true })).toHaveText('S02.13')
  expect(requests.filter(item => item.path === '/api/documents/148').map(item => item.system)).toEqual([null, 'S02'])
  expect(content).toEqual(['0', 'preview'])
  expect(requests.filter(item => item.path === '/api/jd/categories/').every(item => item.system === 'S02')).toBe(true)
  await expect(page.getByRole('link', { name: 'Download', exact: true })).toHaveAttribute('href', '/download/148?system=S02')
  await page.getByRole('button', { name: 'Open on my phone', exact: true }).click()
  await expect(page.getByLabel('Document link', { exact: true })).toHaveValue(/#\/doc\/148\?system=S02$/)
})

test('filing systems does not reload document detail when the sidebar tree arrives', async ({ page }) => {
  const { requests } = await mockFilingSystems(page)
  let tree
  await page.route('**/api/jd/categories/?*', route => { tree = route })
  await page.goto('/#/doc/148?system=S02')
  await expect(page.getByTitle('Filing category address', { exact: true })).toHaveText('S02.13')
  await page.getByRole('button', { name: 'Edit tags', exact: true }).click()
  await expect(page.getByRole('combobox', { name: 'Tag to add', exact: true })).toBeVisible()
  await expect.poll(() => !!tree).toBe(true)
  const finished = page.waitForEvent('requestfinished', request => request === tree.request())
  await tree.fulfill({ json: { results: [{ id: 213, code: 13, name: 'Second filing', area_code: 10, area_name: 'Records' }] } })
  await finished
  await paintSettled(page)
  expect(requests.filter(item => item.path === '/api/documents/148')).toHaveLength(1)
  await expect(page.getByRole('combobox', { name: 'Tag to add', exact: true })).toBeVisible()
})

test('filing systems reuses document filters through detail and Back but not across systems', async ({ page }) => {
  const { options, requests } = await mockFilingSystems(page, {
    tags: [{ id: 1, name: 'First tag', slug: 'first' }],
    correspondents: [{ id: 1, name: 'First sender' }],
  })
  await page.goto('/#/documents?system=S01')
  const tag = page.locator('#document-filter-panel option').filter({ hasText: 'First tag' })
  await expect(tag).toHaveCount(1)
  await page.getByRole('link', { name: 'First private record', exact: true }).click()
  await page.getByRole('button', { name: 'Edit tags' }).click()
  await page.getByRole('combobox', { name: 'Tag to add' }).fill('first')
  await expect(page.getByRole('option', { name: /First tag/ })).toBeVisible()
  await page.getByRole('button', { name: 'Edit correspondent' }).click()
  await page.getByRole('combobox', { name: 'Primary correspondent' }).fill('first')
  await expect(page.getByRole('option', { name: /First sender/ })).toBeVisible()
  await page.getByRole('button', { name: 'Back to results' }).click()
  await expect(tag).toHaveCount(1)
  await page.getByLabel('Sort documents').selectOption('title')
  await expect(page.getByRole('link', { name: 'First private record', exact: true })).toBeVisible()
  for (const path of ['/api/tags/', '/api/correspondents/']) {
    expect(requests.filter(r => r.path === path).map(r => r.system)).toEqual(['S01'])
  }
  options.tags = [{ id: 2, name: 'Second tag', slug: 'second' }]
  await page.evaluate(() => { location.hash = '#/documents?system=S02' })
  await expect(page.locator('#document-filter-panel option').filter({ hasText: 'Second tag' })).toHaveCount(1)
  await expect(tag).toHaveCount(0)
})

test('filing systems preserves cabinet history and resets selected documents', async ({ page }) => {
  await mockFilingSystems(page)
  await page.goto('/#/documents?system=S01')
  await page.getByRole('checkbox', { name: 'Select First private record', exact: true }).check()
  await chooseFilingSystem(page, 'S02')
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  await page.goBack()
  await expect(page).toHaveURL(/#\/documents\?system=S01$/)
  await expect(page.getByRole('checkbox', { name: 'Select First private record', exact: true })).not.toBeChecked()
  await page.goForward()
  await expect(page).toHaveURL(/system=S02$/)
  await page.reload()
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  await expect(page.getByText('First private record', { exact: true })).toHaveCount(0)
})

test('filing systems rejects delayed old tree, counters and recent documents after switching', async ({ page }) => {
  await mockFilingSystems(page)
  const pending = new Map()
  await page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    if (url.searchParams.get('system') === 'S01' && ['/api/documents/', '/api/jd/categories/', '/api/stats/'].includes(url.pathname)) {
      pending.set(url.pathname, [...(pending.get(url.pathname) || []), route])
      return
    }
    return route.fallback()
  })
  await page.goto('/#/dashboard?system=S01')
  await expect.poll(() => pending.size).toBe(3)
  await chooseFilingSystem(page, 'S02')
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  for (const [path, routes] of pending) {
    const json = path === '/api/stats/' ? { documents_total: 731 } : path === '/api/jd/categories/'
      ? { results: [{ id: 113, code: 13, name: 'Foreign secret category', area_code: 10, area_name: 'Foreign secret tree' }] }
      : { count: 1, results: [{ id: 147, title: 'Foreign delayed receipt' }] }
    for (const route of routes) await route.fulfill({ json })
  }
  await paintSettled(page)
  await expect(page.getByText('19', { exact: true })).toBeVisible()
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  await expect(page.getByText(/Foreign delayed receipt|Foreign secret tree|Foreign secret category/)).toHaveCount(0)
  await expect(page.getByText('731', { exact: true })).toHaveCount(0)
})

test('filing systems keeps a continuing upload batch bound to its starting system without new-scope receipts', async ({ page }) => {
  await mockFilingSystems(page)
  const destinations = []
  let first
  await page.route('**/api/documents/?*', route => {
    if (route.request().method() !== 'POST') return route.fallback()
    destinations.push(new URL(route.request().url()).searchParams.get('system'))
    if (destinations.length === 1) { first = route; return }
    return route.fulfill({ json: { id: 902, system_code: 'S01', jd_address: 'S01.49' } })
  })
  await page.goto('/#/upload?system=S01')
  await page.locator('input[type=file]').setInputFiles([
    { name: 'old-first.txt', mimeType: 'text/plain', buffer: Buffer.from('one') },
    { name: 'old-second.txt', mimeType: 'text/plain', buffer: Buffer.from('two') },
  ])
  await expect.poll(() => !!first).toBe(true)
  await chooseFilingSystem(page, 'S02')
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  await first.fulfill({ json: { id: 901, system_code: 'S01', jd_address: 'S01.49' } })
  await expect.poll(() => destinations).toEqual(['S01', 'S01'])
  await paintSettled(page)
  await expect(page.getByText(/old-first|old-second|S01\.49/)).toHaveCount(0)
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
})

test('filing addresses navigate categories', async ({ page }) => {
  const options = {
    filingTreeChosen: true,
    systems: { introduced: false, default_system_code: '', results: [] },
    jdCategories: [{ id: 121, code: 21, name: 'Single filing', area_code: 20, area_name: 'Records' }],
  }
  await mockAPI(page, options)
  const resolved = []
  const searches = []
  await page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    if (url.pathname === '/api/jd/resolve') {
      const address = url.searchParams.get('address')
      resolved.push(address)
      if (address === 'S02.13') {
        return route.fulfill({ json: { system_code: 'S02', jd_category_id: 213, jd_address: address } })
      }
      return route.fulfill({ status: 404, json: { code: 'not_found', error: 'Address unavailable' } })
    }
    if (url.pathname === '/api/search/') searches.push(url.searchParams.get('q'))
    return route.fallback()
  })

  await page.goto('/#/dashboard')
  const omni = page.getByRole('searchbox', { name: 'Search or run a command' })
  // Before introduction there are no addresses, so AREA.AC-looking input is ordinary search text.
  await omni.fill('20.21')
  await omni.press('Enter')
  await expect.poll(() => searches).toContain('20.21')

  options.systems = { introduced: true, default_system_code: 'S01', results: filingCabinets }
  options.jdCategories = [{ id: 213, code: 13, name: 'Second filing', area_code: 10, area_name: 'Records' }]
  await page.goto('/#/dashboard?system=S01')
  await page.reload()
  await page.goto('/#/search?system=S01&q=S02.13')
  await expect(page).toHaveURL(/#\/documents\?system=S02&jd=213$/)

  await page.goto('/#/search?system=S02&q=S02.12')
  await expect.poll(() => searches).toContain('S02.12')
  await expect(page.getByText('Address unavailable', { exact: true })).toHaveCount(0)

  await page.goto('/#/search?system=S02&q=S01.21.147')
  await expect.poll(() => searches).toContain('S01.21.147')
  await page.goto('/#/search?system=S02&q=jd%3A21')
  await expect.poll(() => searches).toContain('jd:21')
  expect(resolved).toEqual(['S02.13', 'S02.12'])
})

test('filing systems first named Apply invalidates unnamed reads and selects the imported system', async ({ page }) => {
  const options = {
    systems: { introduced: false, default_system_code: '', results: [] },
    taxonomyImport: async payload => {
      if (payload.apply) options.systems = { introduced: true, default_system_code: 'S01', results: filingCabinets }
      return taxonomyPreview({ applied: payload.apply, system_code: 'S02', system_name: 'Second cabinet',
        system_created: true, systems_introduced: true, existing_system_code: payload.existing_system_code || '' })
    },
  }
  await mockAPI(page, options)
  let oldRecent
  await page.route('**/api/documents/**', route => {
    const url = new URL(route.request().url())
    if (!url.searchParams.has('system') && url.pathname === '/api/documents/') { oldRecent = route; return }
    return route.fulfill({ json: { count: 1, results: [{ id: 148, title: 'New cabinet record', jd_address: 'S02.13' }] } })
  })
  await page.goto('/#/dashboard')
  await expect.poll(() => !!oldRecent).toBe(true)
  await expect(page.getByRole('combobox', { name: 'Current filing system' })).toHaveCount(0)
  await page.evaluate(() => { location.hash = '#/settings?tab=archive&section=filing-tree' })
  await page.getByRole('button', { name: 'Import or export' }).click()
  await page.getByRole('button', { name: 'Import file' }).click()
  const importer = page.getByRole('region', { name: 'Import taxonomy', exact: true })
  await importer.getByLabel('Paste content', { exact: true }).fill(`system = \"S02\"\n${taxonomyContent}`)
  await importer.getByRole('combobox', { name: 'File format', exact: true }).selectOption('toml')
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(importer.getByRole('group', { name: 'First system import destination' })).toBeVisible()
  await importer.getByRole('radio', { name: /Create separately/ }).check()
  await importer.getByLabel('Existing archive code', { exact: true }).fill('S01')
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await importer.getByRole('button', { name: 'Apply import', exact: true }).click()
  await expect(page).toHaveURL(/#\/dashboard\?system=S02$/)
  await oldRecent.fulfill({ json: { count: 1, results: [{ id: 147, title: 'Obsolete unnamed receipt' }] } })
  await paintSettled(page)
  await expect(page.getByText('New cabinet record', { exact: true })).toBeVisible()
  await expect(page.getByText('Obsolete unnamed receipt', { exact: true })).toHaveCount(0)
  await expect(importer).toHaveCount(0)
})

test('filing systems membership editing preserves complete and inactive grants across directory pages', async ({ page }) => {
  await mockFilingSystems(page)
  const directory = Array.from({ length: 42 }, (_, i) => ({
    id: i + 1, email: `user${i + 1}@example.test`, role: i === 0 ? 'admin' : 'member', disabled: i === 40,
  }))
  let saved
  await page.route('**/api/admin/users', route => route.fulfill({ json: { results: directory } }))
  await page.route('**/api/admin/jd/systems/S01/members', route => {
    if (route.request().method() === 'PUT') saved = route.request().postDataJSON()
    return route.fulfill({ json: saved || { user_ids: [2, 22, 41] } })
  })
  await page.goto('/#/settings?tab=archive&system=S01')
  const panel = page.getByRole('region', { name: 'Filing system access', exact: true })
  await expect(panel.getByRole('checkbox', { name: 'System access for user1@example.test', exact: true })).toBeDisabled()
  await expect(page.getByLabel('Configuration content', { exact: true }).getByRole('link', { name: /People/ })).toContainText('42 users')
  await panel.getByRole('checkbox', { name: 'System access for user3@example.test', exact: true }).check()
  await panel.getByRole('button', { name: 'Next members' }).click()
  await expect(panel.getByRole('checkbox', { name: 'System access for user22@example.test', exact: true })).toBeChecked()
  await panel.getByRole('button', { name: 'Next members' }).click()
  await expect(panel.getByRole('checkbox', { name: 'System access for user41@example.test', exact: true })).toBeChecked()
  await panel.getByRole('button', { name: 'Save memberships' }).click()
  await expect.poll(() => saved).toEqual({ user_ids: [2, 3, 22, 41] })
  await expect(panel.getByRole('checkbox', { name: 'System access for user41@example.test', exact: true })).toBeChecked()
})

test('filing systems with no accessible cabinet offers only account controls and signout', async ({ page }) => {
  const { requests } = await mockFilingSystems(page, {
    userRole: 'member', systems: { introduced: true, default_system_code: '', results: [] },
  })
  await page.goto('/#/documents')
  await expect(page.getByText(/Ask an administrator to grant access/)).toBeVisible()
  await page.getByRole('link', { name: 'My account', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Save profile', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Pair mobile app', exact: true })).toHaveCount(0)
  expect(requests.filter(item => ['/api/documents/', '/api/tokens/', '/api/decryption-passwords/', '/api/jd/categories/'].includes(item.path))).toEqual([])
  await page.getByRole('button', { name: 'Sign out', exact: true }).last().click()
  await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible()
})

test('filing systems cancels a late pairing in its captured cabinet and never restores its secret after a switch', async ({ page }) => {
  await mockFilingSystems(page)
  let pending
  const cancellations = []
  await page.route('**/api/mobile/pairing?*', route => {
    if (route.request().method() === 'POST') { pending = route; return }
    cancellations.push({ code: route.request().postDataJSON().code, system: new URL(route.request().url()).searchParams.get('system') })
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/settings?system=S01')
  await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
  await page.getByRole('button', { name: 'Generate QR code', exact: true }).click()
  await expect.poll(() => !!pending).toBe(true)
  // A native modal makes the switcher inert; history/navigation still changes scope.
  await page.evaluate(() => { location.hash = '#/settings?system=S02' })
  await expect(page.getByRole('dialog', { name: 'Pair mobile app', exact: true })).toHaveCount(0)
  await pending.fulfill({ json: { code: 'old-pairing-code', pairing_url: 'suchi://pair?old-secret', expires_at: Math.floor(Date.now() / 1000) + 300 } })
  await expect.poll(() => cancellations).toEqual([{ code: 'old-pairing-code', system: 'S01' }])
  await page.getByRole('button', { name: 'Pair mobile app', exact: true }).click()
  await expect(page.locator('#pairing-link')).toHaveCount(0)
  await expect(page.getByText('suchi://pair?old-secret')).toHaveCount(0)
})

test('a late Trash move does not offer Undo in another filing system', async ({ page }) => {
  await mockFilingSystems(page)
  let pending
  await page.route('**/api/documents/147?*', route => route.request().method() === 'DELETE'
    ? (pending = route) : route.fallback())
  await page.goto('/#/doc/147?system=S01')
  await page.getByRole('button', { name: 'Trash', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Move to trash' }).click()
  await expect.poll(() => !!pending).toBe(true)
  await page.evaluate(() => { location.hash = '#/doc/148?system=S02' })
  const current = page.getByTitle('Filing category address', { exact: true })
  await expect(current).toHaveText('S02.13')
  const finished = page.waitForEvent('requestfinished', request => request === pending.request())
  await pending.fulfill({ status: 204 })
  await finished
  await paintSettled(page)
  await expect(current).toHaveText('S02.13')
  await expect(page.locator('.notice').getByRole('button', { name: /Undo/ })).toHaveCount(0)
})

test('filing systems ignores a late share response and its clipboard effects after switching', async ({ page }) => {
  await mockFilingSystems(page)
  await page.addInitScript(() => {
    window.shareCopies = []
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
      writeText: async text => { window.shareCopies.push(text) },
    } })
  })
  let pending
  await page.route('**/api/share_links/?*', route => {
    if (route.request().method() === 'POST') { pending = route; return }
    return route.fulfill({ json: { results: [] } })
  })
  await page.goto('/#/doc/147?system=S01')
  await page.getByRole('button', { name: 'Share', exact: true }).click()
  await page.getByRole('button', { name: 'Create & copy', exact: true }).click()
  await expect.poll(() => !!pending).toBe(true)
  expect(new URL(pending.request().url()).searchParams.get('system')).toBe('S01')
  await page.evaluate(() => { location.hash = '#/doc/148?system=S02' })
  await expect(page.getByTitle('Filing category address', { exact: true })).toHaveText('S02.13')
  await pending.fulfill({ json: { id: 9, public_url: 'https://archive.example.test/s/foreign-secret' } })
  await paintSettled(page)
  await expect(page.getByRole('dialog', { name: 'Share document' })).toHaveCount(0)
  await expect(page.getByText(/foreign-secret/)).toHaveCount(0)
  expect(await page.evaluate(() => window.shareCopies)).toEqual([])
})

for (const completed of [false, true]) {
  test(`filing systems discards ${completed ? 'the completed OAuth handoff' : 'a pending OAuth completion'} on switch`, async ({ page }) => {
    await mockFilingSystems(page)
    const submitted = []
    let completion
    await page.route('**/api/email-accounts/**', route => {
      const url = new URL(route.request().url())
      if (url.pathname.endsWith('/oauth/start')) return route.fulfill({ json: {
        flow_handle: 'first-flow', user_code: 'FIRST-CODE', verification_url: 'https://microsoft.com/devicelogin',
        expires_at: Math.floor(Date.now() / 1000) + 300,
      } })
      if (url.pathname.endsWith('/oauth/complete')) {
        completion = route
        if (!completed) return
        return route.fulfill({ json: { ok: true, username: 'first-flow@example.test', oauth_account_id: 'first-account', sealed_secret_b64: 'first-handoff' } })
      }
      return route.fallback()
    })
    await page.route('**/api/email-accounts?*', route => {
      if (route.request().method() !== 'POST') return route.fallback()
      submitted.push({ body: route.request().postDataJSON(), system: new URL(route.request().url()).searchParams.get('system') })
      return route.fulfill({ json: { id: 12 } })
    })
    await page.goto('/#/settings?tab=archive&section=mail&system=S01')
    await page.getByRole('button', { name: 'Add mailbox', exact: true }).click()
    await page.locator('#ma-provider').selectOption('microsoft')
    await page.locator('#ma-oauth-btn').click()
    await expect.poll(() => !!completion).toBe(true)
    expect(new URL(completion.request().url()).searchParams.get('system')).toBe('S01')
    if (completed) await expect(page.getByText('Signed in as first-flow@example.test', { exact: true })).toBeVisible()
    await page.evaluate(() => { location.hash = '#/settings?tab=archive&section=mail&system=S02' })
    await expect(page.getByRole('dialog', { name: 'Sign in with Microsoft', exact: true })).toHaveCount(0)
    if (!completed) await completion.fulfill({ json: { ok: true, username: 'late@example.test', sealed_secret_b64: 'late-handoff' } }).catch(() => {})
    await page.getByRole('button', { name: 'Add mailbox', exact: true }).click()
    await expect(page.locator('#ma-user')).toHaveValue('')
    await expect(page.getByText(/Signed in as first-flow|late@example/)).toHaveCount(0)
    await page.locator('#ma-name').fill('Second cabinet mailbox')
    await page.locator('#ma-owner').selectOption('1')
    await page.locator('#ma-provider').selectOption('gmail')
    await page.locator('#ma-user').fill('second@example.test')
    await page.locator('#ma-pw').fill('new-app-password')
    await page.getByRole('button', { name: 'Create mailbox', exact: true }).click()
    await expect.poll(() => submitted.length).toBe(1)
    expect(submitted[0].system).toBe('S02')
    expect(submitted[0].body.username).toBe('second@example.test')
    expect(submitted[0].body).not.toHaveProperty('sealed_secret_b64')
    expect(submitted[0].body).not.toHaveProperty('oauth_account_id')
  })
}

test('filing systems destroy a parked document question and exclude old documents and history from the next question', async ({ page }) => {
  const chatRequests = []
  await mockFilingSystems(page, {
    chatEnabled: true, chatRequests,
    chatResponse: (_, number) => ({
      answer: number === 1 ? 'First cabinet confidential answer [1].' : 'Second cabinet answer [1].',
      sources: [{ id: number === 1 ? 147 : 148, title: number === 1 ? 'First evidence' : 'Second evidence', snippet: 'Evidence', sensitivity: 'internal' }],
      citations: [1], grounded: true, intelligence: { accepted: {}, pending: {} },
    }),
  })
  await page.goto('/#/documents?system=S01')
  await page.getByRole('searchbox', { name: 'Search or run a command' }).fill('First private question')
  await page.getByRole('button', { name: 'Ask your documents', exact: true }).click()
  await expect(page.getByText('First cabinet confidential answer', { exact: false })).toBeVisible()
  await page.getByRole('link', { name: 'Open document 1: First evidence', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Return to your document question', exact: true })).toBeVisible()
  await chooseFilingSystem(page, 'S02')
  await expect(page.getByRole('button', { name: 'Return to your document question', exact: true })).toHaveCount(0)
  await page.getByRole('searchbox', { name: 'Search or run a command' }).fill('Second question')
  await page.getByRole('button', { name: 'Ask your documents', exact: true }).click()
  await expect(page.getByText('Second cabinet answer', { exact: false })).toBeVisible()
  expect(chatRequests).toHaveLength(2)
  expect(chatRequests[1].history).toEqual([])
  expect(chatRequests[1].context_source_ids).toEqual([])
  await expect(page.getByText(/First private question|First cabinet confidential answer|First evidence/)).toHaveCount(0)
})

test('filing systems does not copy the selected system into a prefixed import body and drops its preview on switch', async ({ page }) => {
  const calls = []
  await mockFilingSystems(page, { taxonomyImport: async payload => {
    calls.push(payload)
    return taxonomyPreview({ system_code: 'S02', system_name: 'Second cabinet', system_created: false, systems_introduced: false })
  } })
  await page.goto('/#/settings?tab=archive&section=filing-tree&system=S01')
  await page.getByRole('button', { name: 'Import or export' }).click()
  await page.getByRole('button', { name: 'Import file', exact: true }).click()
  const importer = page.getByRole('region', { name: 'Import taxonomy', exact: true })
  await importer.getByLabel('Paste content', { exact: true }).fill(`system = \"S02\"\n${taxonomyContent}`)
  await importer.getByRole('button', { name: 'Preview', exact: true }).click()
  await expect(importer.getByText('S02 · Second cabinet', { exact: true })).toBeVisible()
  expect(calls[0]).not.toHaveProperty('target_system')
  await expect(importer.getByRole('group', { name: 'First system import destination' })).toHaveCount(0)
  await chooseFilingSystem(page, 'S02')
  await expect(importer).toHaveCount(0)
  await page.evaluate(() => { location.hash = '#/settings?tab=archive&section=filing-tree&system=S01' })
  await page.getByRole('button', { name: 'Import or export' }).click()
  await page.getByRole('button', { name: 'Import file', exact: true }).click()
  await expect(importer.getByLabel('Paste content', { exact: true })).toHaveValue('')
  await expect(importer.getByRole('button', { name: 'Apply import', exact: true })).toBeDisabled()
})

test('filing systems never shares an in-flight taxonomy GET between accounts with the same system URL', async ({ page }) => {
  await mockFilingSystems(page)
  let actor = 1
  let oldTree
  await page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    if (url.pathname === '/api/logout') { actor = 0; return route.fulfill({ status: 204 }) }
    if (url.pathname === '/api/login') { actor = 2; return route.fulfill({ json: { ok: true } }) }
    if (url.pathname === '/api/whoami') return route.fulfill({ json: {
      user_id: actor, email: `actor${actor}@example.test`, role: 'member', capabilities: [],
    } })
    if (url.pathname === '/api/jd/categories/') {
      if (actor === 1) { oldTree = route; return }
      return route.fulfill({ json: { results: [{
        id: 213, code: 13, name: 'New account category', area_code: 10, area_name: 'New account tree',
      }] } })
    }
    return route.fallback()
  })
  await page.goto('/#/documents?system=S01')
  await expect.poll(() => !!oldTree).toBe(true)
  const openNav = page.getByRole('button', { name: 'Open navigation', exact: true })
  if (await openNav.isVisible()) await openNav.click()
  await page.getByRole('button', { name: 'Sign out', exact: true }).click()
  await page.getByLabel('Email', { exact: true }).fill('actor2@example.test')
  await page.getByLabel('Password', { exact: true }).fill('password')
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.locator('.area-toggle').filter({ hasText: 'New account tree' })).toHaveCount(1)
  await oldTree.fulfill({ json: { results: [{
    id: 113, code: 13, name: 'Old account category', area_code: 10, area_name: 'Old account tree',
  }] } })
  await paintSettled(page)
  await expect(page.locator('.area-toggle').filter({ hasText: 'New account tree' })).toHaveCount(1)
  await expect(page.getByText(/Old account tree|Old account category/)).toHaveCount(0)
})

test('filing systems clears an active surface on system_unavailable instead of falling back', async ({ page }) => {
  const { requests } = await mockFilingSystems(page)
  let denied = false
  await page.route('**/api/documents/?*', route => denied
    ? route.fulfill({ status: 404, json: { code: 'system_unavailable', error: 'System unavailable' } })
    : route.fallback())
  await page.goto('/#/documents?system=S02')
  await expect(page.getByText('Second private record', { exact: true })).toBeVisible()
  denied = true
  await page.getByRole('button', { name: 'Refresh documents', exact: true }).click()
  await expect(page.getByText('Filing system unavailable', { exact: true })).toBeVisible()
  await expect(page.getByText('Second private record', { exact: true })).toHaveCount(0)
  await expect(page.getByText('S02 records', { exact: true })).toHaveCount(0)
  await expect(page).toHaveURL(/system=S02$/)
  expect(requests.filter(item => item.path === '/api/documents/').every(item => item.system === 'S02')).toBe(true)
})

test('filing systems renames a display name without changing its code or document address', async ({ page }) => {
  const { options } = await mockFilingSystems(page)
  const changes = []
  await page.route('**/api/admin/jd/systems/S01/members', route => route.fulfill({ json: { user_ids: [2] } }))
  await page.route('**/api/admin/jd/systems/S01', route => {
    changes.push(route.request().postDataJSON())
    options.systems = { ...options.systems, results: options.systems.results.map(system =>
      system.code === 'S01' ? { ...system, name: changes.at(-1).name } : system) }
    return route.fulfill({ json: options.systems.results[0] })
  })
  await page.goto('/#/settings?tab=archive&system=S01')
  const panel = page.getByRole('region', { name: 'Filing system access', exact: true })
  await panel.getByRole('textbox', { name: 'System name', exact: true }).fill('')
  await expect(panel.getByRole('button', { name: 'Save system name', exact: true })).toBeDisabled()
  await panel.getByRole('textbox', { name: 'System name', exact: true }).fill('Renamed firm')
  await panel.getByRole('button', { name: 'Save system name', exact: true }).click()
  await expect(page.locator('.topbar h1')).toContainText('S01 · Renamed firm')
  expect(changes).toEqual([{ name: 'Renamed firm' }])
  await expect(page).toHaveURL(/system=S01$/)
  await page.evaluate(() => { location.hash = '#/doc/147?system=S01' })
  await expect(page.getByTitle('Filing category address', { exact: true })).toHaveText('S01.13')
})

test('Account subscription connects with device code and requires egress and model test', async ({ page }) => {
  const llmTestRequests = []
  await mockAPI(page, { filingTreeChosen: true, llmHasAPIKey: true, llmTestRequests })
  const actions = []
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/*', route => {
    const action = new URL(route.request().url()).pathname.split('/').at(-1)
    if (action === 'models') return route.fulfill({ json: { models: [{ id: 'subscription-model', name: 'Subscription model' }, { id: 'other-model', name: 'Other model' }] } })
    actions.push(action)
    return route.fulfill({ json: action === 'start'
      ? { user_code: 'ABCD-1234', verification_url: 'https://auth.openai.com/codex/device', interval: 1 }
      : { connected: action !== 'disconnect' } })
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await page.getByLabel('Clear the saved API key when saving. Config-file and environment keys are unchanged.').check()
  await page.getByRole('button', { name: 'Account subscription', exact: true }).click()
  await expect(page.getByText('Experimental', { exact: true })).toBeVisible()
  await expect(page.getByLabel(/Minimum model confidence to apply automatically/)).toBeVisible()
  await expect(page.getByRole('combobox', { name: 'Provider', exact: true })).toHaveValue('openai_chatgpt')
  await expect(page.getByLabel('Model service URL')).toHaveCount(0)
  await expect(page.getByLabel('API key (optional for local models)')).toHaveCount(0)
  await expect(page.getByRole('combobox', { name: 'Model', exact: true })).toBeDisabled()
  const testConnection = page.getByRole('button', { name: 'Test connection', exact: true })
  const saveModel = page.getByRole('button', { name: 'Enable model', exact: true })
  await expect(testConnection).toBeDisabled()
  await page.getByRole('button', { name: 'Connect ChatGPT', exact: true }).click()
  await expect(page.getByText('ABCD-1234', { exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: 'ChatGPT device login' })).toHaveAttribute('href', 'https://auth.openai.com/codex/device')
  await expect(page.getByText('ChatGPT connected', { exact: true })).toBeVisible()
  await expect(page.getByRole('combobox', { name: 'Model', exact: true })).toHaveValue('subscription-model')
  await expect(page.getByRole('combobox', { name: 'Model', exact: true }).locator('option')).toHaveCount(2)
  await expect(testConnection).toBeDisabled()
  await page.getByLabel('This model runs outside this machine. I understand document text will be sent to it.').check()
  await expect(testConnection).toBeEnabled()
  await expect(saveModel).toBeDisabled()
  await testConnection.click()
  await expect(page.getByRole('status').filter({ hasText: 'Responded in 12 ms' })).toContainText('Model confidence 91% (self-reported)')
  await expect(saveModel).toBeEnabled()
  expect(llmTestRequests[0]).toMatchObject({ subscription_provider: 'openai_chatgpt', endpoint_url: '', model: 'subscription-model', api_key: '', clear_api_key: false, egress_ack: true })
  await page.getByRole('combobox', { name: 'Model', exact: true }).selectOption('other-model')
  await expect(saveModel).toBeDisabled()
  await page.getByRole('button', { name: 'Disconnect ChatGPT', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Connect ChatGPT', exact: true })).toBeVisible()
  await expect(testConnection).toBeDisabled()
  await expect(saveModel).toBeDisabled()
  expect(actions).toEqual(['start', 'poll', 'disconnect'])
})

test('Account subscription reloads saved models and retries catalog failures', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.route('**/api/admin/settings/llm', route => route.fulfill({ json: {
    enabled: true, active: true, mode: 'subscription', subscription_provider: 'openai_chatgpt', endpoint_url: '',
    model: 'saved-model', egress_ack: true, subscription_connected: true,
  } }))
  let reads = 0
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/models', route => {
    if (++reads === 1) return route.fulfill({ status: 503, json: { error: 'Catalog temporarily unavailable' } })
    return route.fulfill({ json: { models: [{ id: 'first-model', name: 'First model' }, { id: 'saved-model', name: 'Saved model' }] } })
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  const model = page.getByRole('combobox', { name: 'Model', exact: true })
  await expect(page.getByRole('alert')).toContainText('Catalog temporarily unavailable')
  await expect(model).toBeDisabled()
  await expect(page.getByRole('button', { name: 'Test connection', exact: true })).toBeDisabled()
  await page.getByRole('button', { name: 'Refresh models', exact: true }).click()
  await expect(model).toHaveValue('saved-model')
  await model.selectOption('first-model')
  await page.getByRole('button', { name: 'Refresh models', exact: true }).click()
  await expect(model).toHaveValue('first-model')
  await expect(page.getByRole('button', { name: 'Test connection', exact: true })).toBeEnabled()
})

test('Account subscription discards a catalog that arrives after switching providers', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  await page.route('**/api/admin/settings/llm', route => route.fulfill({ json: {
    mode: 'subscription', subscription_provider: 'openai_chatgpt', endpoint_url: '', model: 'saved-model', subscription_connected: true,
  } }))
  let held
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/models', route => { held = route })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect.poll(() => !!held).toBe(true)
  await page.getByRole('button', { name: 'Local model', exact: true }).click()
  await page.getByRole('textbox', { name: 'Model', exact: true }).fill('local-model')
  await held.fulfill({ json: { models: [{ id: 'late-model', name: 'Late model' }] } })
  await expect(page.getByRole('textbox', { name: 'Model', exact: true })).toHaveValue('local-model')
  await expect(page.getByRole('combobox', { name: 'Model', exact: true })).toHaveCount(0)
})


test('Account subscription saves model selection across page reload without activating it', async ({ page }) => {
  const modelRequests = []
  const settingsRequests = []
  const testRequests = []
  await mockAPI(page, {
    filingTreeChosen: true, subscriptionConnected: true,
    llmEndpoint: '', llmModel: 'first-model',
    subscriptionModelRequests: modelRequests, llmSettingsRequests: settingsRequests, llmTestRequests: testRequests,
  })
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/models', route => route.fulfill({ json: {
    models: [{ id: 'first-model', name: 'First model' }, { id: 'chosen-model', name: 'Chosen model' }],
  } }))
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  const model = page.getByRole('combobox', { name: 'Model', exact: true })
  await expect(model).toHaveValue('first-model')
  await model.selectOption('chosen-model')
  await expect(page.getByText('Model selection saved. Test and enable it to use this model.', { exact: true })).toBeVisible()
  expect(modelRequests).toEqual([{ subscription_provider: 'openai_chatgpt', subscription_model: 'chosen-model' }])
  expect(settingsRequests).toEqual([])
  expect(testRequests).toEqual([])
  await page.reload()
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(model).toHaveValue('chosen-model')
  await expect(page.getByRole('button', { name: 'Set up model', exact: true })).toBeVisible()
  await expect(page.getByRole('switch', { name: 'AI filing suggestions' })).toHaveCount(0)
  await expect(page.getByLabel('This model runs outside this machine. I understand document text will be sent to it.')).not.toBeChecked()
})


test('Account subscription save errors do not block another provider', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true, subscriptionConnected: true,
    llmEndpoint: '', llmModel: 'first-model' })
  await page.route('**/api/admin/settings/llm', route => {
    if (route.request().method() === 'PATCH') return route.fulfill({ status: 503, json: { error: 'Selection save unavailable' } })
    return route.fallback()
  })
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/models', route => route.fulfill({ json: {
    models: [{ id: 'first-model', name: 'First model' }, { id: 'other-model', name: 'Other model' }],
  } }))
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await page.getByRole('combobox', { name: 'Model', exact: true }).selectOption('other-model')
  await expect(page.getByRole('alert')).toContainText('Selection save unavailable')
  await page.getByRole('button', { name: 'Local model', exact: true }).click()
  await page.getByRole('textbox', { name: 'Model', exact: true }).fill('local-model')
  await expect(page.getByRole('button', { name: 'Test connection', exact: true })).toBeEnabled()
})

test('Account subscription allows local matching saves after disconnect without changing model settings', async ({ page }) => {
  const archiveMatchingRequests = []
  const llmSettingsRequests = []
  await mockAPI(page, { filingTreeChosen: true, subscriptionConnected: true,
    llmEnabled: true, llmActive: true, llmModel: 'saved-model', llmEgressAck: true,
    archiveMatchingRequests, llmSettingsRequests })
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/models', route => route.fulfill({ json: {
    models: [{ id: 'saved-model', name: 'Saved model' }],
  } }))
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/disconnect', route => route.fulfill({ json: { connected: false } }))
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  await expect(page.getByRole('combobox', { name: 'Model', exact: true })).toHaveValue('saved-model')
  await page.getByRole('button', { name: 'Disconnect ChatGPT', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Connect ChatGPT', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.getByRole('button', { name: 'Set up model', exact: true }).first().click()
  await expect(page.getByRole('button', { name: 'Test connection', exact: true })).toBeDisabled()
  await expect(page.getByRole('button', { name: 'Enable model', exact: true })).toBeDisabled()
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: 'Adjust', exact: true }).click()
  await page.getByLabel(/Minimum similarity to suggest for review/).fill('0.6')
  await page.getByRole('button', { name: 'Save matching options', exact: true }).click()
  await expect(page.getByText('Similar-document matching saved', { exact: true })).toBeVisible()
  expect(archiveMatchingRequests).toEqual([{ archive_enabled: true, archive_review_threshold: 0.6, archive_auto_threshold: 0.9 }])
  expect(llmSettingsRequests).toEqual([])
})

for (const [mode, endpoint] of [['Hosted model', 'https://models.example.com/v1'], ['Local model', 'http://127.0.0.1:11434/v1']]) {
  test(`Account subscription preserves ${mode} draft across mode round trips`, async ({ page }) => {
    const settingsRequests = []
    await mockAPI(page, { filingTreeChosen: true, llmEnabled: true, llmActive: true,
      llmEndpoint: endpoint, llmModel: 'my-model', llmSettingsRequests: settingsRequests })
    await page.goto('/#/settings?tab=archive&section=llm')
    await page.getByRole('button', { name: 'Manage', exact: true }).first().click()
    const endpointInput = page.getByLabel('Model service URL', { exact: true })
    const model = page.getByRole('textbox', { name: 'Model', exact: true })
    await expect(endpointInput).toHaveValue(endpoint)
    await page.getByRole('button', { name: 'Account subscription', exact: true }).click()
    await page.getByRole('button', { name: mode, exact: true }).click()
    await expect(endpointInput).toHaveValue(endpoint)
    await expect(model).toHaveValue('my-model')
    // Unsaved edits survive too, and disabling sends the restored draft.
    await endpointInput.fill(endpoint + '/draft')
    await model.fill('draft-model')
    await page.getByRole('button', { name: 'Account subscription', exact: true }).click()
    await page.getByRole('button', { name: mode, exact: true }).click()
    await expect(endpointInput).toHaveValue(endpoint + '/draft')
    await expect(model).toHaveValue('draft-model')
    await page.getByRole('button', { name: 'Disable model', exact: true }).click()
    await expect.poll(() => settingsRequests.length).toBe(1)
    expect(settingsRequests[0]).toMatchObject({ enabled: false, endpoint_url: endpoint + '/draft', model: 'draft-model' })
  })
}

test('Account subscription restores saved model after disconnect and reconnect', async ({ page }) => {
  const settingsRequests = []
  const testRequests = []
  await mockAPI(page, { filingTreeChosen: true, subscriptionConnected: true,
    llmModel: 'saved-model', subscriptionModel: 'saved-model',
    llmSettingsRequests: settingsRequests, llmTestRequests: testRequests })
  await page.route('**/api/admin/settings/llm/subscriptions/openai_chatgpt/*', route => {
    const action = new URL(route.request().url()).pathname.split('/').at(-1)
    return route.fulfill({ json: action === 'models'
      ? { models: [{ id: 'first-model', name: 'First model' }, { id: 'saved-model', name: 'Saved model' }] }
      : action === 'start'
        ? { user_code: 'ABCD-1234', verification_url: 'https://auth.openai.com/codex/device', interval: 1 }
        : { connected: action !== 'disconnect' } })
  })
  await page.goto('/#/settings?tab=archive&section=llm')
  await page.getByRole('button', { name: /^(Set up model|Manage)$/ }).first().click()
  const model = page.getByRole('combobox', { name: 'Model', exact: true })
  await expect(model).toHaveValue('saved-model')
  await page.getByRole('button', { name: 'Disconnect ChatGPT', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Connect ChatGPT', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Connect ChatGPT', exact: true }).click()
  await expect(model).toHaveValue('saved-model')
  await expect(page.getByRole('button', { name: 'Enable model', exact: true })).toBeDisabled()
  expect(settingsRequests).toEqual([])
  expect(testRequests).toEqual([])
})

test('processing adds accepted dates without replacing a title draft', async ({ page }) => {
  const options = {
    filingTreeChosen: true,
    capabilities: ['archive_intelligence'],
    processingReading: 1,
    documentDetails: { 42: { document: { processing: true, title: 'Scan' } } },
    intelligenceQueries: [],
  }
  await mockAPI(page, options)
  await page.clock.install()
  await page.goto('/#/doc/42')
  await expect.poll(() => options.intelligenceQueries.some(q => q.document_ids === '42')).toBe(true)
  await page.locator('.title-rename').click()
  const title = page.locator('.title-form input')
  await title.fill('My draft')
  options.processingReading = 0
  options.documentDetails[42].document = { processing: false, title: 'Invoice' }
  options.intelligence = [{ id: 9, document_id: 42, type: 'date', role: 'due', value: { date: '2026-09-30', precision: 'day' } }]
  await page.clock.runFor(5_000)
  await expect(page.locator('.document-date')).toContainText('2026')
  await expect(title).toHaveValue('My draft')
})

test('refreshes a processing document once archive status reports finished work', async ({ page }) => {
  const options = {
    filingTreeChosen: true,
    processingReading: 1,
    documentDetails: { 42: { document: { processing: true, title: 'IMG_2047.pdf', content: '' } } },
  }
  await mockAPI(page, options)
  await page.clock.install()
  await page.goto('/#/doc/42')
  const note = page.getByRole('status').filter({ hasText: 'Still processing.' })
  await expect(note).toBeVisible()
  await expect(page.getByRole('button', { name: 'Processing · 1 left' })).toBeVisible()

  options.processingReading = 0
  options.documentDetails[42].document = { processing: false, title: 'Electricity bill March 2026', content: 'Electricity bill' }
  await page.clock.runFor(5_000)
  await expect(note).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Document queue', exact: true })).toBeVisible()
  await expect(page.locator('.title-rename')).toHaveText('Electricity bill March 2026')
})

test('Refile stays next to the last row or in a phone sheet, with no accidental selection', async ({ page, isMobile }) => {
  const writes = []
  await mockAPI(page, {
    filingTreeChosen: true,
    jdCategories: [
      { id: 11, code: 11, name: 'Identity', area_code: 10, area_name: 'Life admin' },
      { id: 21, code: 21, name: 'Banking', area_code: 20, area_name: 'Money' },
      { id: 22, code: 22, name: 'Investments', area_code: 20, area_name: 'Money' },
    ],
    documents: Array.from({ length: 22 }, (_, i) => ({
      id: i + 1, title: `Statement ${i + 1}`, jd_category_id: 11, created_at: 1780000000, tags: [],
    })),
  })
  await page.route('**/api/documents/22', route => {
    writes.push(route.request().postDataJSON())
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/documents')
  const row = page.locator('.document-row').last()
  await row.scrollIntoViewIfNeeded()
  if (!isMobile) await row.hover()
  const trigger = row.getByRole('button', { name: 'Refile Statement 22' })
  await trigger.click()
  const panel = page.getByRole('dialog', { name: 'Refile Statement 22' })
  const search = panel.getByRole('combobox')
  await expect(search).toBeFocused()
  await expect(panel).toContainText('Currently in 11 Identity')
  const box = await panel.boundingBox()
  if (isMobile) expect(box.y + box.height).toBeCloseTo(page.viewportSize().height, 0)
  else expect(box.y + box.height).toBeLessThan((await trigger.boundingBox()).y)
  await search.fill('money')
  await search.press('Enter')
  await expect(panel.getByRole('option')).toHaveCount(2)
  await page.mouse.click(5, 5)
  await expect(panel).toHaveCount(0)
  expect(writes).toEqual([])
  if (!isMobile) await row.hover()
  await trigger.click()
  await search.fill('22')
  await search.press('Enter')
  await expect(page.locator('.notice')).toContainText('Filed under 22 Investments')
  expect(writes).toEqual([{ jd_category_id: 22 }])
})

test('undoes Inbox filing from the notice and with the keyboard shortcut', async ({ page }) => {
  const writes = []
  await mockAPI(page, {
    filingTreeChosen: true,
    jdCategories: [
      { id: 21, code: 21, name: 'Banking', area_code: 20, area_name: 'Money' },
      { id: 49, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true },
    ],
    documents: [{ id: 42, title: 'Unfiled receipt', jd_category_id: 49, created_at: 1780000000, tags: [] }],
  })
  await page.route('**/api/documents/42', route => {
    if (route.request().method() !== 'PATCH') return route.fallback()
    writes.push(route.request().postDataJSON())
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/inbox')
  const fileUnder = page.getByRole('button', { name: 'File Unfiled receipt under', exact: true })
  const category = page.getByRole('combobox', { name: 'Find a category by code or name' })
  await fileUnder.click()
  await expect(category).toBeFocused()
  await category.fill('bank')
  await category.press('Enter')
  const notice = page.locator('.topbar .notice')
  await expect(notice).toContainText('Filed')
  await notice.getByRole('button', { name: /Undo/ }).click()
  await expect.poll(() => writes).toEqual([{ jd_category_id: 21 }, { jd_category_id: 49 }])
  await expect(notice).toHaveText('Undone')

  await fileUnder.click()
  await page.getByRole('option', { name: /21 Banking/ }).click()
  await expect(notice.getByRole('button', { name: /Undo/ })).toBeVisible()
  await page.locator('body').click({ position: { x: 5, y: 5 } })
  await page.keyboard.press('ControlOrMeta+z')
  await expect.poll(() => writes.length).toBe(4)
  expect(writes.at(-1)).toEqual({ jd_category_id: 49 })
})

test('keyboard filing follows the highlighted Inbox row, not a locked document or a text field', async ({ page }) => {
  const options = {
    filingTreeChosen: true,
    jdCategories: [
      { id: 21, code: 21, name: 'Banking', area_name: 'Money', area_code: 20 },
      { id: 49, code: 49, name: 'Inbox', area_name: 'System', area_code: 40, system: true },
    ],
    documents: [
      { id: 1, title: 'Locked', encryption_state: 'encrypted', created_at: 1780000000 },
      { id: 2, title: 'Statement', jd_category_id: 49, created_at: 1780000000 },
      { id: 3, title: 'Invoice', jd_category_id: 49, created_at: 1780000000 },
    ],
  }
  await mockAPI(page, options)
  const writes = []
  await page.route('**/api/documents/2', route => {
    writes.push(route.request().postDataJSON())
    options.documents.splice(1, 1)
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/inbox')
  await expect(page.getByLabel('Select Statement')).toBeVisible()
  let refresh
  await page.route('**/api/documents/?*', route => { refresh = route })
  await page.keyboard.press('j')
  await page.keyboard.press('f')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await page.keyboard.press('j')
  await page.keyboard.press('f')
  const picker = page.getByRole('dialog', { name: 'File Statement under' })
  const field = picker.getByRole('combobox')
  await expect(field).toBeFocused()
  await field.press('f')
  await expect(field).toHaveValue('f')
  await field.fill('money')
  await field.press('ArrowDown')
  await field.press('Enter')
  await expect.poll(() => !!refresh).toBe(true)
  await expect(page.locator('.document-row.cursor')).toContainText('Invoice')
  expect(writes).toEqual([{ jd_category_id: 21 }])
  await page.keyboard.press('f')
  const next = page.getByRole('dialog', { name: 'File Invoice under' })
  await expect(next).toBeVisible()
  await refresh.fallback()
  await expect(next.getByRole('combobox')).toBeFocused()
})

test('a refused Inbox filing keeps the category search and document available for retry', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    jdCategories: [
      { id: 21, code: 21, name: 'Banking', area_code: 20, area_name: 'Money' },
      { id: 49, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true },
    ],
    documents: [{ id: 42, title: 'Receipt', jd_category_id: 49, created_at: 1780000000 }],
  })
  await page.route('**/api/documents/42', route => route.fulfill({ status: 403, json: { error: 'Cannot file this receipt' } }))
  await page.goto('/#/inbox')
  const trigger = page.getByRole('button', { name: 'File Receipt under' })
  await trigger.click()
  const category = page.getByRole('combobox', { name: 'Find a category by code or name' })
  await category.fill('21')
  await category.press('Enter')
  await expect(page.getByRole('alert')).toHaveText('Cannot file this receipt')
  await expect(category).toHaveValue('21')
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(trigger).toBeVisible()
})

test('refresh keeps the current list and selection until fresh rows arrive', async ({ page }) => {
  await mockAPI(page, { documents: [{ id: 42, title: 'Receipt', created_at: 1780000000 }] })
  await page.goto('/#/documents')
  const selection = page.getByLabel('Select Receipt', { exact: true })
  await selection.check()
  let pending
  await page.route('**/api/documents/?*', route => { pending = route })
  await page.getByRole('button', { name: 'Refresh documents' }).click()
  await expect.poll(() => !!pending).toBe(true)
  await expect(selection).toBeChecked()
  await pending.fulfill({ json: { results: [{ id: 43, title: 'New receipt', created_at: 1780000000 }], count: 1 } })
  await expect(page.getByRole('link', { name: 'New receipt' })).toBeVisible()
  await expect(selection).toHaveCount(0)
  await expect(page.locator('.bulkbar')).toHaveCount(0)
})

test('files an Inbox document under its pending suggestion in one click', async ({ page }) => {
  const resolutions = []
  const writes = []
  const options = {
    filingTreeChosen: true,
    jdCategories: [
      { id: 21, code: 21, name: 'Banking', area_code: 20, area_name: 'Money' },
      { id: 49, code: 49, name: 'Inbox', area_code: 40, area_name: 'System', system: true },
    ],
    documents: [
      { id: 42, title: 'Unfiled statement', jd_category_id: 49, created_at: 1780000000, tags: [] },
      { id: 43, title: 'Unfiled note', jd_category_id: 49, created_at: 1780000000, tags: [] },
    ],
    approvalTasks: [{
      id: 7, doc_id: 42, approval_name: 'document-change', choices: ['apply', 'reject'], status: 'open',
      vars: { field: 'jd_category', proposed_id: 21, proposed_value: 'Banking', source_current: true, review_conflict: false, reason: 'review_first' },
    }],
  }
  await mockAPI(page, options)
  await page.route('**/api/approvals/tasks/7/resolve', route => {
    resolutions.push(route.request().postDataJSON())
    return route.fulfill({ json: {} })
  })
  await page.route('**/api/documents/42', route => {
    if (route.request().method() !== 'PATCH') return route.fallback()
    writes.push(route.request().postDataJSON())
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/inbox')

  const suggested = page.getByRole('button', { name: 'File Unfiled statement under 21 Banking, as suggested', exact: true })
  await expect(suggested).toBeVisible()
  await expect(page.getByRole('button', { name: /Unfiled note under .*, as suggested/ })).toHaveCount(0)
  await suggested.click()
  await expect.poll(() => resolutions).toEqual([{ choice: 'apply' }])
  const notice = page.locator('.topbar .notice')
  await expect(notice).toContainText('Filed under 21 Banking')
  await notice.getByRole('button', { name: /Undo/ }).click()
  await expect.poll(() => writes).toEqual([{ jd_category_id: 49 }])
})

test('shows coming-up dates on the Dashboard and a document date with a calendar file', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-10-23T12:00:00'))
  const date = (id, document_id, document_title, role, value) => ({
    id, document_id, document_title, type: 'date', role, status: 'accepted', reviewed_at: 1780200000,
    value: { date: value, precision: 'day' }, sort_value: value,
  })
  const queries = []
  await mockAPI(page, {
    filingTreeChosen: true,
    capabilities: ['archive_intelligence'],
    documentDetails: { 42: { document: { title: 'Car insurance policy' } } },
    intelligenceQueries: queries,
    intelligence: query => query.document_ids === '42'
      ? { results: [date(9, 42, 'Car insurance policy', 'renewal', '2026-11-20')] }
      : { count: 2, results: [
        date(7, 41, 'Electricity bill', 'due', '2026-10-25'),
        date(9, 42, 'Car insurance policy', 'renewal', '2026-11-20'),
      ] },
  })
  await page.goto('/#/dashboard')
  const comingUp = page.locator('.coming-up')
  await expect(comingUp.locator('.irow')).toHaveCount(2)
  await expect(comingUp.locator('.irow').first()).toContainText('Electricity bill')
  await expect(comingUp.locator('.irow').first()).toContainText('in 2 days')
  await expect(comingUp.locator('.irow').nth(1)).toHaveAttribute('href', '#/doc/42')
  const range = queries.find(query => query.sort_from)
  expect([range.status, range.precision, range.sort_from, range.sort_to]).toEqual(['accepted', 'day', '2026-10-23', '2026-11-22'])
  expect(range.role.split(',').sort()).toEqual(['due', 'expiry', 'renewal'])

  await page.goto('/#/doc/42')
  const dates = page.locator('.document-dates')
  await expect(dates).toContainText('Renewal')
  await expect(dates).toContainText('in 4 weeks')
  await dates.getByRole('button', { name: 'Add to calendar', exact: true }).click()
  await dates.getByRole('combobox', { name: 'Remind me' }).selectOption({ label: 'On the day' })
  const download = page.waitForEvent('download')
  await dates.getByRole('button', { name: 'Download .ics' }).click()
  const file = await download
  expect(file.suggestedFilename()).toBe('suchi-date-9-2026-11-20.ics')
  const chunks = []
  for await (const chunk of await file.createReadStream()) chunks.push(chunk)
  expect(Buffer.concat(chunks).toString()).toContain('TRIGGER:PT0S\r\n')
})

test('moves the rest of a long document date schedule behind More', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-10-23T12:00:00'))
  const schedule = Array.from({ length: 16 }, (_, index) => {
    const value = index ? new Date(Date.UTC(2026, 9 + index, 5)).toISOString().slice(0, 10) : '2026-10-12'
    return {
      id: index + 1, document_id: 42, document_title: 'Car loan schedule', type: 'date', role: index ? 'due' : 'issued',
      status: 'accepted', reviewed_at: 1780200000, value: { date: value, precision: 'day' }, sort_value: value,
    }
  })
  await mockAPI(page, {
    filingTreeChosen: true,
    capabilities: ['archive_intelligence'],
    documentDetails: { 42: { document: { title: 'Car loan schedule' } } },
    intelligence: () => ({ results: schedule, total: schedule.length }),
  })
  await page.goto('/#/doc/42')
  const dates = page.locator('.document-dates').first()
  await expect(dates.locator('.document-date')).toHaveCount(3)
  await expect(dates.locator('.document-date').first()).toContainText('Issued')
  const more = page.locator('.more-fields-toggle')
  await expect(more).toContainText('13 dates')
  await more.click()
  const laterDates = page.locator('.more-fields .document-dates')
  await expect(laterDates.locator('.document-date')).toHaveCount(13)
  await expect(laterDates.locator('.document-date').first()).toContainText('Jan 5, 2027')
  await expect(page.locator('.more-fields dt').first()).toHaveText('Later dates')
  await expect(laterDates.locator('.document-date').last()).toContainText('Jan 5, 2028')
})

test('caps Coming up at three dates and counts the rest in its heading', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-10-24T12:00:00'))
  const dates = Array.from({ length: 18 }, (_, index) => {
    const value = `2026-11-${String(index + 1).padStart(2, '0')}`
    return {
      id: index + 1, document_id: 100 + index, document_title: `Bill ${index + 1}`, type: 'date', role: 'due',
      status: 'accepted', reviewed_at: 1780200000, value: { date: value, precision: 'day' }, sort_value: value,
    }
  })
  await mockAPI(page, {
    filingTreeChosen: true,
    capabilities: ['archive_intelligence'],
    intelligence: query => {
      const issued = Array.from({ length: 50 }, (_, i) => ({ ...dates[0], id: 100 + i, role: 'issued', document_title: `Receipt ${i}` }))
      const matches = [...issued, ...dates].filter(date => !query.role || query.role.split(',').includes(date.role))
      return { count: matches.length, results: matches.slice(0, Number(query.page_size)) }
    },
  })
  await page.goto('/#/dashboard')
  const comingUp = page.locator('.coming-up')
  await expect(comingUp.locator('.irow')).toHaveCount(3)
  await expect(comingUp.locator('.irow').first()).toContainText('Bill 1')
  const count = page.locator('.coming-count')
  await expect(count).toHaveText(' · 18')
  await expect(count).toHaveAttribute('title', '18 dates in the next 30 days')
})

test('keeps Coming up in place with one line when the next 30 days are empty', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    capabilities: ['archive_intelligence'],
    intelligence: () => ({ results: [] }),
  })
  await page.goto('/#/dashboard')
  await expect(page.getByRole('heading', { name: 'Coming up' })).toBeVisible()
  await expect(page.locator('.coming-up')).toHaveText('Nothing in the next 30 days.')
  await expect(page.locator('.dash-head').filter({ hasText: 'Coming up' }).getByRole('link', { name: 'Calendar', exact: true })).toHaveAttribute('href', '#/calendar')
})

test('Omnibox cancels pending document searches on edits and dismissal', async ({ page }) => {
  await mockAPI(page)
  const pending = []
  const views = []
  await page.route('**/api/search/?*', route => { pending.push(route) })
  await page.route('**/api/saved_views/?*', route => { views.push(route.request()) })
  await page.goto('/#/documents')
  const field = page.getByRole('searchbox', { name: 'Search or run a command' })
  await field.focus()
  await field.fill('   ')
  await expect(page.getByRole('listbox')).toBeVisible()
  await paintSettled(page)
  expect(views).toHaveLength(0)
  await field.fill('r')
  await expect.poll(() => views.length).toBe(1)
  await field.fill('rent')
  await expect.poll(() => pending.length).toBe(1)
  const canceled = page.waitForEvent('requestfailed', r => r === pending[0].request())
  await field.fill('receipt')
  await canceled
  await expect.poll(() => pending.length).toBe(2)
  expect(views).toHaveLength(1)
  const dismissed = page.waitForEvent('requestfailed', r => r === pending[1].request())
  const viewsDismissed = page.waitForEvent('requestfailed', r => r === views[0])
  await field.press('Escape')
  await Promise.all([dismissed, viewsDismissed])
  await expect(page.getByRole('listbox')).toHaveCount(0)
  await field.fill('bills')
  await expect.poll(() => views.length).toBe(2)
})

test('Omnibox keeps the highlighted command when matching documents arrive', async ({ page }) => {
  await mockAPI(page, { filingTreeChosen: true })
  let search
  await page.route('**/api/search/?*', route => { search = route })
  await page.goto('/#/dashboard')
  const field = page.getByRole('searchbox', { name: 'Search or run a command' })
  await field.fill('new view')
  await field.press('ArrowDown')
  const command = page.getByRole('option', { name: 'New view', exact: true })
  await expect(command).toHaveAttribute('aria-selected', 'true')
  await expect.poll(() => !!search).toBe(true)
  expect(new URL(search.request().url()).searchParams.get('include_snippets')).toBe('0')
  await search.fulfill({ json: { count: 1, results: [{ id: 11, title: 'New view receipt' }] } })
  await expect(page.getByRole('option', { name: 'New view receipt' })).toBeVisible()
  await expect(command).toHaveAttribute('aria-selected', 'true')
  await field.press('Enter')
  await expect(page).toHaveURL(/#\/views\?new=1$/)
})

test('finds documents, recent documents, views and commands from the Omnibox', async ({ page }) => {
  await mockAPI(page, {
    filingTreeChosen: true,
    documentDetails: { 42: { document: { title: 'Electricity bill' } } },
    savedViews: [{ id: 9, name: 'Electricity bills', filter_json: JSON.stringify({ q: 'electricity' }), shared: false }],
    searchByQuery: { elec: { results: [{ id: 51, title: 'Electricity bill March 2026', snippet: '' }] } },
  })
  await page.goto('/#/doc/42')
  await expect(page.locator('.title-rename')).toHaveText('Electricity bill')
  await page.goto('/#/dashboard')

  const omni = page.getByRole('searchbox', { name: 'Search or run a command' })
  await omni.focus()
  const menu = page.getByRole('listbox')
  await expect(menu.getByText('Recent', { exact: true })).toBeVisible()
  await expect(menu.getByRole('option', { name: 'Electricity bill', exact: true })).toBeVisible()
  await expect(menu.getByRole('option', { name: 'New view', exact: true })).toBeVisible()
  await expect(menu.getByRole('option', { name: 'Pair a phone', exact: true })).toBeVisible()

  await omni.fill('elec')
  await expect(menu.getByRole('option', { name: 'Electricity bill March 2026', exact: true })).toBeVisible()
  await expect(menu.getByRole('option', { name: 'Electricity bills', exact: true })).toBeVisible()
  await omni.press('ArrowDown')
  await omni.press('Enter')
  await expect(page).toHaveURL(/#\/doc\/51$/)

  await omni.fill('pair')
  await menu.getByRole('option', { name: 'Pair a phone', exact: true }).click()
  await expect(page).toHaveURL(/#\/settings$/)
})

test('opens processing issues from the Dashboard and retries them all', async ({ page }) => {
  const retried = []
  await mockAPI(page, {
    filingTreeChosen: true,
    documentsCount: 3,
    deadJobs: [
      { id: 71, kind: 'post-ingest', state: 'dead', attempts: 3, doc_id: 42, doc_title: 'Scanned lease', last_error: 'ocr failed' },
      { id: 72, kind: 'post-ingest', state: 'dead', attempts: 3, doc_id: 43, last_error: 'ocr failed' },
    ],
  })
  await page.route('**/api/tasks/*/retry', route => {
    retried.push(Number(new URL(route.request().url()).pathname.split('/').at(-2)))
    return route.fulfill({ json: {} })
  })
  await page.goto('/#/dashboard')
  await expect(page.locator('a.metric.card.bad')).toHaveAttribute('href', '#/tasks?tab=issues')
  await page.goto('/#/tasks?tab=issues')
  await expect(page.getByRole('link', { name: 'Scanned lease', exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Document #43', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Retry all', exact: true }).click()
  await expect.poll(() => retried).toEqual([71, 72])
  await expect(page.locator('.topbar .notice')).toContainText('Started 2 processing steps again')
})

test('offers rich query examples, a shortcut overlay and other ways to add documents', async ({ page }) => {
  const searches = []
  await mockAPI(page, { filingTreeChosen: true, documentsCount: 0 })
  await page.route('**/api/search/**', route => {
    searches.push(new URL(route.request().url()).searchParams.get('q'))
    return route.fallback()
  })
  await page.goto('/#/dashboard')
  const otherWays = page.locator('.onboarding-alternatives')
  await expect(otherWays.getByRole('link', { name: 'Watch a folder', exact: true })).toHaveAttribute('href', '#/settings?tab=archive&section=sources')
  await expect(otherWays.getByRole('link', { name: 'Pair a phone', exact: true })).toHaveAttribute('href', '#/settings?pair=1')

  await page.locator('body').press('?')
  const help = page.getByRole('dialog', { name: 'Keyboard shortcuts' })
  await expect(help).toContainText('Undo the last filing or Trash move')
  await page.keyboard.press('Escape')
  await expect(help).toHaveCount(0)

  await page.goto('/#/search')
  const example = page.locator('.search-example').filter({ hasText: 'date-role:expiry' })
  await example.click()
  await expect.poll(() => searches.some(query => query?.startsWith('date-role:expiry date:>='))).toBe(true)
  await expect(page).toHaveURL(/#\/search\?q=date-role%3Aexpiry/)
})

test('shows a Vision review when a scan finishes between stats polls', async ({ page }) => {
  const doc = { id: 61, title: 'Scanned receipt', created_at: 1780000000, tags: [] }
  const options = { filingTreeChosen: true, documents: [{ ...doc, processing: true }] }
  await mockAPI(page, options)
  await page.clock.install()
  await page.goto('/#/documents')
  const link = page.getByRole('link', { name: doc.title, exact: true })
  await expect(link).toBeVisible()
  await expect(link).not.toContainText('Review Vision OCR')
  options.documents = [{ ...doc, ocr_review_id: 7 }]
  await page.clock.runFor(15_000)
  await expect(link).toHaveAccessibleDescription('Review Vision OCR')
  await expect(link.getByText('Review Vision OCR')).toBeVisible()
})

test('keeps rescan choices open when another document finishes processing', async ({ page }) => {
  const selected = { id: 61, title: 'Statement', mime_type: 'application/pdf' }
  const other = { id: 62, title: 'Receipt' }
  const options = { filingTreeChosen: true, documents: [selected, { ...other, processing: true }] }
  await mockAPI(page, options)
  await page.route('**/api/documents/rescan-languages?documents=61', route => route.fulfill({ json: { available: ['eng', 'hin'] } }))
  await page.clock.install()
  await page.goto('/#/documents')
  await page.getByLabel('Select Statement', { exact: true }).check()
  await page.getByRole('button', { name: 'Rescan', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Rescan 1 document' })
  const choice = dialog.getByRole('radio', { name: 'Choose languages' })
  await choice.check()
  options.documents = [selected, { ...other, ocr_review_id: 7 }]
  await page.clock.runFor(15_000)
  await expect(page.getByText('Review Vision OCR')).toBeVisible()
  await expect(choice).toBeChecked()
})

test('refreshes the processing list as documents finish and stays quiet when idle', async ({ page }) => {
  const listRequests = []
  const options = {
    filingTreeChosen: true,
    processingReading: 2,
    documents: [
      { id: 61, title: 'Scan one', created_at: 1780000000, tags: [] },
      { id: 62, title: 'Scan two', created_at: 1780000000, tags: [] },
    ],
  }
  await mockAPI(page, options)
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === '/api/documents/' && url.searchParams.get('q') === 'is:processing') listRequests.push(url.search)
  })
  await page.clock.install()
  await page.goto('/#/documents?q=is%3Aprocessing')
  await expect(page.locator('.document-row')).toHaveCount(2)
  const initial = listRequests.length

  options.processingReading = 1
  options.documents = [options.documents[1]]
  await page.clock.runFor(5_000)
  await expect(page.locator('.document-row')).toHaveCount(1)
  expect(listRequests.length).toBe(initial + 1)

  options.processingReading = 0
  options.documents = []
  await page.clock.runFor(5_000)
  await expect(page.locator('.document-row')).toHaveCount(0)
  const settled = listRequests.length
  // Nothing left processing: idle status polls do not reload the list.
  await page.clock.runFor(60_000)
  expect(listRequests.length).toBe(settled)
})
