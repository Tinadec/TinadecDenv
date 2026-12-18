import { ref, watch } from 'vue'

export interface DenvUserProfile {
  displayName: string
  bio: string
  /** Empty = monogram initial, `vector:<shape>:<ink>`, or `data:image/...` / URL. */
  avatar: string
}

const STORAGE_KEY = 'denv_user_profile_v1'

const DEFAULT_PROFILE: DenvUserProfile = {
  displayName: 'You',
  bio: '',
  avatar: '',
}

function readProfile(): DenvUserProfile {
  if (typeof localStorage === 'undefined') return { ...DEFAULT_PROFILE }
  const raw = localStorage.getItem(STORAGE_KEY)
  if (!raw) return { ...DEFAULT_PROFILE }
  try {
    const parsed = JSON.parse(raw) as Partial<DenvUserProfile>
    return {
      displayName: typeof parsed.displayName === 'string' && parsed.displayName.trim() !== ''
        ? parsed.displayName
        : DEFAULT_PROFILE.displayName,
      bio: typeof parsed.bio === 'string' ? parsed.bio : '',
      avatar: typeof parsed.avatar === 'string' ? parsed.avatar : '',
    }
  } catch {
    return { ...DEFAULT_PROFILE }
  }
}

const userProfile = ref<DenvUserProfile>(readProfile())

watch(
  userProfile,
  (next) => {
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
    } catch {
      // Ignore quota / private browsing storage failures.
    }
  },
  { deep: true },
)

export function useUserProfile() {
  function updateProfile(patch: Partial<DenvUserProfile>): void {
    userProfile.value = {
      ...userProfile.value,
      ...patch,
    }
  }

  function resetAvatar(): void {
    userProfile.value = { ...userProfile.value, avatar: '' }
  }

  return {
    userProfile,
    updateProfile,
    resetAvatar,
  }
}
