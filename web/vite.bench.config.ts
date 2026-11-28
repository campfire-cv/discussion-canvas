import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// Bundles src/viz/standalone.tsx (React included) for the Go transcript-sim test bench,
// which embeds the output. Rebuild after changing src/viz: npm run build:bench.
export default defineConfig({
  plugins: [react()],
  publicDir: false,
  define: { 'process.env.NODE_ENV': JSON.stringify('production') },
  build: {
    outDir: '../server/cmd/transcript-sim/static',
    emptyOutDir: true,
    minify: true,
    lib: {
      entry: 'src/viz/standalone.tsx',
      formats: ['es'],
      fileName: () => 'infographic.js',
      cssFileName: 'infographic',
    },
  },
})
