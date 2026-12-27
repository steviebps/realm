import js from '@eslint/js';
import { defineConfig } from 'eslint/config';
import reactHooks from 'eslint-plugin-react-hooks';
import tseslint from 'typescript-eslint';

export default defineConfig(
  { ignores: ['dist'] },
  {
    files: ['{src,test}/**/*.{ts,tsx}'],
    extends: [js.configs.recommended, tseslint.configs.recommendedTypeChecked, reactHooks.configs.flat.recommended],
    languageOptions: { parserOptions: { projectService: true, tsconfigRootDir: import.meta.dirname } },
    rules: { '@typescript-eslint/no-non-null-assertion': 'error' },
  },
  {
    files: ['src/**'],
    rules: {
      'no-restricted-syntax': [
        'error',
        {
          selector:
            "BinaryExpression[left.operator='typeof'][left.argument.type='MemberExpression'][right.value='function']",
          message: 'Do not guard a method its type declares; where a platform may lack it, declare it optional and call it with ?.().',
        },
      ],
    },
  },
  {
    files: ['test/**'],
    rules: {
      'no-restricted-syntax': [
        'error',
        {
          // Only a timer a promise waits for: others may script events on a fake clock.
          selector:
            "NewExpression[callee.name='Promise'] CallExpression:matches([callee.name='setTimeout'], [callee.property.name='setTimeout'])",
          message: 'Do not sleep in a test: wait for what it checks (vi.waitFor, a promise), or advance a fake clock (vi.useFakeTimers).',
        },
      ],
      'no-restricted-imports': [
        'error',
        ...['node:timers/promises', 'timers/promises'].map((name) => ({ name, message: 'Do not sleep in a test.' })),
      ],
    },
  },
);
