// Path templates, which pick a chamber of a subtree for each evaluation
// context (see docs/design/subtree.md). The Go SDK resolves them the same
// way; sdk/conformance/subtree.json holds the cases both run.

import { attribute } from './evaluate.js';
import type { EvaluationContext } from './types.js';

/** A segment of a path template after its root: literal text, or a placeholder for an attribute. */
type Segment = { literal: string } | { attribute: string };

/** A parsed path template, such as `/prod/tenants/{tenantId}/{locationId}/`. */
export interface PathTemplate {
  /**
   * The literal prefix up to the first placeholder, such as `/prod/tenants/`:
   * the subtree to read. Like every chamber path, it starts and ends with `/`.
   */
  readonly root: string;
  // The segments from the first placeholder on.
  readonly segments: readonly Segment[];
}

const placeholder = /^\{([A-Za-z0-9_.-]+)\}$/;

/**
 * Parses template, adding a missing trailing `/`. It throws a TypeError for
 * an invalid template: one that does not start with `/`, or that has an
 * empty segment (`//`), a segment that is `.` or `..`, a brace outside a
 * placeholder (`x{a}`), or a placeholder whose name is empty or uses other
 * characters than `A-Z a-z 0-9 _ - .`.
 */
export function parseTemplate(template: string): PathTemplate {
  const invalid = (why: string) => new TypeError(`invalid path template ${JSON.stringify(template)}: ${why}`);
  if (typeof template !== 'string' || !template.startsWith('/')) throw invalid('it must start with "/"');
  const t = template.endsWith('/') ? template : template + '/';
  const parts = t === '/' ? [] : t.slice(1, -1).split('/');
  let root = '/';
  const segments: Segment[] = [];
  for (const part of parts) {
    let segment: Segment;
    const attribute = placeholder.exec(part)?.[1];
    if (attribute !== undefined) {
      segment = { attribute };
    } else if (part === '') {
      throw invalid('it has an empty segment');
    } else if (part.includes('{') || part.includes('}')) {
      throw invalid(`${JSON.stringify(part)} is neither literal text nor a placeholder such as "{tenantId}"`);
    } else if (part === '.' || part === '..') {
      throw invalid(`it has a ${JSON.stringify(part)} segment`);
    } else {
      segment = { literal: part };
    }
    if (segments.length === 0 && 'literal' in segment) root += `${segment.literal}/`;
    else segments.push(segment);
  }
  return { root, segments };
}

/**
 * Returns the view of the chamber template picks for context, and its path:
 * the deepest candidate that get returns a view for, or undefined when it
 * returns none. Like the Go SDK's pathTemplate.resolve, it looks each
 * candidate up once.
 * The candidates are the root and, segment by segment, the path built so
 * far; a placeholder is filled with the attribute of its name, looked up as
 * targeting clauses look it up (context over defaults; `key` is the
 * context's key). Resolution stops at a placeholder whose value is missing
 * or empty, contains `/` or `..`, or is `.`.
 */
export function resolve<V>(
  template: PathTemplate,
  get: (path: string) => V | undefined,
  context: EvaluationContext,
  defaults?: Record<string, string>,
): { path: string; view: V } | undefined {
  let path = template.root;
  let view = get(path);
  let found = view === undefined ? undefined : { path, view };
  for (const segment of template.segments) {
    let part: string;
    if ('literal' in segment) {
      part = segment.literal;
    } else {
      const value = attribute(context, defaults, segment.attribute);
      if (!value || value.includes('/') || value === '.' || value.includes('..')) break;
      part = value;
    }
    path += `${part}/`;
    view = get(path);
    if (view !== undefined) found = { path, view };
  }
  return found;
}
