import { defineConfig } from 'vitest/config';

export default defineConfig({
  test: {
    include: ['test/**/*.test.js'],
    environment: 'happy-dom',
    // happy-dom's cold start (module load and warm-up, ~300ms) is paid once per
    // worker lane rather than once per file; each file still gets a fresh vm
    // context, so legacy.js is re-evaluated and State is not shared. Not
    // isolate: false, which leaks globals, vi.stubGlobal stubs and State between
    // files in a lane. The vm pools are experimental: delete this line for forks.
    pool: 'vmThreads',
  },
});
