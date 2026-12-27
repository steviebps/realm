import js from '@eslint/js';
import { defineConfig } from 'eslint/config';
import globals from 'globals';
import tseslint from 'typescript-eslint';
import reactHooks from 'eslint-plugin-react-hooks';
import reactRefresh from 'eslint-plugin-react-refresh';
import prettierRecommended from 'eslint-plugin-prettier/recommended';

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
        { name: 'EventSource', message: useRequest },
        { name: 'WebSocket', message: useRequest },
      ],
      'no-restricted-properties': [
        'error',
        { object: 'window', property: 'fetch', message: useRequest },
        { object: 'globalThis', property: 'fetch', message: useRequest },
        { object: 'self', property: 'fetch', message: useRequest },
        { object: 'navigator', property: 'sendBeacon', message: useRequest },
      ],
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
