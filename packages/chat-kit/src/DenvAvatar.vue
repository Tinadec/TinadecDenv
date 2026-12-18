<script lang="ts">
import type { DenvAvatarEntityKind, DenvCharacterId, DenvInkId } from './avatarCatalog'

export interface DenvAvatarIdentity {
  id?: string | null
  name?: string | null
  avatar?: string | null
  kind?: DenvAvatarEntityKind | null
}
</script>

<script setup lang="ts">
/**
 * Shared DS-Bot-style avatar component for TinadecDenv (Agents, Bots, Users, and Channels).
 *
 * Pure Props/Events component (zero store dependencies; ready for `@denv/chat-kit`):
 * 1. Custom uploaded photo (`data:image/...`, `blob:`, `http(s)://`, `/api/...`, `img:<uuid>`)
 *    -> crisp square/circle `<img>` with automatic fallback on load error.
 * 2. Built-in DS-Bot vector character (`vector:<shape>:<color>`, explicit `shape`, or default for
 *    `kind="agent" | "bot"`) -> 100x100 SVG silhouette with eye cutouts + theme-aware ink palette.
 * 3. Human user / Channel without custom photo or vector override -> curated-ink initial badge
 *    (or subtle UserRound glyph when nameless).
 */
import { computed, ref, watch } from 'vue'
import { UserRound } from '@lucide/vue'
import {
  DENV_CHARACTERS,
  DENV_INKS,
  inkCssVar,
  inkSwatchBackground,
  nextAvatarMaskId,
  resolveDenvAvatar,
  resolveInkId,
} from './avatarCatalog'

const props = withDefaults(defineProps<{
  /** Shorthand entity object carrying id / name / avatar / kind. */
  entity?: DenvAvatarIdentity | null
  /** Explicit ID used for deterministic character & ink hashing. */
  id?: string | null
  /** Display name used for user/channel initials and fallback hashing. */
  name?: string | null
  /** Stored avatar value (`vector:<shape>:<color>`, `img:<uuid>`, URL/data-URL, or empty). */
  avatar?: string | null
  /** Entity kind: `'agent' | 'bot'` default to DS-Bot vector silhouette; `'user' | 'channel'` default to initial badge. */
  kind?: DenvAvatarEntityKind
  /** Direct image URL/data-URL override (e.g. instant local preview while editing in Settings). */
  imageSrc?: string | null
  /** Explicit built-in vector character override (e.g. character picker swatches). */
  shape?: DenvCharacterId | string | null
  /** Explicit ink palette id (`indigo`, `aurora`, ...) or `#RRGGBB` hex override. */
  color?: DenvInkId | string | null
  /** Optional custom attachment URL base path for `img:<uuid>` keys. */
  imageBasePath?: string
  /** Square pixel dimension (width = height). */
  size?: number
  /** Accessible label. When empty, the avatar is decorative (`aria-hidden="true"`). */
  alt?: string
  /** Corner radius style: `'rounded'` (soft squircle) or `'circle'`. */
  rounded?: 'rounded' | 'circle'
}>(), {
  entity: null,
  id: null,
  name: null,
  avatar: null,
  kind: 'agent',
  imageSrc: null,
  shape: null,
  color: null,
  imageBasePath: '/api/v1/attachments',
  size: 32,
  alt: '',
  rounded: 'rounded',
})

const maskId = nextAvatarMaskId()
const gradId = `${maskId}-g`
const brokenImageSrc = ref('')

const effectiveKind = computed<DenvAvatarEntityKind>(() => props.entity?.kind ?? props.kind)

const resolved = computed(() => resolveDenvAvatar({
  avatar: props.avatar ?? props.entity?.avatar ?? null,
  id: props.id ?? props.entity?.id ?? null,
  name: props.name ?? props.entity?.name ?? null,
  kind: effectiveKind.value,
  imageSrc: props.imageSrc,
  shape: props.shape,
  color: props.color,
  imageBasePath: props.imageBasePath,
}))

watch(
  () => (resolved.value.kind === 'image' ? resolved.value.src : ''),
  (src) => {
    if (src && src !== brokenImageSrc.value) brokenImageSrc.value = ''
  },
)

const activeImageSrc = computed<string | null>(() => {
  if (resolved.value.kind !== 'image') return null
  return resolved.value.src !== brokenImageSrc.value ? resolved.value.src : null
})

const renderMode = computed<'image' | 'vector' | 'initial'>(() => {
  if (activeImageSrc.value) return 'image'
  if (resolved.value.kind === 'initial') return 'initial'
  if (resolved.value.kind === 'image') {
    return effectiveKind.value === 'user' || effectiveKind.value === 'channel' ? 'initial' : 'vector'
  }
  return 'vector'
})

const vectorLook = computed(() => {
  if (resolved.value.kind === 'vector') {
    return { shape: resolved.value.shape, color: resolved.value.color }
  }
  return resolved.value.fallback
})

const initialText = computed(() => {
  if (resolved.value.kind === 'initial' || resolved.value.kind === 'image') {
    return resolved.value.initial
  }
  return ''
})

const initialColor = computed(() => {
  if (resolved.value.kind === 'initial') return resolved.value.color
  return vectorLook.value.color
})

const characterDef = computed(() => DENV_CHARACTERS[vectorLook.value.shape])

const gradientStops = computed(() => {
  const inkId = resolveInkId(vectorLook.value.color)
  if (!inkId) return null
  return DENV_INKS[inkId].gradient ?? null
})

const svgFill = computed(() => (
  gradientStops.value ? `url(#${gradId})` : inkCssVar(vectorLook.value.color)
))

const boxStyle = computed(() => ({
  width: `${props.size}px`,
  height: `${props.size}px`,
  '--da-size': `${props.size}px`,
  '--da-accent': inkCssVar(initialColor.value),
  '--da-swatch': inkSwatchBackground(initialColor.value),
  fontSize: `${Math.max(10, Math.round(props.size * 0.42))}px`,
}))

function onImageError() {
  if (resolved.value.kind === 'image') {
    brokenImageSrc.value = resolved.value.src
  }
}
</script>

<template>
  <span
    class="denv-avatar"
    :class="[
      `denv-avatar--${renderMode}`,
      `denv-avatar--${rounded}`,
      `denv-avatar--kind-${effectiveKind}`,
    ]"
    :style="boxStyle"
    :data-avatar-kind="effectiveKind"
    :data-avatar-mode="renderMode"
    :data-avatar-shape="renderMode === 'vector' ? vectorLook.shape : undefined"
    :data-avatar-ink="renderMode === 'vector' ? vectorLook.color : initialColor"
    :role="alt ? 'img' : undefined"
    :aria-label="alt || undefined"
    :aria-hidden="alt ? undefined : 'true'"
  >
    <img
      v-if="renderMode === 'image' && activeImageSrc"
      class="denv-avatar-photo"
      :src="activeImageSrc"
      :alt="alt"
      draggable="false"
      @error="onImageError"
    />

    <span v-else-if="renderMode === 'initial'" class="denv-avatar-initial">
      <template v-if="initialText">{{ initialText }}</template>
      <UserRound v-else :size="Math.max(12, Math.round(size * 0.5))" aria-hidden="true" />
    </span>

    <svg
      v-else
      class="denv-avatar-svg"
      viewBox="0 0 100 100"
      aria-hidden="true"
    >
      <defs>
        <linearGradient
          v-if="gradientStops"
          :id="gradId"
          gradientUnits="userSpaceOnUse"
          x1="18"
          y1="10"
          x2="78"
          y2="92"
        >
          <stop
            v-for="([offset, stopColor], index) in gradientStops"
            :key="index"
            :offset="offset"
            :stop-color="stopColor"
          />
        </linearGradient>
        <mask :id="maskId" maskUnits="userSpaceOnUse" x="-100" y="-100" width="300" height="300">
          <rect x="-100" y="-100" width="300" height="300" fill="#ffffff" />
          <g fill="#000000">
            <g
              v-for="([cx, cy, w, h, tilt], index) in characterDef.eyes"
              :key="index"
              :transform="`translate(${cx} ${cy}) rotate(${tilt})`"
            >
              <rect
                :x="-w / 2"
                :y="-h / 2"
                :width="w"
                :height="h"
                :rx="w / 2"
              />
            </g>
          </g>
        </mask>
      </defs>
      <g :mask="`url(#${maskId})`" fill-rule="evenodd">
        <path :d="characterDef.body" :fill="svgFill" />
        <path
          v-for="(paint, index) in characterDef.paints ?? []"
          :key="index"
          :d="paint.d"
          :fill="paint.fill"
          :fill-opacity="paint.opacity"
        />
      </g>
    </svg>
  </span>
</template>

<style scoped>
.denv-avatar {
  /* Light-theme curated ink tokens (aligned 1:1 with TinadecOffice CompanionAvatar) */
  --da-ink-indigo: #4d6bfe;
  --da-ink-cobalt: #2563eb;
  --da-ink-cyan: #06b6d4;
  --da-ink-emerald: #10b981;
  --da-ink-amber: #ffb020;
  --da-ink-tangerine: #ff6b1a;
  --da-ink-coral: #ff3e51;
  --da-ink-rose: #f43f85;
  --da-ink-violet: #8b5cf6;
  --da-ink-brown: #9a6b44;
  --da-ink-slate: #64748b;
  --da-ink-ink: #141416;
  --da-ink-aurora: #00b8d4;

  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 auto;
  vertical-align: middle;
  user-select: none;
}

:global(:root[data-theme='dark']) .denv-avatar,
:global(.dark) .denv-avatar {
  --da-ink-indigo: #6a84ff;
  --da-ink-cobalt: #3b82f6;
  --da-ink-cyan: #22d3ee;
  --da-ink-emerald: #34d399;
  --da-ink-amber: #f59e0b;
  --da-ink-tangerine: #ff8a2e;
  --da-ink-coral: #ff5a7a;
  --da-ink-rose: #fb7185;
  --da-ink-violet: #a78bfa;
  --da-ink-brown: #b6885e;
  --da-ink-slate: #94a3b8;
  --da-ink-ink: #f1f2f4;
  --da-ink-aurora: #2ee6e0;
}

.denv-avatar--image,
.denv-avatar--initial {
  overflow: hidden;
  border-radius: 28%;
}

.denv-avatar--image.denv-avatar--circle,
.denv-avatar--initial.denv-avatar--circle {
  border-radius: 9999px;
}

.denv-avatar--image {
  background: var(--surface-raised, transparent);
}

/* Initial badges keep their per-identity ink so people stay tellable apart,
   but at a whisper: a light wash and ink-tinted text, no coloured ring. On a
   monochrome shell, full-strength swatches were the loudest thing on screen. */
.denv-avatar--initial {
  background: color-mix(in srgb, var(--da-accent, var(--accent-primary)) 11%, var(--surface-raised, transparent));
  border: 1px solid color-mix(in srgb, var(--da-accent, var(--accent-primary)) 10%, var(--border-muted, transparent));
  color: color-mix(in srgb, var(--da-accent, var(--accent-primary)) 72%, var(--text-primary, currentColor));
  font-weight: 600;
  line-height: 1;
}

.denv-avatar-initial {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  height: 100%;
}

.denv-avatar-photo {
  display: block;
  width: 100%;
  height: 100%;
  object-fit: cover;
  pointer-events: none;
}

.denv-avatar-svg {
  display: block;
  width: 100%;
  height: 100%;
  overflow: visible;
  pointer-events: none;
}
</style>
