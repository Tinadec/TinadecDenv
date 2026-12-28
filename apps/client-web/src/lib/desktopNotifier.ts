import { showDesktopNotification } from './desktopBridge'
import { usePrefs, type LocalPrefs } from './prefs'

export interface IncomingNotifyInput {
  conversationId: string
  conversationTitle: string
  senderName: string
  bodyText: string
  isTopicReply: boolean
  isMention: boolean
  conversationPref?: 'all' | 'mentions' | 'muted'
  muted?: boolean
  isSelf: boolean
  isViewingActive: boolean
}

let audioCtx: AudioContext | null = null

export function isWithinQuietHours(prefs: Pick<LocalPrefs, 'quietHoursEnabled' | 'quietHoursStart' | 'quietHoursEnd'>, now: Date = new Date()): boolean {
  if (!prefs.quietHoursEnabled) return false
  const parseHour = (hhmm: string, fallback: number): number => {
    const m = /^(\d{1,2}):(\d{2})$/.exec(hhmm.trim())
    if (!m) return fallback
    const h = Number(m[1])
    const min = Number(m[2])
    if (!Number.isFinite(h) || !Number.isFinite(min)) return fallback
    return h * 60 + min
  }
  const startMin = parseHour(prefs.quietHoursStart, 22 * 60)
  const endMin = parseHour(prefs.quietHoursEnd, 8 * 60)
  if (startMin === endMin) return false
  const curMin = now.getHours() * 60 + now.getMinutes()
  return startMin < endMin
    ? curMin >= startMin && curMin < endMin
    : curMin >= startMin || curMin < endMin
}

export function shouldNotifyIncoming(input: IncomingNotifyInput, prefs: LocalPrefs, now: Date = new Date()): boolean {
  if (input.isSelf) return false
  if (input.muted || input.conversationPref === 'muted') return false
  if (isWithinQuietHours(prefs, now)) return false
  if (input.isTopicReply && !prefs.notifyTopicReplies) return false
  const mentionsOnly = prefs.notifyMentionOnly || input.conversationPref === 'mentions'
  if (mentionsOnly && !input.isMention) return false
  if (input.isViewingActive && typeof document !== 'undefined' && document.hasFocus()) return false
  return true
}

export function playNotificationChime(): void {
  if (typeof window === 'undefined') return
  try {
    const Ctor = window.AudioContext || (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
    if (!Ctor) return
    if (!audioCtx) audioCtx = new Ctor()
    if (audioCtx.state === 'suspended') {
      void audioCtx.resume().catch(() => {})
    }
    const osc = audioCtx.createOscillator()
    const gain = audioCtx.createGain()
    osc.type = 'sine'
    osc.frequency.setValueAtTime(660, audioCtx.currentTime)
    osc.frequency.exponentialRampToValueAtTime(880, audioCtx.currentTime + 0.08)
    gain.gain.setValueAtTime(0.06, audioCtx.currentTime)
    gain.gain.exponentialRampToValueAtTime(0.001, audioCtx.currentTime + 0.16)
    osc.connect(gain)
    gain.connect(audioCtx.destination)
    osc.start()
    osc.stop(audioCtx.currentTime + 0.17)
  } catch {
    // Autoplay blocked or audio unavailable; fail silently.
  }
}

export async function dispatchIncomingNotification(input: IncomingNotifyInput, onClick?: () => void): Promise<boolean> {
  const { prefs } = usePrefs()
  if (!shouldNotifyIncoming(input, prefs.value)) return false

  let delivered = false
  if (prefs.value.notifySound) {
    playNotificationChime()
    delivered = true
  }
  if (prefs.value.notifyDesktop) {
    const title = input.conversationTitle ? `${input.senderName} · ${input.conversationTitle}` : input.senderName
    const body = input.bodyText.trim().slice(0, 140) || 'New message'
    const handledByDesktop = await showDesktopNotification({
      title,
      body,
      conversationId: input.conversationId,
    }).catch(() => false)
    if (handledByDesktop) {
      delivered = true
    } else if (typeof window !== 'undefined' && typeof Notification !== 'undefined' && Notification.permission === 'granted') {
      try {
        const n = new Notification(title, { body, tag: `denv:${input.conversationId}` })
        if (onClick) {
          n.onclick = () => {
            window.focus()
            onClick()
            n.close()
          }
        }
        delivered = true
      } catch {
        // Notification constructor blocked.
      }
    }
  }
  return delivered
}
