<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  // Hand-drawn 24×24 stroke icons in the brand's line weight.
  // No icon dependency; each is a few path commands.
  let { name, size = 17 } = $props()
  const paths = {
    docs: 'M5 4h9l5 5v11H5zM14 4v5h5M8.5 13h7M8.5 16.5h5',
    folder: 'M3 7V5h7l2 2h9v12H3zM3 10h18',
    inbox: 'M4 5h16v14H4zM4 13h5l1.5 2.5h3L15 13h5',
    search: 'M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13zM15.5 15.5 20 20',
    tasks: 'M5 4h14v16H5zM8.5 9l1.8 1.8L13.5 7.5M8.5 15h7',
    zap: 'M13 3 5 13.5h5.5L11 21l8-10.5h-5.5z',
    layers: 'M12 3 21 7.8 12 12.6 3 7.8zM3 12l9 4.8 9-4.8M3 16.2l9 4.8 9-4.8',
    pause: 'M8 5v14M16 5v14',
    play: 'M6 4v16l13-8Z',
    upload: 'M12 16V5M7.5 9 12 4.5 16.5 9M5 19h14',
    settings: 'M4 8h8M16 8h4M4 16h4M12 16h8M14 5.5v5M10 13.5v5',
    tag: 'M4 5h7l9 9-6 6-9-9zM8.5 8.5h.01',
    user: 'M12 4a4 4 0 1 0 0 8 4 4 0 0 0 0-8zM4.5 20a7.5 7.5 0 0 1 15 0',
    sun: 'M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8zM12 2.5v2M12 19.5v2M2.5 12h2M19.5 12h2M5 5l1.4 1.4M17.6 17.6 19 19M5 19l1.4-1.4M17.6 6.4 19 5',
    moon: 'M20 13.5A8 8 0 0 1 10.5 4 8 8 0 1 0 20 13.5z',
    out: 'M10 4H5a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1h5M9 12h12M16.5 7.5 21 12l-4.5 4.5',
    x: 'M6 6l12 12M18 6 6 18',
    check: 'M5 12.5 10 17.5 19 7',
    eye: 'M3 12s3.5-6 9-6 9 6 9 6-3.5 6-9 6-9-6-9-6zM12 9.5a2.5 2.5 0 1 0 0 5 2.5 2.5 0 0 0 0-5z',
    link: 'M9.5 14.5 14.5 9.5M8 11 5.5 13.5a3.5 3.5 0 0 0 5 5L13 16M16 13l2.5-2.5a3.5 3.5 0 0 0-5-5L11 8',
    trash: 'M5 7h14M9.5 7V4.5h5V7M7 7l1 13h8l1-13M10.5 11v5M13.5 11v5',
    plus: 'M12 5v14M5 12h14',
    refresh: 'M20 6v5h-5M4 18v-5h5M18.5 10A7 7 0 0 0 6.2 7.5L4 11M5.5 14A7 7 0 0 0 17.8 16.5L20 13',
    left: 'M14.5 5.5 8 12l6.5 6.5',
    chev: 'M9.5 5.5 16 12l-6.5 6.5',
    gauge: 'M12 4a8 8 0 0 0-8 8h16a8 8 0 0 0-8-8zM12 12l4-3.5M4 12v4h16v-4',
    download: 'M12 4v11M7.5 11 12 15.5 16.5 11M5 19.5h14',
    lock: 'M7 11V8a5 5 0 0 1 10 0v3M5.5 11h13V20h-13zM12 14.5v2.5',
    unlock: 'M7 11V8a5 5 0 0 1 9.5-2M5.5 11h13V20h-13zM12 14.5v2.5',
    pin: 'M9 4h6M10 4v6l-3.5 4h11L14 10V4M12 14v6',
    sync: 'M4 9h15l-4-4M20 15H5l4 4',
    shield: 'M12 3 5 6v5c0 4.5 3 8 7 10 4-2 7-5.5 7-10V6z',
    mail: 'M4 6h16v12H4zM4.5 7l7.5 6 7.5-6',
    menu: 'M4 6h16M4 12h16M4 18h16',
    ask: 'M5 5h14v11H9l-4 4zM9 9h6M9 12.5h4',
    calendar: 'M5 6.5h14V20H5zM8 4v5M16 4v5M5 10h14M8.5 13.5h1M12 13.5h1M15.5 13.5h1M8.5 17h1M12 17h1',
    help: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM9.8 9a2.3 2.3 0 1 1 3.2 2.1c-.8.4-1 1-1 1.9M12 17h.01',
    edit: 'M4 20l4.5-1 10-10a2.1 2.1 0 0 0-3-3l-10 10zM14 7l3 3',
  }
</script>

<svg class="ico" width={size} height={size} viewBox="0 0 24 24" fill="none"
     stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"
     aria-hidden="true">
  <path d={paths[name] || ''} />
</svg>
