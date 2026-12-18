/**
 * XSS-safe GFM Markdown parser, KaTeX math renderer, and fallback syntax highlighter
 * for TinadecDenv (`@denv/chat-kit`).
 *
 * Security invariants (Phase 2 Pillar 3.1):
 * - Every raw text input is HTML-escaped BEFORE inline markdown formatting is applied.
 * - Link hrefs are restricted to safe protocols (`http:`, `https:`, `mailto:`, `#`, `/`).
 * - KaTeX renders with `trust: false` and strict currency shielding (`$100`, `USD $100`,
 *   `$5 and $10`, `$ foo $`, `\$`, and inline code spans never trigger false math).
 * - ALL HTML outputs (prose, tables, quotes, callouts, math, code, search highlights)
 *   pass through `sanitizeMarkdownHtml` before reaching `v-html`.
 */
import katex from 'katex'
import { sanitizeMarkdownHtml } from './sanitizeHtml'

export type CalloutKind = 'note' | 'tip' | 'important' | 'warning' | 'caution'

export type MarkdownBlock =
  | { kind: 'prose'; html: string }
  | { kind: 'table'; html: string }
  | { kind: 'quote'; html: string }
  | { kind: 'code'; html: string; code: string; language: string | null }
  | { kind: 'mermaid'; code: string; html: string }
  | { kind: 'math'; tex: string; html: string }
  | { kind: 'callout'; callout: CalloutKind; title: string; html: string }

export const UNLABELLED_CODE_LANGUAGES = new Set(['', 'text', 'txt', 'plain', 'plaintext', 'none'])

const CALLOUT_HEADER_RE = /^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?:\s+(.*))?$/i
const CURRENCY_PREFIX_RE = /\b(?:USD|EUR|GBP|CNY|RMB|JPY|HKD|CAD|AUD|SGD|CHF)\s*$/i
const CURRENCY_PROSE_BODY_RE = /^\d+(?:[.,]\d+)?(?:\s+[A-Za-z\u4e00-\u9fff]|[\s,.;:!?)]|$)/

export function escapeHtml(text: string): string {
  return text.replace(/[&<>"']/g, (ch) => {
    switch (ch) {
      case '&': return '&amp;'
      case '<': return '&lt;'
      case '>': return '&gt;'
      case '"': return '&quot;'
      case "'": return '&#39;'
      default: return ch
    }
  })
}

function sanitizeHref(rawHref: string): string | null {
  const trimmed = rawHref.trim()
  if (!trimmed) return null
  if (trimmed.startsWith('#') || (trimmed.startsWith('/') && !trimmed.startsWith('//'))) return trimmed
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:' || parsed.protocol === 'mailto:') {
      return trimmed
    }
    return null
  } catch {
    return null
  }
}

export function renderKatexHtml(tex: string, displayMode: boolean): string {
  const trimmed = tex.trim()
  if (!trimmed) return ''
  try {
    const rawHtml = katex.renderToString(trimmed, {
      displayMode,
      throwOnError: false,
      strict: 'ignore',
      trust: false,
      maxSize: 50,
      maxExpand: 300,
    })
    return sanitizeMarkdownHtml(rawHtml)
  } catch {
    const tag = displayMode ? 'div' : 'span'
    return `<${tag} class="md-math-fallback">${escapeHtml(trimmed)}</${tag}>`
  }
}

function isLikelyCurrencyInlineMath(source: string, openIdx: number, body: string, closeIdx: number): boolean {
  if (!body || body.includes('\n')) return true
  // Reject leading/trailing whitespace: `$ foo $`
  if (/^\s/.test(body) || /\s$/.test(body)) return true
  // Reject if preceded by a digit or `$`
  const prevChar = openIdx > 0 ? source[openIdx - 1]! : ''
  if (/[0-9$]/.test(prevChar)) return true
  // Reject if followed by a digit or word character: `$5 and $10`, `$100k`
  const nextChar = closeIdx + 1 < source.length ? source[closeIdx + 1]! : ''
  if (/[0-9A-Za-z$]/.test(nextChar)) return true
  // Reject currency code prefix + numeric start: `USD $100 ...`
  const prefixSlice = source.slice(Math.max(0, openIdx - 8), openIdx)
  if (CURRENCY_PREFIX_RE.test(prefixSlice) && /^\d/.test(body)) return true
  // Reject plain numeric-prose phrases like `5 and `, `100 per month`
  if (CURRENCY_PROSE_BODY_RE.test(body) && !/[\\^_{}=+\-*/<>]/.test(body)) return true
  return false
}

/**
 * Extracts valid inline `$...$` KaTeX math expressions while strictly shielding currency
 * expressions (`$100`, `USD $100`, `$5 and $10`, `$ foo $`), escaped `\$`, and `$$`.
 */
function replaceInlineMath(raw: string, stash: (html: string) => string): string {
  if (!raw.includes('$')) return raw
  let out = ''
  let i = 0

  while (i < raw.length) {
    const ch = raw[i]!
    // Escaped dollar `\$` -> literal `$`
    if (ch === '\\' && raw[i + 1] === '$') {
      out += stash('$')
      i += 2
      continue
    }

    if (ch === '$') {
      // Skip `$$` (double dollar) in inline context
      if (raw[i + 1] === '$') {
        out += '$$'
        i += 2
        continue
      }

      // Find next unescaped single `$` on the same line
      let closeIdx = -1
      for (let j = i + 1; j < raw.length; j += 1) {
        if (raw[j] === '\n') break
        if (raw[j] === '\\' && j + 1 < raw.length) {
          j += 1
          continue
        }
        if (raw[j] === '$') {
          if (raw[j + 1] === '$') {
            break
          }
          closeIdx = j
          break
        }
      }

      if (closeIdx > i + 1) {
        const body = raw.slice(i + 1, closeIdx)
        if (!isLikelyCurrencyInlineMath(raw, i, body, closeIdx)) {
          out += stash(`<span class="md-inline-math">${renderKatexHtml(body, false)}</span>`)
          i = closeIdx + 1
          continue
        }
      }
    }

    out += ch
    i += 1
  }

  return out
}

/**
 * Render inline GFM markdown: inline code, inline KaTeX math, links, bare URLs,
 * bold/italic/strikethrough, and line breaks.
 * Input is raw text (NOT HTML); output is DOMPurify-sanitized HTML.
 */
export function renderInlineMarkdown(raw: string): string {
  if (!raw) return ''

  // Extract inline code spans first so formatting tokens and `$` inside backticks stay literal.
  const placeholders: string[] = []
  const stash = (html: string): string => {
    const idx = placeholders.length
    placeholders.push(html)
    return `\u0000MD${idx}\u0000`
  }

  let working = raw.replace(/`([^`\n]+)`/g, (_m, code: string) =>
    stash(`<code class="md-inline-code">${escapeHtml(code)}</code>`),
  )

  // Extract inline KaTeX math `$...$` with strict currency shielding.
  working = replaceInlineMath(working, stash)

  // Extract Markdown links [label](url) before escaping.
  working = working.replace(/\[([^\]]+)\]\(([^)\s]+(?:\s+"[^"]*")?)\)/g, (match, label: string, target: string) => {
    const hrefPart = target.replace(/\s+"[^"]*"$/, '')
    const safe = sanitizeHref(hrefPart)
    if (!safe) return match
    const isExternal = /^https?:\/\//i.test(safe)
    const attrs = isExternal
      ? `href="${escapeHtml(safe)}" target="_blank" rel="noopener noreferrer"`
      : `href="${escapeHtml(safe)}"`
    return stash(`<a ${attrs}>${renderInlineFormatting(escapeHtml(label))}</a>`)
  })

  // Auto-link ALL bare http(s) URLs on the line (global `/g` flag).
  working = working.replace(/(^|[\s(（【])(https?:\/\/[^\s<>()]+[^\s<>().,;:!?"'\]）])/g, (m, lead: string, url: string) => {
    const safe = sanitizeHref(url)
    if (!safe) return m
    return `${lead}${stash(`<a href="${escapeHtml(safe)}" target="_blank" rel="noopener noreferrer">${escapeHtml(safe)}</a>`)}`
  })

  working = escapeHtml(working)
  working = renderInlineFormatting(working)

  // Restore stashed HTML tokens and run through unified DOMPurify sanitizer.
  const assembled = working.replace(/\u0000MD(\d+)\u0000/g, (_m, idxStr: string) => placeholders[Number(idxStr)] ?? '')
  return sanitizeMarkdownHtml(assembled)
}

function renderInlineFormatting(escaped: string): string {
  let out = escaped
  // Bold + italic ***text***
  out = out.replace(/\*\*\*([^*]+?)\*\*\*/g, '<strong><em>$1</em></strong>')
  // Bold **text** or __text__
  out = out.replace(/\*\*([^*]+?)\*\*/g, '<strong>$1</strong>')
  out = out.replace(/(^|[\s(（【])__([^_]+?)__(?=[\s.,;:!?)\]）】]|$)/g, '$1<strong>$2</strong>')
  // Strikethrough ~~text~~
  out = out.replace(/~~([^~]+?)~~/g, '<del>$1</del>')
  // Italic *text*
  out = out.replace(/(^|[^*])\*([^*\n]+?)\*(?!\*)/g, '$1<em>$2</em>')
  // Soft line breaks
  out = out.replace(/\n/g, '<br />')
  return out
}

const CODE_KEYWORDS = new Set([
  'async', 'await', 'break', 'case', 'catch', 'class', 'const', 'continue', 'default', 'defer',
  'def', 'delete', 'do', 'elif', 'else', 'enum', 'export', 'extends', 'false', 'finally', 'fn',
  'for', 'from', 'func', 'function', 'go', 'if', 'impl', 'import', 'in', 'interface', 'let',
  'match', 'mut', 'new', 'nil', 'none', 'null', 'package', 'private', 'protected', 'pub', 'public',
  'range', 'readonly', 'return', 'select', 'static', 'struct', 'super', 'switch', 'this', 'throw',
  'trait', 'true', 'try', 'type', 'typeof', 'undefined', 'use', 'var', 'void', 'while', 'yield',
  'SELECT', 'FROM', 'WHERE', 'INSERT', 'INTO', 'UPDATE', 'DELETE', 'JOIN', 'ORDER', 'BY', 'GROUP',
  'LIMIT', 'AS', 'AND', 'OR', 'NOT', 'CREATE', 'TABLE', 'ALTER', 'DROP', 'INDEX', 'VALUES',
])

const TOKEN_RE = /(\/\/[^\n]*|#[^\n]*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g

/**
 * Lightweight, synchronous deterministic syntax highlighter used as an instant first-paint
 * fallback before lazy Highlight.js grammar loading completes.
 */
export function highlightCodeHtml(code: string, language: string | null): string {
  const normalized = (language ?? '').toLowerCase()
  if (UNLABELLED_CODE_LANGUAGES.has(normalized)) {
    return escapeHtml(code)
  }

  let out = ''
  let cursor = 0
  TOKEN_RE.lastIndex = 0
  let match: RegExpExecArray | null
  while ((match = TOKEN_RE.exec(code)) !== null) {
    if (match.index > cursor) {
      out += escapeHtml(code.slice(cursor, match.index))
    }
    const token = match[0]
    cursor = match.index + token.length

    if (token.startsWith('//') || token.startsWith('/*') || (token.startsWith('#') && normalized !== 'css')) {
      out += `<span class="tok-comment">${escapeHtml(token)}</span>`
    } else if (token.startsWith('"') || token.startsWith("'") || token.startsWith('`')) {
      out += `<span class="tok-string">${escapeHtml(token)}</span>`
    } else if (/^\d/.test(token)) {
      out += `<span class="tok-number">${escapeHtml(token)}</span>`
    } else if (CODE_KEYWORDS.has(token)) {
      out += `<span class="tok-keyword">${escapeHtml(token)}</span>`
    } else {
      out += escapeHtml(token)
    }
  }
  if (cursor < code.length) {
    out += escapeHtml(code.slice(cursor))
  }
  return sanitizeMarkdownHtml(out)
}

function splitTableRow(line: string): string[] {
  const trimmed = line.trim().replace(/^\|/, '').replace(/\|$/, '')
  return trimmed.split('|').map((cell) => cell.trim())
}

function isTableSeparator(line: string): boolean {
  const trimmed = line.trim()
  if (!trimmed.includes('-')) return false
  const cells = splitTableRow(trimmed)
  return cells.length > 0 && cells.every((cell) => /^:?-{3,}:?$/.test(cell))
}

function parseTableAlignments(line: string): Array<'left' | 'center' | 'right'> {
  return splitTableRow(line).map((cell) => {
    const left = cell.startsWith(':')
    const right = cell.endsWith(':')
    if (left && right) return 'center'
    if (right) return 'right'
    return 'left'
  })
}

function isBlockStart(lines: string[], index: number): boolean {
  const line = lines[index] ?? ''
  const trimmed = line.trim()
  if (!trimmed) return true
  if (/^```/.test(trimmed) || /^~~~/.test(trimmed)) return true
  if (/^\$\$/.test(trimmed)) return true
  if (/^#{1,6}\s+/.test(trimmed)) return true
  if (/^>\s?/.test(trimmed)) return true
  if (/^(?:[-*_]\s*){3,}$/.test(trimmed)) return true
  if (/^[-*+]\s+/.test(trimmed) || /^\d+\.\s+/.test(trimmed)) return true
  if (trimmed.includes('|') && index + 1 < lines.length && isTableSeparator(lines[index + 1]!)) {
    return true
  }
  return false
}

const DEFAULT_CALLOUT_TITLES: Record<CalloutKind, string> = {
  note: 'Note',
  tip: 'Tip',
  important: 'Important',
  warning: 'Warning',
  caution: 'Caution',
}

/**
 * Parse GFM Markdown text into structured blocks (prose, code island, mermaid diagram,
 * KaTeX display math, table island, quote, callout).
 */
export function parseMarkdownBlocks(source: string): MarkdownBlock[] {
  const normalized = (source ?? '').replace(/\r\n?/g, '\n')
  if (!normalized.trim()) return []

  const lines = normalized.split('\n')
  const blocks: MarkdownBlock[] = []
  let i = 0

  while (i < lines.length) {
    const line = lines[i]!
    const trimmed = line.trim()

    if (!trimmed) {
      i += 1
      continue
    }

    // 1. Fenced code block (``` or ~~~) — routes `mermaid` to dedicated MermaidBlock
    const fenceMatch = /^(```+|~~~+)\s*([^\s`~]*)/.exec(trimmed)
    if (fenceMatch) {
      const marker = fenceMatch[1]!
      const langRaw = (fenceMatch[2] ?? '').trim().toLowerCase()
      const language = langRaw || null
      const codeLines: string[] = []
      i += 1
      while (i < lines.length) {
        const current = lines[i]!
        if (current.trim().startsWith(marker[0]!.repeat(marker.length)) && current.trim().replace(new RegExp(`^${marker[0]}+`), '').trim() === '') {
          i += 1
          break
        }
        codeLines.push(current)
        i += 1
      }
      const code = codeLines.join('\n')
      if (language === 'mermaid') {
        blocks.push({
          kind: 'mermaid',
          code,
          html: sanitizeMarkdownHtml(`<pre class="md-pre"><code class="md-code language-mermaid">${escapeHtml(code)}</code></pre>`),
        })
        continue
      }
      const highlighted = highlightCodeHtml(code, language)
      const langClass = language ? ` language-${escapeHtml(language)}` : ''
      blocks.push({
        kind: 'code',
        code,
        language,
        html: sanitizeMarkdownHtml(`<pre class="md-pre"><code class="md-code${langClass}">${highlighted}</code></pre>`),
      })
      continue
    }

    // 2. Display math block (`$$ ... $$`, single-line or multi-line; parsed BEFORE inline `$`)
    if (trimmed.startsWith('$$')) {
      const singleLineMatch = /^\$\$(.+?)\$\$$/.exec(trimmed)
      if (singleLineMatch && singleLineMatch[1]!.trim()) {
        const tex = singleLineMatch[1]!.trim()
        blocks.push({
          kind: 'math',
          tex,
          html: renderKatexHtml(tex, true),
        })
        i += 1
        continue
      }
      if (trimmed === '$$' || trimmed.startsWith('$$')) {
        const mathLines: string[] = []
        const remainder = trimmed.slice(2).trim()
        if (remainder) mathLines.push(remainder)
        let closed = false
        let j = i + 1
        while (j < lines.length) {
          const cur = lines[j]!
          const curTrim = cur.trim()
          if (curTrim === '$$') {
            closed = true
            j += 1
            break
          }
          if (curTrim.endsWith('$$')) {
            const before = curTrim.slice(0, -2).trim()
            if (before) mathLines.push(before)
            closed = true
            j += 1
            break
          }
          mathLines.push(cur)
          j += 1
        }
        if (closed && mathLines.join('\n').trim()) {
          const tex = mathLines.join('\n').trim()
          blocks.push({
            kind: 'math',
            tex,
            html: renderKatexHtml(tex, true),
          })
          i = j
          continue
        }
      }
    }

    // 3. Headings (# .. ######)
    const headingMatch = /^(#{1,6})\s+(.+?)\s*#*$/.exec(trimmed)
    if (headingMatch) {
      const level = headingMatch[1]!.length
      blocks.push({
        kind: 'prose',
        html: sanitizeMarkdownHtml(`<h${level}>${renderInlineMarkdown(headingMatch[2]!)}</h${level}>`),
      })
      i += 1
      continue
    }

    // 4. Horizontal rule
    if (/^(?:[-*_]\s*){3,}$/.test(trimmed)) {
      blocks.push({ kind: 'prose', html: '<hr />' })
      i += 1
      continue
    }

    // 5. GFM Table
    if (trimmed.includes('|') && i + 1 < lines.length && isTableSeparator(lines[i + 1]!)) {
      const headers = splitTableRow(line)
      const alignments = parseTableAlignments(lines[i + 1]!)
      i += 2
      const bodyRows: string[][] = []
      while (i < lines.length) {
        const rowLine = lines[i]!
        if (!rowLine.trim() || !rowLine.includes('|')) break
        bodyRows.push(splitTableRow(rowLine))
        i += 1
      }
      const headCells = headers
        .map((cell, idx) => `<th style="text-align:${alignments[idx] ?? 'left'}">${renderInlineMarkdown(cell)}</th>`)
        .join('')
      const bodyHtml = bodyRows
        .map((row) => {
          const tds = headers
            .map((_h, idx) => `<td style="text-align:${alignments[idx] ?? 'left'}">${renderInlineMarkdown(row[idx] ?? '')}</td>`)
            .join('')
          return `<tr>${tds}</tr>`
        })
        .join('')
      blocks.push({
        kind: 'table',
        html: sanitizeMarkdownHtml(
          `<div class="markdown-table-scroll" tabindex="0" role="region"><table><thead><tr>${headCells}</tr></thead><tbody>${bodyHtml}</tbody></table></div>`,
        ),
      })
      continue
    }

    // 6. Blockquote or GitHub Callout (> [!NOTE])
    if (/^>\s?/.test(trimmed)) {
      const quoteLines: string[] = []
      while (i < lines.length && /^>\s?/.test(lines[i]!.trim())) {
        quoteLines.push(lines[i]!.trim().replace(/^>\s?/, ''))
        i += 1
      }
      const firstLine = (quoteLines[0] ?? '').trim()
      const calloutMatch = CALLOUT_HEADER_RE.exec(firstLine)
      if (calloutMatch) {
        const callout = calloutMatch[1]!.toLowerCase() as CalloutKind
        const customTitle = (calloutMatch[2] ?? '').trim()
        const rest = quoteLines.slice(1).join('\n').trim()
        const bodyHtml = rest ? sanitizeMarkdownHtml(`<p>${renderInlineMarkdown(rest)}</p>`) : ''
        blocks.push({
          kind: 'callout',
          callout,
          title: customTitle || DEFAULT_CALLOUT_TITLES[callout],
          html: bodyHtml,
        })
      } else {
        const content = quoteLines.join('\n').trim()
        blocks.push({
          kind: 'quote',
          html: sanitizeMarkdownHtml(`<blockquote><p>${renderInlineMarkdown(content)}</p></blockquote>`),
        })
      }
      continue
    }

    // 7. Unordered / Task list
    if (/^[-*+]\s+/.test(trimmed)) {
      const items: string[] = []
      while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i]!)) {
        const itemText = lines[i]!.replace(/^\s*[-*+]\s+/, '')
        const taskMatch = /^\[( |x|X)\]\s+(.*)$/.exec(itemText)
        if (taskMatch) {
          const checked = taskMatch[1]!.toLowerCase() === 'x'
          items.push(
            `<li class="md-task-item"><input type="checkbox" disabled ${checked ? 'checked' : ''} /><span>${renderInlineMarkdown(taskMatch[2]!)}</span></li>`,
          )
        } else {
          items.push(`<li>${renderInlineMarkdown(itemText)}</li>`)
        }
        i += 1
      }
      blocks.push({ kind: 'prose', html: sanitizeMarkdownHtml(`<ul>${items.join('')}</ul>`) })
      continue
    }

    // 8. Ordered list
    if (/^\d+\.\s+/.test(trimmed)) {
      const items: string[] = []
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i]!)) {
        const itemText = lines[i]!.replace(/^\s*\d+\.\s+/, '')
        items.push(`<li>${renderInlineMarkdown(itemText)}</li>`)
        i += 1
      }
      blocks.push({ kind: 'prose', html: sanitizeMarkdownHtml(`<ol>${items.join('')}</ol>`) })
      continue
    }

    // 9. Paragraph
    const paraLines: string[] = [line]
    i += 1
    while (i < lines.length && !isBlockStart(lines, i)) {
      paraLines.push(lines[i]!)
      i += 1
    }
    blocks.push({
      kind: 'prose',
      html: sanitizeMarkdownHtml(`<p>${renderInlineMarkdown(paraLines.join('\n'))}</p>`),
    })
  }

  return blocks
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/**
 * Safely highlights case-insensitive occurrences of `query` inside HTML,
 * operating strictly on text segments between HTML tags, never splitting HTML entities,
 * and passing the final result through `sanitizeMarkdownHtml`.
 */
export function highlightSearchInHtml(html: string, query: string | null | undefined): string {
  const needle = (query ?? '').trim()
  if (!needle || !html) return sanitizeMarkdownHtml(html)
  const escapedNeedle = escapeHtml(needle)
  const re = new RegExp(escapeRegExp(escapedNeedle), 'gi')
  // Split into HTML tags (`<...>`) and text segments; only transform text segments.
  const highlighted = html
    .split(/(<[^>]+>)/g)
    .map((segment) => {
      if (!segment || segment.startsWith('<')) return segment
      // Protect HTML entities (e.g. `&amp;`, `&lt;`, `&#39;`) from partial match corruption.
      return segment
        .split(/(&(?:[a-zA-Z]+|#\d+|#x[0-9a-fA-F]+);)/g)
        .map((part) => {
          if (!part || (part.startsWith('&') && part.endsWith(';'))) return part
          return part.replace(re, (match) => `<mark class="md-search-hit">${match}</mark>`)
        })
        .join('')
    })
    .join('')
  return sanitizeMarkdownHtml(highlighted)
}
