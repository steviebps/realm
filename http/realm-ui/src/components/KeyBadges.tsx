import { Badge } from 'flowbite-react';
import type { ApiKey } from '../models/response';

/** What an API key may do, and where: its access, what else it may do, and its path. */
export const KeyBadges = ({ apiKey }: { apiKey: ApiKey }) => (
  <>
    <Badge color={apiKey.access === 'write' ? 'warning' : apiKey.access === 'evaluate' ? 'gray' : 'info'}>
      {apiKey.access}
    </Badge>
    {apiKey.catalog && <Badge color="purple">labels catalog</Badge>}
    {apiKey.delegate && (
      <Badge color="purple" title="May name the user it acts for">
        delegate
      </Badge>
    )}
    <code className="text-xs text-gray-500">{apiKey.path}</code>
  </>
);
