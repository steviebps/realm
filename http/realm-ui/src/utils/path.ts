import { trimSuffix } from './strings.ts';

export function encodePath(path: string) {
  return path
    ? path
        .split('/')
        .map((segment) => encodeURIComponent(segment))
        .join('/')
    : path;
}

/**
 * Decodes each segment of a URL path (such as location.pathname, which keeps
 * the encoding), leaving a malformed one as it is: the inverse of encodePath.
 */
export function decodePath(path: string) {
  return path
    .split('/')
    .map((segment) => {
      try {
        return decodeURIComponent(segment);
      } catch {
        return segment;
      }
    })
    .join('/');
}

export function ensureTrailingSlash(path: string) {
  return path.endsWith('/') ? path : path + '/';
}

/** The page of the chamber at path, as a route: each name encoded, so one that holds "?" or "#" stays one name. */
export const chamberRoute = (path: string) => encodePath(trimSuffix(path, '/')) || '/';

/**
 * Returns the ancestors of a chamber path, nearest first: "/a/b/c/" →
 * ["/a/b/", "/a/", "/"]; "/" → []. Pure string work: it says nothing about
 * which of them are inherited.
 */
export const ancestorsOf = (path: string): string[] => {
  const segments = path.split('/').filter(Boolean);
  const ancestors: string[] = [];
  for (let n = segments.length - 1; n >= 0; n--) {
    ancestors.push(n === 0 ? '/' : `/${segments.slice(0, n).join('/')}/`);
  }
  return ancestors;
};

/** The last name of path: "eu" for "/prod/eu/"; "/" for the root. */
export const nameOf = (path: string) => path.split('/').filter(Boolean).at(-1) ?? '/';
