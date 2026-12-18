import { dotnet } from './dotnet.js';

const IDB_DB_NAME = 'tinadec_denv_cache_v1';
const IDB_DB_VERSION = 1;
const IDB_STORES = [
  'endpoints',
  'conversations',
  'messages',
  'sync_cursors',
  'exec_cursors',
  'outbox',
  'today_inbox',
  'p2p_parts_meta',
  'p2p_chunks',
  'secrets',
];

let exportsApi = null;
let bootPromise = null;
let tickInFlight = false;
let tickIntervalId = null;

const pendingMessages = [];
const activeSockets = new Map();
const reconnectTimers = new Map();
const channelConfigs = new Map();

let dbPromise = null;

function openCacheDb() {
  if (dbPromise) return dbPromise;
  dbPromise = new Promise((resolve, reject) => {
    const req = indexedDB.open(IDB_DB_NAME, IDB_DB_VERSION);
    req.onupgradeneeded = () => {
      const db = req.result;
      if (!db.objectStoreNames.contains('endpoints')) {
        db.createObjectStore('endpoints', { keyPath: 'channel_id' });
      }
      if (!db.objectStoreNames.contains('conversations')) {
        const s = db.createObjectStore('conversations', { keyPath: 'id' });
        s.createIndex('by_channel', 'channel_id', { unique: false });
      }
      if (!db.objectStoreNames.contains('messages')) {
        const s = db.createObjectStore('messages', { keyPath: 'id' });
        s.createIndex('by_channel_conv', ['channel_id', 'conversation_id'], { unique: false });
      }
      if (!db.objectStoreNames.contains('sync_cursors')) {
        const s = db.createObjectStore('sync_cursors', { keyPath: 'key' });
        s.createIndex('by_channel', 'channel_id', { unique: false });
      }
      if (!db.objectStoreNames.contains('exec_cursors')) {
        db.createObjectStore('exec_cursors', { keyPath: 'channel_id' });
      }
      if (!db.objectStoreNames.contains('outbox')) {
        const s = db.createObjectStore('outbox', { keyPath: 'local_id' });
        s.createIndex('by_channel', 'channel_id', { unique: false });
      }
      if (!db.objectStoreNames.contains('today_inbox')) {
        db.createObjectStore('today_inbox', { keyPath: 'id' });
      }
      if (!db.objectStoreNames.contains('p2p_parts_meta')) {
        db.createObjectStore('p2p_parts_meta', { keyPath: 'transfer_id' });
      }
      if (!db.objectStoreNames.contains('p2p_chunks')) {
        const s = db.createObjectStore('p2p_chunks', { keyPath: 'key' });
        s.createIndex('by_transfer', 'transfer_id', { unique: false });
      }
      if (!db.objectStoreNames.contains('secrets')) {
        db.createObjectStore('secrets', { keyPath: 'key' });
      }
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error ?? new Error('Failed to open IndexedDB'));
  });
  return dbPromise;
}

function idbReq(request) {
  return new Promise((resolve, reject) => {
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error ?? new Error('IndexedDB request failed'));
  });
}

function idbTxDone(tx) {
  return new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve();
    tx.onerror = () => reject(tx.error ?? new Error('IndexedDB transaction failed'));
    tx.onabort = () => reject(tx.error ?? new Error('IndexedDB transaction aborted'));
  });
}

async function handleIdbCall(op, argsJson) {
  const args = argsJson ? JSON.parse(argsJson) : {};
  const db = await openCacheDb();

  switch (op) {
    case 'endpoints.upsert': {
      const tx = db.transaction('endpoints', 'readwrite');
      tx.objectStore('endpoints').put(args);
      await idbTxDone(tx);
      return 'null';
    }
    case 'endpoints.get': {
      const tx = db.transaction('endpoints', 'readonly');
      const row = await idbReq(tx.objectStore('endpoints').get(args.channel_id));
      return JSON.stringify(row ?? null);
    }
    case 'endpoints.list': {
      const tx = db.transaction('endpoints', 'readonly');
      const rows = await idbReq(tx.objectStore('endpoints').getAll());
      return JSON.stringify(rows ?? []);
    }
    case 'conversations.upsert': {
      const tx = db.transaction('conversations', 'readwrite');
      tx.objectStore('conversations').put(args);
      await idbTxDone(tx);
      return 'null';
    }
    case 'conversations.list': {
      const tx = db.transaction('conversations', 'readonly');
      const rows = await idbReq(tx.objectStore('conversations').index('by_channel').getAll(args.channel_id));
      rows.sort((a, b) => (b.updated_at ?? 0) - (a.updated_at ?? 0));
      return JSON.stringify(rows);
    }
    case 'messages.upsert': {
      const tx = db.transaction('messages', 'readwrite');
      tx.objectStore('messages').put(args);
      await idbTxDone(tx);
      return 'null';
    }
    case 'messages.list': {
      const tx = db.transaction('messages', 'readonly');
      const rows = await idbReq(
        tx.objectStore('messages').index('by_channel_conv').getAll([args.channel_id, args.conversation_id]),
      );
      const afterSeq = args.after_seq ?? 0;
      const limit = args.limit > 0 ? args.limit : 100;
      const filtered = rows
        .filter((m) => (m.seq ?? 0) > afterSeq)
        .sort((a, b) => (a.seq ?? 0) - (b.seq ?? 0))
        .slice(0, limit);
      return JSON.stringify(filtered);
    }
    case 'sync_cursors.get': {
      const key = `${args.channel_id}::${args.conversation_id}`;
      const tx = db.transaction('sync_cursors', 'readonly');
      const row = await idbReq(tx.objectStore('sync_cursors').get(key));
      return JSON.stringify({ seq: row ? row.after_seq : 0 });
    }
    case 'sync_cursors.set': {
      const key = `${args.channel_id}::${args.conversation_id}`;
      const tx = db.transaction('sync_cursors', 'readwrite');
      tx.objectStore('sync_cursors').put({
        key,
        channel_id: args.channel_id,
        conversation_id: args.conversation_id,
        after_seq: args.seq,
      });
      await idbTxDone(tx);
      return 'null';
    }
    case 'sync_cursors.list': {
      const tx = db.transaction('sync_cursors', 'readonly');
      const rows = await idbReq(tx.objectStore('sync_cursors').index('by_channel').getAll(args.channel_id));
      return JSON.stringify(
        rows.map((r) => ({ conversation_id: r.conversation_id, after_seq: r.after_seq })),
      );
    }
    case 'exec_cursors.get': {
      const tx = db.transaction('exec_cursors', 'readonly');
      const row = await idbReq(tx.objectStore('exec_cursors').get(args.channel_id));
      return JSON.stringify({ exec_cursor: row ? row.exec_cursor : 0 });
    }
    case 'exec_cursors.set': {
      const tx = db.transaction('exec_cursors', 'readwrite');
      tx.objectStore('exec_cursors').put({
        channel_id: args.channel_id,
        exec_cursor: args.exec_cursor,
      });
      await idbTxDone(tx);
      return 'null';
    }
    case 'outbox.enqueue':
    case 'outbox.update': {
      const tx = db.transaction('outbox', 'readwrite');
      tx.objectStore('outbox').put(args);
      await idbTxDone(tx);
      return 'null';
    }
    case 'outbox.get_by_local_id': {
      const tx = db.transaction('outbox', 'readonly');
      const row = await idbReq(tx.objectStore('outbox').get(args.local_id));
      return JSON.stringify(row ?? null);
    }
    case 'outbox.get_by_client_msg_id': {
      const tx = db.transaction('outbox', 'readonly');
      const rows = await idbReq(tx.objectStore('outbox').getAll());
      const found = rows.find(
        (r) => r.conversation_id === args.conversation_id && r.client_msg_id === args.client_msg_id,
      );
      return JSON.stringify(found ?? null);
    }
    case 'outbox.get_pending': {
      const tx = db.transaction('outbox', 'readonly');
      const rows = args.channel_id
        ? await idbReq(tx.objectStore('outbox').index('by_channel').getAll(args.channel_id))
        : await idbReq(tx.objectStore('outbox').getAll());
      // OutboxState: Sending = 0, Uncertain = 1
      const pending = rows
        .filter((r) => r.state === 0 || r.state === 1)
        .sort((a, b) => (a.created_at_ms ?? 0) - (b.created_at_ms ?? 0));
      return JSON.stringify(pending);
    }
    case 'outbox.delete': {
      const tx = db.transaction('outbox', 'readwrite');
      tx.objectStore('outbox').delete(args.local_id);
      await idbTxDone(tx);
      return 'null';
    }
    case 'today_inbox.upsert': {
      const tx = db.transaction('today_inbox', 'readwrite');
      tx.objectStore('today_inbox').put(args);
      await idbTxDone(tx);
      return 'null';
    }
    case 'today_inbox.remove': {
      const tx = db.transaction('today_inbox', 'readwrite');
      tx.objectStore('today_inbox').delete(args.item_id);
      await idbTxDone(tx);
      return 'null';
    }
    case 'today_inbox.get': {
      const tx = db.transaction('today_inbox', 'readonly');
      const rows = await idbReq(tx.objectStore('today_inbox').getAll());
      const mentions = [];
      const pending_approvals = [];
      const due_today_tasks = [];
      for (const item of rows) {
        if (item.kind === 'mention') mentions.push(item);
        else if (item.kind === 'approval') pending_approvals.push(item);
        else if (item.kind === 'work_item') due_today_tasks.push(item);
      }
      return JSON.stringify({
        mentions,
        pending_approvals,
        due_today_tasks,
        updated_at: Date.now(),
      });
    }
    case 'p2p_meta.save': {
      const tx = db.transaction('p2p_parts_meta', 'readwrite');
      tx.objectStore('p2p_parts_meta').put({
        transfer_id: args.transfer_id,
        meta_json: args.meta_json,
      });
      await idbTxDone(tx);
      return 'null';
    }
    case 'p2p_meta.get': {
      const tx = db.transaction('p2p_parts_meta', 'readonly');
      const row = await idbReq(tx.objectStore('p2p_parts_meta').get(args.transfer_id));
      return JSON.stringify({ meta_json: row ? row.meta_json : null });
    }
    case 'p2p_meta.delete': {
      const tx = db.transaction('p2p_parts_meta', 'readwrite');
      tx.objectStore('p2p_parts_meta').delete(args.transfer_id);
      await idbTxDone(tx);
      return 'null';
    }
    case 'secrets.get': {
      const tx = db.transaction('secrets', 'readonly');
      const row = await idbReq(tx.objectStore('secrets').get(args.key));
      return JSON.stringify({
        key: args.key,
        value: row ? row.value : null,
        found: Boolean(row),
      });
    }
    case 'secrets.set': {
      const tx = db.transaction('secrets', 'readwrite');
      tx.objectStore('secrets').put({ key: args.key, value: args.value });
      await idbTxDone(tx);
      return 'null';
    }
    case 'secrets.delete': {
      const tx = db.transaction('secrets', 'readwrite');
      tx.objectStore('secrets').delete(args.key);
      await idbTxDone(tx);
      return 'null';
    }
    default:
      throw new Error(`Unsupported IDB operation: ${op}`);
  }
}

async function getOpfsRoot() {
  if (typeof navigator === 'undefined' || !navigator.storage || typeof navigator.storage.getDirectory !== 'function') {
    return null;
  }
  try {
    return await navigator.storage.getDirectory();
  } catch {
    return null;
  }
}

async function opfsWriteChunk(transferId, chunkIndex, chunkSizeBytes, data) {
  const bytes = data instanceof Uint8Array ? data : new Uint8Array(data);
  const root = await getOpfsRoot();
  if (root) {
    try {
      const partsDir = await root.getDirectoryHandle('denv_p2p_parts', { create: true });
      const fileHandle = await partsDir.getFileHandle(`${transferId}.part`, { create: true });
      if (typeof fileHandle.createSyncAccessHandle === 'function') {
        const access = await fileHandle.createSyncAccessHandle();
        try {
          if (access.write(bytes, { at: chunkIndex * chunkSizeBytes }) !== bytes.length) {
            throw new Error('Incomplete OPFS write');
          }
          access.flush();
          return;
        } finally {
          access.close();
        }
      }
      const writable = await fileHandle.createWritable({ keepExistingData: true });
      try {
        await writable.seek(chunkIndex * chunkSizeBytes);
        await writable.write(bytes);
      } finally {
        await writable.close();
      }
      return;
    } catch {
      // Fallback to IndexedDB p2p_chunks below.
    }
  }

  const db = await openCacheDb();
  const tx = db.transaction('p2p_chunks', 'readwrite');
  tx.objectStore('p2p_chunks').put({
    key: `${transferId}::${chunkIndex}`,
    transfer_id: transferId,
    chunk_index: chunkIndex,
    data: new Uint8Array(bytes),
  });
  await idbTxDone(tx);
}

function bytesToBase64(bytes) {
  if (!bytes || bytes.length === 0) return '';
  let binary = '';
  const chunkSize = 0x8000;
  for (let i = 0; i < bytes.length; i += chunkSize) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunkSize));
  }
  return btoa(binary);
}

async function opfsReadChunk(transferId, chunkIndex, chunkSizeBytes, expectedLength) {
  const db = await openCacheDb();
  const row = await idbReq(db.transaction('p2p_chunks').objectStore('p2p_chunks').get(`${transferId}::${chunkIndex}`));
  if (row) return bytesToBase64(row.data);
  const root = await getOpfsRoot();
  if (root) {
    try {
      const partsDir = await root.getDirectoryHandle('denv_p2p_parts', { create: false });
      const fileHandle = await partsDir.getFileHandle(`${transferId}.part`, { create: false });
      if (typeof fileHandle.createSyncAccessHandle === 'function') {
        const access = await fileHandle.createSyncAccessHandle();
        try {
          const buf = new Uint8Array(expectedLength);
          const read = access.read(buf, { at: chunkIndex * chunkSizeBytes });
          return read === expectedLength ? bytesToBase64(buf) : '';
        } finally {
          access.close();
        }
      }
      const file = await fileHandle.getFile();
      const slice = file.slice(chunkIndex * chunkSizeBytes, chunkIndex * chunkSizeBytes + expectedLength);
      const ab = await slice.arrayBuffer();
      return ab.byteLength === expectedLength ? bytesToBase64(new Uint8Array(ab)) : '';
    } catch {}
  }
  return '';
}

async function opfsFinalize(transferId, sanitizedFileName) {
  const targetName = `${transferId}_${sanitizedFileName}`;
  const db = await openCacheDb();
  const row = await idbReq(db.transaction('p2p_parts_meta').objectStore('p2p_parts_meta').get(transferId));
  const meta = JSON.parse(row.meta_json);
  async function verify(file) {
    if (file.size !== meta.size_bytes) throw new Error('Incomplete P2P file');
    const bytes = await file.arrayBuffer();
    const hash = await crypto.subtle.digest('SHA-256', bytes);
    const hex = Array.from(new Uint8Array(hash), byte => byte.toString(16).padStart(2, '0')).join('');
    if (hex !== meta.file_sha256_hex.toLowerCase()) throw new Error('P2P file SHA-256 mismatch');
    return bytes;
  }
  const chunks = await idbReq(db.transaction('p2p_chunks').objectStore('p2p_chunks').index('by_transfer').getAll(transferId));
  const root = await getOpfsRoot();
  let partFile;
  if (root && chunks.length < meta.chunk_count) {
    try {
      const partsDir = await root.getDirectoryHandle('denv_p2p_parts', { create: false });
      const partHandle = await partsDir.getFileHandle(`${transferId}.part`, { create: false });
      partFile = await partHandle.getFile();
    } catch (error) { if (error.name !== 'NotFoundError') throw error; }
    if (partFile && !chunks.length) {
      await verify(partFile);
      const inboxDir = await root.getDirectoryHandle('denv_p2p_inbox', { create: true });
      const finalHandle = await inboxDir.getFileHandle(targetName, { create: true });
      const writable = await finalHandle.createWritable();
      await writable.write(partFile);
      await writable.close();
      await opfsDeletePart(transferId);
      return `opfs://denv_p2p_inbox/${targetName}`;
    }
  }
  const byIndex = new Map(chunks.map(chunk => [chunk.chunk_index, chunk.data]));
  const parts = Array.from({ length: meta.chunk_count }, (_, index) => {
    const offset = index * meta.chunk_size_bytes;
    const end = Math.min(offset + meta.chunk_size_bytes, meta.size_bytes);
    const part = byIndex.get(index) ?? partFile?.slice(offset, end);
    if (!part || (part.byteLength ?? part.size) !== end - offset) throw new Error(`Missing P2P chunk ${index}`);
    return part;
  });
  const file = new File(parts, sanitizedFileName);
  const url = URL.createObjectURL(new File([await verify(file)], sanitizedFileName));
  await opfsDeletePart(transferId);
  return url;
}

async function opfsDeletePart(transferId) {
  const root = await getOpfsRoot();
  if (root) {
    try {
      const partsDir = await root.getDirectoryHandle('denv_p2p_parts', { create: false });
      await partsDir.removeEntry(`${transferId}.part`).catch(() => {});
    } catch {
      // Ignore
    }
  }
  const db = await openCacheDb();
  const tx = db.transaction('p2p_chunks', 'readwrite');
  const rows = await idbReq(tx.objectStore('p2p_chunks').index('by_transfer').getAllKeys(transferId));
  for (const key of rows) {
    tx.objectStore('p2p_chunks').delete(key);
  }
  await idbTxDone(tx);
}

function clearReconnectTimer(channelId) {
  const timer = reconnectTimers.get(channelId);
  if (timer) {
    clearTimeout(timer);
    reconnectTimers.delete(channelId);
  }
}

function scheduleReconnect(channelId, delayMs) {
  clearReconnectTimer(channelId);
  const wsUrl = channelConfigs.get(channelId);
  if (!wsUrl) return;
  const clampedMs = Math.max(50, Math.round(delayMs));
  const timer = setTimeout(() => {
    reconnectTimers.delete(channelId);
    wsConnect(channelId, wsUrl).catch(() => {});
  }, clampedMs);
  reconnectTimers.set(channelId, timer);
}

async function wsConnect(channelId, wsUrl) {
  clearReconnectTimer(channelId);
  channelConfigs.set(channelId, wsUrl);

  const existing = activeSockets.get(channelId);
  if (existing) {
    activeSockets.delete(channelId);
    try {
      existing.close(1000, 'reconnecting');
    } catch {
      // Ignore
    }
  }

  const ws = new WebSocket(wsUrl);
  ws.binaryType = 'arraybuffer';
  activeSockets.set(channelId, ws);

  ws.onopen = async () => {
    if (activeSockets.get(channelId) !== ws || !exportsApi) return;
    try {
      await exportsApi.OnWebSocketOpened(channelId, Date.now());
    } catch (err) {
      self.postMessage({
        type: 'worker.error',
        channel_id: channelId,
        code: 'ws_open_failed',
        message: String(err),
      });
    }
  };

  ws.onmessage = async (ev) => {
    if (activeSockets.get(channelId) !== ws || !exportsApi) return;
    let bytes;
    if (ev.data instanceof ArrayBuffer) {
      bytes = new Uint8Array(ev.data);
    } else if (ev.data instanceof Blob) {
      bytes = new Uint8Array(await ev.data.arrayBuffer());
    } else if (typeof ev.data === 'string') {
      bytes = new TextEncoder().encode(ev.data);
    } else {
      return;
    }

    try {
      const resJson = await exportsApi.OnWebSocketBinaryMessage(channelId, bytes, Date.now());
      const res = JSON.parse(resJson);
      if (res && typeof res.reconnect_delay_ms === 'number') {
        scheduleReconnect(channelId, res.reconnect_delay_ms);
      }
    } catch (err) {
      self.postMessage({
        type: 'worker.error',
        channel_id: channelId,
        code: 'ws_message_failed',
        message: String(err),
      });
    }
  };

  ws.onclose = async (ev) => {
    if (activeSockets.get(channelId) === ws) {
      activeSockets.delete(channelId);
    }
    if (!exportsApi) return;
    try {
      const resJson = await exportsApi.OnWebSocketClosed(channelId, ev.code ?? 1000, ev.reason ?? '', Date.now());
      const res = JSON.parse(resJson);
      if (res && typeof res.reconnect_delay_ms === 'number') {
        scheduleReconnect(channelId, res.reconnect_delay_ms);
      }
    } catch {
      // Ignore
    }
  };

  ws.onerror = () => {
    // onclose handles reconnect transition cleanly
  };
}

async function wsSendBinary(channelId, frameBytes) {
  const ws = activeSockets.get(channelId);
  if (!ws || ws.readyState !== WebSocket.OPEN) {
    throw new Error(`WebSocket for channel '${channelId}' is not open.`);
  }
  const bytes = frameBytes instanceof Uint8Array ? frameBytes : new Uint8Array(frameBytes);
  ws.send(bytes);
}

async function wsClose(channelId, closeCode, reason) {
  clearReconnectTimer(channelId);
  const ws = activeSockets.get(channelId);
  if (ws) {
    activeSockets.delete(channelId);
    try {
      ws.close(closeCode || 1000, reason || '');
    } catch {
      // Ignore
    }
  }
}

async function httpFetchJson(requestJson) {
  try {
    const req = JSON.parse(requestJson);
    const resp = await fetch(req.url, {
      method: req.method || 'GET',
      headers: req.headers || undefined,
      body: req.body || undefined,
    });
    const bodyText = await resp.text();
    return JSON.stringify({
      status: resp.status,
      ok: resp.ok,
      body_text: bodyText,
    });
  } catch (err) {
    return JSON.stringify({
      status: 0,
      ok: false,
      body_text: String(err),
    });
  }
}

async function ensureBooted() {
  if (exportsApi) return exportsApi;
  if (!bootPromise) {
    bootPromise = (async () => {
      const runtime = await dotnet
        .withDiagnosticTracing(false)
        .create();

      runtime.setModuleImports('denv_host', {
        EmitWorkerEvent: (eventJson) => {
          try {
            self.postMessage(JSON.parse(eventJson));
          } catch {
            self.postMessage({ type: 'worker.error', code: 'invalid_event_json', message: eventJson });
          }
        },
        WsConnectAsync: (channelId, wsUrl) => wsConnect(channelId, wsUrl),
        WsSendBinaryAsync: (channelId, frameBytes) => wsSendBinary(channelId, frameBytes),
        WsCloseAsync: (channelId, closeCode, reason) => wsClose(channelId, closeCode, reason),
        IdbCallAsync: (op, argsJson) => handleIdbCall(op, argsJson),
        OpfsWriteChunkAsync: (transferId, chunkIndex, chunkSizeBytes, data) =>
          opfsWriteChunk(transferId, chunkIndex, chunkSizeBytes, data),
        OpfsReadChunkAsync: (transferId, chunkIndex, chunkSizeBytes, expectedLength) =>
          opfsReadChunk(transferId, chunkIndex, chunkSizeBytes, expectedLength),
        OpfsFinalizeAsync: (transferId, sanitizedFileName) =>
          opfsFinalize(transferId, sanitizedFileName),
        OpfsDeletePartAsync: (transferId) => opfsDeletePart(transferId),
        HttpFetchJsonAsync: (requestJson) => httpFetchJson(requestJson),
      });

      const assemblyExports = await runtime.getAssemblyExports('TinadecDenv.WasmWorker');
      exportsApi = assemblyExports.TinadecDenv.WasmWorker.Interop.WorkerExports;

      if (!tickIntervalId) {
        tickIntervalId = setInterval(async () => {
          if (tickInFlight || !exportsApi) return;
          tickInFlight = true;
          try {
            const tickJson = await exportsApi.Tick(Date.now());
            const tick = JSON.parse(tickJson);
            if (tick && Array.isArray(tick.reconnect_triggers)) {
              for (const trg of tick.reconnect_triggers) {
                if (trg && trg.channel_id && typeof trg.delay_ms === 'number') {
                  scheduleReconnect(trg.channel_id, trg.delay_ms);
                }
              }
            }
          } catch {
            // Keep tick timer alive
          } finally {
            tickInFlight = false;
          }
        }, 1000);
      }

      return exportsApi;
    })();
  }
  return bootPromise;
}

async function handleIncomingMessage(msg) {
  const api = await ensureBooted();

  // Direct structured command envelope: { op, request_id?, channel_id?, data }
  if (msg && typeof msg.op === 'string') {
    const requestId = msg.request_id ?? msg.requestId;
    const envelope = requestId && !msg.request_id ? { ...msg, request_id: requestId } : msg;
    const respJson = await api.DispatchCommandJson(JSON.stringify(envelope));
    const resp = JSON.parse(respJson);
    if (requestId) {
      self.postMessage({ type: 'worker.command_response', ...resp });
    }
    return;
  }

  // Convenience flat message routing
  if (!msg || typeof msg.type !== 'string') {
    return;
  }

  switch (msg.type) {
    case 'init': {
      const config = {
        user_id: msg.user_id ?? msg.userId ?? '',
        device_id: msg.device_id ?? msg.deviceId ?? '',
        client_kind: 'pwa_wasm',
        device_role: 'viewer',
        channel_id: msg.channel_id ?? msg.channelId ?? 'chn_default',
        endpoint_url: msg.endpoint_url ?? msg.endpointUrl ?? msg.wsUrl ?? '',
        ws_url: msg.wsUrl ?? msg.ws_url ?? '',
        token: msg.token ?? '',
        auto_connect: Boolean(msg.wsUrl || msg.ws_url || msg.endpoint_url || msg.endpointUrl),
      };
      await api.Init(JSON.stringify(config));
      break;
    }
    case 'send_im': {
      const requestId = msg.request_id ?? msg.requestId;
      const cmd = {
        op: 'im.send',
        request_id: requestId,
        channel_id: msg.channel_id ?? 'chn_default',
        data: {
          channel_id: msg.channel_id ?? 'chn_default',
          force_offline: Boolean(msg.forceOffline ?? msg.force_offline),
          payload: msg.payload ?? {
            client_msg_id: msg.client_msg_id ?? `cmsg_${Date.now()}`,
            conversation_id: msg.conversation_id ?? 'cnv_general',
            kind: msg.kind ?? 'text',
            body: msg.body_text ?? msg.body ?? '',
          },
        },
      };
      const respJson = await api.DispatchCommandJson(JSON.stringify(cmd));
      if (requestId) {
        const resp = JSON.parse(respJson);
        self.postMessage({ type: 'worker.command_response', ...resp });
      }
      break;
    }
    case 'spawn_core': {
      const requestId = msg.request_id ?? msg.requestId;
      const respJson = await api.DispatchCommandJson(JSON.stringify({
        op: 'core.spawn_requested',
        request_id: requestId,
        channel_id: msg.channel_id,
      }));
      if (requestId) {
        const resp = JSON.parse(respJson);
        self.postMessage({ type: 'worker.command_response', ...resp });
      }
      break;
    }
    case 'decode_raw_frame': {
      const raw = msg.buffer instanceof ArrayBuffer
        ? new Uint8Array(msg.buffer)
        : msg.bytes instanceof Uint8Array
          ? msg.bytes
          : new Uint8Array(0);
      const decodedJson = api.DecodeFrame(raw);
      const decoded = JSON.parse(decodedJson);
      if (!decoded.ok && decoded.error) {
        self.postMessage({
          type: 'worker.error',
          code: decoded.error.code,
          message: decoded.error.message,
        });
      } else {
        self.postMessage({
          type: 'worker.decoded_frame',
          ...decoded,
        });
      }
      break;
    }
    default: {
      const requestId = msg.request_id ?? msg.requestId;
      const respJson = await api.DispatchCommandJson(JSON.stringify({
        op: msg.type,
        request_id: requestId,
        channel_id: msg.channel_id,
        data: msg.data ?? msg,
      }));
      if (requestId) {
        const resp = JSON.parse(respJson);
        self.postMessage({ type: 'worker.command_response', ...resp });
      }
      break;
    }
  }
}

let processingQueue = false;
async function drainQueue() {
  if (processingQueue) return;
  processingQueue = true;
  try {
    while (pendingMessages.length > 0) {
      const next = pendingMessages.shift();
      try {
        await handleIncomingMessage(next);
      } catch (err) {
        self.postMessage({
          type: 'worker.error',
          code: 'worker_command_failed',
          message: String(err),
        });
      }
    }
  } finally {
    processingQueue = false;
  }
}

self.onmessage = (ev) => {
  pendingMessages.push(ev.data);
  drainQueue();
};

// Pre-warm .NET WebAssembly runtime immediately on Worker load.
ensureBooted().catch((err) => {
  self.postMessage({
    type: 'worker.error',
    code: 'wasm_boot_failed',
    message: String(err),
  });
});
