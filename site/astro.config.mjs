import { defineConfig } from 'astro/config';
export default defineConfig({
  base: '/arboveil',
  site: 'https://niks0501.github.io',
  publicDir: './.generated/public',
  trailingSlash: 'always',
  build: { inlineStylesheets: 'never' },
});
