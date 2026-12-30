import { byId } from './dom';
import { drawField, ringAround, type Spot } from './field';
import { describe, evaluate, firstPick, stores, type Controls } from './rollout';

const field = byId('field', SVGSVGElement);
const drawing = byId('drawing', SVGGElement);
const ring = byId('ring', SVGCircleElement);
const percentage = byId('percentage', HTMLInputElement);
const beta = byId('beta', HTMLInputElement);
const targeting = byId('targeting', HTMLInputElement);

let pick = firstPick;
let spots: readonly Spot[] = [];

function read(): Controls {
  return { percentage: percentage.valueAsNumber, beta: beta.checked, targeting: targeting.checked };
}

function draw(): void {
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
  byId('stripe', HTMLElement).style.width = words.rolled;
  byId('rules', HTMLElement).classList.toggle('paused', !controls.targeting);
  document.querySelectorAll<HTMLElement>('.beta-rule').forEach((e) => (e.hidden = !controls.beta));

  field.setAttribute('aria-valuenow', String(pick + 1));
  field.setAttribute('aria-valuetext', `${words.store} ${words.verdict}`);
  const spot = spots[pick];
  if (!spot) return;
  for (const [name, value] of Object.entries(ringAround(spot))) ring.setAttribute(name, String(value));
}

field.addEventListener('click', (event) => {
  const box = field.getBoundingClientRect();
  const distances = spots.map(({ x, y, size }) =>
    Math.hypot(x + size * 0.25 - (event.clientX - box.left), y - (event.clientY - box.top)),
  );
  pick = distances.indexOf(Math.min(...distances));
  show();
});

const STEPS: Readonly<Record<string, number>> = { ArrowRight: 1, ArrowUp: 1, ArrowLeft: -1, ArrowDown: -1 };

field.addEventListener('keydown', (event) => {
  const step = STEPS[event.key];
  // With a modifier the arrows are the browser's, such as Alt+Left to go back.
  if (step === undefined || event.altKey || event.ctrlKey || event.metaKey) return;
  event.preventDefault(); // which would scroll the page
  pick = (pick + step + stores.length) % stores.length;
  show();
});

for (const control of [percentage, beta, targeting]) control.addEventListener('input', show);
// It also reports the size the field starts with.
new ResizeObserver(draw).observe(field);
