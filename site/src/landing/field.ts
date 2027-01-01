import { stores } from './rollout';

/** The center of a store's flag, and its height. */
export interface Spot {
  readonly x: number;
  readonly y: number;
  readonly size: number;
}

/** A drawing of the field: the SVG's markup, and where each store's flag is in it. */
export interface Field {
  readonly markup: string;
  readonly spots: readonly Spot[];
}

// How many flags stand on each hill, from the farthest to the nearest. Together they are every store.
const HILLS = [62, 52, 40, 28, 18];

/** Draws every store's flag on hills of width by height pixels, raised for those that have it (see evaluate). */
export function drawField(width: number, height: number, has: readonly boolean[]): Field {
  const spots: Spot[] = [];
  let markup = '';
  HILLS.forEach((flags, hill) => {
    const base = height * (0.24 + hill * 0.165);
    const ground = (x: number) =>
      base + Math.sin((x / width) * (5.2 - hill * 0.5) + hill * 2.1) * height * 0.05 * (1 - hill * 0.12);
    let ridge = '';
    for (let x = 0; x <= width + 12; x += 12) ridge += `L${x} ${round(ground(x))}`;
    const gap = width / flags;
    const size = Math.min(gap * (1.9 - hill * 0.12), height * 0.34);
    markup +=
      `<path style="fill:var(--h${hill})" d="M0 ${height}${ridge}L${width} ${height}Z"/>` +
      `<g style="--hill:${hill};--drop:${round(size * 0.66)}px">`;

    for (let k = 0; k < flags; k++) {
      const i = spots.length;
      const jitter = (((i * 37) % 17) / 17 - 0.5) * 0.45;
      const x = (k + 0.5 + jitter) * gap - size * 0.2;
      const foot = ground(x) + size * 0.18;
      spots.push({ x: x + size * 0.25, y: foot - size / 2, size });
      markup += flagMarkup(x, foot - size, size, 0.5 + hill * 0.125, (stores[i]?.beta ? ' beta' : '') + (has[i] ? ' on' : ''));
    }
    markup += '</g>';
  });
  return { markup, spots };
}

/** The attributes of the circle that marks the store whose flag is at spot. */
export function ringAround({ x, y, size }: Spot): Readonly<Record<'cx' | 'cy' | 'r', number>> {
  return { cx: round(x), cy: round(y), r: round(Math.max(12, size * 0.66)) };
}

// A tenth of a pixel shows no difference, and keeps the page small.
function round(pixels: number): number {
  return Math.round(pixels * 10) / 10;
}

function flagMarkup(x: number, y: number, size: number, opacity: number, state: string): string {
  const w = (part: number) => round(size * 0.62 * part);
  const h = (part: number) => round(size * 0.4 * part);
  const pole = Math.max(1, round(size * 0.06));
  const cloth = `M0 0C${w(0.3)} ${h(-0.22)} ${w(0.6)} ${h(0.24)} ${w(1)} 0V${h(1)}C${w(0.6)} ${h(1.24)} ${w(0.3)} ${h(0.78)} 0 ${h(1)}Z`;
  const fold = `M${w(0.42)} ${h(0.02)}C${w(0.6)} ${h(0.14)} ${w(0.8)} ${h(0.1)} ${w(1)} 0V${h(1)}C${w(0.8)} ${h(1.1)} ${w(0.6)} ${h(1.14)} ${w(0.42)} ${h(1.02)}Z`;
  return (
    `<g class="flag${state}" transform="translate(${round(x)} ${round(y)})">` +
    `<path d="M0 0h${pole}v${round(size)}h${-pole}z" fill="#fff" opacity="${opacity}"/>` +
    `<g class="cloth"><path d="${cloth}"/><path class="fold" d="${fold}"/></g></g>`
  );
}
