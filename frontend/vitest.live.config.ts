import path from 'node:path'
import { defineConfig } from 'vitest/config'

// Checks that ask real services on the internet. They are not part of the unit
// tests; .github/workflows/map-templates.yml runs them.
export default defineConfig({
  test: {
    environment: 'jsdom',
    include: ['live/**/*.live.ts'],
    alias: { '@': path.resolve(import.meta.dirname, 'src') },
    testTimeout: 60_000,
    // Most requests wait for a server that draws the image.
    sequence: { concurrent: true },
    maxConcurrency: 5,
    // For single failures. The workflow repeats the whole run later in case of an outage.
    retry: { count: 1, delay: 5_000 },
  },
})
