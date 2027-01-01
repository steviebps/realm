import type { Catalog, Flag } from '../models/response';
import { sayValue } from '../utils/describe';
import { isKnownType } from '../utils/flags';
import { stripesOf, type Stripe, type Tone } from '../utils/stripes';

const FILL: Record<Tone, string> = {
  blue: 'bg-blue',
  yellow: 'bg-yellow',
  ink: 'bg-ink',
  pale: 'bg-pale',
  cloth: 'bg-cloth',
};

/** How a stripe is filled: solid, hatched where only some contexts match, or a dashed outline while not applied. */
const fillOf = ({ tone, conditional, idle, percentage }: Omit<Stripe, 'value' | 'who'>) => {
  if (idle) return 'my-[3px] ml-[3px] max-w-[calc(100%-6px)] border border-dashed border-slate';
  return `${FILL[tone]} ${conditional ? 'hatched' : ''} ${percentage > 0 && percentage < 100 ? 'border-r border-edge' : ''}`;
};

const Cloth = ({ field, stripe }: { field: Tone; stripe: Omit<Stripe, 'value' | 'who'> }) => (
  <span aria-hidden="true" className={`block h-full ${FILL[field]}`}>
    <span
      className={`absolute inset-y-0 left-0 motion-safe:transition-[width] motion-safe:duration-150 ${fillOf(stripe)}`}
      style={{ width: `${stripe.percentage}%` }}
    />
  </span>
);

/**
 * A flag drawn as a flag: a stripe for each rule in the order they are checked, then its default, each beside the words
 * for it. The rest of a rule's stripe has the default's color. A flag of an unknown type (see isKnownType) is not
 * drawn: the words say why.
 */
export const FlagDrawing = ({ name, flag, catalog }: { name: string; flag: Flag; catalog: Catalog }) => {
  if (!isKnownType(flag)) {
    return (
      <p className="max-w-[60ch] text-slate [overflow-wrap:anywhere]">
        This server doesn&rsquo;t know the flag type &ldquo;{flag.type}&rdquo;, so it can&rsquo;t show or edit what this
        flag serves. A newer version of realm saved it.
      </p>
    );
  }
  const stripes = stripesOf(flag, catalog);
  const field = stripes[stripes.length - 1].tone;
  return (
    <ol
      aria-label={`What ${name} serves, in the order it is decided`}
      className="grid grid-cols-[72px_minmax(0,1fr)] gap-x-3 sm:grid-cols-[104px_minmax(0,1fr)] sm:gap-x-4"
    >
      {stripes.map((stripe, i) => (
        <li key={i} className="group col-span-2 grid grid-cols-subgrid">
          <span className="relative min-h-7 border-r border-l-[3px] border-edge group-first:border-t group-last:border-b">
            <Cloth field={field} stripe={stripe} />
          </span>
          <span className={`min-h-7 py-[3px] [overflow-wrap:anywhere] ${stripe.idle ? 'text-slate' : ''}`}>
            <strong className="font-semibold">{sayValue(stripe.value)}</strong> {stripe.who}
          </span>
        </li>
      ))}
    </ol>
  );
};

const LEGEND = [
  { label: 'Everyone', percentage: 100, conditional: false, idle: false },
  { label: 'Only where conditions match', percentage: 100, conditional: true, idle: false },
  { label: 'A percentage of them', percentage: 30, conditional: false, idle: false },
  { label: 'Not applied now', percentage: 100, conditional: false, idle: true },
] as const;

/** What the ways a stripe is filled mean. */
export const FlagLegend = () => (
  <ul aria-label="How to read a flag" className="flex flex-wrap gap-x-7 gap-y-2 text-sm text-slate">
    {LEGEND.map(({ label, ...stripe }) => (
      <li key={label} className="flex items-center gap-2">
        <span className="relative h-5 w-11 border border-l-[3px] border-edge">
          <Cloth field="cloth" stripe={{ tone: 'blue', ...stripe }} />
        </span>
        {label}
      </li>
    ))}
  </ul>
);
