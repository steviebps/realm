import { createTheme } from 'flowbite-react';

const field = 'border-rim bg-cloth text-ink placeholder:text-slate focus:border-ink focus:ring-0';
const refusedField = 'border-red bg-cloth text-ink placeholder:text-slate focus:border-red focus:ring-0';
const fieldColors = { gray: field, failure: refusedField };
const fieldSizes = { sm: 'h-9 px-2.5 py-1.5 text-base sm:text-sm', md: 'h-10 px-2.5 py-2 text-base sm:text-sm' };

/**
 * Flowbite overrides that give realm its look; merged into the defaults, except the parts {@link realmApplyTheme}
 * replaces. Colors are the palette in index.css, which has its own dark values, so nothing here needs a dark variant.
 */
export const realmTheme = createTheme({
  button: {
    base: 'cursor-pointer rounded font-semibold focus:ring-0',
    size: { xs: 'h-8 text-sm', sm: 'h-9', md: 'h-10' },
    color: {
      default: 'border border-ink bg-ink text-on-ink hover:opacity-85',
      light: 'border border-rim bg-cloth text-ink hover:border-ink',
      failure: 'border border-red bg-cloth text-red hover:bg-red hover:text-cloth',
    },
  },
  badge: {
    root: {
      base: 'font-medium',
      color: {
        gray: 'border border-line bg-fog text-ink',
        warning: 'border border-yellow bg-yellow text-[#16213a]',
        failure: 'border border-red bg-cloth text-red',
      },
    },
    icon: { off: 'rounded-sm px-1.5 py-0' },
  },
  alert: {
    base: 'border bg-cloth px-4 py-3 text-ink',
    rounded: 'rounded',
    color: { failure: 'border-red', warning: 'border-yellow', success: 'border-ink' },
    closeButton: { color: { success: 'bg-transparent text-slate hover:text-ink' } },
  },
  textInput: {
    field: {
      input: {
        colors: fieldColors,
        sizes: fieldSizes,
        withAddon: { off: 'rounded' },
      },
    },
  },
  select: {
    field: {
      select: {
        colors: fieldColors,
        sizes: { sm: `${fieldSizes.sm} pr-9`, md: `${fieldSizes.md} pr-9` },
        withAddon: { off: 'rounded' },
      },
    },
  },
  textarea: { base: 'rounded text-base sm:text-sm', colors: fieldColors },
  checkbox: {
    base: 'h-4 w-4 shrink-0 appearance-none rounded-sm border border-rim bg-cloth bg-[length:0.55em_0.55em] bg-center bg-no-repeat checked:border-transparent checked:bg-blue checked:bg-check-icon',
  },
  toggleSwitch: { toggle: { checked: { off: 'bg-rim after:border-transparent' } } },
  label: { root: { base: 'mb-1 inline-block font-semibold', colors: { default: 'text-ink' } } },
  helperText: { root: { base: 'mt-1', colors: { gray: 'text-slate', failure: 'text-red' } } },
  dropdown: {
    floating: {
      base: 'rounded shadow-lg',
      item: {
        base: 'flex w-full cursor-pointer items-center px-4 py-2 text-left text-sm font-medium text-ink hover:bg-fog focus:bg-fog',
      },
      style: { auto: 'border border-rim bg-cloth text-ink' },
    },
  },
  modal: {
    root: { show: { on: 'flex bg-[#0a1226]/50' } },
    content: { inner: 'relative flex max-h-[90dvh] flex-col rounded-md bg-cloth shadow-xl' },
    header: {
      base: 'items-center rounded-t-md border-line px-6 py-4',
      title: 'text-xl font-semibold text-ink',
    },
    footer: { base: 'justify-end rounded-b-md border-t border-line px-6 py-3' },
  },
  drawer: {
    root: { base: 'bg-cloth px-6 py-5 shadow-xl', backdrop: 'fixed inset-0 z-30 bg-[#0a1226]/50' },
    header: {
      inner: {
        titleIcon: 'hidden',
        titleText: 'mb-4 inline-flex items-center text-xl font-semibold text-ink',
        closeButton: 'text-slate hover:bg-fog',
      },
    },
  },
});

/** The parts of {@link realmTheme} that replace Flowbite's classes, whose dark variants would otherwise remain. */
export const realmApplyTheme = {
  button: { color: 'replace' },
  badge: { root: { color: 'replace' } },
  alert: { color: 'replace', closeButton: { color: 'replace' } },
  textInput: { field: { input: { colors: 'replace', sizes: 'replace' } } },
  select: { field: { select: { colors: 'replace', sizes: 'replace' } } },
  textarea: { colors: 'replace' },
  checkbox: { base: 'replace' },
  toggleSwitch: { toggle: { checked: { off: 'replace' } } },
  label: { root: { colors: 'replace' } },
  helperText: { root: { colors: 'replace' } },
  dropdown: { floating: { item: { base: 'replace' }, style: { auto: 'replace' } } },
  modal: {
    root: { show: { on: 'replace' } },
    content: { inner: 'replace' },
    header: { title: 'replace' },
  },
  drawer: { root: { backdrop: 'replace' }, header: { inner: { titleText: 'replace' } } },
} as const;

/** Lays a Modal out as a panel down the right side of the window, its full height. */
export const sidePanelTheme = createTheme({
  root: { sizes: { panel: 'max-w-[760px]' } },
  content: {
    base: 'h-dvh p-0 md:h-dvh',
    // Replaces the inner classes above (see realmApplyTheme), so it is complete.
    inner: 'relative flex h-dvh max-h-dvh flex-col bg-cloth shadow-xl',
  },
  header: { base: 'rounded-none' },
  footer: { base: 'rounded-none' },
});
