// Office's default palette is monochrome, so --accent-primary is ink and would
// render some avatars as plain grey next to coloured ones. The tint rotation
// uses only the semantic accents, which stay coloured in every preset.
const AVATAR_ACCENTS = [
  'var(--accent-info)',
  'var(--accent-success)',
  'var(--accent-warning)',
  'var(--accent-recovery)',
] as const

// Stable per-id tint so the same person keeps the same colour across reloads.
export function avatarAccent(seed: string): string {
  let hash = 0
  for (let i = 0; i < seed.length; i += 1) {
    hash = (hash * 31 + seed.charCodeAt(i)) >>> 0
  }
  return AVATAR_ACCENTS[hash % AVATAR_ACCENTS.length]
}

export function avatarInitial(name: string): string {
  const trimmed = name.trim()
  return trimmed === '' ? '?' : Array.from(trimmed)[0].toUpperCase()
}
