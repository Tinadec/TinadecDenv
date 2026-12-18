import type { TestRegistry } from '../../src/types.ts';
import { registerTests as registerF23 } from './f23_scm_sync.test.ts';
import { registerTests as registerF24 } from './f24_rtc_sfu.test.ts';
import { registerTests as registerF25 } from './f25_notify_email.test.ts';
import { registerTests as registerF26 } from './f26_connectors.test.ts';
import { registerTests as registerT3 } from './t3_pairwise.test.ts';
import { registerTests as registerT4 } from './t4_scenarios.test.ts';

export function registerM3Tests(registry: TestRegistry): void {
  registerF23(registry);
  registerF24(registry);
  registerF25(registry);
  registerF26(registry);
  registerT3(registry);
  registerT4(registry);
}
