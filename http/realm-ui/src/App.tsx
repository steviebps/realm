import { useEffect, useState } from 'react';
import { Alert, Badge, Button, Label, Spinner, TextInput, ThemeProvider } from 'flowbite-react';
import { HiBookOpen, HiKey, HiLogout, HiShieldCheck } from 'react-icons/hi';
import { type QueryClient, QueryClientProvider, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { BrowserRouter as Router, Routes, Route, Link, useLocation, useNavigate } from 'react-router-dom';
import { ThemeInit } from '../.flowbite-react/init';
import { trimPrefix, trimSuffix } from './utils/strings';
import { SideNav } from './components/side-nav';
import { ChamberView } from './components/ChamberView';
import {
  ForbiddenError,
  UNAUTHORIZED_EVENT,
  UnauthorizedError,
  createChamber,
  getActor,
  getMe,
  listChambers,
  setActor,
  signOut,
} from './api';
import { decodePath, encodePath, ensureTrailingSlash } from './utils/path';
import { SessionContext, useSession } from './session';
import { SignIn } from './components/SignIn';
import { KeysDrawer } from './components/KeysDrawer';
import { AccessPage } from './components/AccessPage';
import { RealmMark } from './components/RealmMark';
import { PathLink } from './components/FlagTable';
import { realmTheme } from './theme';
import { newQueryClient } from './queryClient';
import { canEditAt, describeRoles, editorPathsBeneath, roleAt } from './utils/access';
import { ACCESS_PAGE } from './utils/accessLog';

const appQueryClient = newQueryClient();

/** The whole UI. A test gives it a query client of its own (see newQueryClient). */
export const App = ({ queryClient = appQueryClient }: { queryClient?: QueryClient }) => {
  return (
    <ThemeProvider theme={realmTheme}>
      <ThemeInit />
      <QueryClientProvider client={queryClient}>
        <Router basename="/ui">
          <AuthGate>
            <Routes>
              <Route
                path={ACCESS_PAGE}
                element={
                  // the page says why the log failed its checks itself
                  <Shell path="/" banner={false}>
                    <AccessPage />
                  </Shell>
                }
              />
              <Route path="*" element={<Content />} />
            </Routes>
          </AuthGate>
        </Router>
      </QueryClientProvider>
    </ThemeProvider>
  );
};

/** Shows the sign-in screen when the server requires it, otherwise provides the session. */
const AuthGate = ({ children }: { children: React.ReactNode }) => {
  const queryClient = useQueryClient();
  const { data: me, error } = useQuery({ queryKey: ['me'], queryFn: getMe });

  // Any request refused for lack of a session re-checks who is signed in,
  // which shows the sign-in screen once the session has ended.
  useEffect(() => {
    const recheck = () => void queryClient.invalidateQueries({ queryKey: ['me'] });
    window.addEventListener(UNAUTHORIZED_EVENT, recheck);
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, recheck);
  }, [queryClient]);

  if (error instanceof Error) {
    return <Alert color="failure">Could not reach the realm server: {error.message}</Alert>;
  }
  if (!me) {
    return <Spinner aria-label="Loading" size="lg" className="m-8" />;
  }
  if (me.authEnabled && !me.user) {
    return <SignIn providers={me.providers} />;
  }
  return <SessionContext.Provider value={me}>{children}</SessionContext.Provider>;
};

/** The signed-in user, with sign-out and (for admins) API key management. */
const UserMenu = ({ path }: { path: string }) => {
  const queryClient = useQueryClient();
  const me = useSession();
  const [keysOpen, setKeysOpen] = useState(false);
  if (!me.user) return null;
  const { isAdmin } = me;
  // a user's role can differ from chamber to chamber: show the one here
  const role = roleAt(me, path);
  return (
    <div className="flex flex-wrap items-center gap-2">
      <span
        className="text-sm text-gray-700 dark:text-gray-300"
        title={me.user.provider && `Signed in with ${me.user.provider}`}
      >
        {me.user.name || me.user.id}
      </span>
      <Badge
        color={isAdmin ? 'info' : 'gray'}
        title={me.user.paths?.length ? `Your role in this chamber. Your roles: ${describeRoles(me.user)}.` : undefined}
      >
        {role === 'none' ? 'no access' : role}
      </Badge>
      {isAdmin && (
        <>
          <Button size="xs" color="light" onClick={() => setKeysOpen(true)}>
            <HiKey className="mr-1" /> API keys
          </Button>
          <KeysDrawer key={path} path={path} open={keysOpen} onClose={() => setKeysOpen(false)} />
          <Button as={Link} to={ACCESS_PAGE} size="xs" color="light">
            <HiShieldCheck className="mr-1" /> Access
          </Button>
        </>
      )}
      <Button
        size="xs"
        color="light"
        onClick={() => {
          void signOut().then(() => queryClient.invalidateQueries({ queryKey: ['me'] }));
        }}
      >
        <HiLogout className="mr-1" /> Sign out
      </Button>
    </div>
  );
};

/** Lets an editor say who they are when the server has no sign-in; recorded with every change. */
const ActorField = () => {
  const [actor, setActorState] = useState(getActor);
  return (
    <div className="flex items-center gap-2">
      <Label htmlFor="actor" className="whitespace-nowrap">
        Editing as
      </Label>
      <TextInput
        id="actor"
        sizing="sm"
        placeholder="your name or email"
        value={actor}
        onChange={(e) => {
          setActorState(e.target.value);
          setActor(e.target.value);
        }}
      />
    </div>
  );
};

type ShellProps = {
  /** The chamber whose role and keys the user menu shows. */
  path: string;
  /** Whether to tell administrators that the access log failed its checks. */
  banner?: boolean;
  children: React.ReactNode;
};

/** Every page's frame: the header, with who is signed in (their role and menu at path), and the banner below it. */
const Shell = ({ path, banner = true, children }: ShellProps) => {
  const me = useSession();
  return (
    <div className="min-h-screen">
      <header className="border-b border-gray-200 bg-white dark:border-gray-700 dark:bg-gray-800">
        <div className="mx-auto flex w-full max-w-[1280px] flex-wrap items-center justify-between gap-3 px-4 py-3">
          <Link
            to="/"
            className="flex items-center gap-2 rounded-md text-lg font-semibold tracking-tight [font-stretch:92%] focus-visible:outline-2 focus-visible:outline-primary-500"
          >
            <RealmMark className="h-6 w-6 text-primary-700 dark:text-primary-400" />
            realm
          </Link>
          <div className="flex flex-wrap items-center gap-3">
            {/* the server's API reference, outside the app's routes (under
                Vite's dev server too, which proxies /v1 to the server) */}
            <Button size="xs" color="light" href="/v1/docs">
              <HiBookOpen className="mr-1" /> API docs
            </Button>
            {me.authEnabled ? <UserMenu path={path} /> : <ActorField />}
          </div>
        </div>
      </header>
      <div className="mx-auto flex w-full max-w-[1280px] flex-col gap-6 px-4 py-6">
        {banner && <AccessLogBanner />}
        {children}
      </div>
    </div>
  );
};

/** Tells administrators, to whom alone the server reports it, that the access log failed its checks. */
const AccessLogBanner = () => {
  const problem = useSession().accessLogProblem;
  if (!problem) return null;
  return (
    <Alert color="failure">
      <strong>The access log failed its checks:</strong> {problem.message}.{' '}
      <Link to={ACCESS_PAGE} className="font-medium underline">
        Open the Access page
      </Link>
    </Alert>
  );
};

const Content = () => {
  const queryClient = useQueryClient();
  const me = useSession();
  const [chamberName, setChamberName] = useState('');
  const location = useLocation();
  const navigate = useNavigate();
  // The URL holds each chamber name encoded (see SideNav); path is the
  // chamber path itself.
  const pathname = decodePath(location.pathname);
  const path = ensureTrailingSlash(pathname);
  const childPath = (name: string) => path + ensureTrailingSlash(trimPrefix(name.trim(), '/'));

  // A user who may not change this chamber may still be an editor beneath it,
  // and create chambers there.
  const canEdit = canEditAt(me, path);
  const editableBeneath = canEdit ? [] : editorPathsBeneath(me, path);
  const cannotCreate = chamberName.trim() !== '' && !canEditAt(me, childPath(chamberName));

  const { data: children = [], error: listError } = useQuery({
    queryKey: ['list', path],
    queryFn: () => listChambers(path),
  });
  // A caller who may not read this chamber sees why in the chamber's own view, and one whose session ended is sent
  // to sign in; any other failure would otherwise read as a chamber with no children.
  const listFailed =
    listError instanceof Error && !(listError instanceof ForbiddenError) && !(listError instanceof UnauthorizedError);

  const create = useMutation({
    mutationFn: (name: string) => createChamber(childPath(name)),
    onSuccess: (_, name) => {
      setChamberName('');
      void queryClient.invalidateQueries({ queryKey: ['list', path] });
      void navigate(encodePath(trimSuffix(childPath(name), '/')));
    },
  });

  const directories = children.filter((c) => c !== '.');
  const trimmed = trimSuffix(trimPrefix(pathname, '/'), '/');
  const up = trimmed !== '' ? trimmed.split('/') : [];

  return (
    <Shell path={path}>
      <ChamberPath segments={up} />
      <div className="grid grid-cols-1 gap-8 md:grid-cols-12">
        <aside className="flex flex-col gap-6 md:col-span-3">
          {listFailed && (
            <Alert color="failure">
              Could not list the chambers below {path}: {listError.message}
            </Alert>
          )}
          {directories.length > 0 && <SideNav directories={directories} />}
          {(canEdit || editableBeneath.length > 0) && (
            <form
              className="flex flex-col gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                create.mutate(chamberName);
              }}
            >
              <Label htmlFor="chamber" className="text-gray-600 dark:text-gray-400">
                New child chamber
              </Label>
              <div className="flex gap-2">
                <TextInput
                  id="chamber"
                  sizing="sm"
                  required
                  className="min-w-0 flex-1 [&_input]:font-mono"
                  placeholder={canEdit ? 'prod' : editableBeneath[0].path.slice(path.length, -1)}
                  value={chamberName}
                  color={cannotCreate ? 'failure' : undefined}
                  aria-describedby={canEdit ? undefined : 'chamber-hint'}
                  onChange={(e) => setChamberName(e.target.value)}
                />
                <Button type="submit" size="sm" color="light" disabled={create.isPending || cannotCreate}>
                  Create
                </Button>
              </div>
              {!canEdit && (
                <p
                  id="chamber-hint"
                  className={`text-xs ${cannotCreate ? 'text-red-700 dark:text-red-400' : 'text-gray-600 dark:text-gray-400'}`}
                >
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
              {create.error instanceof Error && <Alert color="failure">{create.error.message}</Alert>}
            </form>
          )}
        </aside>
        <main className="md:col-span-9">
          <ChamberView key={path} path={path} />
        </main>
      </div>
    </Shell>
  );
};

/**
 * The page heading: the chamber's path, with each ancestor linked so the
 * inheritance chain reads left to right.
 */
const ChamberPath = ({ segments }: { segments: string[] }) => {
  const slash = <span className="px-0.5 text-gray-400 dark:text-gray-500">/</span>;
  return (
    <nav aria-label="Chamber path">
      <h1 className="flex flex-wrap items-baseline font-mono text-2xl font-medium tracking-tight sm:text-3xl">
        {segments.length === 0 ? (
          <span>/</span>
        ) : (
          <Link to="/" aria-label="All chambers" className="text-gray-400 hover:text-primary-700 dark:text-gray-500">
            /
          </Link>
        )}
        {segments.map((segment, index) => {
          const last = index === segments.length - 1;
          return (
            <span key={index} className="flex items-baseline">
              {index > 0 && slash}
              {last ? (
                <span aria-current="page">{segment}</span>
              ) : (
                <Link
                  to={
                    '/' +
                    segments
                      .slice(0, index + 1)
                      .map(encodeURIComponent)
                      .join('/')
                  }
                  className="text-gray-500 hover:text-primary-700 dark:text-gray-400 dark:hover:text-primary-300"
                >
                  {segment}
                </Link>
              )}
            </span>
          );
        })}
      </h1>
    </nav>
  );
};
