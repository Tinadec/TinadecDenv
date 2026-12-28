import { describe, expect, it } from 'vitest'
import { isWithinQuietHours, shouldNotifyIncoming } from './desktopNotifier'
import type { LocalPrefs } from './prefs'

const basePrefs: LocalPrefs = {
  dmDefaultChatStyle: 'compact',
  groupDefaultChatStyle: 'compact',
  sendOnEnter: true,
  groupConsecutiveMessages: true,
  detailViewMode: 'drawer',
  topicOpenMode: 'drawer',
  topicReplyAlsoBroadcast: false,
  notifyDesktop: true,
  notifyMentionOnly: false,
  notifySound: true,
  notifyTopicReplies: true,
  quietHoursEnabled: false,
  quietHoursStart: '22:00',
  quietHoursEnd: '08:00',
  showPresence: true,
  sendReadReceipts: true,
  dmPolicy: 'everyone',
  highRiskToolPolicy: 'ask',
  autoApproveReadOnlyTools: false,
  reducedMotion: false,
  linkPreviewEnabled: true,
  fontScale: 'md',
  density: 'comfortable',
  timezone: 'UTC',
}

const baseMsg = {
  conversationId: 'cnv_1',
  conversationTitle: 'General',
  senderName: 'Alice',
  bodyText: 'hello',
  isTopicReply: false,
  isMention: false,
  conversationPref: 'all' as const,
  muted: false,
  isSelf: false,
  isViewingActive: false,
}

describe('desktopNotifier policy', () => {
  it('handles overnight and same-day quiet hours accurately', () => {
    const overnight = { quietHoursEnabled: true, quietHoursStart: '22:00', quietHoursEnd: '08:00' }
    expect(isWithinQuietHours(overnight, new Date(2026, 0, 1, 23, 30))).toBe(true)
    expect(isWithinQuietHours(overnight, new Date(2026, 0, 1, 7, 15))).toBe(true)
    expect(isWithinQuietHours(overnight, new Date(2026, 0, 1, 12, 0))).toBe(false)

    const daytime = { quietHoursEnabled: true, quietHoursStart: '09:00', quietHoursEnd: '17:00' }
    expect(isWithinQuietHours(daytime, new Date(2026, 0, 1, 10, 0))).toBe(true)
    expect(isWithinQuietHours(daytime, new Date(2026, 0, 1, 18, 0))).toBe(false)
  })

  it('enforces self, muted, mention-only, topic replies, and quiet hours', () => {
    expect(shouldNotifyIncoming(baseMsg, basePrefs)).toBe(true)
    expect(shouldNotifyIncoming({ ...baseMsg, isSelf: true }, basePrefs)).toBe(false)
    expect(shouldNotifyIncoming({ ...baseMsg, muted: true }, basePrefs)).toBe(false)
    expect(shouldNotifyIncoming({ ...baseMsg, conversationPref: 'muted' }, basePrefs)).toBe(false)
    expect(shouldNotifyIncoming({ ...baseMsg, conversationPref: 'mentions' }, basePrefs)).toBe(false)
    expect(shouldNotifyIncoming({ ...baseMsg, conversationPref: 'mentions', isMention: true }, basePrefs)).toBe(true)
    expect(shouldNotifyIncoming(baseMsg, { ...basePrefs, notifyMentionOnly: true })).toBe(false)
    expect(shouldNotifyIncoming({ ...baseMsg, isMention: true }, { ...basePrefs, notifyMentionOnly: true })).toBe(true)
    expect(shouldNotifyIncoming({ ...baseMsg, isTopicReply: true }, { ...basePrefs, notifyTopicReplies: false })).toBe(false)
    expect(
      shouldNotifyIncoming(
        baseMsg,
        { ...basePrefs, quietHoursEnabled: true, quietHoursStart: '00:00', quietHoursEnd: '23:59' },
        new Date(2026, 0, 1, 12, 0),
      ),
    ).toBe(false)
  })
})
