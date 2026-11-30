/**
 * Returns path rooted, with a trailing slash, and without empty or `.`
 * segments (`a//./b` → `/a/b/`): the form the server reads chamber paths in.
 * `..` segments are kept, for the server to reject. The Go SDK uses the same
 * form (utils.CanonicalPath).
 */
export function canonicalPath(path: string): string {
  const segments = path.split('/').filter((s) => s !== '' && s !== '.');
  return segments.length === 0 ? '/' : `/${segments.join('/')}/`;
}
