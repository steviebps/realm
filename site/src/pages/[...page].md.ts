// Each documentation page as Markdown, at its own address with .md in place of
// the last slash: what coding agents ask for.

import type { APIRoute, GetStaticPaths, InferGetStaticPropsType } from 'astro';
import { getCollection } from 'astro:content';

export const getStaticPaths = (async () =>
  (await getCollection('docs')).map((entry) => ({
    params: { page: entry.id },
    props: { title: entry.data.title, body: entry.body ?? '' },
  }))) satisfies GetStaticPaths;

export const GET: APIRoute<InferGetStaticPropsType<typeof getStaticPaths>> = ({ props }) =>
  new Response(`# ${props.title}\n\n${props.body}`);
