// The API reference page, docs.html, which the server serves at /v1/docs:
// Scalar's viewer, reading the OpenAPI document the server serves (and the
// wire schema it refers to), so it always describes the server it is on.
//
// The viewer is Scalar's prebuilt bundle, which docs.html preloads (so it
// downloads beside this module) and Vite emits as one asset of its own,
// listed in licenses.md. Importing the package instead would put the viewer
// and Vue in the vendor chunk the UI loads (see vite.config.ts).
const viewer = document.querySelector<HTMLLinkElement>('link[rel=preload][as=script]')!;

/** The global the bundle defines, as this page uses it. */
type Scalar = { createApiReference(selector: string, configuration: object): unknown };

const script = document.createElement('script');
script.src = viewer.href;
script.onload = () => {
  (window as unknown as { Scalar: Scalar }).Scalar.createApiReference('#docs', {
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
// say so, rather than leave a blank page
script.onerror = () => {
  const link = Object.assign(document.createElement('a'), {
    href: '/v1/openapi.json',
    textContent: 'the OpenAPI document',
  });
  document.getElementById('docs')!.append('The API reference could not be loaded. Read ', link, ' instead.');
};
document.head.append(script);
