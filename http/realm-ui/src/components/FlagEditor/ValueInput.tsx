import { useState } from 'react';
import { HelperText, Select, Textarea, TextInput, ToggleSwitch } from 'flowbite-react';
import { FlagValue, FlagType } from '../../models/response';
import { allowedValues, Bound, numberRange, refusal } from '../../utils/constraints';

type Props = {
  id: string;
  type: FlagType;
  value: FlagValue;
  onChange: (value: FlagValue) => void;
  /** Reports whether the current input is valid (custom JSON may not parse). */
  onValidityChange?: (valid: boolean) => void;
  /** The constraints the value must satisfy: they bound the input, and a value one refuses is explained. */
  bounds?: Bound[];
};

export const ValueInput = ({ id, type, value, onChange, onValidityChange, bounds = [] }: Props) => {
  const [json, setJSON] = useState(() => JSON.stringify(value, null, 2));
  const [jsonError, setJSONError] = useState('');
  // A number field as typed while it holds no number: empty, or only "-" (which a browser reads as ''). It is shown
  // as typed, not as 0, so that a number can be typed afresh, sign first, and it blocks review until it holds one.
  const [numberText, setNumberText] = useState<string | null>(null);

  // Only resync when switching to a different flag/rule, not on every keystroke.
  const [synced, setSynced] = useState({ id, type });
  if (synced.id !== id || synced.type !== type) {
    setSynced({ id, type });
    setNumberText(null);
    if (type === 'custom') {
      setJSON(JSON.stringify(value, null, 2));
    }
  }

  const schemas = bounds.map((b) => b.schema);
  // a custom value that doesn't parse is explained by its JSON error instead
  // an emptied number field is explained as empty instead
  const refused = jsonError || numberText !== null ? undefined : refusal(bounds, value);
  const errorId = `${id}-refused`;
  // what marks an input whose value is refused
  const invalid = refused
    ? { color: 'failure' as const, 'aria-invalid': true, 'aria-describedby': errorId }
    : { color: jsonError ? ('failure' as const) : undefined };

  const input = () => {
    switch (type) {
      case 'boolean':
        return (
          <ToggleSwitch
            id={id}
            checked={value === true}
            label={value ? 'true' : 'false'}
            // Flowbite names the switch by its own "true" or "false"; the label that points at it names it instead
            aria-labelledby={undefined}
            onChange={onChange}
          />
        );
      case 'number': {
        const { min, max, step } = numberRange(schemas);
        return (
          <TextInput
            id={id}
            type="number"
            min={min}
            max={max}
            step={step ?? 'any'}
            value={numberText ?? (value as number)}
            {...(numberText === null
              ? invalid
              : { color: 'failure' as const, 'aria-invalid': true, 'aria-describedby': `${id}-empty` })}
            onChange={(e) => {
              if (e.target.value === '') {
                setNumberText('');
                onValidityChange?.(false);
                return;
              }
              setNumberText(null);
              onValidityChange?.(true);
              onChange(Number(e.target.value));
            }}
          />
        );
      }
      case 'string': {
        const allowed = allowedValues(schemas);
        if (!allowed) {
          return (
            <TextInput
              id={id}
              type="text"
              value={value as string}
              {...invalid}
              onChange={(e) => onChange(e.target.value)}
            />
          );
        }
        // a value saved before the constraints stays selectable, so the editor never changes it unasked
        const options = allowed.includes(value) ? allowed : [value, ...allowed];
        return (
          <Select id={id} value={value as string} {...invalid} onChange={(e) => onChange(e.target.value)}>
            {options.map((v) => (
              <option key={String(v)} value={String(v)}>
                {String(v)}
              </option>
            ))}
          </Select>
        );
      }
      case 'custom':
        return (
          <>
            <Textarea
              id={id}
              rows={4}
              className="font-mono text-sm"
              value={json}
              {...invalid}
              onChange={(e) => {
                setJSON(e.target.value);
                try {
                  const parsed = JSON.parse(e.target.value) as FlagValue;
                  setJSONError('');
                  onValidityChange?.(true);
                  onChange(parsed);
                } catch (err) {
                  setJSONError((err as Error).message);
                  onValidityChange?.(false);
                }
              }}
            />
            {jsonError && <HelperText color="failure">Invalid JSON: {jsonError}</HelperText>}
          </>
        );
    }
  };

  return (
    <div>
      {input()}
      {numberText !== null && (
        <HelperText id={`${id}-empty`} color="failure">
          Enter a number.
        </HelperText>
      )}
      {refused && (
        <HelperText id={errorId} color="failure">
          Not allowed: {refused}.
        </HelperText>
      )}
    </div>
  );
};
