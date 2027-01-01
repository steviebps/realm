/** Reading the same flag in one language. */
export interface Sample {
  readonly label: string;
  readonly before: string;
  /** The line that reads the flag, which the page marks. */
  readonly read: string;
  readonly after?: string;
}

/** The samples, in the order of their tabs. */
export const samples: readonly Sample[] = [
  {
    label: 'Go',
    before: `flags, err := realm.NewRealm(
    realm.WithHttpClient(c),
    realm.WithPath("/prod/checkout/"),
)
// …
err = flags.Start()

user := realm.EvaluationContext{
    Key:        "user-1",
    Attributes: map[string]string{"plan": "beta"},
}
ctx = flags.NewContextWithEvaluation(ctx, user)

// false is the fallback
`,
    read: 'on, _ := flags.Bool(ctx, "new-checkout", false)',
  },
  {
    label: 'Node',
    before: `import { ServerClient } from '@steviebps/realm-sdk';

const flags = new ServerClient({
  address: 'https://realm.example.com',
  path: '/prod/checkout/',
});
await flags.start().catch(console.error); // it retries

const user = { key: 'user-1', attributes: { plan: 'beta' } };

// false is the fallback
`,
    read: `const on = flags.bool('new-checkout', user, false);`,
  },
  {
    label: 'React',
    before: `import { useBoolFlag } from '@steviebps/realm-sdk/react';

function Checkout() {
  // Renders again when the flag changes on the server
  `,
    read: `const on = useBoolFlag('new-checkout', false);`,
    after: `

  return on ? <NewCheckout /> : <LegacyCheckout />;
}`,
  },
  {
    label: 'HTTP',
    before: `# Any other language can ask the server
`,
    read: 'curl -X POST https://realm.example.com/v1/evaluate/prod/checkout/ \\',
    after: `
  -H 'Content-Type: application/json' \\
  -d '{"key": "user-1", "attributes": {"plan": "beta"}}'`,
  },
];
