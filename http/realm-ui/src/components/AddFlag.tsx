import { useState } from 'react';
import { Button, Label, Select, TextInput } from 'flowbite-react';
import type { FlagType } from '../models/response';
import type { AddCheck } from '../utils/chamberSession';
import { Name } from './ChamberName';

type Props = {
  /** Says whether a flag of the name typed may be added. */
  check: (typed: string) => AddCheck;
  /** Called with the name and type of the flag to define. */
  onContinue: (name: string, type: FlagType) => void;
  onCancel: () => void;
};

/** Asks for a new flag's name and type, before the editor defines the rest. */
export const AddFlag = ({ check, onContinue, onCancel }: Props) => {
  const [typed, setTyped] = useState('');
  const [type, setType] = useState<FlagType>('boolean');
  const { name, inherited, sealedBy, exists, allowed } = check(typed);
  const hint = exists ? (
    <>
      <Name>{name}</Name> is already defined here.
    </>
  ) : sealedBy !== undefined ? (
    <>
      <Name>{name}</Name> is sealed by <Name>{sealedBy}</Name>, so chambers below it can&rsquo;t define it.
    </>
  ) : inherited ? (
    <>
      <Name>{name}</Name> is inherited from <Name>{inherited.source}</Name> ({inherited.flag.type}). Adding it here
      overrides that definition.
    </>
  ) : null;
  const refused = exists || sealedBy !== undefined;
  return (
    <form
      aria-label="Add a flag"
      className="grid grid-cols-1 items-start gap-3 rounded bg-fog p-4 sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)_auto]"
      onSubmit={(e) => {
        e.preventDefault();
        if (allowed) onContinue(name, type);
      }}
    >
      <div>
        <Label htmlFor="new-flag">Name</Label>
        <TextInput
          id="new-flag"
          sizing="sm"
          autoFocus
          placeholder="checkout.newFlow"
          value={typed}
          color={refused ? 'failure' : undefined}
          aria-invalid={refused || undefined}
          aria-describedby={hint ? 'new-flag-hint' : undefined}
          onChange={(e) => setTyped(e.target.value)}
        />
        {hint && (
          <p id="new-flag-hint" className={`mt-1 text-sm ${refused ? 'text-red' : 'text-slate'}`}>
            {hint}
          </p>
        )}
      </div>
      <div>
        <Label htmlFor="new-flag-type">Type</Label>
        <Select id="new-flag-type" sizing="sm" value={type} onChange={(e) => setType(e.target.value as FlagType)}>
          <option value="boolean">boolean</option>
          <option value="string">string</option>
          <option value="number">number</option>
          <option value="custom">custom (JSON)</option>
        </Select>
      </div>
      {/* level with the fields, below their labels */}
      <div className="flex gap-2 sm:pt-[26px]">
        <Button type="submit" size="sm" disabled={!allowed}>
          Continue
        </Button>
        <Button size="sm" color="light" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
};
