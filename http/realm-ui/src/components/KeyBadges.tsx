import { Badge } from 'flowbite-react';
import type { ApiKey } from '../models/response';

/** What an API key may do, and where: its access, what else it may do, and its path. */
export const KeyBadges = ({ apiKey }: { apiKey: ApiKey }) => (
  <>
    <Badge color={apiKey.access === 'write' ? 'warning' : 'gray'}>{apiKey.access}</Badge>
    {apiKey.catalog && <Badge color="gray">labels catalog</Badge>}
    {apiKey.delegate && (
      <Badge color="gray" title="May name the user it acts for">
        delegate
      </Badge>
    )}
    {apiKey.attributes &&
      Object.keys(apiKey.attributes)
        .sort()
        .map((name) => (
          <Badge key={name} color="gray" title="Fixed evaluation attribute">
            {name}={apiKey.attributes?.[name]}
          </Badge>
        ))}
    <code className="text-sm text-slate">{apiKey.path}</code>
  </>
);
