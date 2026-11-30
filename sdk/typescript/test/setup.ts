// Runs before every test file (see vitest.config.ts).
import { limits } from '../src/transport.js';

// The clients raise a polling interval under a second to a second, as the Go
// SDK does; tests poll every few milliseconds to run quickly.
limits.minPollingInterval = 1;
