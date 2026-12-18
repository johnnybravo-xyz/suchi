// SPDX-License-Identifier: AGPL-3.0-or-later

import { captureScope, scopeCurrent } from './systems.svelte.js'
import { requestStatusRefresh } from './processing_bus.svelte.js'

// Successful uploads bump this signal so same-tab lists refresh.

export const uploadBus = $state({ revision: 0 })
let refreshTimer
let batchTimer
let batchScope

function refreshStats() {
  clearTimeout(refreshTimer)
  clearTimeout(batchTimer)
  if (scopeCurrent(batchScope)) requestStatusRefresh()
  batchScope = undefined
}

export function markUploaded(scope = captureScope()) {
  if (!scopeCurrent(scope)) return
  uploadBus.revision++
  // Coalesce acceptance and completion, but don't wait for a long batch to go quiet.
  if (!batchScope || !scopeCurrent(batchScope)) {
    clearTimeout(batchTimer)
    batchScope = scope
    batchTimer = setTimeout(refreshStats, 1000)
  }
  clearTimeout(refreshTimer)
  refreshTimer = setTimeout(refreshStats, 200)
}
