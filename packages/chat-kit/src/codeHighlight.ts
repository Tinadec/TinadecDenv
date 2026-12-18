/**
 * Lazy allowlisted Highlight.js (`highlight.js/lib/core`) language loader & cache
 * for `@denv/chat-kit` (Phase 2 Pillar 3.1).
 *
 * - Loads ONLY allowlisted languages on demand via dynamic `import()`, keeping initial bundle lean.
 * - Caches registered languages so each language grammar is imported at most once.
 * - Gracefully degrades to plain escaped text if a language is unknown or fails to load.
 * - Every highlighted HTML string is passed through `sanitizeMarkdownHtml`.
 */
import type { HLJSApi, LanguageFn } from 'highlight.js'
import { escapeHtml } from './markdown'
import { sanitizeMarkdownHtml } from './sanitizeHtml'

export type SupportedHighlightLanguage =
  | 'typescript'
  | 'javascript'
  | 'go'
  | 'python'
  | 'csharp'
  | 'rust'
  | 'bash'
  | 'json'
  | 'yaml'
  | 'sql'
  | 'xml'
  | 'css'
  | 'diff'

const LANGUAGE_ALIASES: Record<string, SupportedHighlightLanguage> = {
  ts: 'typescript',
  tsx: 'typescript',
  typescript: 'typescript',
  js: 'javascript',
  jsx: 'javascript',
  mjs: 'javascript',
  cjs: 'javascript',
  javascript: 'javascript',
  go: 'go',
  golang: 'go',
  py: 'python',
  python: 'python',
  cs: 'csharp',
  csharp: 'csharp',
  'c#': 'csharp',
  rs: 'rust',
  rust: 'rust',
  sh: 'bash',
  shell: 'bash',
  bash: 'bash',
  zsh: 'bash',
  json: 'json',
  jsonc: 'json',
  yml: 'yaml',
  yaml: 'yaml',
  sql: 'sql',
  xml: 'xml',
  html: 'xml',
  vue: 'xml',
  svg: 'xml',
  css: 'css',
  scss: 'css',
  diff: 'diff',
  patch: 'diff',
}

const LANGUAGE_LOADERS: Record<SupportedHighlightLanguage, () => Promise<{ default: LanguageFn }>> = {
  typescript: () => import('highlight.js/lib/languages/typescript'),
  javascript: () => import('highlight.js/lib/languages/javascript'),
  go: () => import('highlight.js/lib/languages/go'),
  python: () => import('highlight.js/lib/languages/python'),
  csharp: () => import('highlight.js/lib/languages/csharp'),
  rust: () => import('highlight.js/lib/languages/rust'),
  bash: () => import('highlight.js/lib/languages/bash'),
  json: () => import('highlight.js/lib/languages/json'),
  yaml: () => import('highlight.js/lib/languages/yaml'),
  sql: () => import('highlight.js/lib/languages/sql'),
  xml: () => import('highlight.js/lib/languages/xml'),
  css: () => import('highlight.js/lib/languages/css'),
  diff: () => import('highlight.js/lib/languages/diff'),
}

let hljsCorePromise: Promise<HLJSApi> | null = null
const registeredLanguages = new Set<SupportedHighlightLanguage>()
const loadingLanguages = new Map<SupportedHighlightLanguage, Promise<boolean>>()

export function resolveAllowlistedLanguage(raw: string | null | undefined): SupportedHighlightLanguage | null {
  if (!raw) return null
  const normalized = raw.trim().toLowerCase()
  return LANGUAGE_ALIASES[normalized] ?? null
}

async function getHljsCore(): Promise<HLJSApi> {
  if (!hljsCorePromise) {
    hljsCorePromise = import('highlight.js/lib/core').then((mod) => mod.default)
  }
  return hljsCorePromise
}

async function ensureLanguageLoaded(lang: SupportedHighlightLanguage): Promise<HLJSApi | null> {
  try {
    const hljs = await getHljsCore()
    if (registeredLanguages.has(lang)) return hljs

    let pending = loadingLanguages.get(lang)
    if (!pending) {
      pending = LANGUAGE_LOADERS[lang]()
        .then((mod) => {
          hljs.registerLanguage(lang, mod.default)
          registeredLanguages.add(lang)
          return true
        })
        .catch(() => false)
        .finally(() => {
          loadingLanguages.delete(lang)
        })
      loadingLanguages.set(lang, pending)
    }
    const ok = await pending
    return ok ? hljs : null
  } catch {
    return null
  }
}

/**
 * Highlights `code` asynchronously using `highlight.js/lib/core` for allowlisted languages,
 * returning DOMPurify-sanitized HTML. Falls back cleanly to escaped plain text on unsupported
 * languages or load errors.
 */
export async function highlightCodeAsync(code: string, language: string | null | undefined): Promise<string> {
  const canonical = resolveAllowlistedLanguage(language)
  if (!canonical) {
    return escapeHtml(code)
  }
  const hljs = await ensureLanguageLoaded(canonical)
  if (!hljs) {
    return escapeHtml(code)
  }
  try {
    const result = hljs.highlight(code, { language: canonical, ignoreIllegals: true })
    return sanitizeMarkdownHtml(result.value)
  } catch {
    return escapeHtml(code)
  }
}
