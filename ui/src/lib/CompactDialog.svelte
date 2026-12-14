<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { onMount } from 'svelte'

  let { anchor, label, busy = false, onClose, children } = $props()
  let dialog

  // Keep native focus containment, Escape and focus return. Only placement
  // differs from a centred dialog. The phone keyboard shrinks the visual viewport.
  function position() {
    const rect = anchor.getBoundingClientRect()
    const view = window.visualViewport
    const height = view?.height ?? innerHeight
    const top = view?.offsetTop ?? 0
    if (innerWidth <= 700) {
      dialog.style.cssText = `bottom:${innerHeight - height - top}px;max-height:${height - 12}px`
      return
    }
    const above = rect.top - top - 18
    const below = top + height - rect.bottom - 18
    const flip = below < 400 && above > below
    const right = Math.max(10, Math.min(innerWidth - rect.right, innerWidth - dialog.offsetWidth - 10))
    const edge = flip ? `bottom:${innerHeight - rect.top + 8}px` : `top:${rect.bottom + 8}px`
    dialog.style.cssText = `${edge};right:${right}px;max-height:${flip ? above : below}px`
  }

  onMount(() => {
    dialog.showModal()
    position()
    dialog.querySelector('input')?.focus({ preventScroll: true })
    window.addEventListener('resize', position)
    window.visualViewport?.addEventListener('resize', position)
    return () => {
      window.removeEventListener('resize', position)
      window.visualViewport?.removeEventListener('resize', position)
      dialog.close()
    }
  })

  function dismiss() {
    if (busy) return
    // Native focus return needs the dialog to still be in the document.
    dialog.close()
    onClose()
  }

  function outside(event) {
    if (event.target !== dialog) return
    const { left, right, top, bottom } = dialog.getBoundingClientRect()
    if (event.clientX < left || event.clientX > right || event.clientY < top || event.clientY > bottom) dismiss()
  }
</script>

<dialog bind:this={dialog} aria-label={label} onpointerdown={outside}
        oncancel={event => { event.preventDefault(); dismiss() }}>
  {@render children()}
</dialog>

<style>
  dialog {
    position: fixed; inset: auto; margin: 0; padding: 0; width: min(390px, 100%); max-width: 100%;
    border: 1px solid var(--line-strong); border-radius: 14px; background: var(--surface); color: var(--ink);
    box-shadow: 0 3px 8px #151e280a, 0 14px 40px #151e2824; overflow-y: auto; overscroll-behavior: contain;
    font-size: .86rem; overflow-wrap: anywhere;
  }
  dialog::backdrop { background: transparent; }
  @media (max-width: 700px) {
    dialog { width: 100%; left: 0; border: 0; border-radius: 18px 18px 0 0; padding-bottom: env(safe-area-inset-bottom); }
    dialog::backdrop { background: #151e2840; }
    dialog::before { content: ''; display: block; margin: 9px auto 0; width: 36px; height: 4px; border-radius: 4px; background: var(--line-strong); }
  }
</style>
