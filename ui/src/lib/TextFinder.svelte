<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { onMount } from 'svelte'
  import { t as translate } from './i18n.svelte.js'
  import { formatNumber } from './format.js'
  import { pdfPage, textMatches, matchWindow } from './textMatches.js'
  import Icon from './Icon.svelte'

  let { doc, passage, focus, preview, close } = $props()
  let input = $state()
  let reader = $state()
  let query = $state('')
  const matches = $derived(query ? textMatches(doc.content, [query]) : passage)
  const count = $derived(matches ? matches.offsets.length / 2 : 0)
  let current = $derived(matches?.current ?? 0)
  const excerpt = $derived(matchWindow(doc.content, matches?.offsets, current))
  const page = $derived(count ? pdfPage(doc, matches.offsets[current * 2]) : null)

  onMount(() => { if (focus) input.focus() })
  $effect(() => {
    excerpt
    const active = reader.querySelector('mark[aria-current]')
    reader.scrollTop = active ? active.offsetTop - (reader.clientHeight - active.offsetHeight) / 2 : 0
  })

  function step(delta) {
    if (count) current = (current + delta + count) % count
  }

  function keydown(event) {
    if (event.isComposing) return
    if (event.key === 'Enter') {
      event.preventDefault()
      step(event.shiftKey ? -1 : 1)
    } else if (event.key === 'Escape') {
      event.preventDefault()
      if (query) query = ''
      else close()
    }
  }
</script>

<section class="finder" aria-label={translate('search.findInText')}>
  <div class="controls">
    <input class="input" type="search" dir="auto" autocomplete="off" spellcheck="false" maxlength="1024"
           bind:this={input} bind:value={query} onkeydown={keydown} aria-label={translate('search.findInText')}
           placeholder={passage ? translate('search.resultMatches') : translate('search.findInText')} />
    <div class="steps">
      <span class="sub" role="status">
        {#if count}
          {translate('search.matchPosition', { position: formatNumber(current + 1), count: formatNumber(count) })}
        {:else if matches}
          {translate('search.noMatches')}
        {/if}
      </span>
      <button class="btn sm" disabled={count < 2} onclick={() => step(-1)}
              aria-label={translate('search.previousMatch')} title={translate('search.previousMatch')}><Icon name="left" /></button>
      <button class="btn sm" disabled={count < 2} onclick={() => step(1)}
              aria-label={translate('search.nextMatch')} title={translate('search.nextMatch')}><Icon name="chev" /></button>
    </div>
    {#if page}
      <a class="btn sm" href={`${preview}#page=${page}`} target="_blank" rel="noreferrer">
        <Icon name="docs" size={14} />{translate('search.pdfPage', { page: formatNumber(page) })}
      </a>
    {/if}
  </div>
  <div class="passage" dir="auto" bind:this={reader}>
    {#each excerpt.parts as part, i}{#if i % 2}<mark aria-current={i === excerpt.active ? 'true' : undefined}>{part}</mark>{:else}{part}{/if}{/each}
  </div>
</section>

<style>
  .finder { display:flex; flex-direction:column; height:100%; min-height:0; }
  .controls, .steps { display:flex; gap:8px; align-items:center; }
  .controls { padding:12px; border-bottom:1px solid var(--line); flex-wrap:wrap; }
  .controls input { flex:1 1 12rem; min-width:0; }
  .steps { margin-inline-start:auto; min-width:0; font-variant-numeric:tabular-nums; }
  .steps .sub { overflow-wrap:anywhere; }
  .steps button { padding:8px; }
  .passage {
    flex:1; position:relative; overflow:auto; padding:clamp(16px, 4%, 36px);
    line-height:1.65; white-space:pre-wrap; overflow-wrap:anywhere; unicode-bidi:plaintext;
  }
  mark { background:var(--warn-soft); color:inherit; border-radius:3px; }
  mark[aria-current] { background:var(--accent); color:var(--accent-ink); outline:2px solid var(--accent); }
  @media (max-width:1000px) { .finder { height:70dvh; } }
  @media (pointer:coarse) {
    .controls input { font-size:max(1rem, 16px); }
    .steps button { min-height:44px; min-width:44px; justify-content:center; }
  }
</style>
