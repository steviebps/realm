// The chambers a visitor sets one flag in. It follows realm's rules for one
// flag; the SDKs receive views the server has already merged, so they have no
// code for the page to run.

/** What the visitor has set. */
export interface Controls {
  /** The flag's value in /prod. */
  readonly on: boolean;
  /** Whether tenant t-42 defines the flag too, as off. */
  readonly override: boolean;
  /** Whether /prod seals the flag. */
  readonly sealed: boolean;
}

/** A chamber, and the value it serves. */
export interface Row {
  readonly path: string;
  readonly on: boolean;
  readonly sealed: boolean;
  /** Whether the value is its own, rather than inherited. */
  readonly own: boolean;
  /** Where the value comes from. */
  readonly why: string;
}

/** The controls the page opens with. */
export const initial: Controls = { on: true, override: true, sealed: false };

/** The chambers under controls, parents first. */
export function chambers({ on, override, sealed }: Controls): [prod: Row, tenant: Row, location: Row, other: Row] {
  const overrides = override && !sealed;
  const below = { on: overrides ? false : on, sealed: false, own: false, why: overrides ? 'from t-42' : 'from /prod' };
  let tenant = below.why;
  if (overrides) tenant = 'defined here, overriding /prod';
  else if (override) tenant = 'sealed by /prod, so its own “off” is not served';
  return [
    { path: '/prod/', on, sealed, own: true, why: sealed ? 'defined here, and sealed' : 'defined here' },
    { path: '/prod/tenants/t-42/', ...below, own: overrides, why: tenant },
    { path: '/prod/tenants/t-42/harbor-street/', ...below },
    { path: '/prod/tenants/t-77/', on, sealed: false, own: false, why: 'from /prod' },
  ];
}
