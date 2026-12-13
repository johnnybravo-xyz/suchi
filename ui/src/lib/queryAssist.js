// SPDX-License-Identifier: AGPL-3.0-or-later

import { autocomplete } from './api.js'

export function createQueryAssistant(onSuggestions, { delay = 140, limit = 8 } = {}) {
  let timer
  let version = 0
  let activeController // stop stale suggestions at the server too

  function cancel() {
    version++
    clearTimeout(timer)
    timer = undefined
    activeController?.abort()
    activeController = undefined
  }

  function clear() {
    cancel()
    onSuggestions([])
  }

  function input(event) {
    const value = event.currentTarget.value
    if (event.isComposing || !value.trim()) return clear()
    cancel()
    const current = version
    timer = setTimeout(async () => {
      timer = undefined
      const controller = new AbortController()
      activeController = controller
      try {
        const response = await autocomplete(value, limit, controller.signal)
        const next = (response?.results || response || []).filter((suggestion) => suggestion.query)
        if (current === version) onSuggestions(next)
      } catch {
        if (current === version) onSuggestions([])
      } finally {
        if (activeController === controller) activeController = undefined
      }
    }, delay)
  }

  return { input, clear, dispose: cancel }
}
