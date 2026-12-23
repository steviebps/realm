import { useState } from 'react';
import { Alert, Button, Label, TextInput } from 'flowbite-react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useNavigate } from 'react-router-dom';
import { createChamber } from '../api';
import { useSession } from '../session';
import { canEditAt, editorPathsBeneath } from '../utils/access';
import { chamberRoute, ensureTrailingSlash } from '../utils/path';
import { trimPrefix } from '../utils/strings';
import { PathLink } from './ChamberName';

/**
 * Creates a chamber beneath the one at path, and opens it. Nothing for a user who may create none there; one who may
 * edit only some paths beneath is told which.
 */
export const NewChamber = ({ path }: { path: string }) => {
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const me = useSession();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState('');
  const childPath = (child: string) => path + ensureTrailingSlash(trimPrefix(child.trim(), '/'));

  const canEdit = canEditAt(me, path);
  const editableBeneath = canEdit ? [] : editorPathsBeneath(me, path);
  const cannotCreate = name.trim() !== '' && !canEditAt(me, childPath(name));

  const create = useMutation({
    mutationFn: (child: string) => createChamber(childPath(child)),
    onSuccess: (_, child) => {
      void queryClient.invalidateQueries({ queryKey: ['list', path] });
      void navigate(chamberRoute(childPath(child)));
    },
  });

  if (!canEdit && editableBeneath.length === 0) return null;
  if (!open) {
    return (
      <button type="button" className="nav-item text-slate" onClick={() => setOpen(true)}>
        New chamber
      </button>
    );
  }
  return (
    <form
      className="flex flex-col gap-2 px-2 py-1"
      onSubmit={(e) => {
        e.preventDefault();
        create.mutate(name);
      }}
    >
      <div>
        <Label htmlFor="chamber" className="[overflow-wrap:anywhere]">
          New chamber in {path}
        </Label>
        <TextInput
          id="chamber"
          sizing="sm"
          required
          autoFocus
          placeholder={canEdit ? 'prod' : editableBeneath[0].path.slice(path.length, -1)}
          value={name}
          color={cannotCreate ? 'failure' : undefined}
          aria-describedby={canEdit ? undefined : 'chamber-hint'}
          onChange={(e) => setName(e.target.value)}
        />
      </div>
      {!canEdit && (
        <p id="chamber-hint" className={`text-sm ${cannotCreate ? 'text-red' : 'text-slate'}`}>
          You can create chambers only at or beneath{' '}
          {editableBeneath.map((entry, i) => (
            <span key={entry.path}>
              {i > 0 && ', '}
              <PathLink path={entry.path} />
            </span>
          ))}
          .
        </p>
      )}
      <div className="flex gap-2">
        <Button type="submit" size="xs" disabled={create.isPending || cannotCreate}>
          Create
        </Button>
        <Button
          size="xs"
          color="light"
          onClick={() => {
            setOpen(false);
            setName('');
            create.reset();
          }}
        >
          Cancel
        </Button>
      </div>
      {create.error instanceof Error && <Alert color="failure">{create.error.message}</Alert>}
    </form>
  );
};
