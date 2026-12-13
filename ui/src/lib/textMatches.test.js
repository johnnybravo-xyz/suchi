// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict'
import test from 'node:test'
import { matchWindow, pdfPage, searchPassage, textMatches } from './textMatches.js'

test('ranked passage chooses the marked occurrence, not an earlier word or a filter', () => {
  const text = 'bill: bills due. Invoice: BILLS due to Ada. More bills.'
  const parts = ['…Invoice: ', 'BILLS', ' due to ', 'Ada', '.…']
  const { offsets, current } = searchPassage(text, parts, 'bill Ada tag:tax')
  const excerpt = matchWindow(text, offsets, current)
  assert.equal(current, 1)
  assert.equal(excerpt.parts[excerpt.active], 'BILLS')
  assert.deepEqual(excerpt.parts.filter((_, i) => i % 2), ['bills', 'BILLS', 'Ada', 'bills'])
  assert.equal(excerpt.parts.join(''), text)
})

test('direct find treats metacharacters and markup as literal text with original Unicode offsets', () => {
  const literal = '<a>([x]+|.*)? $^ \\ {1}'
  const text = `İstanbul ${literal} İstanbul ${literal.toUpperCase()}`
  const { offsets } = textMatches(text, [literal])
  assert.deepEqual(offsets, [9, 9 + literal.length, text.length - literal.length, text.length])
  assert.deepEqual(textMatches('abc', ['.*']).offsets, [])
  assert.deepEqual(textMatches('ab AB', ['a', 'ab', 'ab']).offsets, [0, 2, 3, 5])
})

test('unmarked results only open a matching plain term; stale excerpts never become document text', () => {
  assert.deepEqual(searchPassage('東京へ', [], '東京').offsets, [0, 2])
  assert.equal(searchPassage('tag:tax', [], 'tag:tax'), null)
  assert.equal(searchPassage('elsewhere', ['elsewhere'], 'title'), null)
  assert.equal(searchPassage('', [], 'title'), null)
  const { offsets } = searchPassage('New text', ['previous ', 'secret', ''], 'secret')
  assert.deepEqual(offsets, [])
  assert.equal(matchWindow('New text', offsets, 0).parts.join(''), 'New text')
})

test('many short hits keep a bounded passage centered on the selected occurrence', () => {
  const text = 'a'.repeat(10000) + 'A' + 'a'.repeat(10000)
  const { offsets } = textMatches(text, ['a'])
  const { parts, active } = matchWindow(text, offsets, 10000)
  assert.equal(offsets.length / 2, 20001)
  assert.equal(parts[active], 'A')
  assert.match(parts.join(''), /^…a{1,100}Aa{1,100}…$/)
})

test('PDF links require a server archive with explicit page breaks, including blank pages', () => {
  const doc = { mime_type: 'application/pdf', archive_blob: 'archive', content_source: 'server', content: 'one\f\fthree' }
  assert.equal(pdfPage(doc, 0), 1)
  assert.equal(pdfPage(doc, 5), 3)
  assert.equal(pdfPage({ ...doc, content_source: 'device_ocr' }, 5), null)
  assert.equal(pdfPage({ ...doc, content: 'one\n\nthree' }, 5), null)
  assert.equal(pdfPage({ ...doc, archive_blob: '' }, 5), null)
  assert.equal(pdfPage({ ...doc, mime_type: 'text/plain' }, 5), null)
})
