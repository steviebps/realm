import { defineRouteMiddleware } from '@astrojs/starlight/route-data';
import { guides } from './guides';

/** Tells a program that reads a documentation page where its Markdown is. */
export const onRequest = defineRouteMiddleware(({ locals }) => {
  const { id, head } = locals.starlightRoute;
  if (!guides.some((guide) => guide.id === id)) return;
  head.push({ tag: 'link', attrs: { rel: 'alternate', type: 'text/markdown', href: `/${id}.md` } });
});
