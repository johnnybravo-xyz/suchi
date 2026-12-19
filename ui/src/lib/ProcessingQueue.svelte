<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { getAbortSignal } from 'svelte'
  import { intakeStats, setProcessingPaused } from './api.js'
  import { documentListHash } from './documentFilters.js'
  import { formatNumber, plural } from './format.js'
  import { t } from './i18n.svelte.js'
  import { session } from './session.svelte.js'
  import { scopedHash, systems } from './systems.svelte.js'
  import CompactDialog from './CompactDialog.svelte'
  import Icon from './Icon.svelte'

  let { st, processing, paused, anchor, setPaused, onClose } = $props()
  const admin = $derived(session.user.role === 'admin')
  const system = $derived(systems.results.find(item => item.code === systems.code)?.name)
  const sourceLabels = {
    upload: 'dashboard.sourceWeb', watched_folder: 'dashboard.sourceFolder', mailbox: 'dashboard.sourceMail',
    companion_app: 'dashboard.sourceMobile', api: 'dashboard.sourceApi', import: 'dashboard.sourceImport',
    unknown: 'dashboard.sourceUnknown',
  }
  let sources = $state.raw(null)
  let failed = $state(false)
  let retry = $state(0)
  let saving = $state(false)
  let error = $state('')
  const suggestions = $derived(sources?.reduce((n, row) => n + row.with_suggestions, 0))
  const stopped = $derived(sources?.some(row => row.stopped))
  // Keep the previous breakdown visible while work moves between stages.
  // The shell already polls; identical snapshots need no new read.
  const key = $derived([st?.documents_total, st?.inbox_count, st?.pending_approvals, st?.dead_jobs,
    st?.processing_attention, st?.processing_reading, st?.processing_classifying, retry].join(':'))
  $effect(() => {
    key
    const signal = getAbortSignal()
    failed = false
    intakeStats(signal).then(result => {
      if (!signal.aborted) sources = result.sources
    }).catch(() => {
      if (!signal.aborted) { sources = null; failed = true }
    })
  })

  async function togglePause() {
    saving = true
    error = ''
    try {
      const result = await setProcessingPaused(!paused)
      setPaused(result.paused)
    } catch (ex) {
      error = ex.message
    } finally {
      saving = false
    }
  }
</script>

{#snippet action(hash, label, warning = false)}
  <a href={scopedHash(hash)} class:warning onclick={onClose}>{label}<Icon name="chev" size={15} /></a>
{/snippet}

<CompactDialog {anchor} label={t('app.documentQueue')} {onClose}>
  <header>
    <div class="line">
      <h2>{t(paused ? 'queue.paused' : 'app.documentQueue')}</h2>
      {#if admin && st}
        <button class="btn sm" disabled={saving} onclick={togglePause}>
          <Icon name={paused ? 'play' : 'pause'} size={14} />{t(paused ? 'queue.resume' : 'queue.pause')}
        </button>
      {/if}
      <button class="close" aria-label={t('common.close')} onclick={onClose}><Icon name="x" size={16} /></button>
    </div>
    {#if admin && st}
      <p>{system ? t(paused ? 'queue.pausedSystem' : 'queue.pauseSystem', { system }) : t(paused ? 'queue.pausedArchive' : 'queue.pauseArchive')}</p>
    {/if}
    {#if error}<p class="err" role="alert">{error}</p>{/if}
  </header>
  {#if paused}
    <div class="waiting" role="status">
      <Icon name="pause" size={17} />
      <div><b>{plural('queue.waitingCount', processing)}</b><p>{t('queue.stillSaved')}</p></div>
    </div>
  {:else if processing}
    <div class="stages">
      <div>{t('queue.reading')}<b>{formatNumber(st.processing_reading ?? 0)}</b></div>
      <div>{t('queue.classifying')}<b>{formatNumber(st.processing_classifying ?? 0)}</b></div>
    </div>
  {:else if st}
    <p class="message">{t('dashboard.noProcessing')}</p>
  {/if}
  {#if failed}
    <div class="message" role="alert">{t('dashboard.processingUnavailable')}
      <button class="btn sm" onclick={() => retry++}>{t('common.retry')}</button>
    </div>
  {:else if !sources}
    <div class="skel message" role="status" aria-label={t('common.loading')}></div>
  {:else if sources.length}
    <table aria-label={t('dashboard.processingScope')}>
      <thead><tr><th>{t('queue.source')}</th><th>{t('queue.filed')}</th><th>{t('dashboard.inbox')}</th><th>{t(paused ? 'uploadBox.waiting' : 'queue.inQueue')}</th></tr></thead>
      <tbody>
        {#each sources as row (row.source)}
          <tr>
            <th scope="row">{t(sourceLabels[row.source] ?? sourceLabels.unknown)}
              {#if row.stopped}<small class="problem">{t('dashboard.stoppedCount', { count: row.stopped })}</small>{/if}
              {#if row.encrypted}<small>{t('dashboard.encryptedCount', { count: row.encrypted })}</small>{/if}
            </th>
            <td>{formatNumber(row.documents - row.inbox)}</td><td>{formatNumber(row.inbox)}</td>
            <td class:active={row.reading + row.classifying > 0}>{formatNumber(row.reading + row.classifying)}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
  {#if stopped && !admin}<p class="message">{t('dashboard.askAdmin')}</p>{/if}
  {#if st?.mailbox_errors > 0}
    {@render action(admin ? '#/settings?tab=archive&section=mail' : '#/settings', plural('app.mailboxNeedsAttention', st.mailbox_errors), true)}
  {/if}
  {#if processing}
    {@render action(documentListHash({ q: 'is:processing version:all' }), t('dashboard.viewProcessing'))}
  {/if}
  {#if suggestions}
    {@render action('#/tasks?group=suggestion', plural('queue.reviewCount', suggestions))}
  {:else if st?.pending_approvals}
    {@render action('#/tasks', t('dashboard.approvals'))}
  {/if}
  {#if admin && (st?.dead_jobs > 0 || stopped)}{@render action('#/tasks?tab=issues', t('dashboard.openProcessingIssues'))}{/if}
  {#if sources?.some(row => row.encrypted)}
    {@render action(documentListHash({ q: 'is:encrypted version:all' }), t('dashboard.viewEncrypted'))}
  {/if}
</CompactDialog>

<style>
  header { padding: 12px 12px 12px 16px; }
  .line, .waiting, a { display: flex; align-items: center; gap: 8px; }
  h2 { flex: 1; font-size: .99rem; }
  p, .message { color: var(--muted); font-size: .8rem; line-height: 1.45; margin: 4px 0 0; }
  .message { margin: 0 16px 14px; }
  .close { display: grid; place-items: center; width: 32px; height: 32px; padding: 0; border: 0; border-radius: 7px; background: none; color: var(--muted); }
  .stages, .waiting { margin: 0 14px 12px; padding: 11px 13px; border-radius: 9px; }
  .stages { display: grid; grid-template-columns: 1fr 1fr; background: var(--tint); color: var(--muted); font-size: .78rem; }
  .stages div + div { padding-left: 16px; border-left: 1px solid var(--line); }
  .stages b { display: block; color: var(--ink); font-size: 1.34rem; font-variant-numeric: tabular-nums; }
  .waiting { align-items: flex-start; color: var(--warn); background: var(--warn-soft); }
  .waiting :global(svg) { flex: none; margin-top: 2px; }
  table { width: calc(100% - 32px); margin: 0 16px 10px; border-collapse: collapse; font-size: .8rem; font-variant-numeric: tabular-nums; }
  th, td { text-align: end; padding: 8px 0 8px 10px; border-top: 1px solid var(--line); }
  th:first-child { padding-left: 0; text-align: start; }
  th { font-weight: 550; }
  thead th, small { color: var(--muted); font-size: .735rem; }
  small { display: block; font-weight: 450; }
  .active { color: var(--accent); font-weight: 650; }
  .problem, .err { color: var(--danger); }
  a { padding: 12px 16px; border-top: 1px solid var(--line); text-decoration: none; font-weight: 550; justify-content: space-between; }
  a :global(svg) { color: var(--muted); flex: none; }
  a.warning { background: var(--warn-soft); color: var(--warn); outline-offset: -3px; outline-color: var(--warn); }
  a.warning :global(svg) { color: inherit; }
  @media (hover: hover) {
    a:not(.warning):hover, .close:hover { background: var(--tint); color: var(--accent); }
    a.warning:hover { background: color-mix(in srgb, var(--warn) 9%, var(--warn-soft)); }
  }
  @media (pointer: coarse) { button, a { min-height: 44px; } .close { width: 40px; } }
</style>
