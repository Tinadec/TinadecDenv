/**
 * Curated emoji catalog & caret insertion helper for `@denv/chat-kit`.
 */

export interface ChatEmojiCategory {
  id: string
  labelZh: string
  labelEn: string
  emojis: readonly string[]
}

export const QUICK_REACTION_EMOJIS: readonly string[] = [
  '👍',
  '❤️',
  '😂',
  '🎉',
  '👀',
  '🚀',
  '🔥',
  '✅',
]

export const CHAT_EMOJI_CATEGORIES: readonly ChatEmojiCategory[] = [
  {
    id: 'frequent',
    labelZh: '常用',
    labelEn: 'Quick',
    emojis: ['👍', '❤️', '😂', '🎉', '👀', '🚀', '🔥', '✅', '🙏', '👏', '💡', '⚡', '🎯', '✨', '👌', '💯'],
  },
  {
    id: 'smileys',
    labelZh: '表情',
    labelEn: 'Faces',
    emojis: ['😀', '😄', '😁', '😅', '🤣', '😊', '🙂', '😉', '😍', '🤔', '🤨', '😮', '😭', '😤', '🤯', '🥳'],
  },
  {
    id: 'gestures',
    labelZh: '手势',
    labelEn: 'Hands',
    emojis: ['👍', '👎', '👏', '🙌', '🤝', '🙏', '✌️', '🤞', '👌', '💪', '👋', '🫡', '✍️', '🫶', '☝️', '👉'],
  },
  {
    id: 'work',
    labelZh: '协作',
    labelEn: 'Work',
    emojis: ['✅', '❌', '⚠️', '📌', '📝', '📎', '🔍', '🛠️', '🧪', '📦', '🚢', '🐛', '🔒', '📊', '🗓️', '💬'],
  },
]

export function insertTextAtCaret(
  text: string,
  caretStart: number,
  caretEnd: number,
  snippet: string,
): { text: string; caret: number } {
  const safeStart = Math.max(0, Math.min(caretStart, text.length))
  const safeEnd = Math.max(safeStart, Math.min(caretEnd, text.length))
  const next = text.slice(0, safeStart) + snippet + text.slice(safeEnd)
  return {
    text: next,
    caret: safeStart + snippet.length,
  }
}
