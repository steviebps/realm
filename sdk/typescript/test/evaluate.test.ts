import { describe, expect, it } from 'vitest';
import { attribute, clauseMatches, copyValue, evaluateChamber, normalizeContext } from '../src/evaluate.js';
import { RealmError } from '../src/transport.js';
import type { Chamber, Clause, EvaluationContext } from '../src/types.js';
import { checkChamber } from '../src/validate.js';

// as a JavaScript caller might pass it, with values that are not strings
const loose = (context: Record<string, unknown>) => context as unknown as EvaluationContext;

describe('evaluateChamber', () => {
  it('leaves out flags of unknown types, and flags written as null', () => {
    const chamber = {
      rules: {
        known: { type: 'string', value: 'served' },
        future: { type: 'futureType', value: { variant: 2 }, targeting: 5 },
        untyped: { value: true },
        deleted: null,
      },
    } as unknown as Chamber;
    expect(evaluateChamber(chamber, { key: 'u1' })).toEqual({ known: { type: 'string', value: 'served' } });
  });

  it.each([
    ['targeting that is not an array', { type: 'boolean', value: false, targeting: 5 }],
    ['clauses that are not an array', { type: 'boolean', value: false, targeting: [{ value: true, clauses: { attribute: 'key' } }] }],
    ['a flag that is not an object', 'x'],
    ['a number too large to read', { type: 'number', value: Infinity }],
  ])('throws a RealmError naming the flag for %s', (_name, flag) => {
    const chamber = { rules: { known: { type: 'string', value: 'served' }, bad: flag } } as unknown as Chamber;
    expect(() => evaluateChamber(chamber, {})).toThrow(new RealmError(`flag "bad": ${checkReason(flag)}`));
  });

  it('reads schedule times as Go does', () => {
    const rule = (schedule: unknown) => ({ type: 'boolean', value: false, targeting: [{ value: true, schedule }] });
    const chamber = {
      rules: {
        // time.Parse with time.RFC3339 allows a one-digit hour and a comma
        loose: rule({ start: '2026-11-04T9:00:00,5Z' }),
        // the widest offset realm can write
        offset: rule({ start: '2026-11-04T09:59:00+23:59' }),
        // Go's zero time is no bound
        open: rule({ start: '2026-11-04T09:00:00Z', end: '0001-01-01T00:00:00Z' }),
        nullStart: rule({ start: null, end: '2026-11-04T09:00:00Z' }),
      },
    } as unknown as Chamber;
    const at = (iso: string) => {
      const flags = evaluateChamber(chamber, {}, undefined, Date.parse(iso));
      return Object.fromEntries(Object.entries(flags).map(([k, f]) => [k, f.value]));
    };
    expect(at('2026-11-03T09:59:59.999Z')).toEqual({ loose: false, offset: false, open: false, nullStart: true });
    expect(at('2026-11-03T10:00:00Z')).toEqual({ loose: false, offset: true, open: false, nullStart: true });
    expect(at('2026-11-04T09:00:00.499Z')).toEqual({ loose: false, offset: true, open: true, nullStart: false });
    expect(at('2026-11-04T09:00:00.500Z')).toEqual({ loose: true, offset: true, open: true, nullStart: false });

    expect(checkReason(rule({ start: '2026-11-04T10:00:00+24:00' }))).toBe(
      'targeting rule #1: schedule time "2026-11-04T10:00:00+24:00" has a time zone offset of 24 hours or more',
    );
  });
});

// checkReason returns why checkChamber refuses a chamber holding flag.
function checkReason(flag: unknown): string {
  try {
    checkChamber({ rules: { f: flag } } as unknown as Chamber);
  } catch (e) {
    return (e as Error).message.replace(/^flag "f": /, '');
  }
  return '';
}

describe('attribute', () => {
  it('reads numbers and booleans as strings, and other values as missing', () => {
    const context = loose({ key: 42, attributes: { n: 7, b: false, o: { x: 1 }, s: 's', nil: null } });
    const defaults = { o: 'default', nil: 'default' };
    expect(['key', 'n', 'b', 'o', 's', 'nil', 'none'].map((name) => attribute(context, defaults, name))).toEqual([
      '42',
      '7',
      'false',
      'default',
      's',
      'default',
      undefined,
    ]);
    expect(attribute(loose({ key: 0 }), undefined, 'key')).toBe('0');
    expect(attribute(loose({ key: {}, attributes: { key: 'k' } }), undefined, 'key')).toBe('k');
  });
});

describe('normalizeContext', () => {
  it('returns a context of strings as it is', () => {
    const context = { key: 'u1', attributes: { tenantId: 't1' } };
    expect(normalizeContext(context)).toBe(context);
  });

  it('turns numbers and booleans into strings and leaves out other values', () => {
    expect(normalizeContext(loose({ key: 42, attributes: { n: 1.5, b: true, o: {}, a: ['x'], nil: null, s: 's' } }))).toEqual({
      key: '42',
      attributes: { n: '1.5', b: 'true', s: 's' },
    });
    expect(normalizeContext(loose({ key: { id: 1 }, attributes: ['x'] }))).toEqual({});
    expect(normalizeContext(null)).toEqual({});
  });
});

describe('copyValue', () => {
  it('copies objects deeply and returns primitives as they are', () => {
    const value = { a: [1, { b: 2 }] };
    const copy = copyValue(value);
    expect(copy).toEqual(value);
    expect(copy).not.toBe(value);
    expect(copy.a[1]).not.toBe(value.a[1]);
    expect(copyValue('s')).toBe('s');
    expect(copyValue(null)).toBeNull();
  });

  it('returns a value it cannot copy as it is', () => {
    const value = { fn: () => 1 };
    expect(copyValue(value)).toBe(value);
  });
});

describe('clauseMatches', () => {
  it.each([[['latest']], [[null]], [[]]])('throws for a semver bound that is not a version, which reads refuse: %j', (values) => {
    for (const op of ['semverGte', 'semverLte']) {
      const clause = { attribute: 'version', op, values } as Clause;
      expect(() => clauseMatches(clause, { attributes: { version: '1.2.3' } })).toThrow(/is not a valid semantic version/);
    }
  });
});
