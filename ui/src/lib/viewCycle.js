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

export function cycleLabel(year, start) {
  if (start === 1) return String(year)
  const label = offset => formatDate(new Date(year, start - 1 + offset, 1), { month: 'short', year: 'numeric' })
  return `${label(0)} – ${label(11)}`
}
