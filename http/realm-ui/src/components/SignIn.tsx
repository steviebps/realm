import { Button } from 'flowbite-react';
import { FaGithub } from 'react-icons/fa';
import { signInURL } from '../api';
import { Provider } from '../models/response';
import { RealmMark } from './RealmMark';

/** Shown instead of the app when the server requires sign-in and nobody is signed in. */
export const SignIn = ({ providers }: { providers: Provider[] }) => (
  <div className="flex min-h-dvh items-center justify-center bg-fog px-4">
    <main className="flex w-full max-w-sm flex-col gap-6 rounded-md bg-cloth p-8">
      <div className="flex flex-col gap-2">
        <RealmMark className="-ml-1 h-10 w-10" />
        <h1 className="text-2xl font-semibold">Sign in to realm</h1>
        <p className="text-slate">
          {providers.length > 0
            ? 'Use your work account to view and change flags.'
            : 'Sign-in is not configured on this server. Use the API with an API key instead.'}
        </p>
      </div>
      {providers.length > 0 && (
        <div className="flex flex-col gap-2">
          {providers.map((p) => (
            <Button key={p.name} href={signInURL(p.name)}>
              {p.type === 'github' && <FaGithub aria-hidden="true" className="mr-2 h-4 w-4" />}
              Continue with {p.displayName}
            </Button>
          ))}
        </div>
      )}
    </main>
  </div>
);
