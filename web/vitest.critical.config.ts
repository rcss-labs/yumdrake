import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

// The critical tier: what every pull request runs (npm run test:critical). `vitest run` (npm test) runs every test.
// An allow-list on purpose: a new test file is full-only until it is listed here. List a file when it guards sign-in
// and permissions, the API client, the app shell or a run action (see "Tests" in Yumdrake Docs/contributing.md).
// The rest of vite.config.ts is repeated because vitest merges include lists instead of replacing them.
export default defineConfig({
  plugins: [react()],
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/setup.ts'],
    include: [
      // Logic and model tests: no rendering.
      'src/**/*.test.ts',
      'src/auth/**/*.test.tsx',
      'src/api/**/*.test.tsx',
      'src/shell/**/*.test.tsx',
      'src/App.test.tsx',
      'src/features/runs/RunActions.test.tsx',
    ],
  },
})
