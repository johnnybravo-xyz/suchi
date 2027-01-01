<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { onMount, tick } from 'svelte'
  import { t as translate } from './i18n.svelte.js'
  import { compareLocalized, plural } from './format.js'
  import { ocrOption } from './locale-options.js'
  import { rescanLanguages } from './api.js'

  let { count, onConfirm, onClose, notify } = $props()
  let dialog
  let vision = $state.raw(null)
  let engine = $state('archive')
  let confirmed = $state(false)
  let mode = $state('archive')
  let options = $state.raw([])
  let query = $state('')
  let selected = $state.raw([])

  onMount(() => {
    const request = new AbortController()
    rescanLanguages(request.signal).then(async ({ available, vision: model }) => {
      if (request.signal.aborted) return
      if (!model && available.length < 2) {
        onConfirm({})
        return
      }
      vision = model
      if (available.length > 1) {
        options = available.map(ocrOption).sort((a, b) => compareLocalized(a.name, b.name))
      }
      await tick()
      if (!request.signal.aborted) dialog.showModal()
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

  const canStart = $derived(engine === 'vision'
    ? !vision.hosted || confirmed
    : mode === 'archive' || selected.length > 0)

  function start() {
    if (engine === 'vision') onConfirm({ ocr_engine: 'vision', vision_target: vision.target })
    else onConfirm(mode === 'custom' ? { ocr_languages: selected } : {})
  }

  const matches = $derived.by(() => {
    const needle = query.trim().toLowerCase()
    return needle ? options.filter(({ name, native, code }) =>
      `${name} ${native} ${code}`.toLowerCase().includes(needle)) : options
  })
</script>

<dialog bind:this={dialog} class="modal filing-dialog" aria-labelledby="rescan-title" onclose={onClose}>
  <div class="modal-head"><h3 id="rescan-title">{plural('documents.rescanCount', count)}</h3></div>
  {#if vision}
    <fieldset>
      <legend>{translate('documents.rescanEngine')}</legend>
      <label>
        <input type="radio" name="ocr-engine" value="archive" bind:group={engine} onchange={() => confirmed = false} />
        {translate('documents.rescanArchive')}
      </label>
      <label>
        <input type="radio" name="ocr-engine" value="vision" bind:group={engine} />
        <span>{translate('documents.rescanVision')}
          <small><bdi>{vision.model}</bdi> · {vision.hosted ? translate('documents.rescanVisionHosted') : translate('documents.rescanVisionLocal')}</small>
        </span>
      </label>
    </fieldset>
  {/if}
  {#if engine === 'vision'}
    {#if vision.hosted}
      <div class="disclosure">
        <p id="vision-warning" class="sub">{translate('documents.rescanVisionWarning')}</p>
        <label>
          <input type="checkbox" aria-describedby="vision-warning" bind:checked={confirmed} />
          {translate('documents.rescanVisionConsent')}
        </label>
      </div>
    {/if}
  {:else if options.length}
    <fieldset>
      <legend>{translate('documents.rescanLanguage')}</legend>
      <label>
        <input type="radio" name="ocr-mode" value="archive" bind:group={mode} />
        {vision ? translate('documents.rescanArchiveLanguages') : translate('documents.rescanArchive')}
      </label>
      <label><input type="radio" name="ocr-mode" value="custom" bind:group={mode} /> {translate('documents.rescanChoose')}</label>
    </fieldset>
  {/if}
  {#if engine === 'archive' && mode === 'custom'}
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
  <div class="modal-actions">
    <button class="btn" onclick={() => dialog.close()}>{translate('common.cancel')}</button>
    <button class="btn primary" disabled={!canStart} onclick={start}>{translate('documents.rescanStart')}</button>
  </div>
</dialog>

<style>
  dialog { width:min(500px,94vw); margin:auto; color:var(--ink); overscroll-behavior:contain; overflow-wrap:anywhere }
  dialog::backdrop { background:rgba(0,0,0,.45) }
  fieldset { min-width:0; margin:0; padding:0; border:0 }
  fieldset + fieldset { margin-top:10px }
  fieldset small { margin-inline-start:6px }
  .disclosure { margin-top:10px; padding:12px 12px 4px; border-radius:var(--r-sm); background:var(--warn-soft) }
  .disclosure p { color:var(--ink); margin:0 0 4px }
  legend, small, p { color:var(--muted) }
  legend { font-size:.8rem; font-weight:600 }
  label { display:flex; gap:10px; min-height:36px; align-items:center; cursor:pointer; font-size:.9rem }
  label input { flex:none; accent-color:var(--accent) }
  .languages { margin-top:8px; max-height:32dvh; overflow-y:auto; overscroll-behavior:contain; border-block:1px solid var(--line) }
  .languages label { padding:0 6px; border-radius:var(--r-sm) }
  .languages label:has(:checked) { background:var(--tint) }
  small { margin-inline-start:auto }
  p { margin:10px 0 0 }
  @media (pointer:coarse) { label, .btn { min-height:44px } }
</style>
