import { onBeforeUnmount, onMounted } from 'vue'

export interface ShellShortcutHandlers {
  /** Whether the full-window settings page is currently open (yields Escape to SettingsPage). */
  isOnSettings: () => boolean
  /** Whether the main stage is currently displaying a chat conversation. */
  isInChat: () => boolean
  /** Ctrl/Cmd+K */
  onQuickSwitcher: () => void
  /** Ctrl/Cmd+F when in chat */
  onInChatSearch: () => void
  /** Ctrl/Cmd+\ */
  onToggleLeftPanel: () => void
  /** Ctrl/Cmd+. */
  onToggleRightPanel: () => void
  /** Alt+ArrowUp / Alt+ArrowDown (optional: switch previous/next conversation) */
  onPrevConversation?: () => void
  onNextConversation?: () => void
  /** Alt+Shift+ArrowUp / Alt+Shift+ArrowDown (optional: jump previous/next unread conversation) */
  onPrevUnreadConversation?: () => void
  onNextUnreadConversation?: () => void
  /**
   * Layered Escape handler. Returns `true` if a layer was dismissed and the
   * event should be prevented.
   */
  onEscape: () => boolean
}

function isPrimaryMod(event: KeyboardEvent): boolean {
  return (event.ctrlKey || event.metaKey) && !event.altKey
}

/**
 * Pure dispatcher exported for deterministic unit tests and keyboard wiring.
 * Strictly respects `event.isComposing` / `keyCode === 229` so IME composition
 * (Chinese/Japanese/Korean) NEVER triggers shell shortcuts accidentally!
 */
export function dispatchShellShortcut(
  event: KeyboardEvent,
  handlers: ShellShortcutHandlers,
): boolean {
  if (event.defaultPrevented) return false
  if (event.isComposing || event.keyCode === 229) return false

  const key = event.key.toLowerCase()
  const onSettings = handlers.isOnSettings()

  if (isPrimaryMod(event) && !event.shiftKey) {
    if (key === 'k') {
      event.preventDefault()
      handlers.onQuickSwitcher()
      return true
    }

    if (!onSettings && key === 'f' && handlers.isInChat()) {
      event.preventDefault()
      handlers.onInChatSearch()
      return true
    }

    if (!onSettings && (event.key === '\\' || event.code === 'Backslash')) {
      event.preventDefault()
      handlers.onToggleLeftPanel()
      return true
    }

    if (!onSettings && (event.key === '.' || event.code === 'Period')) {
      event.preventDefault()
      handlers.onToggleRightPanel()
      return true
    }
  }

  // Alt+ArrowUp/Down (switch conversation) & Alt+Shift+ArrowUp/Down (jump unread)
  if (!onSettings && event.altKey && !event.ctrlKey && !event.metaKey) {
    if (event.key === 'ArrowUp') {
      const fn = event.shiftKey ? handlers.onPrevUnreadConversation : handlers.onPrevConversation
      if (fn) {
        event.preventDefault()
        fn()
        return true
      }
    }
    if (event.key === 'ArrowDown') {
      const fn = event.shiftKey ? handlers.onNextUnreadConversation : handlers.onNextConversation
      if (fn) {
        event.preventDefault()
        fn()
        return true
      }
    }
  }

  if (event.key === 'Escape' && !onSettings) {
    const handled = handlers.onEscape()
    if (handled) {
      event.preventDefault()
      return true
    }
  }

  return false
}

export function useShortcuts(handlers: ShellShortcutHandlers): void {
  function onKeydown(event: KeyboardEvent): void {
    dispatchShellShortcut(event, handlers)
  }

  onMounted(() => {
    window.addEventListener('keydown', onKeydown)
  })

  onBeforeUnmount(() => {
    window.removeEventListener('keydown', onKeydown)
  })
}
