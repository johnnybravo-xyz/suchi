<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t as translate } from "./i18n.svelte.js";
  // Awaits a dynamic import and mounts it; keyed on `load` so route
  // switches swap components. Failed fetch (stale deploy) -> reload link.
  let { load, props = {} } = $props()
  // A parent can spread new props without changing the loader. Keep the editor mounted.
  const loader = $derived(load)
  let C = $state(null)
  let failed = $state(false)
  $effect(() => {
    let live = true
    C = null; failed = false
    loader().then(m => { if (live) C = m.default })
            .catch(() => { if (live) failed = true })
    return () => { live = false }
  })
</script>

{#if C}
  <C {...props} />
{:else if failed}
  <div class="empty">
    {translate("lazy.thisViewFailedToLoadLikelyBecause")}
    <a href={location.href} onclick={() => location.reload()}>{translate("lazy.reload")}</a>
  </div>
{:else}
  <div class="route-loading" aria-label={translate("lazy.loadingView")}>
    <div class="skel"></div>
    <div class="skel"></div>
    <div class="skel"></div>
  </div>
{/if}

<style>
  .route-loading { display:grid;gap:12px;width:min(100%,760px);padding:8px 0; }
  .route-loading .skel:nth-child(1) { width:34%;height:16px; }
  .route-loading .skel:nth-child(2) { width:100%; }
  .route-loading .skel:nth-child(3) { width:72%; }
  :global(.opening-document) > .route-loading { width:100%;padding:44px 0 0;gap:18px; }
  :global(.opening-document) > .route-loading .skel:first-child { width:100%;height:70vh; }
  @media (min-width:1001px) {
    :global(.opening-document) > .route-loading { grid-template-columns:minmax(0,7fr) minmax(300px,5fr);grid-template-rows:auto 1fr; }
    :global(.opening-document) > .route-loading .skel:first-child { grid-row:span 2; }
  }
</style>
