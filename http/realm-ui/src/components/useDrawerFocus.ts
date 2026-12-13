import { useEffect, useRef } from 'react';

/**
 * Moves focus into a drawer as it opens, and gives it back to what had it (the button that opened the drawer) as it
 * closes, as a dialog should: Flowbite's Drawer does neither. Pass the returned ref to the Drawer. Focus the user
 * has since moved out of the drawer (into a dialog the drawer opened, say) stays where it is.
 */
export const useDrawerFocus = (open: boolean) => {
  const drawer = useRef<HTMLDivElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  useEffect(() => {
    if (open) {
      opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      drawer.current?.focus();
      return;
    }
    const focused = document.activeElement;
    // closed, the drawer is inert, which blurs what had focus in it (to the body)
    if (opener.current && (focused === document.body || drawer.current?.contains(focused))) {
      opener.current.focus();
    }
    opener.current = null;
  }, [open]);
  return drawer;
};
