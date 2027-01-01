import { byId } from './dom';
import { drawField, ringAround, type Spot } from './field';
import { banner, describe, evaluate, firstPick, stores, type Controls } from './rollout';

const field = byId('field', SVGSVGElement);
const drawing = byId('drawing', SVGGElement);
const ring = byId('ring', SVGCircleElement);
const flag = byId('banner', HTMLElement);
const percentage = byId('percentage', HTMLInputElement);
const beta = byId('beta', HTMLInputElement);
const targeting = byId('targeting', HTMLInputElement);

let pick = firstPick;
let spots: readonly Spot[] = [];

function read(): Controls {
  return { percentage: percentage.valueAsNumber, beta: beta.checked, targeting: targeting.checked };
}

function draw(): void {
  if (spots.length) field.classList.remove('opening'); // or each new size would raise the flags again
  const { clientWidth: width, clientHeight: height } = field;
  field.setAttribute('viewBox', `0 0 ${width} ${height}`);
  const drawn = drawField(width, height, []); // show raises the flags
  drawing.innerHTML = drawn.markup;
  spots = drawn.spots;
  show();
}

function show(): void {
  const controls = read();
  const has = evaluate(controls);
  drawing.querySelectorAll('.flag').forEach((flag, i) => flag.classList.toggle('on', has[i]));

  const words = describe(controls, has, pick);
  for (const [id, text] of Object.entries(words)) byId(id, HTMLElement).textContent = text;
  const { share, classes } = banner(controls);
  flag.style.setProperty('--share', String(share));
  for (const [name, has] of Object.entries(classes)) flag.classList.toggle(name, has);

  field.setAttribute('aria-valuenow', String(pick + 1));
  field.setAttribute('aria-valuetext', `${words.store} ${words.verdict}`);
  const spot = spots[pick];
  if (!spot) return;
  for (const [name, value] of Object.entries(ringAround(spot))) ring.setAttribute(name, String(value));
}

field.addEventListener('click', (event) => {
  const hit = event.target instanceof Element && event.target.closest('.flag');
  pick = hit ? [...drawing.querySelectorAll('.flag')].indexOf(hit) : nearest(event);
  show();
});

/** The store whose flag is the closest to where the visitor clicked. */
function nearest(event: MouseEvent): number {
  const box = field.getBoundingClientRect();
  const distances = spots.map(({ x, y }) => Math.hypot(x - (event.clientX - box.left), y - (event.clientY - box.top)));
  return distances.indexOf(Math.min(...distances));
}

const STEPS: Readonly<Record<string, number>> = { ArrowRight: 1, ArrowUp: 1, ArrowLeft: -1, ArrowDown: -1 };

field.addEventListener('keydown', (event) => {
  const step = STEPS[event.key];
  // With a modifier the arrows are the browser's, such as Alt+Left to go back.
  if (step === undefined || event.altKey || event.ctrlKey || event.metaKey) return;
  event.preventDefault(); // which would scroll the page
  pick = (pick + step + stores.length) % stores.length;
  show();
});

for (const control of [percentage, beta, targeting]) {
  control.addEventListener('input', () => {
    field.classList.remove('opening'); // whose delays would hold back what the visitor changes
    show();
  });
}
// It also reports the size the field starts with.
new ResizeObserver(draw).observe(field);
