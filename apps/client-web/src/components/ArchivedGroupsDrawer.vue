<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Archive, ArchiveRestore, ChevronDown, ChevronRight } from '@lucide/vue'
import { UiButton } from '@denv/tinadec-ui/ui'
import { listArchivedConversations } from '../lib/p1Api'
import { patchConversation } from '../lib/realApi'
import { useWorkspaceStore } from '../stores/workspace'

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const workspace = useWorkspaceStore()

const expanded = ref(false)
const loading = ref(false)
const busyId = ref('')
const items = ref<Array<{ id: string; title: string; kind: string; topic?: string }>>([])

async function toggle(): Promise<void> {
  expanded.value = !expanded.value
  if (!expanded.value) return
  loading.value = true
  try {
    const res = await listArchivedConversations()
    items.value = res.items ?? []
  } catch {
    items.value = []
  } finally {
    loading.value = false
  }
}

async function restore(id: string): Promise<void> {
  if (busyId.value) return
  busyId.value = id
  try {
    await patchConversation(id, { archived: false })
    items.value = items.value.filter((c) => c.id !== id)
    if (workspace.activeSpaceId && workspace.activeSpaceId !== 'home') {
      void workspace.enterWorkspace(workspace.activeSpaceId)
    }
  } finally {
    busyId.value = ''
  }
}
</script>

<template>
  <div class="agd-wrap" data-testid="archived-groups-drawer">
    <button type="button" class="agd-toggle" @click="toggle">
      <ChevronDown v-if="expanded" :size="12" aria-hidden="true" />
      <ChevronRight v-else :size="12" aria-hidden="true" />
      <Archive :size="12" aria-hidden="true" />
      <span>{{ copy('已归档群聊', 'Archived groups') }}</span>
    </button>
    <div v-if="expanded" class="agd-body">
      <p v-if="loading" class="agd-muted">{{ copy('加载中…', 'Loading…') }}</p>
      <p v-else-if="!items.length" class="agd-muted">{{ copy('暂无可管理的已归档群聊', 'No archived groups') }}</p>
      <div v-for="item in items" :key="item.id" class="agd-row">
        <span class="agd-title">{{ item.title }}</span>
        <UiButton variant="ghost" size="xs" :disabled="busyId === item.id" @click="restore(item.id)">
          <ArchiveRestore :size="12" />
          <span>{{ copy('恢复', 'Restore') }}</span>
        </UiButton>
      </div>
    </div>
  </div>
</template>

<style scoped>
.agd-wrap { padding: 4px 8px; border-top: 1px solid var(--border-subtle); }
.agd-toggle { width: 100%; display: flex; align-items: center; gap: 6px; padding: 5px 6px; border: 0; background: transparent; color: var(--text-secondary); font-size: 11.5px; cursor: pointer; border-radius: 6px; }
.agd-toggle:hover { background: var(--bg-hover, rgba(128,128,128,0.08)); color: var(--text-primary); }
.agd-body { padding: 2px 4px 6px; display: flex; flex-direction: column; gap: 4px; }
.agd-muted { font-size: 11px; color: var(--text-secondary); margin: 2px 4px; }
.agd-row { display: flex; align-items: center; justify-content: space-between; gap: 6px; padding: 2px 4px; font-size: 12px; }
.agd-title { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text-secondary); }
</style>
