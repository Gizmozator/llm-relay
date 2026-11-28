import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  server: {
    // The connect-your-server page imports the deploy/ spoke templates with
    // ?raw. `allow` replaces Vite's default (the whole workspace root), so it
    // must name the web root too plus the two template directories — nothing
    // else above web/ may be served through /@fs/ (#50).
    fs: { allow: ['.', '../deploy/remote-backend', '../deploy/full-server'] },
    proxy: {
      '/api': 'http://127.0.0.1:8081',
      '/v1': 'http://127.0.0.1:8080',
    },
  },
});
