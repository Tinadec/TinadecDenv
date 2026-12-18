/**
 * Pure slash-command parsing & catalog helpers for `@denv/chat-kit` (`DenvComposer` / `DenvSlashMenu`).
 */

export type ChatSlashCommandIcon = 'topic' | 'work' | 'agent' | 'clear' | 'command'

export interface ChatSlashCommand {
  id: string
  /** Command token without the leading `/`, e.g. `'topic'`, `'work'`, `'agent'`, `'clear'`. */
  name: string
  /** Short localized display label, e.g. `'发起话题'`. */
  label: string
  /** Secondary description shown in the menu. */
  description: string
  /** Optional usage hint, e.g. `'/topic [标题]'`. */
  usage?: string
  icon?: ChatSlashCommandIcon
  keywords?: readonly string[]
}

export interface SlashCommandToken {
  /** Index of the leading `/` character in the input string. */
  from: number
  /** Current command fragment right after `/`, before any whitespace. */
  query: string
  /** Any trailing text after the command fragment (if present). */
  args: string
}

export interface ChatSlashCommandEvent {
  command: ChatSlashCommand
  args: string
  rawText: string
}

export function getDefaultSlashCommands(locale = 'zh-CN'): ChatSlashCommand[] {
  const isZh = locale.startsWith('zh')
  return [
    {
      id: 'topic',
      name: 'topic',
      label: isZh ? '发起话题' : 'Start topic',
      description: isZh ? '在当前会话中发起带标题的话题讨论' : 'Start a titled topic thread in this conversation',
      usage: isZh ? '/topic [标题]' : '/topic [title]',
      icon: 'topic',
      keywords: ['话题', '讨论', 'thread', 'topic'],
    },
    {
      id: 'work',
      name: 'work',
      label: isZh ? '创建工作项' : 'Create work item',
      description: isZh ? '快速从对话创建待办或任务工作项' : 'Create a work item or task from chat',
      usage: isZh ? '/work [任务标题]' : '/work [task title]',
      icon: 'work',
      keywords: ['工作项', '任务', '工单', 'work', 'task', 'todo'],
    },
    {
      id: 'agent',
      name: 'agent',
      label: isZh ? '提及 Agent' : 'Mention agent',
      description: isZh ? '打开 @提及面板，呼叫智能体协同处理' : 'Open the @mention menu to summon an agent',
      usage: '/agent',
      icon: 'agent',
      keywords: ['智能体', '机器人', '提及', 'agent', 'bot', 'mention'],
    },
    {
      id: 'clear',
      name: 'clear',
      label: isZh ? '清空输入' : 'Clear input',
      description: isZh ? '清空当前输入框内容、附件和本地草稿' : 'Clear current composer text, attachments, and draft',
      usage: '/clear',
      icon: 'clear',
      keywords: ['清空', '重置', '清除', 'clear', 'reset'],
    },
  ]
}

/**
 * Parses an active `/command` token when `/` appears at the start of the composer input
 * (ignoring optional leading spaces) and the caret is still within the command name token.
 */
export function parseSlashCommandToken(text: string, caret: number): SlashCommandToken | null {
  const safeCaret = Math.max(0, Math.min(caret, text.length))
  const beforeCaret = text.slice(0, safeCaret)
  const leadingMatch = /^([ \t]*)\/([^\s]*)$/.exec(beforeCaret)
  if (!leadingMatch) return null
  const from = leadingMatch[1]!.length
  const query = leadingMatch[2] ?? ''
  const afterCaret = text.slice(safeCaret)
  // If there is non-whitespace immediately attached after the caret, user is editing mid-word.
  if (afterCaret.length > 0 && !/^\s/.test(afterCaret)) return null
  return {
    from,
    query,
    args: afterCaret.trim(),
  }
}

export function filterSlashCommands(
  commands: readonly ChatSlashCommand[],
  query: string,
  limit = 10,
): ChatSlashCommand[] {
  const needle = query.trim().toLowerCase()
  const scored: Array<{ command: ChatSlashCommand; rank: number; order: number }> = []
  commands.forEach((command, order) => {
    const name = command.name.toLowerCase()
    const label = command.label.toLowerCase()
    const desc = command.description.toLowerCase()
    const keywords = (command.keywords ?? []).map((k) => k.toLowerCase())

    if (!needle) {
      scored.push({ command, rank: 3, order })
    } else if (name.startsWith(needle)) {
      scored.push({ command, rank: 0, order })
    } else if (name.includes(needle) || label.includes(needle)) {
      scored.push({ command, rank: 1, order })
    } else if (keywords.some((k) => k.includes(needle)) || desc.includes(needle)) {
      scored.push({ command, rank: 2, order })
    }
  })

  return scored
    .sort((a, b) => a.rank - b.rank || a.order - b.order)
    .slice(0, limit)
    .map((row) => row.command)
}

/**
 * Strips the leading `/command` token and returns the remaining text as command arguments.
 */
export function extractSlashCommandArgs(text: string, commandName: string): string {
  const trimmed = text.trimStart()
  const re = new RegExp(`^/${commandName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(?:\\s+([\\s\\S]*))?$`, 'i')
  const match = re.exec(trimmed)
  if (match) return (match[1] ?? '').trim()
  const generic = /^\/[^\s]*(?:\s+([\s\S]*))?$/.exec(trimmed)
  if (generic) return (generic[1] ?? '').trim()
  return trimmed.trim()
}
