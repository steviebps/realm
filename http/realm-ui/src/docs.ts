// The API reference page, docs.html, which the server serves at /v1/docs:
// Scalar's viewer, reading the OpenAPI document the server serves (and the
// wire schema it refers to), so it always describes the server it is on.
//
// The viewer is Scalar's prebuilt browser bundle, emitted as an asset of its
// own (and listed in licenses.md, by its path in node_modules): it is not in
// the package's exports, so it is found by its path.
const viewer = new URL('../node_modules/@scalar/api-reference/dist/browser/standalone.js', import.meta.url);

/** The part of the bundle's global this page uses. */
declare global {
  interface Window {
    Scalar: { createApiReference(selector: string, configuration: object): unknown };
  }
}

const script = document.createElement('script');
script.src = viewer.href;
script.onload = () => {
  window.Scalar.createApiReference('#docs', {
    url: '/v1/openapi.json',
    // requests leave for nowhere but this server (see the page's
    // Content-Security-Policy): no telemetry, AI agent, or MCP integration
    telemetry: false,
    agent: { disabled: true },
    mcp: { disabled: true },
    documentDownloadType: 'json',
    // links to Scalar's hosted services: its toolbar offers to publish the
    // document to Scalar's registry, and the button opens its web client
    showDeveloperTools: 'never',
    hideClientButton: true,
  });
};
document.head.append(script);
