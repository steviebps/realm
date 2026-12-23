import { useEffect, useState } from 'react';
import { Alert, Button, Label, Spinner, TextInput } from 'flowbite-react';
import { type QueryClient, QueryClientProvider, useQuery, useQueryClient } from '@tanstack/react-query';
import { BrowserRouter as Router, Routes, Route, Link, useLocation } from 'react-router-dom';
import { ThemeInit } from '../.flowbite-react/init';
import { ChamberTree } from './components/ChamberTree';
import { ChamberView } from './components/ChamberView';
import { UNAUTHORIZED_EVENT, getActor, getMe, setActor, signOut } from './api';
import { ancestorsOf, chamberRoute, decodePath, ensureTrailingSlash, nameOf } from './utils/path';
import { SessionContext, useSession } from './session';
import { SignIn } from './components/SignIn';
import { KeysDrawer } from './components/KeysDrawer';
import { AccessPage } from './components/AccessPage';
import { NewChamber } from './components/NewChamber';
import { RealmMark } from './components/RealmMark';
import { RealmTheme } from './components/RealmTheme';
import { trimSuffix } from './utils/strings';
import { newQueryClient } from './queryClient';
import { describeRoles, roleAt } from './utils/access';
import { ACCESS_PAGE } from './utils/accessLog';

const appQueryClient = newQueryClient();

/** The whole UI. A test gives it a query client of its own (see newQueryClient). */
export const App = ({ queryClient = appQueryClient }: { queryClient?: QueryClient }) => {
  return (
    <RealmTheme>
      <ThemeInit />
      <QueryClientProvider client={queryClient}>
        <Router basename="/ui">
          <AuthGate>
            <Routes>
              <Route
                path={ACCESS_PAGE}
                element={
                  <Shell path="/">
                    <AccessPage />
                  </Shell>
                }
              />
              <Route path="*" element={<ChamberPage />} />
            </Routes>
          </AuthGate>
        </Router>
      </QueryClientProvider>
    </RealmTheme>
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

/** The links and controls of the whole server, and who is using it: below the chambers, on every page. */
const ServerMenu = ({ path }: { path: string }) => {
  const me = useSession();
  const { pathname } = useLocation();
  const [keysOpen, setKeysOpen] = useState(false);
  const administers = me.user !== null && me.isAdmin;
  return (
    <div className="flex flex-col gap-0.5">
      {administers && (
        <>
          <Link
            to={ACCESS_PAGE}
            aria-current={trimSuffix(pathname, '/') === ACCESS_PAGE ? 'page' : undefined}
            className="nav-item text-slate"
          >
            Access
          </Link>
          <button type="button" className="nav-item text-slate" onClick={() => setKeysOpen(true)}>
            API keys
          </button>
          <KeysDrawer key={path} path={path} open={keysOpen} onClose={() => setKeysOpen(false)} />
        </>
      )}
      {/* the server's API reference, outside the app's routes (under
          Vite's dev server too, which proxies /v1 to the server) */}
      <a href="/v1/docs" className="nav-item text-slate">
        API docs
      </a>
      <div className="mx-2 mt-3 border-t border-line pt-3">
        {me.authEnabled ? <SignedInUser path={path} /> : <ActorField />}
      </div>
    </div>
  );
};

/** Who is signed in, their role in the chamber at path, and sign-out. */
const SignedInUser = ({ path }: { path: string }) => {
  const queryClient = useQueryClient();
  const me = useSession();
  if (!me.user) return null;
  const role = roleAt(me, path);
  return (
    <div className="flex items-end justify-between gap-3">
      <div className="min-w-0">
        <div className="truncate font-semibold" title={me.user.provider && `Signed in with ${me.user.provider}`}>
          {me.user.name || me.user.id}
        </div>
        <div
          className="w-fit text-sm text-slate first-letter:uppercase"
          title={
            me.user.paths?.length ? `Your role in this chamber. Your roles: ${describeRoles(me.user)}.` : undefined
          }
        >
          {role === 'none' ? 'no access' : role}
        </div>
      </div>
      <button
        type="button"
        className="link shrink-0 text-sm"
        onClick={() => {
          void signOut().then(() => queryClient.invalidateQueries({ queryKey: ['me'] }));
        }}
      >
        Sign out
      </button>
    </div>
  );
};

/** Lets an editor say who they are when the server has no sign-in; recorded with every change. */
const ActorField = () => {
  const [actor, setActorState] = useState(getActor);
  return (
    <div>
      <Label htmlFor="actor">Editing as</Label>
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
  /** The chamber the tree is opened to, whose role and keys the menu shows. */
  path: string;
  /** Whether the page is that chamber's. */
  chamberPage?: boolean;
  children: React.ReactNode;
};

/** Every page's frame: the chambers and the server's menu down the side, and the page, with the banner above a chamber's. */
const Shell = ({ path, chamberPage = false, children }: ShellProps) => {
  const { pathname } = useLocation();
  // The page whose menu is open on a small screen, where it is closed at first: opening another page closes it.
  const [menuAt, setMenuAt] = useState<string | null>(null);
  const menuOpen = menuAt === pathname;
  return (
    <div className="md:grid md:min-h-dvh md:grid-cols-[248px_minmax(0,1fr)]">
      <header className="flex flex-col gap-5 bg-fog px-4 py-3 md:sticky md:top-0 md:z-10 md:h-dvh md:px-3 md:py-5">
        <div className="flex items-center justify-between">
          <Link to="/" className="flex items-center gap-2 rounded text-xl font-bold md:px-2">
            <RealmMark className="h-6 w-6" />
            realm
          </Link>
          <Button
            size="sm"
            color="light"
            className="md:hidden"
            aria-expanded={menuOpen}
            aria-controls="menu"
            onClick={() => setMenuAt(menuOpen ? null : pathname)}
          >
            Chambers
          </Button>
        </div>
        <div id="menu" className={`${menuOpen ? 'flex' : 'hidden'} min-h-0 flex-1 flex-col gap-5 md:flex`}>
          <div className="min-h-0 flex-1 md:overflow-y-auto">
            <ChamberTree path={path} current={chamberPage}>
              {chamberPage && <NewChamber key={path} path={path} />}
            </ChamberTree>
          </div>
          <ServerMenu path={path} />
        </div>
      </header>
      <main className="flex w-full max-w-[1240px] min-w-0 flex-col gap-6 px-4 pt-6 pb-14 md:px-10 md:pt-8">
        {/* the Access page says why the log failed its checks itself */}
        {chamberPage && <AccessLogBanner />}
        {children}
      </main>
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
      <Link to={ACCESS_PAGE} className="link font-medium">
        Open the Access page
      </Link>
    </Alert>
  );
};

/** The page of the chamber the URL names. */
const ChamberPage = () => {
  // The URL holds each chamber name encoded (see chamberRoute); path is the chamber path itself.
  const path = ensureTrailingSlash(decodePath(useLocation().pathname));
  return (
    <Shell path={path} chamberPage>
      <div className="flex flex-col gap-1.5">
        <ChamberPath path={path} />
        <ChamberView key={path} path={path} />
      </div>
    </Shell>
  );
};

/**
 * The page heading: the chamber's path, with each ancestor linked so the
 * inheritance chain reads left to right.
 */
const ChamberPath = ({ path }: { path: string }) => {
  const [, ...named] = [...ancestorsOf(path).reverse(), path];
  const parent = 'rounded font-normal text-slate hover:text-ink hover:underline';
  return (
    <nav aria-label="Chamber path">
      <h1 className="page-title flex flex-wrap items-baseline">
        {named.length === 0 ? (
          <span aria-current="page">/</span>
        ) : (
          <Link to="/" aria-label="All chambers" className={`${parent} pr-1`}>
            /
          </Link>
        )}
        {named.map((at, i) => (
          <span key={at} className="flex min-w-0 items-baseline">
            {i > 0 && <span className="px-1.5 font-light text-slate">/</span>}
            {at === path ? (
              <span aria-current="page" className="[overflow-wrap:anywhere]">
                {nameOf(at)}
              </span>
            ) : (
              <Link to={chamberRoute(at)} className={parent}>
                {nameOf(at)}
              </Link>
            )}
          </span>
        ))}
      </h1>
    </nav>
  );
};
