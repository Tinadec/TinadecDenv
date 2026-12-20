import { computed, ref, watch } from 'vue'
import {
  joinedChannels,
  updateChannelEntryStatus,
  type JoinedChannelEntry,
} from './channelRegistry'
import { fetchOfficeCompanionsForServer, type SyncedCompanionDto } from './officeBridge'
import { listDirectoryMembers, type DirectoryMemberDto } from './realApi'

export interface AggregatedHumanMember extends DirectoryMemberDto {
  channelEntryId: string
  channelName: string
  channelBaseUrl: string
  hostMode: 'selfhost' | 'official'
}

export interface AggregatedCompanion extends SyncedCompanionDto {
  channelEntryId: string
  channelName: string
  channelBaseUrl: string
  hostMode: 'selfhost' | 'official'
}

export interface ChannelDirectoryError {
  requiresLogin?: boolean
  channelEntryId: string
  channelName: string
  message: string
}

export const globalHumanMembers = ref<AggregatedHumanMember[]>([])
export const globalCompanions = ref<AggregatedCompanion[]>([])
export const globalDirectoryLoading = ref(false)
export const globalDirectoryErrors = ref<Record<string, ChannelDirectoryError>>({})

export const globalDirectoryErrorList = computed(() =>
  Object.values(globalDirectoryErrors.value),
)

let directoryGeneration = 0

watch(() => JSON.stringify(joinedChannels.value.map((entry) => [entry.id, entry.userId])), () => {
  directoryGeneration++
  globalHumanMembers.value = []
  globalCompanions.value = []
  globalDirectoryLoading.value = false
  globalDirectoryErrors.value = {}
}, { flush: 'sync' })

/**
 * Fetches directory members and synced Office AI companions across ALL joined
 * channels/servers in parallel.
 *
 * Isolation rule: if one server is offline or returns an error, its isolated
 * error is surfaced in `globalDirectoryErrors[ch.id]` and that channel's
 * online indicator is updated, WITHOUT breaking or clearing other channels!
 */
export async function refreshGlobalDirectory(
  channels: readonly JoinedChannelEntry[] = joinedChannels.value,
): Promise<void> {
  const generation = ++directoryGeneration
  if (channels.length === 0) {
    globalHumanMembers.value = []
    globalCompanions.value = []
    globalDirectoryErrors.value = {}
    globalDirectoryLoading.value = false
    return
  }

  globalDirectoryLoading.value = true
  const nextErrors: Record<string, ChannelDirectoryError> = {}
  const humansByChannel = new Map<string, AggregatedHumanMember[]>()
  const compsByChannel = new Map<string, AggregatedCompanion[]>()

  // Seed maps with previously loaded items so a transient failure on one channel preserves its last data
  for (const prev of globalHumanMembers.value) {
    const arr = humansByChannel.get(prev.channelEntryId) ?? []
    arr.push(prev)
    humansByChannel.set(prev.channelEntryId, arr)
  }
  for (const prev of globalCompanions.value) {
    const arr = compsByChannel.get(prev.channelEntryId) ?? []
    arr.push(prev)
    compsByChannel.set(prev.channelEntryId, arr)
  }

  await Promise.allSettled(
    channels.map(async (ch) => {
      if (!ch.accessToken) {
        nextErrors[ch.id] = {
          channelEntryId: ch.id,
          channelName: ch.name,
          message: 'Not signed in to this channel',
        }
        updateChannelEntryStatus(ch.id, { online: false, lastError: 'Not signed in' })
        return
      }

      const [membersRes, compsRes] = await Promise.allSettled([
        listDirectoryMembers({}, { baseUrl: ch.baseUrl, token: ch.accessToken, channelId: ch.channelId }),
        fetchOfficeCompanionsForServer(ch.baseUrl, ch.accessToken, ch.spaceId, ch.channelId),
      ])

      if (generation !== directoryGeneration) return
      const requiresLogin = [membersRes, compsRes].some((res) => res.status === 'rejected' && res.reason?.status === 401)
      const errs: string[] = []

      if (membersRes.status === 'fulfilled') {
        humansByChannel.set(
          ch.id,
          (membersRes.value.items ?? []).map((m) => ({
            ...m,
            channelEntryId: ch.id,
            channelName: ch.name,
            channelBaseUrl: ch.baseUrl,
            hostMode: ch.hostMode,
          })),
        )
      } else {
        errs.push(
          membersRes.reason instanceof Error
            ? membersRes.reason.message
            : String(membersRes.reason),
        )
      }

      if (compsRes.status === 'fulfilled') {
        compsByChannel.set(
          ch.id,
          (compsRes.value.items ?? [])
            .filter((c) => c.sync_enabled !== false)
            .map((c) => ({
              ...c,
              channelEntryId: ch.id,
              channelName: ch.name,
              channelBaseUrl: ch.baseUrl,
              hostMode: ch.hostMode,
            })),
        )
      } else {
        errs.push(
          compsRes.reason instanceof Error
            ? compsRes.reason.message
            : String(compsRes.reason),
        )
      }

      if (errs.length > 0) {
        const msg = requiresLogin ? 'Sign in again' : errs[0]!
        nextErrors[ch.id] = {
          requiresLogin,
          channelEntryId: ch.id,
          channelName: ch.name,
          message: msg,
        }
        updateChannelEntryStatus(ch.id, {
          online: membersRes.status === 'fulfilled',
          lastError: msg,
        })
      } else {
        updateChannelEntryStatus(ch.id, { online: true, lastError: null })
      }
    }),
  )

  if (generation !== directoryGeneration) return
  const activeIds = new Set(joinedChannels.value.map((c) => c.id))
  const flatHumans: AggregatedHumanMember[] = []
  const flatComps: AggregatedCompanion[] = []
  for (const ch of channels) {
    if (!activeIds.has(ch.id)) continue
    flatHumans.push(...(humansByChannel.get(ch.id) ?? []))
    flatComps.push(...(compsByChannel.get(ch.id) ?? []))
  }

  globalHumanMembers.value = flatHumans
  globalCompanions.value = flatComps
  globalDirectoryErrors.value = nextErrors
  globalDirectoryLoading.value = false
}
