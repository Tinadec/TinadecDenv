export type ExecutionMode = 'mock' | 'live';
export type TestTier = 1 | 2 | 3 | 4;
export type CapabilityFlag =
  | 'official'
  | 'selfhost'
  | 'postgres'
  | 'daemon'
  | 'core'
  | 'playwright'
  | 'build_artifacts'
  | 'rtc'
  | 'mock_only';

export interface E2EConfig {
  mode: ExecutionMode;
  repoRoot: string;
  officeRoot: string;
  tinadecUiRoot: string;
  officialBin?: string;
  officialUrl?: string;
  selfhostBin?: string;
  selfhostUrl?: string;
  daemonBin?: string;
  daemonUrl: string;
  daemonToken?: string;
  coreUrl: string;
  coreBin: string;
  electronBin?: string;
  pwaUrl?: string;
  pgDsn?: string;
  pgWslDistro: string;
  pgWslPort: number;
  playwrightChannel: string;
  playwrightExecutable?: string;
  licensePrivkeyPem?: string;
  licensePubkeyHex?: string;
  mockPortBase: number;
  allowMissingLive: boolean;
  tempRoot: string;
}

export interface MockHubController {
  startMockOfficialHub(opts?: {
    oidcProvider?: {
      name?: string;
      issuer: string;
      authorizeUrl: string;
      tokenUrl: string;
      jwksUrl: string;
      clientId?: string;
      publicKeyPem: string;
    };
  }): Promise<import('./helpers/mocks.ts').MockOfficialServer>;
  startMockSelfhostServer(opts?: {
    officialUrl?: string;
    officialJwks?: Array<Record<string, unknown>>;
    licensePubKeyPem?: string;
    nowProvider?: () => number;
    enterpriseLicense?: import('./helpers/ed25519.ts').SignedLicenseFile;
    embedPwaDir?: string;
    instancePubKeyHex?: string;
    oidcProvider?: {
      name?: string;
      issuer: string;
      authorizeUrl: string;
      tokenUrl: string;
      jwksUrl: string;
      clientId?: string;
      publicKeyPem: string;
    };
  }): Promise<import('./helpers/mocks.ts').MockSelfhostServer>;
  startMockOidcIdp(opts?: {
    issuer?: string;
    clientId?: string;
  }): Promise<import('./helpers/mocks.ts').MockOidcServer>;
  startMockTinadecCore(): Promise<import('./helpers/mocks.ts').MockCoreServer>;
  startMockSmtpImap(): Promise<import('./helpers/mocks.ts').MockSmtpImapServer>;
  startMockScmWebhook(): Promise<import('./helpers/mocks.ts').MockScmWebhookServer>;
  stopAll(): Promise<void>;
}

export interface TestContext {
  mode: ExecutionMode;
  config: E2EConfig;
  tempDir: string;
  cleanupFns: Array<() => Promise<void> | void>;
  onCleanup(fn: () => Promise<void> | void): void;
  log(msg: string): void;
  mocks: MockHubController;
}

export interface E2ETestDefinition {
  id: string;
  featureId: number;
  tier: TestTier;
  name: string;
  tags: string[];
  requires: CapabilityFlag[];
  timeoutMs?: number;
  run(ctx: TestContext): Promise<void>;
}

export interface TestRegistry {
  register(test: E2ETestDefinition): void;
  list(): readonly E2ETestDefinition[];
}

export function defineE2ETest(def: E2ETestDefinition): E2ETestDefinition {
  return def;
}

export interface TestRunResult {
  id: string;
  featureId: number;
  tier: TestTier;
  name: string;
  status: 'passed' | 'failed' | 'skipped';
  durationMs: number;
  error?: string;
}

export interface JsonReport {
  runId: string;
  mode: ExecutionMode;
  startedAt: string;
  finishedAt: string;
  summary: {
    total: number;
    passed: number;
    failed: number;
    skipped: number;
    byTier: Record<TestTier, number>;
    byFeature: Record<number, number>;
  };
  results: TestRunResult[];
}

export class MissingLiveCapabilityError extends Error {
  readonly capability: CapabilityFlag;
  constructor(capability: CapabilityFlag, detail: string) {
    super(`Missing live capability '${capability}': ${detail}`);
    this.name = 'MissingLiveCapabilityError';
    this.capability = capability;
  }
}
