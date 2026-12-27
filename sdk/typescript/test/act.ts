import { act } from 'react';

const react = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };

// settled runs update and settles once React has rendered it and run its
// effects, and the updates those make.
export async function settled(update: () => void) {
  const before = react.IS_REACT_ACT_ENVIRONMENT;
  react.IS_REACT_ACT_ENVIRONMENT = true;
  try {
    // a promise, so that act also waits for what update leaves to microtasks
    await act(() => Promise.resolve(update()));
  } finally {
    react.IS_REACT_ACT_ENVIRONMENT = before;
  }
}
