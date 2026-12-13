<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  import { t } from './i18n.svelte.js'
  import { plural } from './format.js'
  import { defaultReminder, downloadCalendarDate, REMINDER_DAYS } from './calendarExport.js'
  import Icon from './Icon.svelte'

  let { event } = $props()
  let expanded = $state(false)
  let days = $derived(defaultReminder(event.role))
  let error = $state('')

  function download() {
    error = ''
    try {
      downloadCalendarDate(event, days)
    } catch (ex) {
      error = ex.message || t('calendar.couldNotDownloadTheCalendarEvent')
    }
  }
</script>

<span class="export" class:expanded>
  <button class="btn sm" type="button" aria-expanded={expanded} onclick={() => expanded = !expanded}>
    <Icon name="calendar" size={13} />{t('calendar.addToCalendar')}
  </button>
  {#if expanded}
    <span class="notice-text">{t('calendar.theIcsFileIncludesTheDocumentTitle')}</span>
    <label>{t('calendarExport.remindMe')}
      <select class="input" bind:value={days}>
        <option value={null}>{t('calendarExport.none')}</option>
        {#each REMINDER_DAYS as lead}
          <option value={lead}>{lead === 0 ? t('calendarExport.onDate') : plural('calendarExport.daysBefore', lead)}</option>
        {/each}
      </select>
    </label>
    <button class="btn primary sm" type="button" onclick={download}>
      <Icon name="download" size={13} />{t('calendar.downloadIcs')}
    </button>
    {#if error}<span class="err" role="alert">{error}</span>{/if}
  {/if}
</span>

<style>
  .export, label { display:flex; align-items:center; flex-wrap:wrap; gap:6px 10px; font-size:.75rem; }
  .expanded { flex-basis:100%; padding-block:4px; }
  .notice-text { flex-basis:100%; color:var(--muted); line-height:1.5; }
  select.input { width:auto; max-width:100%; padding-block:4px; }
</style>
