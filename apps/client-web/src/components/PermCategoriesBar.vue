<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ChevronDown, ChevronRight, FolderKanban, Lock, Plus, Trash2 } from '@lucide/vue'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { type CategoryDto } from '../lib/policy'
import { requestJson } from '../lib/realApi'
import { currentBaseRole } from '../lib/sessionBoot'
import { useWorkspaceStore } from '../stores/workspace'

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const workspace = useWorkspaceStore()
const isAdmin = computed(() => currentBaseRole.value === 'owner' || currentBaseRole.value === 'admin')

const open = ref(false)
const showAdd = ref(false)
const items = ref<CategoryDto[]>([])
const newName = ref('')
const busy = ref(false)
const err = ref('')

async function load(): Promise<void> {
  if (!workspace.activeChannelId) return
  err.value = ''
  try {
    const res = await requestJson<{ items: CategoryDto[] }>('/api/v1/permissions/categories')
    items.value = res.items ?? []
  } catch {
    items.value = []
  }
}

async function createCategory(): Promise<void> {
  const name = newName.value.trim()
  if (!name || busy.value) return
  busy.value = true
  err.value = ''
  try {
    await requestJson<CategoryDto>('/api/v1/permissions/categories', {
      method: 'POST',
      body: { name, sort_order: items.value.length, is_private: false },
    })
    newName.value = ''
    showAdd.value = false
    open.value = true
    await load()
  } catch (e) {
    err.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function removeCategory(id: string): Promise<void> {
  if (busy.value) return
  busy.value = true
  try {
    await requestJson(`/api/v1/permissions/categories/${encodeURIComponent(id)}`, { method: 'DELETE' })
    items.value = items.value.filter((c) => c.id !== id)
  } catch (e) {
    err.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

watch(() => workspace.activeChannelId, () => {
  void load()
}, { immediate: true })
</script>

<template>
  <section v-if="items.length > 0 || isAdmin" class="cat-wrap" data-testid="perm-categories-bar">
    <div class="cat-head">
      <button type="button" class="cat-toggle" @click="open = !open">
        <ChevronDown v-if="open" :size="12" aria-hidden="true" />
        <ChevronRight v-else :size="12" aria-hidden="true" />
        <FolderKanban :size="12" aria-hidden="true" />
        <span>{{ copy('分组分类', 'Categories') }} ({{ items.length }})</span>
      </button>
      <UiButton
        v-if="isAdmin"
        variant="ghost"
        size="xs"
        :aria-label="copy('新建分类', 'New category')"
        @click="showAdd = !showAdd; open = true"
      >
        <Plus :size="12" />
      </UiButton>
    </div>

    <div v-if="open" class="cat-body">
      <p v-if="err" class="cat-err" role="alert">{{ err }}</p>
      <div v-if="showAdd && isAdmin" class="cat-add-row">
        <UiInput v-model="newName" :placeholder="copy('分类名称…', 'Category name…')" @keydown.enter="createCategory" />
        <UiButton variant="outline" size="xs" :disabled="busy || !newName.trim()" @click="createCategory">
          {{ copy('创建', 'Add') }}
        </UiButton>
      </div>
      <p v-if="!items.length" class="cat-empty">
        {{ copy('暂无分组分类，可点击右上角创建（支持继承权限）。', 'No categories yet.') }}
      </p>
      <ul v-else class="cat-list">
        <li v-for="c in items" :key="c.id" class="cat-row">
          <span class="cat-name">
            <Lock v-if="c.is_private" :size="11" aria-hidden="true" />
            <span>{{ c.name }}</span>
          </span>
          <UiButton v-if="isAdmin" variant="ghost" size="xs" :disabled="busy" @click="removeCategory(c.id)">
            <Trash2 :size="11" />
          </UiButton>
        </li>
      </ul>
    </div>
  </section>
</template>

<style scoped>
.cat-wrap { padding: 4px 8px 2px; border-top: 1px solid var(--border-muted); }
.cat-head { display: flex; align-items: center; justify-content: space-between; gap: 4px; }
.cat-toggle { display: inline-flex; align-items: center; gap: 5px; background: none; border: 0; padding: 3px 2px; font-size: 11px; font-weight: 600; color: var(--text-secondary); cursor: pointer; }
.cat-body { display: flex; flex-direction: column; gap: 4px; padding: 4px 0 6px; }
.cat-add-row { display: flex; gap: 4px; align-items: center; }
.cat-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 2px; }
.cat-row { display: flex; align-items: center; justify-content: space-between; gap: 4px; padding: 2px 4px; border-radius: 6px; font-size: 12px; color: var(--text-primary); }
.cat-name { display: inline-flex; align-items: center; gap: 4px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cat-empty { margin: 0; font-size: 11px; color: var(--text-muted); }
.cat-err { margin: 0; font-size: 11px; color: var(--accent-danger, #ef4444); }
</style>
