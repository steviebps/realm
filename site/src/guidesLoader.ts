import type { Loader } from 'astro/loaders';
import { readFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { asides, guides, toPage, type Guide } from './guides';

/** Loads every guide as an entry of Starlight's docs, and again when its file changes in `astro dev`. */
export const guidesLoader: Loader = {
  name: 'realm-guides',
  async load(context) {
    const { config, store, watcher } = context;
    const site = fileURLToPath(config.root);
    const fileOf = (guide: Guide) => path.resolve(site, '..', guide.file);
    const load = async (guide: Guide) => {
      const file = fileOf(guide);
      const { title, body } = toPage(guide, await readFile(file, 'utf8'));
      store.set({
        id: guide.id,
        data: await context.parseData({ id: guide.id, data: { title } }),
        body,
        filePath: path.relative(site, file),
        rendered: await context.renderMarkdown(asides(body), { fileURL: pathToFileURL(file) }),
      });
    };
    store.clear();
    await Promise.all(guides.map(load));

    watcher?.add(guides.map(fileOf));
    watcher?.on('change', (changed) => {
      const guide = guides.find((g) => fileOf(g) === changed);
      if (guide) load(guide).catch(console.error);
    });
  },
};
