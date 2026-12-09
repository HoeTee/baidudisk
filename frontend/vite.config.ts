import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

const backend = 'http://127.0.0.1:8086';

export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../static-dist',
    emptyOutDir: true,
    sourcemap: false,
    target: 'es2022',
    chunkSizeWarningLimit: 600,
    rollupOptions: {
      output: {
        manualChunks: {
          react: ['react', 'react-dom', 'react-router-dom'],
          motion: ['motion'],
          icons: ['lucide-react'],
          astryx: ['@astryxdesign/core']
        }
      }
    }
  },
  publicDir: 'public',
  server: {
    port: 5173,
    proxy: Object.fromEntries(
      ['/api', '/wopi', '/ready', '/themes', '/magic'].map((path) => [
        path,
        { target: backend, changeOrigin: false }
      ])
    )
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./vitest.setup.ts'],
    css: false,
    include: ['src/**/*.test.{ts,tsx}']
  }
});
