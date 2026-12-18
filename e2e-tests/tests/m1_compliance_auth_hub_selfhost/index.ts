import type { TestRegistry } from '../../src/types.ts';
import { registerTests as registerF01 } from './f01_contracts.test.ts';
import { registerTests as registerF09 } from './f09_builtin_auth_jwks.test.ts';
import { registerTests as registerF10 } from './f10_external_oidc.test.ts';
import { registerTests as registerF11 } from './f11_enterprise_local_auth.test.ts';
import { registerTests as registerF12 } from './f12_official_friends_dms.test.ts';
import { registerTests as registerF13 } from './f13_official_registry_directory.test.ts';
import { registerTests as registerF14 } from './f14_selfhost_lock_quotas.test.ts';
import { registerTests as registerF15 } from './f15_selfhost_grace_license.test.ts';
import { registerTests as registerF35 } from './f35_build_compliance_pwa.test.ts';
import { registerTests as registerT3 } from './t3_pairwise.test.ts';
import { registerTests as registerT4 } from './t4_scenarios.test.ts';

export function registerM1Tests(registry: TestRegistry): void {
  registerF01(registry);
  registerF09(registry);
  registerF10(registry);
  registerF11(registry);
  registerF12(registry);
  registerF13(registry);
  registerF14(registry);
  registerF15(registry);
  registerF35(registry);
  registerT3(registry);
  registerT4(registry);
}
