<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { untrack } from 'svelte'
  import { localeState } from './i18n.svelte.js'
  import { compareLocalized } from './format.js'
  import Icon from './Icon.svelte'

  let {
    items = [],
    excludedValues = [],
    valueKey = 'id',
    disabled = false,
    label = '',
    menuId = 'typeahead-options',
    placeholder = '',
    emptyText = '',
    initialQuery = '',
    inline = false,
    clearOnChoose = true,
    onQueryChange,
    onChoose,
  } = $props()
  let query = $state(untrack(() => initialQuery))
  let open = $state(false)
  let highlight = $state(-1)
  let working = $state(false)
  let box

  const matches = $derived.by(() => {
    const needle = query.trim().toLocaleLowerCase(localeState.locale)
    const excluded = new Set(excludedValues.map(value => String(value)))
    const filtered = items.filter(item => {
      const name = (inline ? `${item.code} ${item.name}` : String(item?.name || '')).toLocaleLowerCase(localeState.locale)
      const secondary = String(item?.slug || '').toLocaleLowerCase(localeState.locale)
      return !excluded.has(String(item?.[valueKey])) &&
        (!needle || name.includes(needle) || secondary.includes(needle))
    }).sort((a, b) => inline ? compareLocalized(a.code, b.code)
      : Number(b.slug === needle) - Number(a.slug === needle) || compareLocalized(a.name, b.name) || a.id - b.id)
    return inline ? filtered : filtered.slice(0, 8)
  })

  function close() {
    open = false
    highlight = -1
  }

  function outside(event) {
    if (!inline && box && !box.contains(event.target)) close()
  }

  function queryChanged(event) {
    open = true
    highlight = -1
    onQueryChange?.(event.currentTarget.value)
  }

  async function choose(item) {
    if (working || disabled || !item) return
    working = true
    try {
      if (await onChoose(item)) {
        query = clearOnChoose ? '' : item.name
        close()
      }
    } finally {
      working = false
    }
  }

  function keydown(event) {
    if (event.isComposing) return
    if (event.key === 'Escape' && !inline) {
      if (open) event.preventDefault()
      close()
      return
    }
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      if (!open) {
        open = true
        highlight = -1
      }
      highlight = event.key === 'ArrowDown'
        ? Math.min(highlight + 1, matches.length - 1)
        : Math.max(highlight - 1, 0)
      if (inline) document.getElementById(`${menuId}-${highlight}`)?.scrollIntoView({ block: 'nearest' })
    } else if (event.key === 'Enter' && (open || inline)) {
      event.preventDefault()
      if (highlight >= 0) choose(matches[highlight])
      else if (inline && query.trim() && matches.length === 1) choose(matches[0])
    }
  }
</script>

<svelte:window onmousedown={outside} />
<div class="typeahead-picker" class:inline bind:this={box}>
  {#if inline}<span class="lens"><Icon name="search" size={16} /></span>{/if}
  <!-- A search input consumes Escape to clear its value instead of closing the dialog. -->
  <input class="input" dir="auto" type={inline ? 'text' : 'search'} bind:value={query}
         disabled={!inline && disabled} readonly={inline && disabled}
         autocomplete="off" role="combobox" aria-label={label} aria-autocomplete="list"
         aria-expanded={inline || open} aria-controls={menuId}
         aria-activedescendant={open && highlight >= 0 && matches[highlight] ? `${menuId}-${highlight}` : undefined}
         {placeholder} onfocus={() => (open = true)}
         oninput={queryChanged} onkeydown={keydown} />
  {#if inline || (open && !disabled)}
    <div class="omni-drop" id={menuId} role="listbox" aria-label={label}>
      {#each matches as item, i (item.id)}
        <button type="button" class="omni-row" class:hot={highlight === i}
                id={`${menuId}-${i}`} role="option" aria-selected={highlight === i} tabindex={inline ? -1 : undefined}
                disabled={working} onmousedown={(event) => event.preventDefault()}
                onclick={() => choose(item)}>
          {#if inline}<span class="filing-code">{item.code}</span>{/if}
          <bdi>{item.name}</bdi>
          {#if item.slug}<span class="secondary" dir="auto">{item.slug}</span>{/if}
        </button>
      {:else}
        <div class="empty">{emptyText}</div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .typeahead-picker { position:relative; min-width:0; width:min(100%, 260px) }
  .typeahead-picker input { width:100%; min-width:0 }
  .omni-drop { left:0; right:auto; width:min(320px, 90vw); max-width:100% }
  .omni-row { min-width:0; justify-content:space-between; gap:12px; overflow-wrap:anywhere }
  .secondary { color:var(--muted); overflow:hidden; text-overflow:ellipsis; white-space:nowrap; font-size:.75rem }
  .empty { padding:10px; color:var(--muted); font-size:.85rem }
  .inline { display:flex; flex-direction:column; min-height:0; width:100%; padding:0 6px; }
  .inline input { flex:none; width:calc(100% - 12px); margin-inline:6px; padding-inline-start:33px; min-height:38px; }
  .lens { position:absolute; inset-inline-start:21px; top:11px; color:var(--muted); pointer-events:none; }
  .inline .omni-drop {
    position:static; width:100%; height:240px; margin-top:7px;
    border:0; box-shadow:none; padding:0 0 6px; background:none; overscroll-behavior:contain;
  }
  .inline .omni-row { font-size:.85rem; gap:9px; min-height:39px; }
  .inline .secondary { margin-inline-start:auto; flex:none; max-width:36%; text-align:end; }
  .inline bdi { flex:1; }
  @media (pointer: coarse) { .inline .omni-row { min-height:44px; } }
</style>
