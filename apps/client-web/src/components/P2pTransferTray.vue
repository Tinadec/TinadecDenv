<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  ArrowDownToLine,
  ArrowUpRight,
  Check,
  FileText,
  X,
} from '@lucide/vue'
import {
  acceptIncomingP2pTransfer,
  cancelP2pTransfer,
  dismissP2pTransfer,
  p2pTransfers,
  rejectIncomingP2pTransfer,
  type P2pTransferItem,
} from '../lib/p2pTransfer'

const { locale } = useI18n()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx += 1
  }
  return `${val >= 10 || idx === 0 ? Math.round(val) : val.toFixed(1)} ${units[idx]}`
}

function formatStatus(item: P2pTransferItem): string {
  switch (item.status) {
    case 'hashing':
    case 'offering':
    case 'connecting':
      return copy('正在发送…', 'Preparing…')
    case 'pending_accept':
      return copy('收到文件', 'Incoming file')
    case 'transferring':
      return isZh.value
        ? `${item.progressPct}%，${formatBytes(item.speedBytesPerSec)}/s`
        : `${item.progressPct}%, ${formatBytes(item.speedBytesPerSec)}/s`
    case 'verifying':
      return copy('正在校验文件…', 'Verifying…')
    case 'completed':
      return copy('传输完成', 'Completed')
    case 'fallback_ready':
    case 'falling_back':
      return copy('正在上传文件…', 'Uploading file…')
    case 'fallback_sent':
      return copy('已发送', 'Sent')
    case 'rejected':
      return copy('对方已拒绝', 'Declined')
    case 'cancelled':
      return copy('已取消', 'Cancelled')
    default:
      return copy('传输失败', 'Transfer failed')
  }
}
function handleDismissOrCancel(item: P2pTransferItem): void {
  if (item.status === 'pending_accept') {
    rejectIncomingP2pTransfer(item.id)
    return
  }
  if (['hashing', 'offering', 'connecting', 'transferring', 'verifying'].includes(item.status)) {
    cancelP2pTransfer(item.id)
    return
  }
  dismissP2pTransfer(item.id)
}
</script>

<template>
  <!-- Floating File Transfer Progress Pill -->
  <aside
    v-if="p2pTransfers.length > 0"
    class="transfer-tray"
    data-testid="file-transfer-tray"
    :aria-label="copy('文件传输', 'File Transfers')"
  >
    <div class="transfer-tray-header">
      <FileText :size="13" aria-hidden="true" />
      <span>{{ copy('文件传输', 'File Transfers') }}</span>
    </div>
    <div
      v-for="item in p2pTransfers"
      :key="item.id"
      class="transfer-item"
      :data-testid="`file-transfer-item-${item.id}`"
    >
      <div class="transfer-item-head">
        <ArrowUpRight v-if="item.direction === 'outgoing'" :size="13" aria-hidden="true" />
        <ArrowDownToLine v-else :size="13" aria-hidden="true" />
        <strong class="transfer-item-name">{{ item.fileName }}</strong>
        <span class="transfer-item-size">{{ formatBytes(item.sizeBytes) }}</span>
        <button
          type="button"
          class="transfer-icon-btn"
          :title="copy('关闭', 'Dismiss')"
          @click="handleDismissOrCancel(item)"
        >
          <X :size="12" aria-hidden="true" />
        </button>
      </div>

      <div class="transfer-item-meta">
        <span>{{ item.peerName }}</span>
        <span class="transfer-meta-sep" aria-hidden="true">{{ isZh ? '，' : ',' }}</span>
        <span>{{ formatStatus(item) }}</span>
      </div>

      <div class="transfer-progress-track">
        <div class="transfer-progress-fill" :style="{ width: `${item.progressPct}%` }" />
      </div>

      <div
        v-if="item.status === 'pending_accept' || (item.status === 'completed' && item.downloadUrl)"
        class="transfer-item-actions"
      >
        <template v-if="item.status === 'pending_accept'">
          <button
            type="button"
            class="transfer-btn transfer-btn--primary"
            data-testid="file-transfer-accept-btn"
            @click="acceptIncomingP2pTransfer(item.id)"
          >
            <Check :size="12" aria-hidden="true" />
            <span>{{ copy('接收', 'Accept') }}</span>
          </button>
          <button
            type="button"
            class="transfer-btn"
            data-testid="file-transfer-reject-btn"
            @click="rejectIncomingP2pTransfer(item.id)"
          >
            <X :size="12" aria-hidden="true" />
            <span>{{ copy('拒绝', 'Decline') }}</span>
          </button>
        </template>

        <a
          v-else-if="item.status === 'completed' && item.downloadUrl"
          :href="item.downloadUrl"
          :download="item.fileName"
          class="transfer-btn transfer-btn--primary"
          data-testid="file-transfer-save-btn"
        >
          <ArrowDownToLine :size="12" aria-hidden="true" />
          <span>{{ copy('保存文件', 'Save File') }}</span>
        </a>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.transfer-tray {
  pointer-events: auto;
  width: min(328px, calc(100vw - 24px));
  max-height: 45vh;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px;
  border-radius: 14px;
  border: 1px solid var(--material-floating-border, var(--border-card));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
}

.transfer-tray-header {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
  white-space: nowrap;
}

.transfer-tray-header svg,
.transfer-item-head svg,
.transfer-btn svg,
.transfer-icon-btn svg {
  flex-shrink: 0;
}

.transfer-item {
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  padding: 9px 10px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.transfer-item-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  font-size: 12px;
}

.transfer-item-name {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.transfer-item-size {
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
}

.transfer-item-meta {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px;
  font-size: 11px;
  color: var(--text-secondary);
}

.transfer-meta-sep {
  margin-right: 2px;
}

.transfer-progress-track {
  height: 4px;
  border-radius: 999px;
  background: var(--surface-hover);
  overflow: hidden;
}

.transfer-progress-fill {
  height: 100%;
  border-radius: 999px;
  background: var(--accent-primary);
  transition: width 160ms ease;
}

.transfer-item-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  gap: 6px;
}

.transfer-btn,
.transfer-icon-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  white-space: nowrap;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-button);
  color: var(--text-primary);
  font-size: 12px;
  cursor: pointer;
  text-decoration: none;
  padding: 5px 10px;
}

.transfer-btn--primary {
  background: var(--bg-primary-button);
  border-color: var(--bg-primary-button);
  color: var(--text-on-primary);
}

.transfer-icon-btn {
  width: 24px;
  height: 24px;
  padding: 0;
  border: none;
  background: transparent;
  color: var(--text-muted);
}

.transfer-icon-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}
</style>
