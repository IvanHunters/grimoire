/// <reference types="vitest/config" />
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// https://vite.dev/config/
export default defineConfig({
  plugins: [react()],
  // svg2pdf.js resolves to its UMD build under vitest's node resolution, which
  // throws at import ("Cannot read properties of undefined (reading 'jsPDF')").
  // Inline it so vitest transforms the ESM build instead.
  test: {
    server: {
      deps: {
        inline: ['svg2pdf.js'],
      },
    },
  },
  server: {
    port: 5173,
    host: '0.0.0.0',
    proxy: {
      '/api': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
      '/uploads': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
      '/claude-chat': {
        target: 'ws://localhost:8080',
        ws: true,
        changeOrigin: true,
      },
    },
  },
})
