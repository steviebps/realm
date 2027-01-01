import js from '@eslint/js';
import { defineConfig } from 'eslint/config';
import astro from 'eslint-plugin-astro';
import tseslint from 'typescript-eslint';

export default defineConfig(
  { ignores: ['dist', '.astro', '.wrangler'] },
  {
    files: ['**/*.ts'],
    extends: [js.configs.recommended, tseslint.configs.recommendedTypeChecked],
    languageOptions: { parserOptions: { projectService: true, tsconfigRootDir: import.meta.dirname } },
    rules: { '@typescript-eslint/no-non-null-assertion': 'error' },
  },
  {
    files: ['**/*.astro'],
    extends: [
      js.configs.recommended,
      tseslint.configs.recommended,
      astro.configs['flat/recommended'],
      astro.configs['flat/jsx-a11y-strict'],
    ],
    rules: {
      '@typescript-eslint/no-non-null-assertion': 'error',
      // A panel whose text scrolls and holds nothing to focus takes focus itself, or a keyboard could not scroll it.
      'astro/jsx-a11y/no-noninteractive-tabindex': ['error', { roles: ['tabpanel'] }],
    },
  },
);
