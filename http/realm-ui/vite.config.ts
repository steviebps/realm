import { readdirSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { defineConfig, Plugin, UserConfig } from 'vite';
import react, { reactCompilerPreset } from '@vitejs/plugin-react';
import babel from '@rolldown/plugin-babel';
import basicSsl from '@vitejs/plugin-basic-ssl';
import tailwindcss from '@tailwindcss/vite';
import flowbiteReact from 'flowbite-react/plugin/vite';

// The licenses of the bundled packages, written by Vite (build.license) and
// completed by assetLicenses. It ships with the UI and in the release
// notices (scripts/notices).
const licenseFile = 'licenses.md';

// assetLicenses adds to Vite's license file the packages behind emitted
// assets, such as the fonts index.css imports and the API reference's viewer
// (src/docs.ts): Vite lists only the packages in the JavaScript chunks.
// Entries follow Vite's format.
function assetLicenses(): Plugin {
  let root = '';
  return {
    name: 'realm:asset-licenses',
    apply: 'build',
    configResolved(config) {
      root = config.root;
    },
    generateBundle: {
      // after Vite has written the file
      order: 'post',
      handler(_, bundle) {
        const file = bundle[licenseFile];
        if (file?.type !== 'asset') {
          return;
        }
        let text = String(file.source);
        const seen = new Set<string>();
        for (const asset of Object.values(bundle)) {
          if (asset.type !== 'asset') {
            continue;
          }
          for (const source of asset.originalFileNames) {
            const at = source.lastIndexOf('node_modules/');
            if (at < 0) {
              continue;
            }
            const [scope, name] = source.slice(at + 'node_modules/'.length).split('/');
            const dir = resolve(
              root,
              source.slice(0, at),
              'node_modules',
              scope.startsWith('@') ? `${scope}/${name}` : scope
            );
            if (seen.has(dir)) {
              continue;
            }
            seen.add(dir);
            const pkg = JSON.parse(readFileSync(resolve(dir, 'package.json'), 'utf8'));
            const heading = `\n## ${pkg.name} - ${pkg.version}${pkg.license ? ` (${pkg.license})` : ''}\n`;
            if (text.includes(heading)) {
              continue;
            }
            text += heading;
            // its license, and the notices of what it bundles (such as
            // Scalar's THIRD_PARTY_NOTICES)
            const files = readdirSync(dir).filter((f) =>
              /^(licen[cs]e|copying|(third[-_]party[-_])?notices?)/i.test(f)
            );
            for (const file of files.sort()) {
              text += `\n${readFileSync(resolve(dir, file), 'utf8').trim()}\n`;
            }
          }
        }
        file.source = text;
      },
    },
  };
}

// resolvedPages fails the build when a page still refers to node_modules: a
// path Vite could not resolve, such as docs.html's preload of Scalar's
// viewer after the package moved it, which would ship a blank page.
function resolvedPages(): Plugin {
  return {
    name: 'realm:resolved-pages',
    apply: 'build',
    transformIndexHtml: {
      order: 'post',
      handler(html, { path }) {
        const unresolved = html.match(/["'][^"']*\/node_modules\/[^"']*/);
        if (unresolved) {
          throw new Error(`${path} refers to ${unresolved[0].slice(1)}, which the build did not resolve`);
        }
      },
    },
  };
}

// unmappedAssets drops the source-map comment from the scripts and styles
// the build copies as they are, such as Scalar's viewer (see src/docs.ts),
// when the map it names is not in the build: the browser's developer tools
// would warn, on every visit, that they cannot load it. (The asset's name
// keeps the hash of the file it was copied from.)
function unmappedAssets(): Plugin {
  return {
    name: 'realm:unmapped-assets',
    apply: 'build',
    generateBundle(_, bundle) {
      for (const asset of Object.values(bundle)) {
        if (asset.type !== 'asset' || !/\.(js|css)$/.test(asset.fileName)) {
          continue;
        }
        const text = typeof asset.source === 'string' ? asset.source : new TextDecoder().decode(asset.source);
        // the comment ends the file: //# in a script, /*# */ in a style
        const comment = text.match(/\n?(?:\/\/|\/\*)# sourceMappingURL=(\S+?)(?:\s*\*\/)?\s*$/);
        if (!comment || comment[1].startsWith('data:')) {
          continue;
        }
        const map = new URL(comment[1], `file:///${asset.fileName}`).pathname.slice(1);
        if (!(map in bundle)) {
          asset.source = text.slice(0, comment.index) + '\n';
        }
      }
    },
  };
}

// https://vitejs.dev/config/
export default defineConfig(({ mode }): UserConfig => {
  return {
    plugins: [
      basicSsl(),
      react(),
      babel({ presets: [reactCompilerPreset()] }),
      tailwindcss(),
      flowbiteReact(),
      assetLicenses(),
      resolvedPages(),
      unmappedAssets(),
    ],
    base: '/ui',
    build: {
      rolldownOptions: {
        input: {
          index: resolve(import.meta.dirname, 'index.html'),
          // the API reference the server serves at /v1/docs (src/docs.ts)
          docs: resolve(import.meta.dirname, 'docs.html'),
        },
        output: {
          codeSplitting: {
            groups: [
              { name: 'react', test: /node_modules[\\/](react|react-dom|react-router|scheduler)[\\/]/ },
              { name: 'vendor', test: /node_modules[\\/]/ },
            ],
          },
        },
      },
      // every browser the UI supports preloads modules: without the polyfill,
      // the two pages share no chunk
      modulePreload: { polyfill: false },
      minify: true,
      license: { fileName: licenseFile },
      sourcemap: mode === 'development',
      emptyOutDir: true,
    },
    server: {
      open: true,
      proxy: {
        '/v1': {
          changeOrigin: true,
          target: 'http://localhost:8080/',
        },
      },
    },
  };
});
