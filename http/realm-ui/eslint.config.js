import js from '@eslint/js';
import { defineConfig } from 'eslint/config';
import globals from 'globals';
import tseslint from 'typescript-eslint';
import reactHooks from 'eslint-plugin-react-hooks';
import reactRefresh from 'eslint-plugin-react-refresh';
import prettierRecommended from 'eslint-plugin-prettier/recommended';

// request unwraps the API's envelope and turns each failure into the error
// the UI shows; a request sent another way shows the user neither.
const useRequest = "Send API requests through request (src/api.ts): it reads the response's envelope and errors.";

export default defineConfig(
  { ignores: ['dist'] },
  {
    files: ['src/**/*.{ts,tsx}'],
    extends: [
      js.configs.recommended,
      tseslint.configs.recommendedTypeChecked,
      reactHooks.configs.flat.recommended,
      reactRefresh.configs.vite,
      prettierRecommended,
    ],
    languageOptions: {
      ecmaVersion: 'latest',
      globals: globals.browser,
      parserOptions: {
        projectService: true,
        tsconfigRootDir: import.meta.dirname,
      },
    },
    rules: {
      '@typescript-eslint/no-non-null-assertion': 'error',
      'no-restricted-globals': [
        'error',
        { name: 'fetch', message: useRequest },
        { name: 'XMLHttpRequest', message: useRequest },
      ],
      'no-restricted-properties': [
        'error',
        { object: 'window', property: 'fetch', message: useRequest },
        { object: 'globalThis', property: 'fetch', message: useRequest },
      ],
    },
  },
  {
    files: ['src/api.ts'],
    rules: {
      'no-restricted-globals': 'off',
      'no-restricted-properties': 'off',
    },
  },
  {
    // Tests and their helpers are never hot-reloaded.
    files: ['src/**/*.test.tsx', 'src/test/**'],
    rules: {
      'react-refresh/only-export-components': 'off',
    },
  }
);
