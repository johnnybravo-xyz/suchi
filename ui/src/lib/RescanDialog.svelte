<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { onMount } from 'svelte'
  import { t as translate } from './i18n.svelte.js'
  import { compareLocalized, plural } from './format.js'
  import { ocrOption } from './locale-options.js'
  import { rescanLanguages } from './api.js'

  let { count, onConfirm, onClose, notify } = $props()
  let dialog
  let mode = $state('archive')
  let options = $state.raw([])
  let query = $state('')
  let selected = $state.raw([])

  onMount(() => {
    const request = new AbortController()
    rescanLanguages(request.signal).then(({ available }) => {
      if (request.signal.aborted) return
      if (available.length < 2) {
        onConfirm({})
        return
      }
      options = available.map(ocrOption).sort((a, b) => compareLocalized(a.name, b.name))
      dialog.showModal()
    }, () => {
      if (request.signal.aborted) return
      notify?.(translate('documents.rescanLanguageError'))
      onClose()
    })
    return () => {
      request.abort()
      dialog.close()
    }
  })

  const matches = $derived.by(() => {
    const needle = query.trim().toLowerCase()
    return needle ? options.filter(({ name, native, code }) =>
      `${name} ${native} ${code}`.toLowerCase().includes(needle)) : options
  })
</script>

<dialog bind:this={dialog} class="modal filing-dialog" aria-labelledby="rescan-title" onclose={onClose}>
  <div class="modal-head"><h3 id="rescan-title">{plural('documents.rescanCount', count)}</h3></div>
  <fieldset>
    <legend>{translate('documents.rescanLanguage')}</legend>
    <label><input type="radio" name="ocr-mode" value="archive" bind:group={mode} /> {translate('documents.rescanArchive')}</label>
    <label><input type="radio" name="ocr-mode" value="custom" bind:group={mode} /> {translate('documents.rescanChoose')}</label>
  </fieldset>
  {#if mode === 'custom'}
    {#if options.length > 8}
      <input class="input" type="search" dir="auto" bind:value={query} autocapitalize="none" spellcheck="false"
             aria-label={translate('configurationSection.ocrSearch')} placeholder={translate('configurationSection.ocrSearch')} />
    {/if}
    <div class="languages" role="group" aria-label={translate('configurationSection.ocrLanguages')}>
      {#each matches as { code, name, native } (code)}
        <label>
          <input type="checkbox" checked={selected.includes(code)}
                 onchange={event => selected = event.currentTarget.checked ? [...selected, code] : selected.filter(value => value !== code)} />
          <span><bdi>{name}</bdi>{#if native} · <bdi>{native}</bdi>{/if}</span>
          {#if name !== code}<small dir="ltr" class="mono">{code}</small>{/if}
        </label>
      {:else}
        <p class="sub">{translate('configurationSection.ocrNoMatches')}</p>
      {/each}
    </div>
    <p class="sub" role="status">{selected.length ? translate('configurationSection.ocrSelected', { codes: selected.join(', ') }) : translate('documents.rescanOnly')}</p>
  {/if}
  <div class="toolbar actions">
    <button class="btn" onclick={() => dialog.close()}>{translate('common.cancel')}</button>
    <button class="btn primary" disabled={mode === 'custom' && !selected.length}
            onclick={() => onConfirm(mode === 'custom' ? { ocr_languages: selected } : {})}>{translate('documents.rescanStart')}</button>
  </div>
</dialog>

<style>
  dialog { overscroll-behavior:contain; overflow-wrap:anywhere }
  fieldset { min-width:0; margin:0; padding:0; border:0 }
  legend, small, p { color:var(--muted) }
  legend { font-size:.8rem; font-weight:600 }
  label { display:flex; gap:10px; min-height:36px; align-items:center; cursor:pointer; font-size:.9rem }
  label input { flex:none; accent-color:var(--accent) }
  .languages { margin-top:8px; max-height:32dvh; overflow-y:auto; overscroll-behavior:contain; border-block:1px solid var(--line) }
  .languages label { padding:0 6px; border-radius:var(--r-sm) }
  .languages label:has(:checked) { background:var(--tint) }
  small { margin-inline-start:auto }
  p { margin:10px 0 0 }
  .actions { margin:16px 0 0; justify-content:flex-end }
  @media (pointer:coarse) { label, .btn { min-height:44px } }
</style>
