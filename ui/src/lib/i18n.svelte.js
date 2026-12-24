// SPDX-License-Identifier: AGPL-3.0-or-later

const englishModule = await import('../i18n/locales/en.json')
const english = englishModule.default || englishModule

export const DEFAULT_LOCALE = 'en'

const defaultDirection = english['_meta.direction']
export const localeRuntimeState = {
  fallback: english,
  catalogs: new Map([[DEFAULT_LOCALE, english]]),
  loaders: new Map(),
  numberFormat: new Intl.NumberFormat(),
}

export const localeState = $state({
  locale: DEFAULT_LOCALE,
  direction: defaultDirection,
})

export async function setLocale(preference, options) {
  const runtime = await import('./locale-runtime.js')
  return runtime.setLocale(preference, options)
}

export function t(key, values = {}, catalog = localeRuntimeState.catalogs.get(localeState.locale)) {
  const message = catalog[key] ?? english[key]
  if (message === undefined) return key
  return message.replace(/\{([A-Za-z][A-Za-z0-9_]*)\}/g, (_, name) => {
    const value = values[name]
    if (value == null) return `{${name}}`
    return typeof value === 'number' ? localeRuntimeState.numberFormat.format(value) : value
  })
}
