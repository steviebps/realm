import { useState } from 'react';
import { Alert, Button, Label, Select, Spinner, TextInput } from 'flowbite-react';
import { HiTrash } from 'react-icons/hi';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { addGrant, listGrants, removeGrant } from '../api';
import type { ListedGrant, NewGrant } from '../models/response';
import { describeGrant } from '../utils/accessLog';

type Props = {
  /** Whether the server signs its access log, without which it keeps no stored grants; undefined until known. */
  signed?: boolean;
};

/** The grants that give signed-in users their roles: administrators add and remove the stored ones. */
export const GrantsSection = ({ signed }: Props) => {
  const queryClient = useQueryClient();
  const grants = useQuery({ queryKey: ['grants'], queryFn: listGrants });
  // a grant change is an entry of the access log, and one refused may be refused because of it
  const settled = () => {
    void queryClient.invalidateQueries({ queryKey: ['grants'] });
    void queryClient.invalidateQueries({ queryKey: ['access'] });
  };
  const remove = useMutation({ mutationFn: removeGrant, onSettled: settled });

  return (
    <section aria-labelledby="grants-heading" className="flex flex-col gap-3">
      <h2 id="grants-heading" className="text-xl font-medium">
        Grants
      </h2>
      <p className="max-w-3xl text-sm text-gray-600 dark:text-gray-400">
        Who may sign in, and with what role: a user gets, on each chamber, the highest role any grant gives them. The
        config&apos;s grants change only with the config. Administrators add and remove the others here, as editors or
        viewers: the admin role comes only from the config. A change reaches users at their next request, and a group
        grant reaches users already signed in at their next sign-in.
      </p>
      {signed === false && (
        <p className="max-w-3xl rounded-lg border border-yellow-300 bg-yellow-50 p-3 text-sm text-yellow-800 dark:border-yellow-800 dark:bg-gray-800 dark:text-yellow-300">
          Stored grants need a signing key, without which anyone who can write realm&apos;s storage could add one. Set{' '}
          <code>auth.signingKey</code> in the config; until then, only the config grants roles.
        </p>
      )}
      {signed && <AddGrantForm onSettled={settled} />}
      {grants.error instanceof Error && (
        <Alert color="failure">Could not read the grants: {grants.error.message}</Alert>
      )}
      {remove.error instanceof Error && <Alert color="failure">{remove.error.message}</Alert>}
      {grants.isLoading && <Spinner aria-label="Loading the grants" />}
      {grants.data?.length === 0 && <p className="text-gray-500 dark:text-gray-400">No grants yet.</p>}
      {!!grants.data?.length && (
        <div className="overflow-x-auto rounded-lg border border-gray-200 dark:border-gray-700">
          <table aria-label="Grants" className="w-full text-left text-sm">
            <thead className="bg-gray-50 text-xs text-gray-600 uppercase dark:bg-gray-800 dark:text-gray-400">
              <tr>
                <th className="px-3 py-2">Role</th>
                <th className="px-3 py-2">Who, and where</th>
                <th className="px-3 py-2">From</th>
                <th className="px-3 py-2">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-gray-200 dark:divide-gray-700">
              {grants.data.map((grant, i) => (
                <tr key={grant.id ?? `config-${i}`}>
                  <td className="px-3 py-2 align-top">{grant.role}</td>
                  <td className="px-3 py-2 align-top break-words">{describeGrant(grant)}</td>
                  <td className="px-3 py-2 align-top text-gray-600 dark:text-gray-400">{sourceOf(grant)}</td>
                  <td className="px-3 py-2 text-right align-top">
                    {grant.source === 'stored' && grant.id && (
                      <Button
                        size="xs"
                        color="red"
                        outline
                        disabled={remove.isPending}
                        onClick={() => {
                          const described = `the ${grant.role} grant to ${describeGrant(grant)}`;
                          if (window.confirm(`Remove ${described}?`)) remove.mutate(grant.id!);
                        }}
                      >
                        <HiTrash className="mr-1" /> Remove
                      </Button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
};

/** Where a grant comes from: who stored it, and when, or the config. */
const sourceOf = (grant: ListedGrant) =>
  grant.source === 'config'
    ? 'The config'
    : `Added by ${grant.createdBy} on ${new Date(grant.createdAt ?? '').toLocaleDateString()}`;

/** The fields of a grant an admin fills in: each lists values separated by commas. */
const fields = [
  { name: 'emails', label: 'Emails', placeholder: 'dev@example.com' },
  { name: 'domains', label: 'Domains', placeholder: 'example.com' },
  { name: 'githubOrgs', label: 'GitHub organizations', placeholder: 'example-org' },
  { name: 'groups', label: 'Groups', placeholder: 'sso:engineering, github:example-org/platform' },
  { name: 'paths', label: 'Chamber paths', placeholder: 'every chamber when empty' },
] as const;

type Field = (typeof fields)[number]['name'];

const noValues: Record<Field, string> = { emails: '', domains: '', githubOrgs: '', groups: '', paths: '' };

/** The values a field lists, separated by commas or new lines. */
const valuesOf = (text: string) =>
  text
    .split(/[,\n]/)
    .map((v) => v.trim())
    .filter(Boolean);

/** Stores a grant: a role, whom it gives it (one of them at least), and the chambers it gives it on. */
const AddGrantForm = ({ onSettled }: { onSettled: () => void }) => {
  const [role, setRole] = useState<NewGrant['role']>('viewer');
  const [values, setValues] = useState(noValues);
  const add = useMutation({
    mutationFn: addGrant,
    onSuccess: () => setValues(noValues),
    onSettled,
  });
  const grant: NewGrant = { role };
  for (const { name } of fields) {
    const listed = valuesOf(values[name]);
    if (listed.length > 0) grant[name] = listed;
  }
  const namesSomeone = !!(grant.emails ?? grant.domains ?? grant.githubOrgs ?? grant.groups);

  return (
    <form
      aria-label="Add a grant"
      className="flex max-w-3xl flex-col gap-3 rounded-lg border border-gray-200 p-3 dark:border-gray-700"
      onSubmit={(e) => {
        e.preventDefault();
        add.mutate(grant);
      }}
    >
      <div className="grid gap-3 sm:grid-cols-[auto_1fr_1fr]">
        <div>
          <Label htmlFor="grant-role">Role</Label>
          <Select id="grant-role" value={role} onChange={(e) => setRole(e.target.value as NewGrant['role'])}>
            <option value="editor">editor</option>
            <option value="viewer">viewer</option>
          </Select>
        </div>
        {fields.map(({ name, label, placeholder }) => (
          <div key={name}>
            <Label htmlFor={`grant-${name}`}>{label}</Label>
            <TextInput
              id={`grant-${name}`}
              placeholder={placeholder}
              value={values[name]}
              onChange={(e) => setValues({ ...values, [name]: e.target.value })}
            />
          </div>
        ))}
      </div>
      <p className="text-xs text-gray-500 dark:text-gray-400">
        Separate several values with commas. A group is <code>&lt;provider&gt;:&lt;group&gt;</code>, a GitHub team{' '}
        <code>&lt;provider&gt;:&lt;org&gt;/&lt;team&gt;</code>.
      </p>
      {add.error instanceof Error && <Alert color="failure">{add.error.message}</Alert>}
      <div>
        <Button type="submit" size="sm" disabled={!namesSomeone || add.isPending}>
          Add grant
        </Button>
      </div>
    </form>
  );
};
