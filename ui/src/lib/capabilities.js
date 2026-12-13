// SPDX-License-Identifier: AGPL-3.0-or-later
import { t } from './i18n.svelte.js'


const USER_CAPABILITIES = Object.freeze([
  Object.freeze({
    key: 'archive_chat',
    get label() { return t('capabilities.archiveChat.label') },
    get description() { return t('capabilities.archiveChat.description') },
  }),
  Object.freeze({
    key: 'archive_intelligence',
    get label() { return t('capabilities.archiveIntelligence.label') },
    get description() { return t('capabilities.archiveIntelligence.description') },
  }),
  Object.freeze({
    key: 'browse_folders',
    get label() { return t('capabilities.browseFolders.label') },
    get description() { return t('capabilities.browseFolders.description') },
  }),
  Object.freeze({
    key: 'mailboxes',
    get label() { return t('capabilities.mailboxes.label') },
    get description() { return t('capabilities.mailboxes.description') },
  }),
  Object.freeze({
    key: 'share_links',
    get label() { return t('capabilities.shareLinks.label') },
    get description() { return t('capabilities.shareLinks.description') },
  }),
  Object.freeze({
    key: 'share_views',
    get label() { return t('capabilities.shareViews.label') },
    get description() { return t('capabilities.shareViews.description') },
  }),
])

const ADMIN_OPTIONS = USER_CAPABILITIES.filter(cap => cap.key === 'browse_folders')

export function capabilityOptions(role) {
  return role === 'admin' ? ADMIN_OPTIONS : USER_CAPABILITIES
}

export function hasCapability(user, capability) {
  return (user?.role === 'admin' && capability !== 'browse_folders') ||
    user?.capabilities?.includes(capability) === true
}
