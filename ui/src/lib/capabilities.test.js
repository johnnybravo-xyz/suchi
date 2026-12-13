// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict'
import test from 'node:test'
import { hasCapability } from './capabilities.js'

test('Browse requires a per-user grant for either role', () => {
  for (const role of ['admin', 'member']) {
    assert.equal(hasCapability({ role }, 'browse_folders'), false)
    assert.equal(hasCapability({ role, capabilities: ['mailboxes'] }, 'browse_folders'), false)
    assert.equal(hasCapability({ role, capabilities: ['browse_folders'] }, 'browse_folders'), true)
  }
})

test('treats admins as implicitly capable and checks member grants', () => {
  assert.equal(hasCapability({ role: 'admin', capabilities: [] }, 'share_views'), true)
  assert.equal(hasCapability({ role: 'member', capabilities: ['share_views'] }, 'share_views'), true)
  assert.equal(hasCapability({ role: 'member', capabilities: [] }, 'share_views'), false)
})
