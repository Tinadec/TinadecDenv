import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import {
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import {
  API_ROUTES,
  CONTRACT_REGISTRY,
  CORE_BRIDGE_DEFAULT_URL,
  DISCOVERY_SCHEMA_VERSION,
  ID_PREFIXES,
  LOCAL_API_DEFAULT_PORT,
  WIRE_HEADER_SIZE,
  WIRE_MAGIC,
  WIRE_MAX_PAYLOAD_BYTES,
  WIRE_VERSION,
  WireChannelId,
  WireFrameFlags,
  WireFrameType,
  WireOpcode,
} from "../index.ts";
import * as GenTs from "../../ui-core/src/generated/contracts.gen.ts";
import { resolvePipelineSteps } from "../../../scripts/build-all.mjs";
import { resolveServerPlan } from "../../../scripts/build-server.mjs";
import { generateContracts } from "../../../scripts/gen-contracts.mjs";

const testDir = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(testDir, "../../..");

function withScratchDir<T>(prefix: string, fn: (dir: string) => T): T {
  const base = process.env.DENV_TEST_SCRATCH_DIR
    ? resolve(process.env.DENV_TEST_SCRATCH_DIR)
    : repoRoot;
  mkdirSync(base, { recursive: true });
  const dir = mkdtempSync(resolve(base, `.${prefix}-`));
  const cleanup = () => rmSync(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 50 });
  try {
    const result = fn(dir);
    if (
      result !== null &&
      typeof result === "object" &&
      "finally" in result &&
      typeof (result as Promise<unknown>).finally === "function"
    ) {
      return (result as Promise<unknown>).finally(cleanup) as T;
    }
    cleanup();
    return result;
  } catch (err) {
    cleanup();
    throw err;
  }
}

describe("TinadecDenv Contracts AST & Constants", () => {
  test("includes all 24 canonical ID prefixes and uses cnv_ (not conv_)", () => {
    const expectedPrefixes = [
      "usr_",
      "ses_",
      "dmc_",
      "dmm_",
      "chn_",
      "rol_",
      "dev_",
      "agt_",
      "grt_",
      "cnv_",
      "msg_",
      "mls_",
      "wrk_",
      "dep_",
      "scm_",
      "swl_",
      "exc_",
      "apr_",
      "att_",
      "con_",
      "inv_",
      "req_",
      "lse_",
      "rtc_",
    ];
    const actual = Object.values(ID_PREFIXES);
    for (const p of expectedPrefixes) {
      expect(actual).toContain(p);
    }
    expect(actual).not.toContain("conv_");
    expect(GenTs.IdPrefix.Conversation).toBe("cnv_");
  });

  test("wire protocol v1 header constants and opcodes match spec", () => {
    expect(WIRE_MAGIC).toBe(0x44);
    expect(WIRE_VERSION).toBe(0x01);
    expect(WIRE_HEADER_SIZE).toBe(16);
    expect(WIRE_MAX_PAYLOAD_BYTES).toBe(4_194_304);
    expect(WireChannelId).toEqual({
      Ctrl: 0x00,
      Im: 0x01,
      Exec: 0x02,
      Stream: 0x03,
      Signal: 0x04,
    });
    expect(WireFrameType).toEqual({
      JsonEvent: 0x01,
      Ack: 0x02,
      BinaryChunk: 0x03,
      Ping: 0x04,
      Pong: 0x05,
    });
    expect(WireFrameFlags).toEqual({
      None: 0x0000,
      ExpectAck: 0x0001,
      CompressedZstd: 0x0002,
      Error: 0x0004,
    });

    expect(GenTs.WireProtocol.Magic).toBe(0x44);
    expect(GenTs.WireProtocol.Version).toBe(0x01);
    expect(GenTs.WireProtocol.HeaderSize).toBe(16);
    expect(GenTs.WireProtocol.MaxPayloadBytes).toBe(4_194_304);

    const expectedOps = [
      "ctrl.hello",
      "ctrl.hello_ok",
      "ctrl.error",
      "im.send",
      "im.event",
      "im.read_ack",
      "exec.work_updated",
      "exec.task_assign",
      "exec.lease_renew",
      "exec.approval_requested",
      "exec.approval_decided",
      "exec.task_finished",
      "stream.subscribe",
      "stream.unsubscribe",
      "stream.delta",
      "signal.typing",
      "signal.presence",
      "rtc.signal",
    ];
    for (const op of expectedOps) {
      expect(Object.values(WireOpcode)).toContain(op);
      expect(Object.values(GenTs.WireOp)).toContain(op);
    }
  });

  test("work items standardize on start_at and due_at (never start_date/due_date)", () => {
    const workObjNames = ["WorkItemDto", "CreateWorkItemRequest", "PatchWorkItemRequest"];
    for (const name of workObjNames) {
      const obj = CONTRACT_REGISTRY.objects.find((o) => o.name === name);
      expect(obj).toBeDefined();
      expect(Object.keys(obj!.fields)).toContain("start_at");
      expect(Object.keys(obj!.fields)).toContain("due_at");
      expect(Object.keys(obj!.fields)).not.toContain("start_date");
      expect(Object.keys(obj!.fields)).not.toContain("due_date");
    }
  });

  test("TinadecCore bridge routes use /decision (never /decide) and CoreReadinessReceipt", () => {
    const corePaths = API_ROUTES.filter((r) => r.scope === "core").map((r) => r.path);
    expect(corePaths).toContain("/api/v1/health");
    expect(corePaths).toContain("/api/v1/readiness");
    expect(corePaths).toContain("/api/v1/agents");
    expect(corePaths).toContain("/api/v1/agent-packs");
    expect(corePaths).toContain("/api/v1/sessions");
    expect(corePaths).toContain("/api/v1/sessions/{sessionId}/interactions");
    expect(corePaths).toContain("/api/v1/runs/{runId}/stream");
    expect(corePaths).toContain("/api/v1/events");
    expect(corePaths).toContain("/api/v1/governance/permission-requests");
    expect(corePaths).toContain("/api/v1/governance/permission-requests/{id}/decision");
    expect(corePaths).toContain("/api/v1/approvals");
    expect(corePaths).toContain("/api/v1/approvals/{id}/decision");
    for (const p of corePaths) {
      expect(p).not.toContain("/decide");
    }

    const readinessRoute = API_ROUTES.find((r) => r.name === "CoreReadiness");
    expect(readinessRoute?.response).toBe("CoreReadinessReceipt");
    expect(CORE_BRIDGE_DEFAULT_URL).toBe("http://127.0.0.1:48731");
    expect(DISCOVERY_SCHEMA_VERSION).toBe("tinadec.discovery/v1");
    expect(LOCAL_API_DEFAULT_PORT).toBe(48740);
  });

  test("Unified Refactor Track A1 frozen contracts (Doc 02 / Doc 03 / Doc 06)", () => {
    // 1. ScmProvider includes cnb alongside github, gitee, gitlab
    const scmProvider = CONTRACT_REGISTRY.enums.find((e) => e.name === "ScmProvider");
    expect(scmProvider?.values).toEqual(["github", "cnb", "gitee", "gitlab"]);
    expect(GenTs.ScmProviderValues).toContain("cnb");

    // 2. WorkItem delivery fields (Doc 06)
    for (const name of ["WorkItemDto", "CreateWorkItemRequest", "PatchWorkItemRequest"]) {
      const obj = CONTRACT_REGISTRY.objects.find((o) => o.name === name);
      expect(obj).toBeDefined();
      for (const f of [
        "project_id",
        "linked_thread_id",
        "git_branch",
        "pr_url",
        "ci_status",
        "acceptance_status",
      ]) {
        expect(Object.keys(obj!.fields)).toContain(f);
      }
    }

    // 3. First-class Project, ProjectScmBinding, ProjectAutopilotRule DTOs
    for (const name of ["ProjectDto", "ProjectScmBindingDto", "ProjectAutopilotRuleDto"]) {
      expect(CONTRACT_REGISTRY.objects.find((o) => o.name === name)).toBeDefined();
    }

    // 4. Unified Node Bus enums & DTOs (Doc 02)
    expect(CONTRACT_REGISTRY.enums.find((e) => e.name === "NodeRing")?.values).toEqual([
      "hand",
      "brain",
      "office",
    ]);
    expect(
      CONTRACT_REGISTRY.enums.find((e) => e.name === "SessionExecutorKind")?.values,
    ).toEqual(["tinadec_mode", "external_cli"]);
    expect(
      CONTRACT_REGISTRY.enums.find((e) => e.name === "InteractionGateKind")?.values,
    ).toEqual([
      "tool_approval",
      "diff_approval",
      "plan_confirm",
      "spec_confirm",
      "supervision_review",
      "browser_handoff",
      "agent_question",
    ]);

    for (const objName of [
      "NodeManifestSyncPayload",
      "NodeWorkspaceDto",
      "NodeModeDto",
      "NodeExternalAgentDto",
      "WorkThreadDto",
      "InteractionGateDto",
      "SessionDispatchPayload",
      "SessionSteerPayload",
      "SessionCancelPayload",
      "SessionArchivePayload",
      "SessionDeltaPayload",
      "SessionProgressPayload",
      "SessionArtifactPayload",
      "SessionCompletePayload",
      "SessionErrorPayload",
      "InteractionGateRequestedPayload",
      "InteractionGateDecidedPayload",
      "InteractionGateResultPayload",
      "ToolRemoteInvokePayload",
      "ToolRemoteResultPayload",
      "P2pOfferPayload",
      "P2pAnswerPayload",
      "P2pIcePayload",
      "CanvasOp",
      "BoardDocument",
    ]) {
      expect(CONTRACT_REGISTRY.objects.find((o) => o.name === objName)).toBeDefined();
    }

    // 5. BoardDocument & CanvasOp are keyed by board_id (never session_id)
    const boardDoc = CONTRACT_REGISTRY.objects.find((o) => o.name === "BoardDocument")!;
    expect(Object.keys(boardDoc.fields)).toContain("board_id");
    expect(Object.keys(boardDoc.fields)).not.toContain("session_id");
    const canvasOp = CONTRACT_REGISTRY.objects.find((o) => o.name === "CanvasOp")!;
    expect(Object.keys(canvasOp.fields)).toContain("board_id");
    expect(Object.keys(canvasOp.fields)).not.toContain("session_id");

    // 6. Required REST routes (Doc 02 §4 & Doc 06 §4)
    const routeByName = new Map(API_ROUTES.map((r) => [r.name, r]));
    expect(routeByName.get("OfficeBridgeSpaceCatalog")?.path).toBe(
      "/api/v1/office-bridge/spaces/{spaceId}/catalog",
    );
    expect(routeByName.get("ConversationWorkThreadsList")?.path).toBe(
      "/api/v1/conversations/{convId}/work-threads",
    );
    expect(routeByName.get("ConversationWorkThreadsCreate")?.method).toBe("POST");
    expect(routeByName.get("ConversationWorkThreadArchive")?.path).toBe(
      "/api/v1/conversations/{convId}/work-threads/{threadId}/archive",
    );
    expect(routeByName.get("ConversationWorkThreadUnarchive")?.path).toBe(
      "/api/v1/conversations/{convId}/work-threads/{threadId}/unarchive",
    );
    expect(routeByName.get("OfficeBridgeGateDecide")?.path).toBe(
      "/api/v1/office-bridge/gates/{gateId}/decide",
    );
    expect(routeByName.get("ProjectsList")?.path).toBe("/api/v1/projects");
    expect(routeByName.get("ProjectsCreate")?.method).toBe("POST");
    expect(routeByName.get("ProjectPatch")?.method).toBe("PATCH");
    expect(routeByName.get("ProjectDelete")?.method).toBe("DELETE");
    expect(routeByName.get("ProjectScmBindingsList")?.path).toBe(
      "/api/v1/projects/{projectId}/scm-bindings",
    );
    expect(routeByName.get("ProjectScmBindingsCreate")?.method).toBe("POST");
    expect(routeByName.get("ProjectScmBindingPatch")?.method).toBe("PATCH");
    expect(routeByName.get("ProjectScmBindingDelete")?.method).toBe("DELETE");
    expect(routeByName.get("ProjectAutopilotRulesList")?.path).toBe(
      "/api/v1/projects/{projectId}/autopilot-rules",
    );
    expect(routeByName.get("ProjectAutopilotRulesCreate")?.method).toBe("POST");
    expect(routeByName.get("ProjectAutopilotRulePatch")?.method).toBe("PATCH");
    expect(routeByName.get("ProjectAutopilotRuleDelete")?.method).toBe("DELETE");
    expect(routeByName.get("CanvasBoardGet")?.path).toBe("/api/v1/canvas/boards/{boardId}");
    expect(routeByName.get("CanvasBoardApplyOps")?.path).toBe(
      "/api/v1/canvas/boards/{boardId}/ops",
    );
  });

  test("core_bridge.ts and message page schemas match live TinadecCore and Doc 17 polish items", () => {
    const coreStreamKind = CONTRACT_REGISTRY.enums.find((e) => e.name === "CoreRunStreamKind");
    expect(coreStreamKind).toBeDefined();
    for (const kind of [
      "started",
      "delta",
      "answer.started",
      "answer.delta",
      "answer.failed",
      "ack",
      "queued",
      "assigned",
      "steering",
      "context_conflict",
      "control",
      "done",
      "error",
    ]) {
      expect(coreStreamKind!.values).toContain(kind);
    }

    const approvalObj = CONTRACT_REGISTRY.objects.find((o) => o.name === "CoreApprovalDto");
    expect(approvalObj).toBeDefined();
    expect(approvalObj!.fields.arguments).toEqual({
      kind: "optional",
      inner: { kind: "string" },
    });

    for (const revObjName of ["CoreAgentDirectoryItemDto", "CoreAgentPackInstallationDto"]) {
      const obj = CONTRACT_REGISTRY.objects.find((o) => o.name === revObjName);
      expect(obj).toBeDefined();
      expect(obj!.fields.revision).toEqual({ kind: "int64" });
    }

    for (const pageObjName of ["DmMessagesPageResponse", "MessagesPageResponse"]) {
      const obj = CONTRACT_REGISTRY.objects.find((o) => o.name === pageObjName);
      expect(obj).toBeDefined();
      expect(obj!.fields.next_after_seq).toEqual({
        kind: "optional",
        inner: { kind: "int64" },
      });
      expect(obj!.fields.next_before_seq).toEqual({
        kind: "optional",
        inner: { kind: "int64" },
      });
    }
  });
});

describe("Zero-Protoc Codegen Determinism & Drift Detection", () => {
  test("repo generated files pass --check", () => {
    const res = spawnSync("bun", ["scripts/gen-contracts.mjs", "--check"], {
      cwd: repoRoot,
      encoding: "utf8",
      windowsHide: true,
    });
    expect(res.status).toBe(0);
  });

  test("two consecutive runs are byte-identical and drift causes non-zero exit", async () => {
    await withScratchDir("codegen", async (scratch) => {
      const rootA = resolve(scratch, "runA");
      const rootB = resolve(scratch, "runB");
      mkdirSync(rootA, { recursive: true });
      mkdirSync(rootB, { recursive: true });

      await generateContracts({ rootDir: rootA, check: false });
      await generateContracts({ rootDir: rootB, check: false });

      const relPaths = [
        "services/server/internal/protocol/gen_types.go",
        "packages/denv-go/protocol/gen_types.go",
        "packages/ui-core/src/generated/contracts.gen.ts",
      ];
      for (const rel of relPaths) {
        const bytesA = readFileSync(resolve(rootA, rel));
        const bytesB = readFileSync(resolve(rootB, rel));
        expect(bytesA.equals(bytesB)).toBe(true);
      }

      // --check passes on clean rootA
      const cleanCheck = spawnSync(
        "bun",
        ["scripts/gen-contracts.mjs", "--check", "--root", rootA],
        { cwd: repoRoot, encoding: "utf8", windowsHide: true },
      );
      expect(cleanCheck.status).toBe(0);

      // Mutate TS file -> --check fails with non-zero exit
      const tsPath = resolve(rootA, relPaths[2]);
      writeFileSync(tsPath, readFileSync(tsPath, "utf8") + "\n// drifted\n", "utf8");
      const driftedCheck = spawnSync(
        "bun",
        ["scripts/gen-contracts.mjs", "--check", "--root", rootA],
        { cwd: repoRoot, encoding: "utf8", windowsHide: true },
      );
      expect(driftedCheck.status).toBe(1);
      expect(driftedCheck.stderr).toContain("DRIFT DETECTED");

      // Delete Go file -> --check fails with non-zero exit
      unlinkSync(resolve(rootA, relPaths[0]));
      const missingCheck = spawnSync(
        "bun",
        ["scripts/gen-contracts.mjs", "--check", "--root", rootA],
        { cwd: repoRoot, encoding: "utf8", windowsHide: true },
      );
      expect(missingCheck.status).toBe(1);
      expect(missingCheck.stderr).toContain("missing");
    });
  });
});

describe("Cross-Language Compilation & Round-Trip Verification", () => {
  test("Go gen_types.go passes gofmt -l, go vet, and go test", () => {
    withScratchDir("go-verify", (scratch) => {
      const protoDir = resolve(scratch, "protocol");
      mkdirSync(protoDir, { recursive: true });
      cpSync(
        resolve(repoRoot, "services/server/internal/protocol/gen_types.go"),
        resolve(protoDir, "gen_types.go"),
      );
      writeFileSync(resolve(scratch, "go.mod"), "module denvcheck\n\ngo 1.27.0\n", "utf8");
      writeFileSync(
        resolve(protoDir, "gen_types_test.go"),
        `package protocol

import (
\t"encoding/json"
\t"math"
\t"strings"
\t"testing"
)

func TestGeneratedContractsRoundTrip(t *testing.T) {
\tif WireProtocolMagic != 0x44 || WireProtocolVersion != 0x01 || WireProtocolHeaderSize != 16 {
\t\tt.Fatalf("unexpected wire constants")
\t}
\tif !ClientKindMygoDesktop.Valid() || !ClientKindWeb.Valid() || !ClientKindMygoMobile.Valid() {
\t\tt.Fatalf("expected unified client_kind values to be valid")
\t}
\tfor _, kind := range []CoreRunStreamKind{
\t\tCoreRunStreamKindQueued,
\t\tCoreRunStreamKindAssigned,
\t\tCoreRunStreamKindAnswerStarted,
\t\tCoreRunStreamKindAnswerFailed,
\t\tCoreRunStreamKindControl,
\t} {
\t\tif !kind.Valid() {
\t\t\tt.Fatalf("expected CoreRunStreamKind %q to be valid", kind)
\t\t}
\t}

\tstart := int64(1700000000000)
\tdue := int64(1700086400000)
\tw := WorkItemDto{
\t\tID:            "wrk_01J00000000000000000000000",
\t\tChannelID:     "chn_01J00000000000000000000000",
\t\tTitle:         "Verify contracts",
\t\tDescriptionMD: "M1 check",
\t\tStatus:        WorkItemStatusInProgress,
\t\tPriority:      WorkItemPriorityHigh,
\t\tStartAt:       &start,
\t\tDueAt:         &due,
\t\tProgressPct:   50,
\t\tBoardOrder:    1,
\t\tLabels:        []string{"m1"},
\t\tCreatedBy:     "usr_01J00000000000000000000000",
\t\tCreatedAt:     start,
\t\tUpdatedAt:     due,
\t}
\tb, err := json.Marshal(w)
\tif err != nil {
\t\tt.Fatalf("marshal error: %v", err)
\t}
\tvar decoded WorkItemDto
\tif err := json.Unmarshal(b, &decoded); err != nil {
\t\tt.Fatalf("unmarshal error: %v", err)
\t}
\tif decoded.StartAt == nil || *decoded.StartAt != start || decoded.DueAt == nil || *decoded.DueAt != due {
\t\tt.Fatalf("start_at/due_at roundtrip mismatch")
\t}

\targsStr := "{\\"path\\":\\"a.txt\\"}"
\tappr := CoreApprovalDto{
\t\tID:        "apr_1",
\t\tKind:      "tool",
\t\tToolID:    "write_file",
\t\tRisk:      "high",
\t\tArguments: &argsStr,
\t\tStatus:    "pending",
\t\tCreatedAt: "2026-11-27T00:00:00Z",
\t\tUpdatedAt: "2026-11-27T00:00:00Z",
\t}
\tapprBytes, err := json.Marshal(appr)
\tif err != nil {
\t\tt.Fatalf("marshal CoreApprovalDto error: %v", err)
\t}
\tvar apprOut CoreApprovalDto
\tif err := json.Unmarshal(apprBytes, &apprOut); err != nil {
\t\tt.Fatalf("unmarshal CoreApprovalDto error: %v", err)
\t}
\tif apprOut.Arguments == nil || *apprOut.Arguments != argsStr {
\t\tt.Fatalf("CoreApprovalDto.Arguments roundtrip mismatch: %v", apprOut.Arguments)
\t}

\tbigRev := int64(math.MaxInt32) + 123456
\tdirItem := CoreAgentDirectoryItemDto{
\t\tID: "agt_1", Slug: "coder", DisplayName: "Coder", Layer: "app", Role: "worker",
\t\tSourceKind: "builtin", SourceKey: "coder", Managed: true, Writable: false,
\t\tEnabled: true, Status: "active", Revision: bigRev, Version: 1, UpdatedAt: "2026-11-27T00:00:00Z",
\t}
\tpackItem := CoreAgentPackInstallationDto{
\t\tPackID: "pack_1", Owner: "tinadec", ProductID: "denv", Name: "Default",
\t\tStatus: "installed", Revision: bigRev, InstalledAt: "2026-11-27T00:00:00Z", UpdatedAt: "2026-11-27T00:00:00Z",
\t}
\tdirBytes, err := json.Marshal(dirItem)
\tif err != nil {
\t\tt.Fatalf("marshal dirItem: %v", err)
\t}
\tvar dirOut CoreAgentDirectoryItemDto
\tif err := json.Unmarshal(dirBytes, &dirOut); err != nil || dirOut.Revision != bigRev {
\t\tt.Fatalf("CoreAgentDirectoryItemDto revision roundtrip mismatch: err=%v rev=%d", err, dirOut.Revision)
\t}
\tpackBytes, err := json.Marshal(packItem)
\tif err != nil {
\t\tt.Fatalf("marshal packItem: %v", err)
\t}
\tvar packOut CoreAgentPackInstallationDto
\tif err := json.Unmarshal(packBytes, &packOut); err != nil || packOut.Revision != bigRev {
\t\tt.Fatalf("CoreAgentPackInstallationDto revision roundtrip mismatch: err=%v rev=%d", err, packOut.Revision)
\t}

\tdmOmitted := DmMessagesPageResponse{Items: []DmMessageDto{}, HasMore: false}
\tdmOmittedBytes, err := json.Marshal(dmOmitted)
\tif err != nil || strings.Contains(string(dmOmittedBytes), "next_after_seq") || strings.Contains(string(dmOmittedBytes), "next_before_seq") {
\t\tt.Fatalf("expected omitted DM cursors, got %s (err=%v)", string(dmOmittedBytes), err)
\t}
\tnextAfter := int64(42)
\tnextBefore := int64(10)
\tdmPopulated := DmMessagesPageResponse{Items: []DmMessageDto{}, HasMore: true, NextAfterSeq: &nextAfter, NextBeforeSeq: &nextBefore}
\tdmPopBytes, err := json.Marshal(dmPopulated)
\tif err != nil {
\t\tt.Fatalf("marshal dmPopulated: %v", err)
\t}
\tvar dmOut DmMessagesPageResponse
\tif err := json.Unmarshal(dmPopBytes, &dmOut); err != nil || dmOut.NextAfterSeq == nil || *dmOut.NextAfterSeq != 42 || dmOut.NextBeforeSeq == nil || *dmOut.NextBeforeSeq != 10 {
\t\tt.Fatalf("DmMessagesPageResponse cursor roundtrip mismatch: err=%v out=%+v", err, dmOut)
\t}

\tmsgOmitted := MessagesPageResponse{Items: []MessageDto{}, HasMore: false}
\tmsgOmittedBytes, err := json.Marshal(msgOmitted)
\tif err != nil || strings.Contains(string(msgOmittedBytes), "next_after_seq") || strings.Contains(string(msgOmittedBytes), "next_before_seq") {
\t\tt.Fatalf("expected omitted channel cursors, got %s (err=%v)", string(msgOmittedBytes), err)
\t}
\tmsgPopulated := MessagesPageResponse{Items: []MessageDto{}, HasMore: true, NextAfterSeq: &nextAfter, NextBeforeSeq: &nextBefore}
\tmsgPopBytes, err := json.Marshal(msgPopulated)
\tif err != nil {
\t\tt.Fatalf("marshal msgPopulated: %v", err)
\t}
\tvar msgOut MessagesPageResponse
\tif err := json.Unmarshal(msgPopBytes, &msgOut); err != nil || msgOut.NextAfterSeq == nil || *msgOut.NextAfterSeq != 42 || msgOut.NextBeforeSeq == nil || *msgOut.NextBeforeSeq != 10 {
\t\tt.Fatalf("MessagesPageResponse cursor roundtrip mismatch: err=%v out=%+v", err, msgOut)
\t}

\tif !ScmProviderCnb.Valid() || !NodeRingHand.Valid() || !NodeRingBrain.Valid() || !NodeRingOffice.Valid() {
\t\tt.Fatalf("expected ScmProviderCnb and NodeRing enums to be valid")
\t}
\tif !InteractionGateKindBrowserHandoff.Valid() || !SessionExecutorKindExternalCli.Valid() {
\t\tt.Fatalf("expected unified node bus enums to be valid")
\t}
\tprojID := "prj_01J00000000000000000000000"
\tciPassed := WorkItemCiStatusPassed
\taccApproved := WorkItemAcceptanceStatusApproved
\twDelivery := WorkItemDto{
\t\tID:               "wrk_2",
\t\tChannelID:        "chn_1",
\t\tTitle:            "CNB Delivery",
\t\tDescriptionMD:    "delivery check",
\t\tStatus:           WorkItemStatusInReview,
\t\tPriority:         WorkItemPriorityHigh,
\t\tProgressPct:      90,
\t\tBoardOrder:       2,
\t\tLabels:           []string{"cnb"},
\t\tProjectID:        &projID,
\t\tCIStatus:         &ciPassed,
\t\tAcceptanceStatus: &accApproved,
\t\tCreatedBy:        "usr_1",
\t\tCreatedAt:        start,
\t\tUpdatedAt:        due,
\t}
\twdBytes, err := json.Marshal(wDelivery)
\tif err != nil {
\t\tt.Fatalf("marshal wDelivery: %v", err)
\t}
\tvar wdOut WorkItemDto
\tif err := json.Unmarshal(wdBytes, &wdOut); err != nil || wdOut.ProjectID == nil || *wdOut.ProjectID != projID || wdOut.CIStatus == nil || *wdOut.CIStatus != WorkItemCiStatusPassed {
\t\tt.Fatalf("WorkItemDto delivery roundtrip mismatch: err=%v out=%+v", err, wdOut)
\t}
\tboard := BoardDocument{
\t\tBoardID:        "brd_1",
\t\tTitle:          "Architecture Board",
\t\tOwnerKind:      CanvasOwnerKindProject,
\t\tSeq:            7,
\t\tObjects:        map[string]CanvasObjectDto{},
\t\tComments:       []CanvasCommentPin{},
\t\tCollaborators:  []CanvasCollaboratorPresence{},
\t\tCreatedAtUnixMs: start,
\t\tUpdatedAtUnixMs: due,
\t}
\tbBytes, err := json.Marshal(board)
\tif err != nil || !strings.Contains(string(bBytes), "\\"board_id\\":\\"brd_1\\"") {
\t\tt.Fatalf("BoardDocument marshal mismatch: err=%v json=%s", err, string(bBytes))
\t}
\tvar boardOut BoardDocument
\tif err := json.Unmarshal(bBytes, &boardOut); err != nil || boardOut.BoardID != "brd_1" || boardOut.Seq != 7 {
\t\tt.Fatalf("BoardDocument roundtrip mismatch: err=%v out=%+v", err, boardOut)
\t}
}
`,
        "utf8",
      );

      const fmtRes = spawnSync("gofmt", ["-l", "protocol/gen_types.go"], {
        cwd: scratch,
        encoding: "utf8",
        windowsHide: true,
      });
      expect(fmtRes.status).toBe(0);
      expect(fmtRes.stdout.trim()).toBe("");

      const vetRes = spawnSync("go", ["vet", "./..."], {
        cwd: scratch,
        encoding: "utf8",
        windowsHide: true,
      });
      if (vetRes.status !== 0) {
        throw new Error(`go vet failed:\n${vetRes.stdout}\n${vetRes.stderr}`);
      }

      const testRes = spawnSync("go", ["test", "./..."], {
        cwd: scratch,
        encoding: "utf8",
        windowsHide: true,
      });
      if (testRes.status !== 0) {
        throw new Error(`go test failed:\n${testRes.stdout}\n${testRes.stderr}`);
      }
    });
  }, 180_000);

  test("TypeScript contracts.gen.ts bundles cleanly with bun build", () => {
    withScratchDir("ts-verify", (scratch) => {
      const outDir = resolve(scratch, "out");
      const res = spawnSync(
        "bun",
        [
          "build",
          resolve(repoRoot, "packages/ui-core/src/generated/contracts.gen.ts"),
          "--outdir",
          outDir,
        ],
        { cwd: repoRoot, encoding: "utf8", windowsHide: true },
      );
      if (res.status !== 0) {
        throw new Error(`bun build failed:\n${res.stdout}\n${res.stderr}`);
      }
      expect(existsSync(resolve(outDir, "contracts.gen.js"))).toBe(true);
    });
  });
});

describe("Full-Go & Pure-TS Build Pipeline Scripts", () => {
  test("static hosts and the self-host image build the same Web client as CI", () => {
    const read = (name: string) => readFileSync(resolve(repoRoot, name), "utf8");
    const scripts = JSON.parse(read("package.json")).scripts;
    const vercel = JSON.parse(read("vercel.json"));
    const edgeone = JSON.parse(read("edgeone.json")).build;
    const netlify = Bun.TOML.parse(read("netlify.toml")).build as { command: string; publish: string };
    const docker = read("Dockerfile.selfhost");
    expect(scripts["build:web"]).toBeTruthy();
    for (const host of [vercel, edgeone, { buildCommand: netlify.command, outputDirectory: netlify.publish }]) {
      expect(host.buildCommand).toMatch(/\bbun run build:web$/);
      expect(host.outputDirectory).toBe("services/server/internal/webui/dist");
    }
    expect(docker).toContain("bun run build:web && bun run build:admin");
    expect(docker).not.toContain("services/client-core");
    expect(docker).not.toContain("wasm-builder");
    expect(existsSync(resolve(repoRoot, "deploy/.env.selfhost.example"))).toBe(true);
  });

  test("build-server.mjs and build-all.mjs support --dry-run (zero .NET steps)", () => {
    const srv = spawnSync("bun", ["scripts/build-server.mjs", "--version", "0.1.0-alpha.1", "--dry-run"], {
      cwd: repoRoot,
      encoding: "utf8",
      windowsHide: true,
    });
    expect(srv.status).toBe(0);
    expect(srv.stdout).toContain("CGO_ENABLED=0");
    expect(srv.stdout).toContain("-X tinadec.dev/denv/server/cmd/shared.ServerVersion=0.1.0-alpha.1");
    expect(srv.stdout).toContain("webui=");
    expect(srv.stdout).toContain("adminui=");
    expect(srv.stdout).toContain("denv-selfhost-win-amd64");
    expect(srv.stdout).toContain("denv-selfhost-linux-arm64");
    expect(srv.stdout).toContain("denv-selfhost-darwin-arm64");

    const all = spawnSync("bun", ["scripts/build-all.mjs", "--dry-run"], {
      cwd: repoRoot,
      encoding: "utf8",
      windowsHide: true,
    });
    expect(all.status).toBe(0);
    expect(all.stdout).toContain("[1/4 gen-contracts]");
    expect(all.stdout).toContain("[2/4 client-web]");
    expect(all.stdout).toContain("[3/4 selfhost-admin]");
    expect(all.stdout).toContain("[4/4 build-server]");
    expect(all.stdout).not.toContain("wasm-worker");
    expect(all.stdout).not.toContain("build-daemon");
  });

  test("build-server.mjs and build-all.mjs report clear precondition errors when sources are missing", () => {
    withScratchDir("missing-preconds", (scratch) => {
      const srvPlan = resolveServerPlan({ rootDir: scratch });
      expect(
        srvPlan.missingPreconditions.some((m) => m.includes("services/server/go.mod not found")),
      ).toBe(true);

      const steps = resolvePipelineSteps({ rootDir: scratch });
      const serverStep = steps.find((s) => s.id === "build-server");
      expect(serverStep?.missing.length).toBeGreaterThan(0);
    });
  });

  test("resolveServerPlan deduplicates missing ./cmd/denv-selfhost precondition checks across 6 targets", () => {
    withScratchDir("srv-plan", (scratch) => {
      for (const target of ["all", "selfhost"]) {
        const plan = resolveServerPlan({ rootDir: scratch, target });
        const selfhostMsgs = plan.missingPreconditions.filter((m) =>
          m.includes("./cmd/denv-selfhost"),
        );
        expect(selfhostMsgs.length).toBe(1);
      }
    });
  });

  test("repo package.json has TinadecDenv open-source license, workspaces, and zero GPL/AGPL/TinadecManger refs", () => {
    const pkg = JSON.parse(readFileSync(resolve(repoRoot, "package.json"), "utf8"));
    expect(pkg.license).toBe("LicenseRef-TinadecDenv-OpenSource-1.0");
    expect(pkg.workspaces).toEqual(["apps/*", "packages/*"]);
    expect(pkg.dependencies).toBeUndefined();
    const rawPkg = readFileSync(resolve(repoRoot, "package.json"), "utf8");
    expect(rawPkg.toLowerCase()).not.toContain("gpl");
    expect(rawPkg.toLowerCase()).not.toContain("tinadecmanger");
  });
});
