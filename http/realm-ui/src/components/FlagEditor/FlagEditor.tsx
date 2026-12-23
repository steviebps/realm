import { useState } from 'react';
import {
  Alert,
  Button,
  Checkbox,
  Label,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Select,
  Textarea,
  TextInput,
} from 'flowbite-react';
import { Catalog, Flag, Lifecycle, TargetingRule } from '../../models/response';
import { Bound, constraintProblems, describeConstraints, parseConstraints } from '../../utils/constraints';
import {
  newRuleId,
  rulesOf,
  targetingPaused,
  validateFlag,
  withFields,
  withRules,
  withSealed,
} from '../../utils/flags';
import { sidePanelTheme } from '../../theme';
import { stripesOf } from '../../utils/stripes';
import { FlagDrawing } from '../FlagDrawing';
import { Name } from '../ChamberName';
import { ConstraintsEditor } from './ConstraintsEditor';
import { RuleEditor } from './RuleEditor';
import { ValueInput } from './ValueInput';

type Props = {
  name: string;
  flag: Flag;
  catalog: Catalog;
  attributes: string[];
  /** Rollout seeds used in this chamber and the ones above it, suggested for each rule's seed. */
  seeds: string[];
  /** The constraints of the flag in the chambers above, farthest first: every value must satisfy them too. */
  parentBounds: Bound[];
  onCancel: () => void;
  /** Called with the edited flag; the caller confirms the diff and saves. */
  onReview: (flag: Flag) => void;
};

// Rules have no stable identity of their own, so the editor gives each one a
// client-side key (never sent to the server) for React keys and validity.
let nextRuleKey = 0;
const newRuleKey = () => `rule-${nextRuleKey++}`;

/** An empty text field removes its field from the flag. */
const orUndefined = (s: string) => (s.trim() === '' ? undefined : s);

/**
 * Edits a flag in a panel beside the chamber's flags: the flag as it is being edited, drawn at the top, then its rules,
 * one open at a time, its default, and the rest of what a flag has. It saves nothing: it hands on the flag to review.
 */
export const FlagEditor = ({ name, flag, catalog, attributes, seeds, parentBounds, onCancel, onReview }: Props) => {
  const [draft, setDraft] = useState<Flag>(() => structuredClone(flag));
  // Kept apart from the draft, which can't be paused without rules, so that rules added while targeting is off stay
  // paused.
  const [paused, setPaused] = useState(() => targetingPaused(flag));
  const [ruleKeys, setRuleKeys] = useState<string[]>(() => rulesOf(flag).map(newRuleKey));
  const [openRule, setOpenRule] = useState<string | null>(null);
  const [invalid, setInvalid] = useState<Set<string>>(new Set());
  const [showProblems, setShowProblems] = useState(false);
  const rules = rulesOf(draft);
  const stripes = stripesOf(draft, catalog);
  // the flag's own constraints bind its values only once they parse; until then their error is the problem
  const own = draft.constraints === undefined ? undefined : parseConstraints(draft.constraints, draft.type);
  const bounds: Bound[] = [...parentBounds, ...(own?.schema ? [{ schema: own.schema }] : [])];
  const problems = [
    ...validateFlag(draft),
    ...(own?.error !== undefined ? [`Allowed values: ${own.error}.`] : []),
    ...constraintProblems(draft, bounds),
  ];

  // setRules replaces the rules, and their keys, which must stay in step.
  const setRules = (next: TargetingRule[], keys: string[]) => {
    setDraft(withRules(draft, next, paused));
    setRuleKeys(keys);
  };
  const setValidity = (key: string) => (valid: boolean) =>
    setInvalid((prev) => {
      const next = new Set(prev);
      if (valid) next.delete(key);
      else next.add(key);
      return next;
    });

  return (
    <Modal show size="panel" position="center-right" theme={sidePanelTheme} onClose={onCancel}>
      <ModalHeader className="border-b-0 pb-2">
        <span className="[overflow-wrap:anywhere]">{name}</span>{' '}
        <span className="ml-1 text-base font-normal text-slate">{draft.type}</span>
      </ModalHeader>
      <div className="max-h-[38dvh] shrink-0 overflow-y-auto border-b border-line px-6 pt-1 pb-5">
        <FlagDrawing name={name} flag={draft} catalog={catalog} />
      </div>
      <ModalBody className="flex flex-col gap-8">
        <section aria-labelledby="editor-rules">
          <h4 id="editor-rules" className="text-lg font-semibold">
            Rules
          </h4>
          <p className="mb-3 text-sm text-slate">
            Checked top to bottom; the first rule that applies decides the value. If none applies, the default is
            served.
          </p>
          {paused && (
            <Alert color="warning" className="mb-3">
              Targeting is off: every context gets the default. These rules are kept, and can be edited, but
              aren&rsquo;t applied until you turn targeting back on.
            </Alert>
          )}
          {rules.map((rule, i) => {
            const key = ruleKeys[i];
            return (
              <RuleEditor
                key={key}
                index={i}
                stripe={stripes[i]}
                open={openRule === key}
                onToggle={() => setOpenRule(openRule === key ? null : key)}
                invalid={invalid.has(key)}
                count={rules.length}
                rule={rule}
                type={draft.type}
                catalog={catalog}
                attributes={attributes}
                seeds={seeds}
                bounds={bounds}
                onChange={(r) =>
                  setRules(
                    rules.map((x, j) => (j === i ? r : x)),
                    ruleKeys
                  )
                }
                onMove={(delta) => {
                  const next = [...rules];
                  const keys = [...ruleKeys];
                  [next[i], next[i + delta]] = [next[i + delta], next[i]];
                  [keys[i], keys[i + delta]] = [keys[i + delta], keys[i]];
                  setRules(next, keys);
                }}
                onRemove={() => {
                  setRules(
                    rules.filter((_, j) => j !== i),
                    ruleKeys.filter((_, j) => j !== i)
                  );
                  // A removed rule's invalid input no longer blocks review.
                  setValidity(key)(true);
                }}
                onValidityChange={setValidity(key)}
              />
            );
          })}

          <div className="pt-3">
            <Button
              size="sm"
              color="light"
              onClick={() => {
                const key = newRuleKey();
                setRules([...rules, { id: newRuleId(draft), clauses: [], value: draft.value }], [...ruleKeys, key]);
                setOpenRule(key);
              }}
            >
              Add rule
            </Button>
          </div>
        </section>
        <div>
          <Label htmlFor="flag-default">Default (when no rule applies)</Label>
          <ValueInput
            id="flag-default"
            type={draft.type}
            value={draft.value}
            onChange={(value) => setDraft({ ...draft, value })}
            onValidityChange={setValidity('default')}
            bounds={bounds}
          />
        </div>

        <section aria-labelledby="editor-about">
          <h4 id="editor-about" className="mb-3 text-lg font-semibold">
            About this flag
          </h4>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-[2fr_1fr_1fr]">
            <div>
              <Label htmlFor="flag-description">Description</Label>
              <Textarea
                id="flag-description"
                rows={2}
                placeholder="What the flag is for"
                value={draft.description ?? ''}
                onChange={(e) => setDraft(withFields(draft, { description: orUndefined(e.target.value) }))}
              />
            </div>
            <div>
              <Label htmlFor="flag-owner">Owner</Label>
              <TextInput
                id="flag-owner"
                placeholder="A team or a person"
                value={draft.owner ?? ''}
                onChange={(e) => setDraft(withFields(draft, { owner: orUndefined(e.target.value) }))}
              />
            </div>
            <div>
              <Label htmlFor="flag-lifecycle">Lifecycle</Label>
              <Select
                id="flag-lifecycle"
                value={draft.lifecycle ?? ''}
                onChange={(e) =>
                  setDraft(withFields(draft, { lifecycle: orUndefined(e.target.value) as Lifecycle | undefined }))
                }
              >
                <option value="">Not set</option>
                <option value="temporary">Temporary</option>
                <option value="permanent">Permanent</option>
                {/* a lifecycle a newer server knows stays as it is */}
                {draft.lifecycle && draft.lifecycle !== 'temporary' && draft.lifecycle !== 'permanent' && (
                  <option value={draft.lifecycle}>{draft.lifecycle}</option>
                )}
              </Select>
            </div>
          </div>
        </section>
        {(draft.type !== 'boolean' || draft.constraints !== undefined || parentBounds.length > 0) && (
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-1 text-lg font-semibold">Allowed values</legend>
            <p className="text-sm text-slate">
              Saving is refused when the default or a rule&rsquo;s value falls outside them, here and in every chamber
              below that overrides <Name>{name}</Name>.
            </p>
            {parentBounds.length > 0 && (
              <ul className="text-sm text-slate">
                {parentBounds.map(({ path, schema }) => (
                  <li key={path}>
                    Set by <Name>{path}</Name>: {describeConstraints(schema, draft.type)}
                  </li>
                ))}
              </ul>
            )}
            <ConstraintsEditor
              type={draft.type}
              constraints={draft.constraints}
              onChange={(constraints) => setDraft(withFields(draft, { constraints }))}
              onValidityChange={setValidity('constraints')}
            />
          </fieldset>
        )}

        <div className="flex items-start gap-2">
          <Checkbox
            id="flag-paused"
            className="mt-0.5"
            aria-describedby="flag-paused-help"
            checked={paused}
            onChange={(e) => {
              setPaused(e.target.checked);
              setDraft(withRules(draft, rules, e.target.checked));
            }}
          />
          <div className="flex flex-col">
            <Label htmlFor="flag-paused">Turn targeting off</Label>
            <p id="flag-paused-help" className="text-sm text-slate">
              Every context gets the default, and the rules are kept for when you turn targeting back on. Chambers below
              that override <Name>{name}</Name> aren&rsquo;t affected unless it&rsquo;s sealed.
            </p>
          </div>
        </div>

        <div className="flex items-start gap-2">
          <Checkbox
            id="flag-sealed"
            className="mt-0.5"
            aria-describedby="flag-sealed-help"
            checked={draft.sealed === true}
            onChange={(e) => setDraft(withSealed(draft, e.target.checked))}
          />
          <div className="flex flex-col">
            <Label htmlFor="flag-sealed">Seal</Label>
            <p id="flag-sealed-help" className="text-sm text-slate">
              Chambers below this one can&rsquo;t override <Name>{name}</Name>. Definitions they saved earlier stop
              being served.
            </p>
          </div>
        </div>
      </ModalBody>
      {showProblems && problems.length > 0 && (
        <Alert color="failure" className="mx-6 mb-3 max-h-[30dvh] shrink-0 overflow-y-auto">
          <ul className="list-disc pl-4">
            {problems.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
        </Alert>
      )}
      <ModalFooter>
        <Button color="light" onClick={onCancel}>
          Cancel
        </Button>
        <Button
          disabled={invalid.size > 0}
          onClick={() => {
            if (problems.length > 0) {
              setShowProblems(true);
              return;
            }
            onReview(draft);
          }}
        >
          Review changes
        </Button>
      </ModalFooter>
    </Modal>
  );
};
