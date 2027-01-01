// SPDX-License-Identifier: AGPL-3.0-or-later
import { formatDate } from './format.js'

// Existing whole-year windows already encode the intended month boundary.
export function cycleStart(period) {
  if (!period) return 1
  if (period.start_month) return period.start_month
  const first = Number(period.from.slice(5))
  return Number(period.to.slice(5)) % 12 + 1 === first ? first : 1
}

export function cycleYear(month, start) {
  return Number(month.slice(0, 4)) - (Number(month.slice(5)) < start ? 1 : 0)
}

// Keep the saved range intact until more than twelve months have finished.
export function trackerWindow(period, now) {
  const index = month => Number(month.slice(0, 4)) * 12 + Number(month.slice(5)) - 1
  const last = index(period.to)
  const finished = now.getFullYear() * 12 + now.getMonth() - 1
  const first = Math.max(index(period.from), Math.min(last, finished) - 11)
  return { year: Math.floor(first / 12), start: first % 12 + 1, length: Math.min(12, last - first + 1) }
}

export function cycleLabel(year, start, length = 12) {
  if (start === 1 && length === 12) return String(year)
  const label = offset => formatDate(new Date(year, start - 1 + offset, 1), { month: 'short', year: 'numeric' })
  return length === 1 ? label(0) : `${label(0)} – ${label(length - 1)}`
}
