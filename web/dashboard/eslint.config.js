import js from '@eslint/js'
import globals from 'globals'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import tseslint from 'typescript-eslint'
import { defineConfig, globalIgnores } from 'eslint/config'

export default defineConfig([
  globalIgnores(['dist']),
  {
    files: ['**/*.{ts,tsx}'],
    extends: [
      js.configs.recommended,
      tseslint.configs.recommended,
      reactHooks.configs.flat.recommended,
      reactRefresh.configs.vite,
    ],
    languageOptions: {
      globals: globals.browser,
    },
    rules: {
      // Every request goes through authFetch/apiJSON (src/data/auth.ts): it
      // adds X-Gubern-Request, which the server requires for writes made with
      // the session cookie, and signs out on 401. A raw fetch silently loses
      // writes (403 cross-site-request), which is how the legacy pages broke.
      'no-restricted-globals': ['error', {
        name: 'fetch',
        message: 'Use authFetch or apiJSON from src/data/auth.ts so the request carries the session guard.',
      }],
    },
  },
  {
    // The guarded client itself, and the mock (no network), may use fetch.
    files: ['src/data/auth.ts', 'src/data/mock.ts'],
    rules: { 'no-restricted-globals': 'off' },
  },
])
