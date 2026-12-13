// SPDX-License-Identifier: AGPL-3.0-or-later
import { t } from './i18n.svelte.js'

import { DATE_ROLES, intelligenceRoleLabel } from './intelligence.js'

function dayBounds(event) {
  if (event?.type !== 'date' || event.status !== 'accepted' ||
      !Number.isSafeInteger(event.reviewed_at) || event.reviewed_at <= 0 ||
      !DATE_ROLES.includes(event.role) || event.value?.precision !== 'day' ||
      !Number.isSafeInteger(event.id) || event.id <= 0 ||
      !Number.isSafeInteger(event.document_id) || event.document_id <= 0) return null
  const value = event.value.date
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value) || value.startsWith('0000-')) return null
  const date = new Date(`${value}T00:00:00Z`)
  if (!Number.isFinite(date.getTime()) || date.toISOString().slice(0, 10) !== value) return null
  date.setUTCDate(date.getUTCDate() + 1)
  if (date.getUTCFullYear() > 9999) return null
  return { start: value.replaceAll('-', ''), end: date.toISOString().slice(0, 10).replaceAll('-', '') }
}

export const REMINDER_DAYS = Object.freeze([0, 1, 7, 30, 60, 90])

export function defaultReminder(role) {
  if (role === 'due') return 1
  return role === 'expiry' || role === 'renewal' ? 7 : null
}

export function canExportCalendarDate(event) {
  return dayBounds(event) !== null
}

function escapeText(value) {
  return String(value).replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '')
    .replaceAll('\\', '\\\\').replace(/\r\n|\r|\n/g, '\\n').replaceAll(';', '\\;').replaceAll(',', '\\,')
}

function foldLine(value) {
  const encoder = new TextEncoder()
  let folded = ''
  let width = 0
  // RFC 5545 limits physical lines to 75 UTF-8 octets, including continuation whitespace.
  for (const character of value) {
    const size = encoder.encode(character).length
    if (width + size > 75) {
      folded += '\r\n '
      width = 1
    }
    folded += character
    width += size
  }
  return folded
}

export function calendarDateFile(event, appURL, now = new Date(), days = defaultReminder(event?.role)) {
  const bounds = dayBounds(event)
  if (!bounds) throw new Error(t('calendarExport.exactDayOnly'))
  if (days !== null && !REMINDER_DAYS.includes(days)) throw new Error(t('calendarExport.invalidReminder'))
  const documentURL = new URL(appURL)
  if (!['http:', 'https:'].includes(documentURL.protocol)) throw new Error(t('calendarExport.httpURLRequired'))
  documentURL.username = ''
  documentURL.password = ''
  documentURL.search = ''
  const system = new URLSearchParams(documentURL.hash.split('?')[1] || '').get('system')
  documentURL.hash = `/doc/${event.document_id}${system ? `?system=${encodeURIComponent(system)}` : ''}`
  const title = event.document_title || t('calendarExport.documentNumber', { id: event.document_id })
  const stamp = now.toISOString().replace(/[-:]/g, '').replace(/\.\d{3}Z$/, 'Z')
  const lines = [
    'BEGIN:VCALENDAR',
    'VERSION:2.0',
    'PRODID:-//Suchi//Document dates//EN',
    'BEGIN:VEVENT',
    `UID:${escapeText(`${documentURL.origin}${documentURL.pathname}#suchi-date-${event.id}-${event.reviewed_at}`)}`,
    `DTSTAMP:${stamp}`,
    `DTSTART;VALUE=DATE:${bounds.start}`,
    `DTEND;VALUE=DATE:${bounds.end}`,
    `SUMMARY:${escapeText(`${intelligenceRoleLabel(event.role)}: ${title}`)}`,
    `DESCRIPTION:${escapeText(`${t('calendarExport.reviewedDateDescription')}\n${documentURL.href}`)}`,
    `URL:${documentURL.href}`,
    'CLASS:PRIVATE',
    'TRANSP:TRANSPARENT',
    ...(days !== null ? [
      'BEGIN:VALARM',
      'ACTION:DISPLAY',
      days === 0 ? 'TRIGGER:PT0S' : `TRIGGER:-P${days}D`,
      `DESCRIPTION:${escapeText(`${intelligenceRoleLabel(event.role)}: ${title}`)}`,
      'END:VALARM',
    ] : []),
    'END:VEVENT',
    'END:VCALENDAR',
  ]
  return {
    filename: `suchi-date-${event.id}-${event.value.date}.ics`,
    contents: lines.map(foldLine).join('\r\n') + '\r\n',
  }
}

// Saves the event as an .ics file; throws when the date cannot be exported.
export function downloadCalendarDate(event, days) {
  const file = calendarDateFile(event, window.location.href, new Date(), days)
  const link = document.createElement('a')
  const url = URL.createObjectURL(new Blob([file.contents], { type: 'text/calendar;charset=utf-8' }))
  link.href = url
  link.download = file.filename
  setTimeout(() => URL.revokeObjectURL(url), 10_000)
  link.click()
}
