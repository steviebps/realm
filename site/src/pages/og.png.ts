// The picture a link to the site is shown with: the README's, on a card of the
// size social networks ask for.

import type { APIRoute } from 'astro';
import { readFile } from 'node:fs/promises';
import sharp from 'sharp';

const WIDTH = 1200;
const HEIGHT = 630;
const FOG = '#edf0f4'; // the picture's own background

export const GET: APIRoute = async () => {
  const card = await sharp(await readFile('../docs/assets/hero-light.svg'))
    .resize(WIDTH, HEIGHT, { fit: 'contain', background: FOG })
    .flatten({ background: FOG })
    .png()
    .toBuffer();
  return new Response(new Uint8Array(card));
};
