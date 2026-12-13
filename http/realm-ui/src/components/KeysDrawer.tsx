import { useState } from 'react';
import {
  Alert,
  Badge,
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
import { HiKey, HiTrash } from 'react-icons/hi';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { createKey, listKeys, revokeKey } from '../api';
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
  const { data: keys, isLoading, error } = useQuery({ queryKey: ['keys'], queryFn: listKeys, enabled: open });
  const [name, setName] = useState('');
  const [access, setAccess] = useState<KeyAccess>('read');
  const [scope, setScope] = useState(path);
  const [labelsCatalog, setLabelsCatalog] = useState(false);
  // evaluate keys are public, so they cannot label the catalog
  const mayLabel = access !== 'evaluate';
  const [delegate, setDelegate] = useState(false);
  // only writes record who they were made for
  const mayDelegate = access === 'write';
  const [created, setCreated] = useState<CreatedKey | null>(null);

  // A key change is an entry of the access log. A refused one may be refused because the log failed its checks,
  // which who is signed in reports, for the banner.
  const changed = () => {
    void queryClient.invalidateQueries({ queryKey: ['keys'] });
    void queryClient.invalidateQueries({ queryKey: ['access'] });
  };
  const refused = () => void queryClient.invalidateQueries({ queryKey: ['me'] });
  const create = useMutation({
    mutationFn: createKey,
    onSuccess: (result) => {
      setCreated(result);
      setName('');
      changed();
    },
    onError: refused,
  });
  const revoke = useMutation({
    mutationFn: revokeKey,
    onSuccess: changed,
    onError: refused,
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
      <DrawerHeader title="API keys" titleIcon={HiKey} />
      <DrawerItems className="flex flex-col gap-5">
        <p className="text-sm text-gray-500 dark:text-gray-400">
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
          className="flex flex-col gap-3 rounded-lg border border-gray-200 p-3 dark:border-gray-700"
          onSubmit={(e) => {
            e.preventDefault();
            create.mutate({
              name: name.trim(),
              access,
              path: scope,
              catalog: mayLabel && labelsCatalog,
              delegate: mayDelegate && delegate,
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
                <p id="key-delegate-help" className="text-xs text-gray-500 dark:text-gray-400">
                  For a backend that changes flags for its own users: its writes may send{' '}
                  <code>X-Realm-On-Behalf-Of</code>, and history shows that user beside the key. realm records the name
                  as the key&apos;s claim and doesn&apos;t verify it.
                </p>
              </div>
            </div>
          )}
          {create.error instanceof Error && <Alert color="failure">{create.error.message}</Alert>}
          <Button type="submit" size="sm" disabled={!name.trim() || create.isPending}>
            Create key
          </Button>
        </form>

        {isLoading && <Spinner aria-label="Loading keys" />}
        {error instanceof Error && <p className="text-red-600">{error.message}</p>}
        {revoke.error instanceof Error && <Alert color="failure">{revoke.error.message}</Alert>}
        {keys?.length === 0 && <p className="text-gray-500">No API keys yet.</p>}
        <ul className="flex flex-col gap-2">
          {keys?.map((key) => (
            <li
              key={key.id}
              className="flex items-center justify-between gap-2 rounded-lg border border-gray-200 p-2 dark:border-gray-700"
            >
              <div className="min-w-0 text-sm">
                <div className="flex items-center gap-2 font-medium">
                  <span className="truncate">{key.name}</span>
                  <Badge color={key.access === 'write' ? 'warning' : key.access === 'evaluate' ? 'gray' : 'info'}>
                    {key.access}
                  </Badge>
                  {key.catalog && <Badge color="purple">labels catalog</Badge>}
                  {key.delegate && (
                    <Badge color="purple" title="May name the user it acts for">
                      delegate
                    </Badge>
                  )}
                  <code className="text-xs text-gray-500">{key.path}</code>
                </div>
                <div className="text-gray-500">
                  {key.id} · created {new Date(key.createdAt).toLocaleDateString()} by {key.createdBy}
                </div>
              </div>
              <Button
                size="xs"
                color="red"
                outline
                disabled={revoke.isPending}
                onClick={() => {
                  if (window.confirm(`Revoke “${key.name}”? Anything using it will lose access.`)) {
                    revoke.mutate(key.id);
                  }
                }}
              >
                <HiTrash className="mr-1" /> Revoke
              </Button>
            </li>
          ))}
        </ul>
      </DrawerItems>
    </Drawer>
  );
};
