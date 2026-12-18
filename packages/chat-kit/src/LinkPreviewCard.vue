<script setup lang="ts">
/**
 * Safe OpenGraph Link Preview Card (`@denv/chat-kit`, Phase 2 Pillar 3.2).
 *
 * Security invariants:
 * - Renders strictly plain-text title, description, siteName, and domain (ZERO `v-html`).
 * - Thumbnails are restricted to same-origin proxied URLs (`/api/v1/links/unfurl-image/...`)
 *   to prevent third-party IP/Referer leaks and secondary SSRF, with `referrerpolicy="no-referrer"`.
 * - Target URL is strictly validated (`http:` / `https:` only) and opens with `rel="noopener noreferrer"`.
 */
import { computed, ref } from 'vue'
import { ExternalLink, Globe } from '@lucide/vue'

export interface DenvLinkPreview {
  url: string
  title?: string | null
  description?: string | null
  siteName?: string | null
  imageUrl?: string | null
  faviconUrl?: string | null
  domain?: string | null
}

const props = withDefaults(defineProps<{
  preview: DenvLinkPreview
  compact?: boolean
  locale?: string
}>(), {
  compact: false,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  open: [url: string]
}>()

const thumbBroken = ref(false)
const isZh = computed(() => props.locale.startsWith('zh'))

const safeHref = computed<string | null>(() => {
  const raw = (props.preview.url ?? '').trim()
  if (!raw) return null
  try {
    const parsed = new URL(raw)
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return parsed.toString()
    }
    return null
  } catch {
    return null
  }
})

const resolvedDomain = computed(() => {
  if (props.preview.domain?.trim()) return props.preview.domain.trim()
  if (!safeHref.value) return ''
  try {
    return new URL(safeHref.value).hostname
  } catch {
    return ''
  }
})

/**
 * Only allow same-origin proxied image paths (e.g. `/api/v1/links/unfurl-image/{hash}`),
 * blocking arbitrary third-party hotlinks, `//` protocol-relative URLs, and `data:` SVGs.
 */
const safeProxiedImageUrl = computed<string | null>(() => {
  const raw = (props.preview.imageUrl ?? '').trim()
  if (!raw) return null
  if (raw.startsWith('/api/v1/links/unfurl-image/') && !raw.startsWith('//')) {
    return raw
  }
  return null
})

const displayTitle = computed(() =>
  props.preview.title?.trim() || resolvedDomain.value || safeHref.value || '',
)

function onCardClick(): void {
  if (safeHref.value) {
    emit('open', safeHref.value)
  }
}
</script>

<template>
  <a
    v-if="safeHref"
    class="denv-link-preview-card"
    :class="{ 'is-compact': compact, 'has-thumb': Boolean(safeProxiedImageUrl && !thumbBroken) }"
    :href="safeHref"
    target="_blank"
    rel="noopener noreferrer"
    referrerpolicy="no-referrer"
    data-testid="denv-link-preview-card"
    @click="onCardClick"
  >
    <div class="link-preview-copy">
      <div class="link-preview-site">
        <Globe :size="11" aria-hidden="true" />
        <span class="link-preview-site-name">{{ preview.siteName || resolvedDomain }}</span>
        <ExternalLink :size="11" class="link-preview-ext" aria-hidden="true" />
      </div>

      <strong class="link-preview-title" :title="displayTitle" data-testid="link-preview-title">
        {{ displayTitle }}
      </strong>

      <p v-if="preview.description && !compact" class="link-preview-desc" data-testid="link-preview-desc">
        {{ preview.description }}
      </p>
    </div>

    <div
      v-if="safeProxiedImageUrl && !thumbBroken"
      class="link-preview-thumb-wrap"
      data-testid="link-preview-thumb"
    >
      <img
        :src="safeProxiedImageUrl"
        :alt="displayTitle || (isZh ? '链接预览缩略图' : 'Link preview thumbnail')"
        class="link-preview-thumb"
        loading="lazy"
        referrerpolicy="no-referrer"
        @error="thumbBroken = true"
      />
    </div>
  </a>
</template>

<style scoped>
.denv-link-preview-card {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: stretch;
  gap: 10px;
  max-width: min(100%, 420px);
  padding: 9px 11px;
  border-radius: 10px;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  background: var(--surface-section, #f4f4f5);
  color: var(--text-primary, #18181b);
  text-decoration: none;
  box-sizing: border-box;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    border-color var(--duration-tap, 120ms) ease;
}

.denv-link-preview-card:hover {
  background: var(--surface-hover, #e4e4e7);
  border-color: var(--border-default, var(--accent-primary, #18181b));
}

.link-preview-copy {
  display: flex;
  flex-direction: column;
  gap: 3px;
  flex: 1 1 auto;
  min-width: 0;
}

.link-preview-site {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
  min-width: 0;
}

.link-preview-site svg {
  flex-shrink: 0;
}

.link-preview-site-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.link-preview-ext {
  opacity: 0.65;
}

.link-preview-title {
  font-size: 12.5px;
  font-weight: 600;
  line-height: 1.35;
  color: var(--text-primary);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.link-preview-desc {
  margin: 0;
  font-size: 11.5px;
  line-height: 1.4;
  color: var(--text-secondary);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.link-preview-thumb-wrap {
  flex: none;
  width: 72px;
  height: 72px;
  border-radius: 7px;
  overflow: hidden;
  border: 1px solid var(--border-muted, #e4e4e7);
  background: var(--surface-raised, #fafafa);
  align-self: center;
}

.link-preview-thumb {
  display: block;
  width: 100%;
  height: 100%;
  object-fit: cover;
}

@media (prefers-reduced-motion: reduce) {
  .denv-link-preview-card {
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-link-preview-card {
  transition: none;
}
</style>
