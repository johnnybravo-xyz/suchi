// SPDX-License-Identifier: AGPL-3.0-or-later

import { DEFAULT_LOCALE, localeRuntimeState, localeState } from './i18n.svelte.js'

export function availableLocales() {
  return [...localeRuntimeState.loaders.keys()].sort((a, b) => a === DEFAULT_LOCALE ? -1 : b === DEFAULT_LOCALE ? 1 : a.localeCompare(b))
}

let names
let namesLocale
export function displayLanguage(locale, displayLocale = localeState.locale) {
  try {
    if (displayLocale !== localeState.locale) {
      return new Intl.DisplayNames(displayLocale, { type: 'language' }).of(locale) || locale
    }
    if (displayLocale !== namesLocale) {
      names = new Intl.DisplayNames(displayLocale, { type: 'language' })
      namesLocale = displayLocale
    }
    return names.of(locale) || locale
  } catch { return locale }
}

// Keep a recognizable name even when the current interface is unreadable.
export function languageOption(locale) {
  const label = displayLanguage(locale)
  if (locale === localeState.locale) return label
  const native = displayLanguage(locale, locale)
  if (native === locale || native === label) return label
  return label === locale ? native : `${native} · ${label}`
}

// Display translated names without changing the model IDs sent to OCR.
export function ocrOption(code) {
  const base = code.replace(/_(vert|old)$/, '')
  const locale = base === 'chi_sim' ? 'zh-Hans' : base === 'chi_tra' ? 'zh-Hant' : base.replaceAll('_', '-')
  const name = displayLanguage(locale)
  const native = displayLanguage(locale, locale)
  return { code, name: name === locale ? code : name, native: native === locale || native === name ? '' : native }
}

// Intl supplies the translations, but doesn't enumerate language codes.
const isoLanguages = 'aa ab ae af ak am an ar as av ay az ba be bg bh bi bm bn bo br bs ca ce ch co cr cs cu cv cy da de dv dz ee el en eo es et eu fa ff fi fj fo fr fy ga gd gl gn gu gv ha he hi ho hr ht hu hy hz ia id ie ig ii ik io is it iu ja jv ka kg ki kj kk kl km kn ko kr ks ku kv kw ky la lb lg li ln lo lt lu lv mg mh mi mk ml mn mr ms mt my na nb nd ne ng nl nn no nr nv ny oc oj om or os pa pi pl ps pt qu rm rn ro ru rw sa sc sd se sg si sk sl sm sn so sq sr ss st su sv sw ta te tg th ti tk tl tn to tr ts tt tw ty ug uk ur uz ve vi vo wa wo xh yi yo za zh zu'

export function languageCode(value) {
  const code = value.trim().toLowerCase()
  if (!/^[a-z]{3}$/.test(code)) return code
  const [canonical] = Intl.getCanonicalLocales(code)
  return canonical.length === 2 ? canonical : code
}

export function languageNames() {
  return isoLanguages.split(' ').map(id => {
    const label = displayLanguage(id)
    const native = displayLanguage(id, id)
    return { id, slug: id, name: native && native !== label && native !== id ? `${label} · ${native}` : label }
  })
}
