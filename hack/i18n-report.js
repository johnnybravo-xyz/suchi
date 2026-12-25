// SPDX-License-Identifier: AGPL-3.0-or-later

import { readdirSync, readFileSync } from 'node:fs'

const base = process.env.I18N_BASE || 'HEAD'

function report(dir, suffix, parse, metadata) {
  const path = `${dir}/en${suffix}`
  const english = parse(readFileSync(path, 'utf8'))
  const keys = Object.keys(english).filter(key => !key.startsWith(metadata))
  const git = Bun.spawnSync(['git', 'cat-file', 'blob', `${base}:${path}`], { stderr: 'inherit' })
  if (!git.success) process.exit(1)
  const previous = parse(git.stdout.toString())
  const changed = keys.filter(key => Object.hasOwn(previous, key) && previous[key] !== english[key])

  console.log(`\n${dir} — ${keys.length} English messages`)
  console.log(`  Changed English wording since ${base}: ${changed.length}`)
  for (const key of changed) console.log(`    review: ${key}`)

  for (const file of readdirSync(dir).sort()) {
    if (!file.endsWith(suffix) || file === `en${suffix}`) continue
    const catalog = parse(readFileSync(`${dir}/${file}`, 'utf8'))
    const missing = keys.filter(key => !Object.hasOwn(catalog, key))
    const translated = keys.length - missing.length
    const percent = (100 * translated / keys.length).toFixed(2)
    console.log(`  ${file}: ${translated}/${keys.length} (${percent}%)`)
    for (const key of missing) console.log(`    missing: ${key}`)
  }
}

report('ui/src/i18n/locales', '.json', JSON.parse, '_meta.')
report('core/i18n/strings', '.yaml', Bun.YAML.parse, 'meta.')
