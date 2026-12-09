// The names the docs' TypeScript snippets use without defining them, so each
// snippet typechecks on its own (see ../snippets.test.ts): what the reader's
// own code would define, what an earlier snippet on the page defined, and
// what an earlier snippet imported. A snippet that defines or imports one of
// these names itself uses its own. Kept out of tsconfig.json, so the tests
// never see these globals.

/// <reference types="react" />

// Imported by an earlier snippet
type ServerClient = import('@steviebps/realm-sdk').ServerClient;
declare const ServerClient: typeof import('@steviebps/realm-sdk').ServerClient;
type BrowserClient = import('@steviebps/realm-sdk').BrowserClient;
declare const BrowserClient: typeof import('@steviebps/realm-sdk').BrowserClient;
type EvaluationContext = import('@steviebps/realm-sdk').EvaluationContext;
type InitialState = import('@steviebps/realm-sdk').InitialState;
declare const browserVisitorId: typeof import('@steviebps/realm-sdk').browserVisitorId;
declare const RealmProvider: typeof import('@steviebps/realm-sdk/react').RealmProvider;
type ReactNode = React.ReactNode;
declare const useState: typeof React.useState;

// Defined by an earlier snippet
declare const realm: ServerClient;
declare const flags: BrowserClient;
declare const context: EvaluationContext;
declare function createFlags(initialState?: InitialState): BrowserClient;
declare function contextFor(user: User | undefined, visitorId: string): EvaluationContext;
declare function App(props: { flags: BrowserClient }): React.JSX.Element;
declare function Flags(props: { initialState: InitialState; children: ReactNode }): React.JSX.Element;
declare function Checkout(): React.JSX.Element;

// The reader's own code
interface User {
  id: string;
  tenantId: string;
}
declare const user: User;
declare const otherUser: User;
declare const currentUser: User | undefined;
declare const userId: string;
declare const otherUserId: string;
declare const tenantId: string;
declare const locationId: string;
declare const device: { id: string; location: string };
declare const address: string;
declare const token: string;
declare const span: import('@opentelemetry/api').Span;
declare function render(): void;
declare function NewCheckout(): React.JSX.Element;
declare function LegacyCheckout(): React.JSX.Element;
declare function Spinner(): React.JSX.Element;

// A web framework's app, such as Express's: only what the snippets call, so
// a snippet's use of the framework itself is not checked
declare const app: {
  get(path: string, handler: (req: AppRequest, res: AppResponse) => void): void;
};
interface AppRequest {
  user: User;
  headers: { cookie?: string };
}
interface AppResponse {
  append(field: string, value: string): void;
  send(body: string): void;
}
