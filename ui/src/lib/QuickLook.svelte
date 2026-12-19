<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { onMount } from 'svelte'
  import { t } from './i18n.svelte.js'
  import DocumentPreview from './DocumentPreview.svelte'
  import Icon from './Icon.svelte'

  let { doc, index, count, onStep, onOpen, onClose } = $props()
  let dialog

  onMount(() => {
    dialog.showModal()
    dialog.focus()
    return () => dialog.close()
  })

  function close() {
    dialog.close()
    onClose()
  }

  function step(next) {
    dialog.focus()
    onStep(next)
  }

  function onKey(event) {
    if (event.isComposing || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
    if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
      event.preventDefault()
      step(index + (event.key === 'ArrowLeft' ? -1 : 1))
    } else if (event.target === dialog && (event.key === ' ' || event.key === 'Enter')) {
      event.preventDefault()
      if (event.repeat) return
      if (event.key === ' ') close()
      else onOpen(doc.id)
    }
  }
</script>

<dialog bind:this={dialog} class="modal" aria-labelledby="quick-look-title" onkeydown={onKey}
        oncancel={event => { event.preventDefault(); close() }}
        onpointerdown={event => { if (event.target === dialog) { event.preventDefault(); close() } }}>
  <header>
    <h3 dir="auto" id="quick-look-title" aria-live="polite">{doc.title || t('documents.documentNumber', { id: doc.id })}</h3>
    <button class="btn sm" onclick={close} aria-label={t('common.close')}><Icon name="x" size={16} /></button>
  </header>
  <div class="preview">
    {#key doc.id}
      {#if doc.encryption_state === 'encrypted'}
        <div class="reveal"><Icon name="lock" size={20} />{t('documents.thisDocIsEncryptedUnlockToMake')}</div>
      {:else}
        <DocumentPreview {doc} />
      {/if}
    {/key}
  </div>
  <footer>
    <button class="btn" disabled={index === 0} onclick={() => step(index - 1)} aria-label={t('documentDetail.previousDocument')}><Icon name="left" size={16} /></button>
    <span>{t('documentDetail.resultPosition', { position: index + 1, count })}</span>
    <button class="btn" disabled={index === count - 1} onclick={() => step(index + 1)} aria-label={t('documentDetail.nextDocument')}><Icon name="chev" size={16} /></button>
    <button class="btn" onclick={() => onOpen(doc.id)}>{t('tasks.openDocument')}</button>
  </footer>
</dialog>

<style>
  dialog { width: min(960px, 96vw); height: 92dvh; max-height: 96dvh; margin: auto; padding: 0; color: var(--ink); }
  dialog[open] { display: flex; flex-direction: column; animation: none; }
  dialog::backdrop { background: rgba(0, 0, 0, .45); }
  header, footer { display: flex; align-items: center; gap: 10px; padding: 10px 14px; }
  h3 { flex: 1; font-size: 1rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .preview { flex: 1; min-height: 0; border-inline: 0; border-radius: 0; }
  .preview :global(iframe) { height: 100%; }
  .reveal { text-align: center; padding: 20px; }
  footer span { color: var(--muted); font-size: .85rem; font-variant-numeric: tabular-nums; }
  footer :last-child { margin-inline-start: auto; }
  @media (max-width: 600px) {
    header, footer { gap: 6px; padding: 6px; }
    .btn { min-height: 44px; padding: 8px; }
    button[aria-label] { width: 44px; }
  }
</style>
