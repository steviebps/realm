import starlight from '@astrojs/starlight';
import { defineConfig } from 'astro/config';
import { GITHUB, groups } from './src/guides';

export default defineConfig({
  site: 'https://realmflags.com',
  integrations: [
    starlight({
      title: 'realm',
      logo: { light: './src/mark-light.svg', dark: './src/mark-dark.svg', alt: '' },
      favicon: '/favicon.svg',
      social: [{ icon: 'github', label: 'GitHub', href: GITHUB }],
      // Starlight adds each file's path from site/.
      editLink: { baseUrl: `${GITHUB}/edit/master/site/` },
      customCss: [
        '@fontsource-variable/atkinson-hyperlegible-next/wght.css',
        '@fontsource-variable/atkinson-hyperlegible-mono/wght.css',
        './src/styles/docs.css',
      ],
      // Starlight applies its Markdown features (warning boxes, heading
      // links) only to its own content directory and to these.
      markdown: { processedDirs: ['..'] },
      head: [{ tag: 'meta', attrs: { property: 'og:image', content: 'https://realmflags.com/og.png' } }],
      routeMiddleware: './src/markdownLink.ts',
      sidebar: groups.map(({ label, guides }) => ({ label, items: guides.map(({ id }) => id) })),
    }),
  ],
  // The guides, the SDK's sources, and the screenshots are outside site/.
  vite: { server: { fs: { allow: ['..'] } } },
});
