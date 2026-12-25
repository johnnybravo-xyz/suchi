// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict'
import test from 'node:test'
import { readdirSync } from 'node:fs'
import english from '../i18n/locales/en.json' with { type: 'json' }
import german from '../testdata/locales/de.js'
import { localeRuntimeState, localeState, setLocale, t } from './i18n.svelte.js'
import { initializeLocale, validateCatalog } from './locale-runtime.js'
import { availableLocales, languageOption } from './locale-options.js'
import { refreshSession, session } from './session.svelte.js'
import { formatDate, formatNumber, plural } from './format.js'

test('every selectable language has a matching server catalog and valid translations', async () => {
  const browser = new URL('../i18n/locales/', import.meta.url)
  const server = new URL('../../../core/i18n/strings/', import.meta.url)
  const tags = (dir, suffix) => readdirSync(dir).filter(file => file.endsWith(suffix)).map(file => file.slice(0, -suffix.length)).sort()
  const locales = tags(browser, '.json')
  assert.deepEqual(locales, tags(server, '.yaml'))
  for (const locale of locales) {
    assert.equal(Intl.getCanonicalLocales(locale)[0], locale)
    const catalog = await Bun.file(new URL(`${locale}.json`, browser)).json()
    validateCatalog(locale, catalog)
    const yaml = Bun.YAML.parse(await Bun.file(new URL(`${locale}.yaml`, server)).text())
    assert.equal(catalog['_meta.direction'], yaml['meta.direction'], locale)
  }
})

test('switches message and plural language without changing regional formats', async () => {
  await initializeLocale({ './en.json': async () => english, './de.json': async () => german })
  try {
    await setLocale('en', { persist: false })
    assert.equal(languageOption('de'), 'Deutsch · German')
    assert.equal(languageOption('en'), 'English')
    await setLocale('de-DE', { persist: false })
    assert.equal(languageOption('de'), 'Deutsch')
    assert.equal(languageOption('en'), 'English · Englisch')
    assert.equal(languageOption('zz'), 'zz')
    assert.equal(localeState.locale, 'de')
    assert.equal(localeState.direction, 'ltr')
    assert.equal(t('language.label'), 'Sprache')
    assert.equal(t('accountSettings.profileSaved'), 'Profile saved')
    assert.equal(t('apiError.requestFailed', { status: 418 }), 'Die Anfrage ist fehlgeschlagen (HTTP 418).')
    const numbers = new Intl.NumberFormat()
    assert.equal(formatNumber(1234.5), numbers.format(1234.5))
    assert.equal(plural('archiveChat.documentCount', 1), `${numbers.format(1)} Dokument`)
    assert.equal(plural('archiveChat.documentCount', 1234), `${numbers.format(1234)} Dokumente`)
    const date = new Date(2026, 8, 14)
    const parts = { day: 'numeric', month: 'long', year: 'numeric' }
    assert.equal(formatDate(date, parts), new Intl.DateTimeFormat(undefined, { ...parts, calendar: 'gregory' }).format(date))
  } finally {
    await setLocale('en', { persist: false })
    localeRuntimeState.loaders.clear()
    localeRuntimeState.catalogs.delete('de')
  }
})

test('an unavailable language keeps the signed-in account and retries on the next refresh', async () => {
  const previousFetch = globalThis.fetch
  const previousSession = { ...session }
  globalThis.fetch = async () => Response.json({ user_id: 7, locale: 'fr' })
  let offline = true
  try {
    await initializeLocale({
      './en.json': async () => english,
      './fr.json': async () => {
        if (offline) throw new Error('offline')
        return { '_meta.locale': 'fr', '_meta.direction': 'ltr', 'language.label': 'Langue' }
      },
    })
    assert.deepEqual(availableLocales(), ['en', 'fr'])
    await refreshSession()
    assert.equal(session.user.user_id, 7)
    assert.equal(session.user.locale, 'fr')
    assert.equal(t('language.label'), 'Language')
    offline = false
    await refreshSession()
    assert.equal(t('language.label'), 'Langue')
    assert.equal(plural('archiveChat.documentCount', 0), '0 documents')
  } finally {
    globalThis.fetch = previousFetch
    Object.assign(session, previousSession)
    await setLocale('en', { persist: false })
    localeRuntimeState.loaders.clear()
    localeRuntimeState.catalogs.delete('fr')
  }
})

test('rejects invalid translations but allows additional plural forms', () => {
  const validate = entries => validateCatalog('de', { ...german, ...entries })
  validate({ 'archiveChat.documentCount.few': '{count} Dokumente' })
  assert.throws(() => validate({ 'common.cancel': '  ' }), /empty locale message/)
  assert.throws(() => validate({ 'common.removed': 'Alt' }), /unknown locale message/)
  assert.throws(() => validate({ 'intelligence.role.few': 'Andere' }), /unknown locale message/)
  assert.throws(() => validate({ 'apiError.requestFailed': 'Fehler {code}' }), /placeholders differ/)
  assert.throws(() => validate({ 'archiveChat.documentCount.few': 'Dokumente' }), /placeholders differ/)
  assert.throws(() => validate({ '_meta.direction': 'left' }), /invalid locale direction/)
})

test('every English placeholder can be interpolated', () => {
  // `{{ … }}` is literal folder-layout template text, not a placeholder.
  for (const [key, message] of Object.entries(english)) {
    for (const [placeholder] of String(message).matchAll(/(?<!\{)\{[^{}]*\}(?!\})/g)) {
      assert.match(placeholder, /^\{[A-Za-z][A-Za-z0-9_]*\}$/, `${key}: ${placeholder}`)
    }
  }
})
