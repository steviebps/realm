import { useState } from 'react';
import {
  Alert,
  Button,
  Checkbox,
  ClipboardWithIconText,
  Drawer,
  DrawerHeader,
  DrawerItems,
  Label,
  Select,
  Spinner,
  TextInput,
} from 'flowbite-react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { accessKeys, invalidateAccess } from '../accessQueries';
import { createKey, listKeys, revokeKey } from '../api';
import { KeyBadges } from './KeyBadges';
import { CreatedKey, KeyAccess } from '../models/response';

type Props = {
  /** Suggested scope for new keys: the chamber being viewed. */
  path: string;
  open: boolean;
  onClose: () => void;
};

/** Lets administrators create and revoke API keys. */
export const KeysDrawer = ({ path, open, onClose }: Props) => {
  const queryClient = useQueryClient();
  const { data: keys, isLoading, error } = useQuery({ queryKey: accessKeys.keys, queryFn: listKeys, enabled: open });
  const [name, setName] = useState('');
  const [access, setAccess] = useState<KeyAccess>('read');
  const [scope, setScope] = useState(path);
  const [labelsCatalog, setLabelsCatalog] = useState(false);
  // evaluate keys are public, so they cannot label the catalog
  const mayLabel = access !== 'evaluate';
  const [delegate, setDelegate] = useState(false);
  // only writes record who they were made for
  const mayDelegate = access === 'write';
  const [attributes, setAttributes] = useState<{ name: string; value: string }[]>([]);
  // only evaluate keys fix context attributes on evaluate requests
  const mayFixAttributes = access === 'evaluate';
  const [created, setCreated] = useState<CreatedKey | null>(null);

  const settled = () => invalidateAccess(queryClient);
  const create = useMutation({
    mutationFn: createKey,
    onSuccess: (result) => {
      setCreated(result);
      setName('');
      setAttributes([]);
    },
    onSettled: settled,
  });
  const revoke = useMutation({
    mutationFn: revokeKey,
    onSettled: settled,
  });

  const close = () => {
    setCreated(null);
    onClose();
  };

  return (
    // Closed, Flowbite's drawer is only moved off-screen: inert keeps the keyboard and screen readers out of it.
    <Drawer
      open={open}
      onClose={close}
      position="right"
      className="w-full max-w-lg"
      aria-label="API keys"
      inert={!open}
    >
      <DrawerHeader title="API keys" />
      <DrawerItems className="flex flex-col gap-5">
        <p className="text-sm text-slate">
          Browsers use an <strong>evaluate</strong> key, which only reveals the values a user receives, so it is safe to
          ship in front-end code. Backend services read flags with a <strong>read</strong> key; automation that changes
          flags needs a <strong>write</strong> key. A key only works for chambers at or beneath its path, and what they
          inherit. A read or write key may also <strong>label catalog values</strong>, whatever its path, so automation
          can name the tenants or locations it creates; it still can&apos;t read the catalog unless its path is{' '}
          <code>/</code>.
        </p>

        {created && (
          <Alert color="success" onDismiss={() => setCreated(null)}>
            <p className="mb-2 font-medium">
              Created “{created.key.name}”. Copy the token now — it won&apos;t be shown again.
            </p>
            <div className="relative">
              <TextInput readOnly value={created.token} className="font-mono" aria-label="New API key token" />
              <ClipboardWithIconText valueToCopy={created.token} />
            </div>
          </Alert>
        )}

        <form
          className="flex flex-col gap-3 rounded border border-line p-3"
          onSubmit={(e) => {
            e.preventDefault();
            const fixed: Record<string, string> = {};
            if (mayFixAttributes) {
              for (const row of attributes) {
                const attrName = row.name.trim();
                if (attrName) fixed[attrName] = row.value;
              }
            }
            create.mutate({
              name: name.trim(),
              access,
              path: scope,
              catalog: mayLabel && labelsCatalog,
              delegate: mayDelegate && delegate,
              ...(Object.keys(fixed).length > 0 ? { attributes: fixed } : {}),
            });
          }}
        >
          <div>
            <Label htmlFor="key-name">Name</Label>
            <TextInput
              id="key-name"
              required
              maxLength={64}
              placeholder="checkout-service (production)"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </div>
          <div className="grid grid-cols-[1fr_2fr] gap-3">
            <div>
              <Label htmlFor="key-access">Access</Label>
              <Select id="key-access" value={access} onChange={(e) => setAccess(e.target.value as KeyAccess)}>
                <option value="evaluate">evaluate</option>
                <option value="read">read</option>
                <option value="write">write</option>
              </Select>
            </div>
            <div>
              <Label htmlFor="key-path">Chamber path</Label>
              <TextInput id="key-path" value={scope} onChange={(e) => setScope(e.target.value)} />
            </div>
          </div>
          {mayLabel && (
            <div className="flex items-center gap-2">
              <Checkbox id="key-catalog" checked={labelsCatalog} onChange={(e) => setLabelsCatalog(e.target.checked)} />
              <Label htmlFor="key-catalog">May label catalog values</Label>
            </div>
          )}
          {mayDelegate && (
            <div className="flex items-start gap-2">
              <Checkbox
                id="key-delegate"
                className="mt-0.5"
                checked={delegate}
                aria-describedby="key-delegate-help"
                onChange={(e) => setDelegate(e.target.checked)}
              />
              <div>
                <Label htmlFor="key-delegate">May name the user it acts for</Label>
                <p id="key-delegate-help" className="text-sm text-slate">
                  For a backend that changes flags for its own users: its writes may send{' '}
                  <code>X-Realm-On-Behalf-Of</code>, and history shows that user beside the key. realm records the name
                  as the key&apos;s claim and doesn&apos;t verify it.
                </p>
              </div>
            </div>
          )}
          {mayFixAttributes && (
            <div className="flex flex-col gap-2">
              <div className="flex items-center justify-between gap-2">
                <div>
                  <span className="text-sm font-medium">Fixed attributes</span>
                  <p className="text-sm text-slate">
                    Merged over every evaluation request; the browser cannot override them.
                  </p>
                </div>
                <Button
                  type="button"
                  size="xs"
                  color="light"
                  onClick={() => setAttributes((rows) => [...rows, { name: '', value: '' }])}
                >
                  Add attribute
                </Button>
              </div>
              {attributes.map((row, idx) => (
                <div key={idx} className="grid grid-cols-[1fr_1fr_auto] items-center gap-2">
                  <TextInput
                    sizing="sm"
                    aria-label={`Attribute name ${idx + 1}`}
                    placeholder="tenantId"
                    value={row.name}
                    onChange={(e) =>
                      setAttributes((rows) => rows.map((r, i) => (i === idx ? { ...r, name: e.target.value } : r)))
                    }
                  />
                  <TextInput
                    sizing="sm"
                    aria-label={`Attribute value ${idx + 1}`}
                    placeholder="t-42"
                    value={row.value}
                    onChange={(e) =>
                      setAttributes((rows) => rows.map((r, i) => (i === idx ? { ...r, value: e.target.value } : r)))
                    }
                  />
                  <Button
                    type="button"
                    size="xs"
                    color="light"
                    aria-label={`Remove attribute ${idx + 1}`}
                    onClick={() => setAttributes((rows) => rows.filter((_, i) => i !== idx))}
                  >
                    Remove
                  </Button>
                </div>
              ))}
            </div>
          )}
          {create.error instanceof Error && <Alert color="failure">{create.error.message}</Alert>}
          <Button type="submit" size="sm" disabled={!name.trim() || create.isPending}>
            Create key
          </Button>
        </form>

        {isLoading && <Spinner aria-label="Loading keys" />}
        {error instanceof Error && <p className="text-red">{error.message}</p>}
        {revoke.error instanceof Error && <Alert color="failure">{revoke.error.message}</Alert>}
        {keys?.length === 0 && <p className="text-slate">No API keys yet.</p>}
        <ul className="flex flex-col gap-2">
          {keys?.map((key) => (
            <li key={key.id} className="flex items-start justify-between gap-2 rounded border border-line p-3">
              <div className="min-w-0 text-sm">
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1 font-medium">
                  <span className="[overflow-wrap:anywhere]">{key.name}</span>
                  <KeyBadges apiKey={key} />
                </div>
                <div className="text-slate">
                  {key.id}, created {new Date(key.createdAt).toLocaleDateString()} by {key.createdBy}
                </div>
              </div>
              <Button
                size="xs"
                color="failure"
                disabled={revoke.isPending}
                onClick={() => {
                  if (window.confirm(`Revoke “${key.name}”? Anything using it will lose access.`)) {
                    revoke.mutate(key.id);
                  }
                }}
              >
                Revoke
              </Button>
            </li>
          ))}
        </ul>
      </DrawerItems>
    </Drawer>
  );
};
