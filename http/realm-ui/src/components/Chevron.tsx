import { HiChevronDown } from 'react-icons/hi';

/** Marks a button that opens what follows it, turned over while open. */
export const Chevron = ({ open }: { open: boolean }) => (
  <HiChevronDown
    aria-hidden="true"
    className={`mt-1 h-4 w-4 shrink-0 text-slate motion-safe:transition-transform ${open ? 'rotate-180' : ''}`}
  />
);
