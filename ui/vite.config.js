// SPDX-License-Identifier: AGPL-3.0-or-later
import { gzipSync } from 'node:zlib'
import { defineConfig } from 'vite'
import { svelte } from '@sveltejs/vite-plugin-svelte'

const serverProxy = Object.fromEntries(
  ['/api', '/preview', '/download', '/login', '/setup', '/assets']
    .map(path => [path, 'http://127.0.0.1:8000'])
)

// Run after Vite has rewritten imports to their final hashed paths.
const compressAssets = {
  name: 'suchi-compress-assets',
  apply: 'build',
  enforce: 'post',
  generateBundle: {
    order: 'post',
    handler(_, bundle) {
      for (const [name, output] of Object.entries(bundle)) {
        if (!/^assets\/.+\.(js|css)$/.test(name)) continue
        const source = gzipSync(output.type === 'chunk' ? output.code : output.source)
        this.emitFile({ type: 'asset', fileName: `${name}.gz`, source })
      }
    },
  },
}

export default defineConfig({
  plugins: [svelte({ configFile: false }), compressAssets],
  base: './',                       // embeddable at any path
  // Dev: run `make run` (suchi on :8000) alongside `make ui-dev`.
  server: { proxy: serverProxy },
  // Preview serves its generated /assets locally while retaining backend routes.
  preview: { proxy: Object.fromEntries(Object.entries(serverProxy).filter(([path]) => path !== '/assets')) },
  build: {
    target: 'baseline-widely-available',
    assetsInlineLimit: 8192,        // favicon + icons inline into the bundle
    cssCodeSplit: true,             // load route styles with lazy route chunks
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [{
            name: 'shell',
            test: /[\\/]src[\\/](?:App\.svelte(?:\?|$)|lib[\\/](?:api-core|systems\.svelte)\.js$)/,
            includeDependenciesRecursively: true,
          }, {
            name: 'document-controls',
            test: /[\\/]src[\\/]lib[\\/](?:(?:ConfirmDialog|ISODateInput|LinkQR|DocumentUnlockStatus|ShareLinkForm|TypeaheadPicker)\.svelte(?:\?|$)|(?:api|clipboard|queryAssist|upload_bus\.svelte|format|configuration|suggestions|intelligence|calendarExport)\.js$)/,
            // Shared controls stay lazy; their shell dependencies keep their existing owner.
            includeDependenciesRecursively: false,
          }],
        },
        // Content hashes prevent an upgraded binary from pairing with a
        // browser-cached bundle from the previous release.
        entryFileNames: 'assets/[name]-[hash].js',
        chunkFileNames: 'assets/[name]-[hash].js',
        assetFileNames: 'assets/[name]-[hash][extname]',
      },
    },
  }
})
