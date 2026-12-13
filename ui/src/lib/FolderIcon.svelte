<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  let { size = 30 } = $props()
  const id = $props.id()
</script>

<svg width={size} height={size * 31 / 36} viewBox="0 0 36 31" aria-hidden="true">
  <defs>
    <linearGradient id="{id}-tab" x2="0" y2="1">
      <stop stop-color="#e7ba61" /><stop offset="1" stop-color="#b38b3d" />
    </linearGradient>
    <linearGradient id="{id}-flap" x2=".1" y2="1">
      <stop stop-color="#ffebbe" /><stop offset="1" stop-color="#f1cd82" />
    </linearGradient>
  </defs>
  <path d="M2 6q0-3 3-3h9q1.7 0 3 1.7L19 7h12q3 0 3 3v15q0 3-3 3H5q-3 0-3-3Z"
        fill="url(#{id}-tab)" stroke="#967234" stroke-opacity=".6" />
  <path d="M4 9h28v13H4z" fill="#fffdfa" />
  <path d="M1.5 13q0-2 2-2h29q2 0 2 2L33 26q-.2 2-2.4 2H5.5Q3.3 28 3 26Z"
        fill="url(#{id}-flap)" stroke="#b6904a" stroke-width=".8" />
  <path d="M3 12h30" stroke="#fff2d6" />
</svg>
