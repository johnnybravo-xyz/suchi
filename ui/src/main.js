// SPDX-License-Identifier: AGPL-3.0-or-later

import { mount } from 'svelte'
import './app.css'
import App from './App.svelte'

const { initializeLocale } = await import('./lib/locale-runtime.js')
await initializeLocale()

export default mount(App, { target: document.body })
