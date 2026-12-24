// SPDX-License-Identifier: AGPL-3.0-or-later

import { DEFAULT_LOCALE, localeRuntimeState, localeState } from './i18n.svelte.js'

const COOKIE_NAME = 'suchi_locale'
const { loaders, catalogs, fallback } = localeRuntimeState

function normalizeTag(value) {
  const raw = String(value || '').trim().replaceAll('_', '-')
  if (!raw) return ''
  try { return Intl.getCanonicalLocales(raw)[0] || '' } catch { return '' }
}

function resolveLocale(value) {
  const exact = normalizeTag(value)
  if (!exact) return ''
  if (loaders.has(exact)) return exact
  const base = exact.split('-')[0]
  return loaders.has(base) ? base : ''
}

function cookieLocale() {
  if (typeof document === 'undefined') return ''
  const prefix = `${COOKIE_NAME}=`
  for (const part of document.cookie.split(';')) {
    const item = part.trim()
    if (item.startsWith(prefix)) return decodeURIComponent(item.slice(prefix.length))
  }
  return ''
}

function browserLocale() {
  if (typeof navigator === 'undefined') return DEFAULT_LOCALE
  for (const candidate of navigator.languages || [navigator.language]) {
    const locale = resolveLocale(candidate)
    if (locale) return locale
  }
  return DEFAULT_LOCALE
}

export function validateCatalog(locale, catalog) {
  if (!catalog || typeof catalog !== 'object' || Array.isArray(catalog)) {
    throw new Error(`invalid locale catalog: ${locale}`)
  }
  if (catalog['_meta.locale'] !== locale) throw new Error(`locale metadata mismatch: ${locale}`)
  const direction = catalog['_meta.direction']
  if (direction !== 'ltr' && direction !== 'rtl') throw new Error(`invalid locale direction: ${locale}`)
  for (const key of Object.keys(catalog)) {
    if (key === '_meta.locale' || key === '_meta.direction') continue
    const value = catalog[key]
    if (typeof value !== 'string' || !value.trim()) throw new Error(`empty locale message: ${locale}:${key}`)
    let source = fallback[key]
    if (!Object.hasOwn(fallback, key)) {
      const group = key.match(/^(.*)\.(zero|two|few|many)$/)?.[1]
      if (!group || !fallback[`${group}.one`]) throw new Error(`unknown locale message: ${locale}:${key}`)
      source = fallback[`${group}.other`]
    }
    if (!samePlaceholders(source, value)) throw new Error(`locale placeholders differ: ${locale}:${key}`)
  }
}

function samePlaceholders(expectedMessage, actualMessage) {
  const expected = placeholders(expectedMessage)
  const actual = placeholders(actualMessage)
  return expected.length === actual.length && expected.every((name, index) => name === actual[index])
}

function placeholders(message) {
  return [...new Set([...String(message).matchAll(/\{([A-Za-z][A-Za-z0-9_]*)\}/g)].map((match) => match[1]))].sort()
}

async function applyLocale(locale) {
  let catalog = catalogs.get(locale)
  if (!catalog) {
    try {
      catalog = await loaders.get(locale)()
      validateCatalog(locale, catalog)
      catalogs.set(locale, catalog)
    } catch {
      // A missing chunk must not invalidate the session or its saved preference.
      locale = DEFAULT_LOCALE
      catalog = fallback
    }
  }
  localeState.locale = locale
  localeState.direction = catalog['_meta.direction']
  if (typeof document !== 'undefined') {
    document.documentElement.lang = locale
    document.documentElement.dir = localeState.direction
  }
}

// Vite expands the glob at build time. Bun tests supply their own lazy modules.
export function initializeLocale(modules = import.meta.glob('../i18n/locales/*.json', { import: 'default' })) {
  for (const [path, load] of Object.entries(modules)) {
    const locale = path.slice(path.lastIndexOf('/') + 1, -'.json'.length)
    loaders.set(locale, load)
  }
  return applyLocale(resolveLocale(cookieLocale()) || browserLocale())
}

export async function setLocale(preference, { persist = true, reload = false } = {}) {
  const requested = preference === 'auto' || preference === '' ? browserLocale() : resolveLocale(preference)
  const locale = requested || DEFAULT_LOCALE
  await applyLocale(locale)
  if (persist && typeof document !== 'undefined') {
    if (preference === 'auto' || preference === '') {
      document.cookie = `${COOKIE_NAME}=; Path=/; Max-Age=0; SameSite=Lax`
    } else {
      document.cookie = `${COOKIE_NAME}=${encodeURIComponent(locale)}; Path=/; Max-Age=31536000; SameSite=Lax`
    }
  }
  if (reload && typeof location !== 'undefined') location.reload()
  return localeState.locale
}
