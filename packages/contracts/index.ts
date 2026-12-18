export * from "./schema/_dsl.ts";
export * from "./schema/common.schema.ts";
export * from "./schema/auth.schema.ts";
export * from "./schema/hub.schema.ts";
export * from "./schema/channel.schema.ts";
export * from "./schema/perm.schema.ts";
export * from "./schema/work.schema.ts";
export * from "./schema/node_bus.schema.ts";
export * from "./schema/canvas.schema.ts";
export * from "./schema/rtc_notify_conn.schema.ts";
export * from "./wire/frame.ts";
export * from "./wire/opcodes.ts";
export * from "./rest/routes.ts";
export * from "./rest/local_api.ts";
export * from "./rest/core_bridge.ts";

import { AUTH_ENUMS, AUTH_OBJECTS } from "./schema/auth.schema.ts";
import { CANVAS_ENUMS, CANVAS_OBJECTS } from "./schema/canvas.schema.ts";
import { CHANNEL_ENUMS, CHANNEL_OBJECTS } from "./schema/channel.schema.ts";
import { COMMON_CONSTANTS, COMMON_ENUMS, COMMON_OBJECTS } from "./schema/common.schema.ts";
import { HUB_ENUMS, HUB_OBJECTS } from "./schema/hub.schema.ts";
import { NODE_BUS_CONSTANTS, NODE_BUS_ENUMS, NODE_BUS_OBJECTS } from "./schema/node_bus.schema.ts";
import { PERM_ENUMS, PERM_OBJECTS } from "./schema/perm.schema.ts";
import { RTC_NOTIFY_CONN_ENUMS, RTC_NOTIFY_CONN_OBJECTS } from "./schema/rtc_notify_conn.schema.ts";
import { WORK_ENUMS, WORK_OBJECTS } from "./schema/work.schema.ts";
import { WIRE_CONSTANTS } from "./wire/frame.ts";
import { WIRE_ENUMS, WIRE_OBJECTS, WIRE_OPCODE_CONSTANTS } from "./wire/opcodes.ts";
import {
  CORE_BRIDGE_COLLECTION_SERIALIZABLES,
  CORE_BRIDGE_CONSTANTS,
  CORE_BRIDGE_ENUMS,
  CORE_BRIDGE_OBJECTS,
} from "./rest/core_bridge.ts";
import { LOCAL_API_CONSTANTS, LOCAL_API_ENUMS, LOCAL_API_OBJECTS } from "./rest/local_api.ts";
import { API_ROUTES, ROUTE_CONSTANTS } from "./rest/routes.ts";

export const CONTRACT_REGISTRY = {
  constants: [
    ...COMMON_CONSTANTS,
    ...NODE_BUS_CONSTANTS,
    ...WIRE_CONSTANTS,
    ...WIRE_OPCODE_CONSTANTS,
    ...LOCAL_API_CONSTANTS,
    ...CORE_BRIDGE_CONSTANTS,
    ...ROUTE_CONSTANTS,
  ],
  enums: [
    ...COMMON_ENUMS,
    ...AUTH_ENUMS,
    ...HUB_ENUMS,
    ...CHANNEL_ENUMS,
    ...PERM_ENUMS,
    ...WORK_ENUMS,
    ...NODE_BUS_ENUMS,
    ...CANVAS_ENUMS,
    ...RTC_NOTIFY_CONN_ENUMS,
    ...WIRE_ENUMS,
    ...LOCAL_API_ENUMS,
    ...CORE_BRIDGE_ENUMS,
  ],
  objects: [
    ...COMMON_OBJECTS,
    ...AUTH_OBJECTS,
    ...HUB_OBJECTS,
    ...CHANNEL_OBJECTS,
    ...PERM_OBJECTS,
    ...WORK_OBJECTS,
    ...NODE_BUS_OBJECTS,
    ...CANVAS_OBJECTS,
    ...RTC_NOTIFY_CONN_OBJECTS,
    ...WIRE_OBJECTS,
    ...LOCAL_API_OBJECTS,
    ...CORE_BRIDGE_OBJECTS,
  ],
  routes: API_ROUTES,
  extraCsSerializables: CORE_BRIDGE_COLLECTION_SERIALIZABLES,
} as const;
