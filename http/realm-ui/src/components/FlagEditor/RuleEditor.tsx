import { useId } from 'react';
import { Button, Label, RangeSlider, Select, TextInput, ToggleSwitch } from 'flowbite-react';
import { HiTrash } from 'react-icons/hi';
import { Catalog, Clause, Operator, FlagType, TargetingRule } from '../../models/response';
import { Bound } from '../../utils/constraints';
import { OPERATOR_LABELS, sayValue } from '../../utils/describe';
import { fromLocalInput, nextHour, toLocalInput } from '../../utils/schedule';
import type { Stripe } from '../../utils/stripes';
import { Chevron } from '../Chevron';
import { ValueInput } from './ValueInput';
import { ValuesPicker } from './ValuesPicker';

type Props = {
  index: number;
  count: number;
  rule: TargetingRule;
  /** The rule as its flag is drawn, for the words that sum it up. */
  stripe: Stripe;
  /** Whether the rule's fields are shown. */
  open: boolean;
  onToggle: () => void;
  /** Whether one of its fields holds something that cannot be read, which blocks review. */
  invalid: boolean;
  type: FlagType;
  catalog: Catalog;
  attributes: string[];
  /** Rollout seeds used in this chamber and the ones above it, suggested for the seed field. */
  seeds: string[];
  /** The constraints the rule's value must satisfy. */
  bounds: Bound[];
  onChange: (rule: TargetingRule) => void;
  onMove: (delta: -1 | 1) => void;
  onRemove: () => void;
  onValidityChange: (valid: boolean) => void;
};

const isSemver = (op: Operator) => op === 'semverGte' || op === 'semverLte';

const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone;

/** One rule of the flag being edited: a line that sums it up, which opens its fields. */
export const RuleEditor = ({
  index,
  count,
  rule,
  stripe,
  open,
  onToggle,
  invalid,
  type,
  catalog,
  attributes,
  seeds,
  bounds,
  onChange,
  onMove,
  onRemove,
  onValidityChange,
}: Props) => {
  const attrListId = useId();
  const clauses = rule.clauses ?? [];

  const setClause = (i: number, clause: Clause) =>
    onChange({ ...rule, clauses: clauses.map((c, j) => (j === i ? clause : c)) });

  return (
    <section aria-label={`Rule ${index + 1}`} className="border-t border-line">
      <h5>
        <button
          type="button"
          aria-expanded={open}
          aria-controls={`${attrListId}-fields`}
          onClick={onToggle}
          className="group flex w-full cursor-pointer items-start gap-3 rounded py-3 text-left"
        >
          <span className="w-4 shrink-0 text-slate">{index + 1}</span>
          <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
            <span className="group-hover:underline underline-offset-3">
              Serve <strong className="font-semibold">{sayValue(rule.value)}</strong> {stripe.who}
            </span>
            {rule.description && <span className="block text-sm text-slate">{rule.description}</span>}
            {invalid && <span className="block text-sm text-red">Its value can&rsquo;t be read yet.</span>}
          </span>
          <Chevron open={open} />
        </button>
      </h5>
      {/* Closed, the fields stay: a value half typed is kept, and still blocks review. */}
      <div id={`${attrListId}-fields`} hidden={!open} className="pb-6 pl-7">
        <div className="flex flex-col gap-4">
          <div>
            <Label htmlFor={`${attrListId}-desc`}>Description</Label>
            <TextInput
              id={`${attrListId}-desc`}
              sizing="sm"
              placeholder="e.g. Pilot locations"
              value={rule.description ?? ''}
              onChange={(e) => onChange({ ...rule, description: e.target.value || undefined })}
            />
          </div>

          <div className="flex flex-col gap-2">
            <Label>
              Conditions{' '}
              {clauses.length === 0 && <span className="font-normal text-slate">(none: matches everyone)</span>}
            </Label>
            {clauses.map((clause, i) => (
              <div key={i} className="grid grid-cols-1 items-start gap-2 sm:grid-cols-[3fr_3fr_5fr_auto]">
                <TextInput
                  sizing="sm"
                  list={attrListId}
                  placeholder="attribute"
                  aria-label="Attribute"
                  value={clause.attribute}
                  onChange={(e) => setClause(i, { ...clause, attribute: e.target.value })}
                />
                <Select
                  sizing="sm"
                  aria-label="Operator"
                  value={clause.op}
                  onChange={(e) => {
                    const op = e.target.value as Operator;
                    setClause(i, { ...clause, op, values: isSemver(op) ? clause.values.slice(0, 1) : clause.values });
                  }}
                >
                  {(Object.keys(OPERATOR_LABELS) as Operator[]).map((op) => (
                    <option key={op} value={op}>
                      {OPERATOR_LABELS[op]}
                    </option>
                  ))}
                </Select>
                {isSemver(clause.op) ? (
                  <TextInput
                    sizing="sm"
                    placeholder="v1.2.0"
                    aria-label="Version"
                    value={clause.values[0] ?? ''}
                    onChange={(e) => setClause(i, { ...clause, values: e.target.value ? [e.target.value] : [] })}
                  />
                ) : (
                  <ValuesPicker
                    attribute={clause.attribute}
                    values={clause.values}
                    catalog={catalog}
                    onChange={(values) => setClause(i, { ...clause, values })}
                  />
                )}
                <Button
                  size="sm"
                  color="light"
                  aria-label="Remove condition"
                  onClick={() => onChange({ ...rule, clauses: clauses.filter((_, j) => j !== i) })}
                >
                  <HiTrash />
                </Button>
              </div>
            ))}
            <div>
              <Button
                size="xs"
                color="light"
                onClick={() => onChange({ ...rule, clauses: [...clauses, { attribute: '', op: 'in', values: [] }] })}
              >
                Add condition
              </Button>
            </div>
            <datalist id={attrListId}>
              {attributes.map((a) => (
                <option key={a} value={a} />
              ))}
            </datalist>
          </div>

          <div>
            <Label htmlFor={`${attrListId}-value`}>Serve</Label>
            <ValueInput
              id={`${attrListId}-value`}
              type={type}
              value={rule.value}
              onChange={(value) => onChange({ ...rule, value })}
              onValidityChange={onValidityChange}
              bounds={bounds}
            />
          </div>

          <div className="flex flex-col gap-2">
            <ToggleSwitch
              checked={!!rule.rollout}
              label="Gradual rollout"
              onChange={(on) => onChange({ ...rule, rollout: on ? { percentage: 10 } : undefined })}
            />
            {rule.rollout && (
              <div className="grid grid-cols-1 items-end gap-3 sm:grid-cols-[2fr_1fr_1fr]">
                <div>
                  <Label htmlFor={`${attrListId}-pct`}>
                    {rule.rollout.percentage}% of matching {rule.rollout.bucketBy || 'key'}s
                  </Label>
                  <RangeSlider
                    id={`${attrListId}-pct`}
                    min={0}
                    max={100}
                    step={1}
                    value={rule.rollout.percentage}
                    onChange={(e) =>
                      onChange({ ...rule, rollout: { ...rule.rollout!, percentage: Number(e.target.value) } })
                    }
                  />
                </div>
                <div>
                  <Label htmlFor={`${attrListId}-by`}>Bucket by</Label>
                  <TextInput
                    id={`${attrListId}-by`}
                    sizing="sm"
                    list={attrListId}
                    placeholder="key"
                    value={rule.rollout.bucketBy ?? ''}
                    onChange={(e) =>
                      onChange({ ...rule, rollout: { ...rule.rollout!, bucketBy: e.target.value || undefined } })
                    }
                  />
                </div>
                <div>
                  <Label htmlFor={`${attrListId}-seed`}>Seed</Label>
                  <TextInput
                    id={`${attrListId}-seed`}
                    sizing="sm"
                    list={`${attrListId}-seeds`}
                    placeholder="flag key"
                    value={rule.rollout.seed ?? ''}
                    onChange={(e) =>
                      onChange({ ...rule, rollout: { ...rule.rollout!, seed: e.target.value || undefined } })
                    }
                  />
                  <datalist id={`${attrListId}-seeds`}>
                    {seeds.map((s) => (
                      <option key={s} value={s} />
                    ))}
                  </datalist>
                </div>
                <p className="text-sm text-slate sm:col-span-3">
                  Without a seed, each flag picks its own {rule.rollout.bucketBy || 'key'}s. Rollouts that share a seed
                  reach the same ones, and changing the seed picks new ones.
                </p>
              </div>
            )}
          </div>

          <div className="flex flex-col gap-2">
            <ToggleSwitch
              checked={!!rule.schedule}
              label="Only during a window of time"
              onChange={(on) => onChange({ ...rule, schedule: on ? nextHour() : undefined })}
            />
            {rule.schedule && (
              <>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  {(['start', 'end'] as const).map((bound) => (
                    <div key={bound}>
                      <Label htmlFor={`${attrListId}-${bound}`}>{bound === 'start' ? 'Starts' : 'Ends'}</Label>
                      <TextInput
                        id={`${attrListId}-${bound}`}
                        type="datetime-local"
                        sizing="sm"
                        value={toLocalInput(rule.schedule![bound])}
                        onChange={(e) =>
                          onChange({ ...rule, schedule: { ...rule.schedule, [bound]: fromLocalInput(e.target.value) } })
                        }
                      />
                    </div>
                  ))}
                </div>
                <p className="text-sm text-slate">
                  Times are in your time zone ({timeZone}). Leave one empty for an open-ended window.
                </p>
              </>
            )}
          </div>
          <div className="flex flex-wrap gap-2">
            <Button size="xs" color="light" disabled={index === 0} onClick={() => onMove(-1)}>
              Move up
            </Button>
            <Button size="xs" color="light" disabled={index === count - 1} onClick={() => onMove(1)}>
              Move down
            </Button>
            <Button size="xs" color="failure" className="ml-auto" onClick={onRemove}>
              Delete rule
            </Button>
          </div>
        </div>
      </div>
    </section>
  );
};
