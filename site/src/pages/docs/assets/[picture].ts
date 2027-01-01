// The pictures the guides show (see PICTURES).

import type { APIRoute, GetStaticPaths } from 'astro';
import { readdir, readFile } from 'node:fs/promises';
import { PICTURES } from '../../../guides';

export const getStaticPaths = (async () =>
  (await readdir(`../${PICTURES}`)).map((picture) => ({ params: { picture } }))) satisfies GetStaticPaths;

export const GET: APIRoute<Record<string, never>, { picture: string }> = async ({ params }) =>
  new Response(new Uint8Array(await readFile(`../${PICTURES}/${params.picture}`)));
