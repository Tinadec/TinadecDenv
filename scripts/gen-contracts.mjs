#!/usr/bin/env node
// Zero-protoc AST-driven contract code generator for TinadecDenv.
// Reads TypeScript AST definitions from packages/contracts/ and emits:
//   1. services/server/internal/protocol/gen_types.go
//   2. services/client-core/TinadecDenv.Contracts/Generated/Contracts.g.cs
//   3. packages/ui-core/src/generated/contracts.gen.ts
//
// Usage:
//   bun scripts/gen-contracts.mjs [--check] [--root <dir>]

import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const scriptPath = fileURLToPath(import.meta.url);
const defaultRoot = resolve(dirname(scriptPath), "..");

const GO_ACRONYMS = new Set([
  "id",
  "url",
  "uri",
  "http",
  "https",
  "sse",
  "ws",
  "api",
  "ip",
  "ui",
  "ms",
  "sec",
  "json",
  "jwt",
  "jwks",
  "oidc",
  "sso",
  "dm",
  "dms",
  "im",
  "rtc",
  "sfu",
  "scm",
  "pr",
  "prs",
  "ci",
  "os",
  "ttl",
  "smtp",
  "imap",
  "vapid",
  "p2p",
  "a2a",
  "nl",
  "md",
  "b64",
  "hex",
  "ice",
  "sdp",
  "ack",
  "tls",
  "sha256",
  "p256dh",
]);

function splitIdentifierParts(raw) {
  return raw
    .replace(/([a-z0-9])([A-Z])/g, "$1_$2")
    .split(/[^a-zA-Z0-9]+/)
    .filter(Boolean);
}

function toGoPascal(raw) {
  const parts = splitIdentifierParts(raw);
  return parts
    .map((part) => {
      const lower = part.toLowerCase();
      if (GO_ACRONYMS.has(lower)) {
        if (lower === "p2p") return "P2P";
        if (lower === "a2a") return "A2A";
        if (lower === "sha256") return "SHA256";
        if (lower === "p256dh") return "P256DH";
        if (lower === "b64") return "B64";
        if (lower === "ms") return "Ms";
        if (lower === "sec") return "Sec";
        if (lower === "hex") return "Hex";
        if (lower === "prs") return "PRs";
        if (lower === "dms") return "DMs";
        return lower.toUpperCase();
      }
      return lower.charAt(0).toUpperCase() + lower.slice(1);
    })
    .join("");
}

function toCsPascal(raw) {
  const parts = splitIdentifierParts(raw);
  return parts
    .map((part) => {
      const lower = part.toLowerCase();
      return lower.charAt(0).toUpperCase() + lower.slice(1);
    })
    .join("");
}

function formatLiteral(value) {
  if (typeof value === "string") return JSON.stringify(value);
  return String(value);
}

function formatGoHexOrValue(value, valueType) {
  if (valueType === "string") return JSON.stringify(String(value));
  if (typeof value === "number" && (valueType === "uint8" || valueType === "uint16")) {
    return `0x${value.toString(16).padStart(valueType === "uint8" ? 2 : 4, "0")}`;
  }
  return String(value);
}

function formatCsHexOrValue(value, valueType) {
  if (valueType === "string") return JSON.stringify(String(value));
  if (typeof value === "number" && (valueType === "uint8" || valueType === "uint16")) {
    return `0x${value.toString(16).padStart(valueType === "uint8" ? 2 : 4, "0")}`;
  }
  return String(value);
}

function unwrapOptionalNullable(node) {
  let optional = false;
  let nullable = false;
  let cur = node;
  while (cur && (cur.kind === "optional" || cur.kind === "nullable")) {
    if (cur.kind === "optional") optional = true;
    if (cur.kind === "nullable") nullable = true;
    cur = cur.inner;
  }
  return { optional, nullable, inner: cur };
}

function validateRegistry(registry) {
  const enumMap = new Map();
  const objectMap = new Map();
  const constSet = new Set();

  for (const grp of registry.constants) {
    if (constSet.has(grp.name)) {
      throw new Error(`Duplicate constant group: ${grp.name}`);
    }
    constSet.add(grp.name);
  }

  for (const e of registry.enums) {
    if (enumMap.has(e.name) || objectMap.has(e.name)) {
      throw new Error(`Duplicate enum name: ${e.name}`);
    }
    if (!Array.isArray(e.values) || e.values.length === 0) {
      throw new Error(`Enum ${e.name} has no values`);
    }
    enumMap.set(e.name, e);
  }

  for (const obj of registry.objects) {
    if (enumMap.has(obj.name) || objectMap.has(obj.name)) {
      throw new Error(`Duplicate object name: ${obj.name}`);
    }
    objectMap.set(obj.name, obj);
  }

  function validateNode(node, pathLabel) {
    if (!node || typeof node !== "object") {
      throw new Error(`Invalid schema node at ${pathLabel}`);
    }
    switch (node.kind) {
      case "string":
      case "int64":
      case "int32":
      case "uint32":
      case "uint16":
      case "uint8":
      case "float64":
      case "bool":
      case "literal":
      case "json_any":
      case "json_map":
        return;
      case "array":
        validateNode(node.item, `${pathLabel}[]`);
        return;
      case "map":
        validateNode(node.value, `${pathLabel}{}`);
        return;
      case "optional":
      case "nullable":
        validateNode(node.inner, pathLabel);
        return;
      case "ref":
        if (!enumMap.has(node.target) && !objectMap.has(node.target)) {
          throw new Error(`Unresolved Ref("${node.target}") at ${pathLabel}`);
        }
        return;
      default:
        throw new Error(`Unsupported schema node kind "${node.kind}" at ${pathLabel}`);
    }
  }

  for (const obj of registry.objects) {
    for (const [fieldName, fieldNode] of Object.entries(obj.fields)) {
      validateNode(fieldNode, `${obj.name}.${fieldName}`);
    }
  }

  for (const route of registry.routes) {
    if (route.request && !objectMap.has(route.request)) {
      throw new Error(`Route ${route.name} references unknown request DTO ${route.request}`);
    }
    if (route.response && !objectMap.has(route.response)) {
      throw new Error(`Route ${route.name} references unknown response DTO ${route.response}`);
    }
  }

  return { enumMap, objectMap };
}

function emitGo(registry, { enumMap }) {
  const lines = [];
  lines.push("// Code generated by scripts/gen-contracts.mjs; DO NOT EDIT.");
  lines.push("");
  lines.push("package protocol");
  lines.push("");
  lines.push('import "encoding/json"');
  lines.push("");

  // Constant groups
  for (const grp of registry.constants) {
    if (grp.description) {
      lines.push(`// ${grp.name}: ${grp.description}`);
    }
    const items = Object.entries(grp.entries).map(([k, v]) => ({
      name: `${grp.name}${toGoPascal(k)}`,
      type: grp.valueType === "string" ? "string" : grp.valueType,
      val: formatGoHexOrValue(v, grp.valueType),
    }));
    const maxNameLen = Math.max(...items.map((i) => i.name.length));
    const maxTypeLen = Math.max(...items.map((i) => i.type.length));
    lines.push("const (");
    for (const item of items) {
      const namePad = " ".repeat(maxNameLen - item.name.length);
      const typePad = " ".repeat(maxTypeLen - item.type.length);
      lines.push(`\t${item.name}${namePad} ${item.type}${typePad} = ${item.val}`);
    }
    lines.push(")");
    lines.push("");
  }

  // Enums
  for (const e of registry.enums) {
    lines.push(`type ${e.name} string`);
    lines.push("");
    const items = e.values.map((v) => ({
      constName: `${e.name}${toGoPascal(v)}`,
      lit: JSON.stringify(v),
    }));
    const maxLen = Math.max(...items.map((i) => i.constName.length));
    lines.push("const (");
    for (const item of items) {
      const pad = " ".repeat(maxLen - item.constName.length);
      lines.push(`\t${item.constName}${pad} ${e.name} = ${item.lit}`);
    }
    lines.push(")");
    lines.push("");
    lines.push(`func (v ${e.name}) Valid() bool {`);
    lines.push("\tswitch v {");
    lines.push(`\tcase ${items.map((i) => i.constName).join(", ")}:`);
    lines.push("\t\treturn true");
    lines.push("\tdefault:");
    lines.push("\t\treturn false");
    lines.push("\t}");
    lines.push("}");
    lines.push("");
  }

  function goBaseType(node) {
    switch (node.kind) {
      case "string":
        return "string";
      case "int64":
        return "int64";
      case "int32":
        return "int32";
      case "uint32":
        return "uint32";
      case "uint16":
        return "uint16";
      case "uint8":
        return "uint8";
      case "float64":
        return "float64";
      case "bool":
        return "bool";
      case "literal":
        if (typeof node.value === "boolean") return "bool";
        if (typeof node.value === "number") return "int64";
        return "string";
      case "json_any":
        return "json.RawMessage";
      case "json_map":
        return "map[string]json.RawMessage";
      case "array":
        return `[]${goBaseType(node.item)}`;
      case "map":
        return `map[string]${goBaseType(node.value)}`;
      case "ref":
        return node.target;
      default:
        throw new Error(`Unexpected node kind in Go type: ${node.kind}`);
    }
  }

  function goFieldType(fieldNode) {
    const { optional, nullable, inner } = unwrapOptionalNullable(fieldNode);
    const base = goBaseType(inner);
    const isRefNillable =
      inner.kind === "array" ||
      inner.kind === "map" ||
      inner.kind === "json_any" ||
      inner.kind === "json_map";
    const needsPointer = (optional || nullable) && !isRefNillable;
    const goType = needsPointer ? `*${base}` : base;
    const omitempty = optional || nullable;
    return { goType, omitempty };
  }

  // Structs
  for (const obj of registry.objects) {
    if (obj.description) {
      lines.push(`// ${obj.name}: ${obj.description}`);
    }
    const entries = Object.entries(obj.fields);
    if (entries.length === 0) {
      lines.push(`type ${obj.name} struct{}`);
      lines.push("");
      continue;
    }
    const rows = entries.map(([jsonKey, fieldNode]) => {
      const goField = toGoPascal(jsonKey);
      const { goType, omitempty } = goFieldType(fieldNode);
      const tag = omitempty
        ? `\`json:"${jsonKey},omitempty"\``
        : `\`json:"${jsonKey}"\``;
      return { goField, goType, tag };
    });
    const maxFieldLen = Math.max(...rows.map((r) => r.goField.length));
    const maxTypeLen = Math.max(...rows.map((r) => r.goType.length));
    lines.push(`type ${obj.name} struct {`);
    for (const r of rows) {
      const fPad = " ".repeat(maxFieldLen - r.goField.length);
      const tPad = " ".repeat(maxTypeLen - r.goType.length);
      lines.push(`\t${r.goField}${fPad} ${r.goType}${tPad} ${r.tag}`);
    }
    lines.push("}");
    lines.push("");
  }

  // Suppress unused import if somehow no json.RawMessage existed
  void enumMap;

  return lines.join("\n").replace(/\n+$/, "\n");
}

function emitCSharp(registry, { enumMap }) {
  const lines = [];
  lines.push("// <auto-generated />");
  lines.push("// Generated by scripts/gen-contracts.mjs; DO NOT EDIT.");
  lines.push("");
  lines.push("#nullable enable");
  lines.push("");
  lines.push("using System;");
  lines.push("using System.Collections.Generic;");
  lines.push("using System.Text.Json;");
  lines.push("using System.Text.Json.Serialization;");
  lines.push("");
  lines.push("namespace TinadecDenv.Contracts.Generated;");
  lines.push("");

  function csConstType(valueType) {
    switch (valueType) {
      case "uint8":
        return "byte";
      case "uint16":
        return "ushort";
      case "uint32":
        return "uint";
      case "int32":
        return "int";
      case "int64":
        return "long";
      case "string":
        return "string";
      default:
        return "string";
    }
  }

  // Constant classes
  for (const grp of registry.constants) {
    if (grp.description) {
      lines.push(`/// <summary>${escapeXmlText(grp.description)}</summary>`);
    }
    lines.push(`public static class ${grp.name}`);
    lines.push("{");
    const csType = csConstType(grp.valueType);
    for (const [k, v] of Object.entries(grp.entries)) {
      lines.push(
        `    public const ${csType} ${toCsPascal(k)} = ${formatCsHexOrValue(v, grp.valueType)};`,
      );
    }
    lines.push("}");
    lines.push("");
  }

  // Enum value classes
  for (const e of registry.enums) {
    lines.push(`public static class ${e.name}Values`);
    lines.push("{");
    const constNames = [];
    for (const val of e.values) {
      let cName = toCsPascal(val);
      if (cName === "AllValues" || cName === "IsValid") {
        cName = `${cName}Value`;
      }
      constNames.push(cName);
      lines.push(`    public const string ${cName} = ${JSON.stringify(val)};`);
    }
    lines.push(
      `    public static readonly IReadOnlyList<string> AllValues = new[] { ${constNames.join(", ")} };`,
    );
    lines.push(
      `    public static bool IsValid(string? value) => value switch { ${constNames.map((c) => `${c} => true`).join(", ")}, _ => false };`,
    );
    lines.push("}");
    lines.push("");
  }

  function csBaseType(node) {
    switch (node.kind) {
      case "string":
        return "string";
      case "int64":
        return "long";
      case "int32":
        return "int";
      case "uint32":
        return "uint";
      case "uint16":
        return "ushort";
      case "uint8":
        return "byte";
      case "float64":
        return "double";
      case "bool":
        return "bool";
      case "literal":
        if (typeof node.value === "boolean") return "bool";
        if (typeof node.value === "number") return "long";
        return "string";
      case "json_any":
        return "JsonElement";
      case "json_map":
        return "IReadOnlyDictionary<string, JsonElement>";
      case "array":
        return `IReadOnlyList<${csBaseType(node.item)}>`;
      case "map":
        return `IReadOnlyDictionary<string, ${csBaseType(node.value)}>`;
      case "ref":
        if (enumMap.has(node.target)) return "string";
        return node.target;
      default:
        throw new Error(`Unexpected node kind in C# type: ${node.kind}`);
    }
  }

  // Sealed records
  for (const obj of registry.objects) {
    if (obj.description) {
      lines.push(`/// <summary>${escapeXmlText(obj.description)}</summary>`);
    }
    lines.push(`public sealed record ${obj.name}`);
    lines.push("{");
    for (const [jsonKey, fieldNode] of Object.entries(obj.fields)) {
      const { optional, nullable, inner } = unwrapOptionalNullable(fieldNode);
      const baseType = csBaseType(inner);
      let propName = toCsPascal(jsonKey);
      if (propName === obj.name) {
        propName = `${propName}Value`;
      }
      const isNullable = optional || nullable;
      lines.push(`    [JsonPropertyName(${JSON.stringify(jsonKey)})]`);
      if (isNullable) {
        lines.push(`    public ${baseType}? ${propName} { get; init; }`);
      } else {
        lines.push(`    public required ${baseType} ${propName} { get; init; }`);
      }
    }
    lines.push("}");
    lines.push("");
  }

  // System.Text.Json Source Generation Context (zero reflection for NativeAOT & WASM AOT)
  lines.push("[JsonSourceGenerationOptions(");
  lines.push("    PropertyNamingPolicy = JsonKnownNamingPolicy.SnakeCaseLower,");
  lines.push("    DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]");
  for (const obj of registry.objects) {
    lines.push(`[JsonSerializable(typeof(${obj.name}))]`);
  }
  for (const extra of registry.extraCsSerializables ?? []) {
    lines.push(`[JsonSerializable(typeof(${extra}))]`);
  }
  lines.push("public partial class DenvJsonContext : JsonSerializerContext");
  lines.push("{");
  lines.push("}");
  lines.push("");

  return lines.join("\n").replace(/\n+$/, "\n");
}

function emitTypeScript(registry) {
  const lines = [];
  lines.push("// Code generated by scripts/gen-contracts.mjs; DO NOT EDIT.");
  lines.push("");

  // Constants
  for (const grp of registry.constants) {
    if (grp.description) {
      lines.push(`/** ${grp.description} */`);
    }
    lines.push(`export const ${grp.name} = {`);
    for (const [k, v] of Object.entries(grp.entries)) {
      lines.push(`  ${k}: ${formatLiteral(v)},`);
    }
    lines.push("} as const;");
    lines.push("");
  }

  // Enums
  for (const e of registry.enums) {
    lines.push(`export const ${e.name}Values = [`);
    for (const v of e.values) {
      lines.push(`  ${JSON.stringify(v)},`);
    }
    lines.push("] as const;");
    lines.push(`export type ${e.name} = (typeof ${e.name}Values)[number];`);
    lines.push("");
  }

  function tsBaseType(node) {
    switch (node.kind) {
      case "string":
        return "string";
      case "int64":
      case "int32":
      case "uint32":
      case "uint16":
      case "uint8":
      case "float64":
        return "number";
      case "bool":
        return "boolean";
      case "literal":
        return formatLiteral(node.value);
      case "json_any":
        return "unknown";
      case "json_map":
        return "Record<string, unknown>";
      case "array": {
        const inner = tsBaseType(node.item);
        return inner.includes(" ") ? `(${inner})[]` : `${inner}[]`;
      }
      case "map":
        return `Record<string, ${tsBaseType(node.value)}>`;
      case "ref":
        return node.target;
      default:
        throw new Error(`Unexpected node kind in TS type: ${node.kind}`);
    }
  }

  // Interfaces
  for (const obj of registry.objects) {
    if (obj.description) {
      lines.push(`/** ${obj.description} */`);
    }
    lines.push(`export interface ${obj.name} {`);
    for (const [jsonKey, fieldNode] of Object.entries(obj.fields)) {
      const { optional, nullable, inner } = unwrapOptionalNullable(fieldNode);
      const base = tsBaseType(inner);
      const fullType = nullable ? `${base} | null` : base;
      const optMark = optional ? "?" : "";
      lines.push(`  ${jsonKey}${optMark}: ${fullType};`);
    }
    lines.push("}");
    lines.push("");
  }

  // Route specs
  lines.push("export interface ApiRouteSpec {");
  lines.push("  readonly name: string;");
  lines.push('  readonly method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE" | "WS" | "SSE";');
  lines.push("  readonly path: string;");
  lines.push('  readonly scope: "official" | "channel" | "shared" | "local" | "core";');
  lines.push("  readonly request?: string;");
  lines.push("  readonly response?: string;");
  lines.push("}");
  lines.push("");
  lines.push("export const API_ROUTE_SPECS: readonly ApiRouteSpec[] = [");
  for (const r of registry.routes) {
    const parts = [
      `name: ${JSON.stringify(r.name)}`,
      `method: ${JSON.stringify(r.method)}`,
      `path: ${JSON.stringify(r.path)}`,
      `scope: ${JSON.stringify(r.scope)}`,
    ];
    if (r.request) parts.push(`request: ${JSON.stringify(r.request)}`);
    if (r.response) parts.push(`response: ${JSON.stringify(r.response)}`);
    lines.push(`  { ${parts.join(", ")} },`);
  }
  lines.push("] as const;");
  lines.push("");

  return lines.join("\n").replace(/\n+$/, "\n");
}

function normalizeLf(text) {
  return text.replace(/\r\n/g, "\n");
}

export async function generateContracts(options = {}) {
  const rootDir = resolve(options.rootDir ?? defaultRoot);
  const check = Boolean(options.check);

  const rootContractsEntry = resolve(rootDir, "packages/contracts/index.ts");
  const fallbackContractsEntry = resolve(defaultRoot, "packages/contracts/index.ts");
  const contractsEntry = existsSync(rootContractsEntry)
    ? rootContractsEntry
    : fallbackContractsEntry;

  const mod = await import(pathToFileURL(contractsEntry).href);
  const registry = mod.CONTRACT_REGISTRY;
  if (!registry) {
    throw new Error(`CONTRACT_REGISTRY not exported from ${contractsEntry}`);
  }

  const lookup = validateRegistry(registry);

  const goContent = normalizeLf(emitGo(registry, lookup));

  const outputs = [
    {
      relPath: "services/server/internal/protocol/gen_types.go",
      absPath: resolve(rootDir, "services/server/internal/protocol/gen_types.go"),
      content: goContent,
    },
    {
      relPath: "packages/denv-go/protocol/gen_types.go",
      absPath: resolve(rootDir, "packages/denv-go/protocol/gen_types.go"),
      content: goContent,
    },
    {
      relPath: "services/client-core/TinadecDenv.Contracts/Generated/Contracts.g.cs",
      absPath: resolve(
        rootDir,
        "services/client-core/TinadecDenv.Contracts/Generated/Contracts.g.cs",
      ),
      content: normalizeLf(emitCSharp(registry, lookup)),
    },
    {
      relPath: "packages/ui-core/src/generated/contracts.gen.ts",
      absPath: resolve(
        rootDir,
        "packages/ui-core/src/generated/contracts.gen.ts",
      ),
      content: normalizeLf(emitTypeScript(registry)),
    },
  ];

  const drifted = [];
  for (const out of outputs) {
    if (check) {
      if (!existsSync(out.absPath)) {
        drifted.push(`${out.relPath} (missing)`);
        continue;
      }
      const existing = normalizeLf(readFileSync(out.absPath, "utf8"));
      if (existing !== out.content) {
        drifted.push(`${out.relPath} (content differs)`);
      }
    } else {
      mkdirSync(dirname(out.absPath), { recursive: true });
      writeFileSync(out.absPath, out.content, "utf8");
    }
  }

  return {
    rootDir,
    check,
    drifted,
    outputs: outputs.map((o) => ({
      relPath: o.relPath,
      absPath: o.absPath,
      bytes: Buffer.byteLength(o.content, "utf8"),
    })),
  };
}

function parseCliArgs(argv) {
  let check = false;
  let rootDir = defaultRoot;
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--check") {
      check = true;
    } else if (arg === "--root") {
      const next = argv[i + 1];
      if (!next) {
        throw new Error("--root requires a directory argument");
      }
      rootDir = resolve(next);
      i++;
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return { check, rootDir };
}

const isMain =
  typeof process.argv[1] === "string" &&
  resolve(process.argv[1]) === resolve(scriptPath);

if (isMain) {
  try {
    const cli = parseCliArgs(process.argv.slice(2));
    const result = await generateContracts(cli);
    if (cli.check) {
      if (result.drifted.length > 0) {
        console.error("[gen-contracts] DRIFT DETECTED:");
        for (const item of result.drifted) {
          console.error(`  - ${item}`);
        }
        console.error("[gen-contracts] Run `bun run gen:contracts` to regenerate.");
        process.exit(1);
      }
      console.log(
        `[gen-contracts] OK: all ${result.outputs.length} generated contract files are up to date.`,
      );
    } else {
      for (const out of result.outputs) {
        console.log(`[gen-contracts] wrote ${out.relPath} (${out.bytes} bytes)`);
      }
    }
  } catch (err) {
    console.error(`[gen-contracts] ERROR: ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
function escapeXmlText(text) {
  return text.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');
}
