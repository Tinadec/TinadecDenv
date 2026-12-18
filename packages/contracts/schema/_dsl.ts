// Zero-dependency TypeScript Schema AST DSL for TinadecDenv contracts.
// Serves as the single source of truth for Go, C# NativeAOT/WASM, and TypeScript codegen.

export type PrimitiveKind =
  | "string"
  | "int64"
  | "int32"
  | "uint32"
  | "uint16"
  | "uint8"
  | "float64"
  | "bool"
  | "json_any"
  | "json_map";

export interface SchemaMeta {
  description?: string;
}

export interface StringSchema extends SchemaMeta {
  readonly kind: "string";
  readonly format?: string;
  readonly minLength?: number;
  readonly maxLength?: number;
  readonly pattern?: string;
}

export interface NumberSchema extends SchemaMeta {
  readonly kind: "int64" | "int32" | "uint32" | "uint16" | "uint8" | "float64";
}

export interface BoolSchema extends SchemaMeta {
  readonly kind: "bool";
}

export interface LiteralSchema extends SchemaMeta {
  readonly kind: "literal";
  readonly value: string | number | boolean;
}

export interface JsonAnySchema extends SchemaMeta {
  readonly kind: "json_any";
}

export interface JsonMapSchema extends SchemaMeta {
  readonly kind: "json_map";
}

export interface ArraySchema extends SchemaMeta {
  readonly kind: "array";
  readonly item: SchemaNode;
}

export interface MapSchema extends SchemaMeta {
  readonly kind: "map";
  readonly value: SchemaNode;
}

export interface EnumSchema<
  Name extends string = string,
  Values extends readonly string[] = readonly string[],
> extends SchemaMeta {
  readonly kind: "enum";
  readonly name: Name;
  readonly values: Values;
}

export interface RefSchema<Target extends string = string> extends SchemaMeta {
  readonly kind: "ref";
  readonly target: Target;
}

export interface OptionalSchema<Inner extends SchemaNode = SchemaNode> {
  readonly kind: "optional";
  readonly inner: Inner;
}

export interface NullableSchema<Inner extends SchemaNode = SchemaNode> {
  readonly kind: "nullable";
  readonly inner: Inner;
}

export interface ObjectSchema<
  Name extends string = string,
  Fields extends Record<string, SchemaNode> = Record<string, SchemaNode>,
> extends SchemaMeta {
  readonly kind: "object";
  readonly name: Name;
  readonly fields: Fields;
}

export type SchemaNode =
  | StringSchema
  | NumberSchema
  | BoolSchema
  | LiteralSchema
  | JsonAnySchema
  | JsonMapSchema
  | ArraySchema
  | MapSchema
  | EnumSchema
  | RefSchema
  | OptionalSchema
  | NullableSchema
  | ObjectSchema;

export interface RouteDef {
  readonly name: string;
  readonly method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE" | "WS" | "SSE";
  readonly path: string;
  readonly scope: "official" | "channel" | "shared" | "local" | "core";
  readonly request?: string;
  readonly response?: string;
  readonly description?: string;
}

export interface ConstantGroup {
  readonly name: string;
  readonly valueType: "uint8" | "uint16" | "uint32" | "int32" | "int64" | "string";
  readonly entries: Readonly<Record<string, string | number>>;
  readonly description?: string;
}

export const T = {
  String(opts: Omit<StringSchema, "kind"> = {}): StringSchema {
    return { kind: "string", ...opts };
  },
  Int64(opts: SchemaMeta = {}): NumberSchema {
    return { kind: "int64", ...opts };
  },
  Int32(opts: SchemaMeta = {}): NumberSchema {
    return { kind: "int32", ...opts };
  },
  UInt32(opts: SchemaMeta = {}): NumberSchema {
    return { kind: "uint32", ...opts };
  },
  UInt16(opts: SchemaMeta = {}): NumberSchema {
    return { kind: "uint16", ...opts };
  },
  UInt8(opts: SchemaMeta = {}): NumberSchema {
    return { kind: "uint8", ...opts };
  },
  Float64(opts: SchemaMeta = {}): NumberSchema {
    return { kind: "float64", ...opts };
  },
  Bool(opts: SchemaMeta = {}): BoolSchema {
    return { kind: "bool", ...opts };
  },
  Literal(value: string | number | boolean, opts: SchemaMeta = {}): LiteralSchema {
    return { kind: "literal", value, ...opts };
  },
  JsonAny(opts: SchemaMeta = {}): JsonAnySchema {
    return { kind: "json_any", ...opts };
  },
  JsonMap(opts: SchemaMeta = {}): JsonMapSchema {
    return { kind: "json_map", ...opts };
  },
  Array(item: SchemaNode, opts: SchemaMeta = {}): ArraySchema {
    return { kind: "array", item, ...opts };
  },
  Map(value: SchemaNode, opts: SchemaMeta = {}): MapSchema {
    return { kind: "map", value, ...opts };
  },
  Enum<const Name extends string, const Values extends readonly string[]>(
    name: Name,
    values: Values,
    opts: SchemaMeta = {},
  ): EnumSchema<Name, Values> {
    return { kind: "enum", name, values, ...opts };
  },
  Ref<const Target extends string>(target: Target, opts: SchemaMeta = {}): RefSchema<Target> {
    return { kind: "ref", target, ...opts };
  },
  Optional<const Inner extends SchemaNode>(inner: Inner): OptionalSchema<Inner> {
    return { kind: "optional", inner };
  },
  Nullable<const Inner extends SchemaNode>(inner: Inner): NullableSchema<Inner> {
    return { kind: "nullable", inner };
  },
  Object<const Name extends string, const Fields extends Record<string, SchemaNode>>(
    name: Name,
    fields: Fields,
    opts: SchemaMeta = {},
  ): ObjectSchema<Name, Fields> {
    return { kind: "object", name, fields, ...opts };
  },
} as const;
