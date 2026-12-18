/**
 * Unified DOMPurify HTML & SVG sanitizer for `@denv/chat-kit`.
 *
 * Security invariants (Phase 2 Pillar 3.1):
 * - EVERY `v-html` output (Markdown, Highlight.js, KaTeX, Mermaid SVG, search highlights)
 *   MUST pass through `sanitizeMarkdownHtml` or `sanitizeMermaidSvg`.
 * - Uses DOMPurify with strict allowlists in browser DOM environments.
 * - Uses a deterministic single-pass state-machine HTML/SVG tokenizer (ZERO regex
 *   tag-stripping, fail-closed on malformed/nested/unclosed markup) in DOM-less SSR / Node
 *   environments so nested payloads like `<scr<script>ipt>` or unclosed tags can never bypass.
 */
import DOMPurify from 'dompurify'

const MARKDOWN_ALLOWED_TAGS: readonly string[] = [
  // Prose & structure
  'p', 'br', 'hr', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6',
  'strong', 'b', 'em', 'i', 'del', 's', 'u', 'sub', 'sup',
  'ul', 'ol', 'li', 'blockquote', 'a', 'code', 'pre', 'span', 'div', 'mark', 'input',
  // Tables
  'table', 'thead', 'tbody', 'tfoot', 'tr', 'th', 'td', 'colgroup', 'col',
  // KaTeX MathML & inline math SVG primitives
  'math', 'semantics', 'mrow', 'mi', 'mo', 'mn', 'ms', 'mspace', 'mtext',
  'mfrac', 'msqrt', 'mroot', 'msub', 'msup', 'msubsup', 'munder', 'mover',
  'munderover', 'mtable', 'mtr', 'mtd', 'annotation', 'mpadded', 'mstyle',
  'svg', 'path', 'line', 'rect', 'g',
]

const MARKDOWN_ALLOWED_ATTR: readonly string[] = [
  'class', 'href', 'target', 'rel', 'title', 'style',
  'tabindex', 'role', 'aria-hidden', 'aria-label',
  'type', 'disabled', 'checked',
  // KaTeX / SVG presentation attributes
  'xmlns', 'encoding', 'mathvariant', 'stretchy', 'fence', 'separator',
  'lspace', 'rspace', 'accent', 'columnalign', 'rowspacing', 'columnspacing',
  'viewBox', 'width', 'height', 'd', 'fill', 'stroke', 'stroke-width',
  'x', 'y', 'x1', 'y1', 'x2', 'y2', 'preserveAspectRatio',
]

const MARKDOWN_FORBID_TAGS: readonly string[] = [
  'script', 'iframe', 'object', 'embed', 'foreignObject', 'foreignobject',
  'form', 'textarea', 'button', 'select', 'style', 'link', 'meta', 'base',
  'applet', 'audio', 'video', 'source', 'img', 'use', 'image',
]

const MERMAID_ALLOWED_SVG_TAGS: readonly string[] = [
  'svg', 'g', 'path', 'rect', 'circle', 'ellipse', 'line', 'polyline', 'polygon',
  'text', 'tspan', 'defs', 'marker', 'clippath', 'lineargradient', 'radialgradient',
  'stop', 'pattern', 'mask', 'filter', 'fedropshadow', 'fegaussianblur', 'feoffset',
  'feblend', 'femerge', 'femergenode', 'title', 'desc', 'style', 'symbol',
]

const MERMAID_ALLOWED_SVG_ATTR: readonly string[] = [
  'id', 'class', 'style', 'xmlns', 'viewbox', 'width', 'height', 'preserveaspectratio',
  'transform', 'd', 'points', 'x', 'y', 'x1', 'y1', 'x2', 'y2', 'dx', 'dy', 'rx', 'ry',
  'cx', 'cy', 'r', 'fill', 'fill-opacity', 'fill-rule', 'stroke', 'stroke-width',
  'stroke-opacity', 'stroke-dasharray', 'stroke-dashoffset', 'stroke-linecap',
  'stroke-linejoin', 'opacity', 'font-family', 'font-size', 'font-weight', 'font-style',
  'text-anchor', 'dominant-baseline', 'alignment-baseline', 'marker-start', 'marker-mid',
  'marker-end', 'markerwidth', 'markerheight', 'markerunits', 'refx', 'refy', 'orient',
  'clip-path', 'mask', 'filter', 'offset', 'stop-color', 'stop-opacity', 'role',
  'aria-label', 'aria-roledescription', 'aria-hidden', 'href', 'xlink:href',
]

const MERMAID_FORBID_TAGS: readonly string[] = [
  'script', 'iframe', 'object', 'embed', 'foreignObject', 'foreignobject',
  'form', 'input', 'textarea', 'button', 'select', 'link', 'meta', 'base',
  'applet', 'audio', 'video', 'source', 'img', 'image', 'a',
  'animate', 'animateMotion', 'animateTransform', 'set',
]

const MARKDOWN_ALLOWED_TAG_SET = new Set(MARKDOWN_ALLOWED_TAGS.map((t) => t.toLowerCase()))
const MARKDOWN_ALLOWED_ATTR_SET = new Set(MARKDOWN_ALLOWED_ATTR.map((a) => a.toLowerCase()))
const MERMAID_ALLOWED_TAG_SET = new Set(MERMAID_ALLOWED_SVG_TAGS.map((t) => t.toLowerCase()))
const MERMAID_ALLOWED_ATTR_SET = new Set(MERMAID_ALLOWED_SVG_ATTR.map((a) => a.toLowerCase()))
const VOID_TAGS = new Set(['br', 'hr', 'input', 'col'])
const DROP_CONTENT_MARKDOWN = new Set(['script', 'iframe', 'object', 'embed', 'foreignobject', 'style', 'form', 'applet'])
const DROP_CONTENT_SVG = new Set(['script', 'iframe', 'object', 'embed', 'foreignobject', 'form', 'applet'])

const SAFE_HREF_RE = /^(?:https?:\/\/|mailto:|#|\/(?!\/))/i
const LOCAL_FRAGMENT_RE = /^#[A-Za-z0-9_.:-]+$/
const UNSAFE_CSS_TOKEN_RE = /expression\s*\(|@import\b|behavior\s*:|-moz-binding|javascript\s*:|vbscript\s*:/gi
const CSS_URL_RE = /url\(\s*(['"]?)(.*?)\1\s*\)/gi

/**
 * Strips dangerous CSS constructs (`expression()`, `@import`, `javascript:`, and `url()`).
 * When `allowLocalFragmentUrl` is true (Mermaid SVG markers), local `url(#id)` references are preserved.
 */
export function stripUnsafeCss(cssText: string, allowLocalFragmentUrl = false): string {
  if (!cssText) return ''
  let cleaned = cssText.replace(UNSAFE_CSS_TOKEN_RE, '')
  cleaned = cleaned.replace(CSS_URL_RE, (_m, _q: string, target: string) => {
    const trimmed = target.trim()
    if (allowLocalFragmentUrl && LOCAL_FRAGMENT_RE.test(trimmed)) {
      return `url(${trimmed})`
    }
    return 'none'
  })
  return cleaned
}

let registeredPurifyInstance: typeof DOMPurify | null = null

function ensureDomPurifyHooks(): boolean {
  if (typeof window === 'undefined' || !DOMPurify?.isSupported) return false
  if (registeredPurifyInstance === DOMPurify) return true

  DOMPurify.addHook('uponSanitizeAttribute', (node, data) => {
    const attrName = (data.attrName || '').toLowerCase()
    const attrVal = (data.attrValue || '').trim()

    if (attrName.startsWith('on')) {
      data.keepAttr = false
      return
    }

    if (attrName === 'style') {
      const inSvg = node.namespaceURI === 'http://www.w3.org/2000/svg'
      const safe = stripUnsafeCss(attrVal, inSvg)
      if (!safe.trim()) {
        data.keepAttr = false
      } else {
        data.attrValue = safe
      }
      return
    }

    if (attrName === 'href' || attrName === 'xlink:href') {
      const inSvg = node.namespaceURI === 'http://www.w3.org/2000/svg'
      if (inSvg) {
        if (!LOCAL_FRAGMENT_RE.test(attrVal)) {
          data.keepAttr = false
        }
      } else if (!SAFE_HREF_RE.test(attrVal)) {
        data.keepAttr = false
      }
      return
    }

    if (node.tagName?.toLowerCase() === 'input') {
      if (attrName === 'type' && attrVal.toLowerCase() !== 'checkbox') {
        data.attrValue = 'checkbox'
      }
    }
  })

  DOMPurify.addHook('afterSanitizeElements', (node) => {
    if (node.nodeType !== 1) return
    const el = node as Element
    const tag = el.tagName.toLowerCase()
    if (tag === 'style' && el.textContent) {
      el.textContent = stripUnsafeCss(el.textContent, true)
    }
    if (tag === 'a') {
      const href = el.getAttribute('href') ?? ''
      if (/^https?:\/\//i.test(href)) {
        el.setAttribute('target', '_blank')
        el.setAttribute('rel', 'noopener noreferrer')
      }
    }
    if (tag === 'input') {
      el.setAttribute('type', 'checkbox')
      el.setAttribute('disabled', '')
    }
  })

  registeredPurifyInstance = DOMPurify
  return true
}

function escapeAttrValue(value: string): string {
  return value
    .replace(/&/g, '&amp;')
    .replace(/"/g, '&quot;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
}

function isAsciiLetter(code: number): boolean {
  return (code >= 65 && code <= 90) || (code >= 97 && code <= 122)
}

function isTagNameChar(code: number): boolean {
  return isAsciiLetter(code)
    || (code >= 48 && code <= 57)
    || code === 45 // -
    || code === 58 // :
}

function isAttrNameChar(code: number): boolean {
  return isTagNameChar(code) || code === 95 || code === 46 // _ .
}

function isSpaceChar(code: number): boolean {
  return code === 32 || code === 9 || code === 10 || code === 12 || code === 13
}

interface ParsedAttr {
  name: string
  value: string
  hasValue: boolean
}

/**
 * Single-pass state-machine HTML/SVG tokenizer & allowlist serializer for DOM-less
 * SSR / Node environments. Zero regex tag-stripping; fails closed on malformed,
 * nested (`<scr<script>ipt>`), or unclosed tags.
 */
function tokenizeAndSanitize(raw: string, mode: 'markdown' | 'svg'): string {
  if (!raw) return ''
  const allowedTags = mode === 'svg' ? MERMAID_ALLOWED_TAG_SET : MARKDOWN_ALLOWED_TAG_SET
  const allowedAttrs = mode === 'svg' ? MERMAID_ALLOWED_ATTR_SET : MARKDOWN_ALLOWED_ATTR_SET
  const dropContentTags = mode === 'svg' ? DROP_CONTENT_SVG : DROP_CONTENT_MARKDOWN

  const len = raw.length
  const out: string[] = []
  const openStack: string[] = []
  let dropUntilTag: string | null = null
  let inSvgStyle = false
  let svgStyleBuf = ''
  let i = 0

  while (i < len) {
    // 1. Inside a dropped element (<script>, <foreignObject>, <iframe>, etc.): skip until matching close tag or EOF.
    if (dropUntilTag !== null) {
      const nextLt = raw.indexOf('<', i)
      if (nextLt === -1) break // Unclosed dropped tag -> fail closed to EOF
      if (nextLt + 2 < len && raw[nextLt + 1] === '/') {
        let p = nextLt + 2
        while (p < len && isTagNameChar(raw.charCodeAt(p))) p += 1
        const closeName = raw.slice(nextLt + 2, p).toLowerCase()
        while (p < len && isSpaceChar(raw.charCodeAt(p))) p += 1
        if (closeName === dropUntilTag && p < len && raw[p] === '>') {
          dropUntilTag = null
          i = p + 1
          continue
        }
      }
      i = nextLt + 1
      continue
    }

    // 2. Inside SVG <style>: accumulate raw CSS until </style> and sanitize strictly.
    if (inSvgStyle) {
      const nextLt = raw.indexOf('<', i)
      if (nextLt === -1) {
        // Unclosed <style> -> fail closed (drop)
        inSvgStyle = false
        svgStyleBuf = ''
        break
      }
      svgStyleBuf += raw.slice(i, nextLt)
      if (nextLt + 2 < len && raw[nextLt + 1] === '/') {
        let p = nextLt + 2
        while (p < len && isTagNameChar(raw.charCodeAt(p))) p += 1
        const closeName = raw.slice(nextLt + 2, p).toLowerCase()
        while (p < len && isSpaceChar(raw.charCodeAt(p))) p += 1
        if (closeName === 'style' && p < len && raw[p] === '>') {
          const safeCss = stripUnsafeCss(svgStyleBuf, true).replace(/</g, '')
          out.push(`<style>${safeCss}</style>`)
          inSvgStyle = false
          svgStyleBuf = ''
          i = p + 1
          continue
        }
      }
      i = nextLt + 1
      continue
    }

    // 3. Normal text outside tags
    if (raw[i] !== '<') {
      const nextLt = raw.indexOf('<', i)
      const end = nextLt === -1 ? len : nextLt
      out.push(raw.slice(i, end).replace(/>/g, '&gt;'))
      i = end
      continue
    }

    // 4. HTML comments `<!-- ... -->`: skip cleanly (fail closed if unclosed)
    if (raw.startsWith('<!--', i)) {
      const closeComment = raw.indexOf('-->', i + 4)
      if (closeComment === -1) break
      i = closeComment + 3
      continue
    }

    // 5. Closing tag `</name>`
    if (i + 1 < len && raw[i + 1] === '/') {
      let p = i + 2
      if (p >= len || !isAsciiLetter(raw.charCodeAt(p))) {
        // Malformed closing sequence -> drop token
        i += 2
        continue
      }
      while (p < len && isTagNameChar(raw.charCodeAt(p))) p += 1
      const rawName = raw.slice(i + 2, p)
      const lowerName = rawName.toLowerCase()
      while (p < len && isSpaceChar(raw.charCodeAt(p))) p += 1
      if (p < len && raw[p] === '>') {
        i = p + 1
        if (allowedTags.has(lowerName)) {
          const stackIdx = openStack.lastIndexOf(lowerName)
          if (stackIdx !== -1) {
            while (openStack.length > stackIdx) {
              const popped = openStack.pop()!
              out.push(`</${popped}>`)
            }
          }
        }
      } else {
        // Malformed / unclosed closing tag -> fail closed
        i = p
      }
      continue
    }

    // 6. Opening tag `<name attrs...>`
    let p = i + 1
    if (p >= len || !isAsciiLetter(raw.charCodeAt(p))) {
      out.push('&lt;')
      i += 1
      continue
    }

    const nameStart = p
    while (p < len && isTagNameChar(raw.charCodeAt(p))) p += 1
    const rawTagName = raw.slice(nameStart, p)
    const lowerTag = rawTagName.toLowerCase()

    // Parse attributes with quote-aware state machine; abort & fail closed on nested `<` or EOF
    const attrs: ParsedAttr[] = []
    let selfClosing = false
    let closedCleanly = false
    let malformedNestedLt = false

    while (p < len) {
      while (p < len && isSpaceChar(raw.charCodeAt(p))) p += 1
      if (p >= len) break

      const ch = raw[p]!
      if (ch === '>') {
        closedCleanly = true
        p += 1
        break
      }
      if (ch === '/' && p + 1 < len && raw[p + 1] === '>') {
        selfClosing = true
        closedCleanly = true
        p += 2
        break
      }
      if (ch === '<') {
        // Nested `<` inside unclosed tag (e.g. `<scr<script>ipt>`) -> abort this outer tag and re-parse from `<`!
        malformedNestedLt = true
        break
      }

      const attrStart = p
      while (p < len && isAttrNameChar(raw.charCodeAt(p))) p += 1
      if (p === attrStart) {
        // Unexpected punctuation inside tag -> skip character safely
        p += 1
        continue
      }
      const attrName = raw.slice(attrStart, p)
      while (p < len && isSpaceChar(raw.charCodeAt(p))) p += 1

      let attrValue = ''
      let hasValue = false
      if (p < len && raw[p] === '=') {
        hasValue = true
        p += 1
        while (p < len && isSpaceChar(raw.charCodeAt(p))) p += 1
        if (p < len && (raw[p] === '"' || raw[p] === "'")) {
          const quote = raw[p]!
          p += 1
          const valStart = p
          while (p < len && raw[p] !== quote) p += 1
          attrValue = raw.slice(valStart, p)
          if (p < len && raw[p] === quote) {
            p += 1
          } else {
            // Unclosed quoted attribute -> fail closed to EOF
            closedCleanly = false
            break
          }
        } else {
          const valStart = p
          while (p < len && !isSpaceChar(raw.charCodeAt(p)) && raw[p] !== '>' && raw[p] !== '<') {
            p += 1
          }
          attrValue = raw.slice(valStart, p)
        }
      }
      attrs.push({ name: attrName, value: attrValue, hasValue })
    }

    if (malformedNestedLt) {
      // Drop the malformed outer fragment and resume tokenization cleanly at the nested `<`
      i = p
      continue
    }

    if (!closedCleanly) {
      // Unclosed tag reaching EOF -> fail closed (drop tag completely)
      break
    }

    i = p

    if (dropContentTags.has(lowerTag)) {
      if (!selfClosing) {
        dropUntilTag = lowerTag
      }
      continue
    }

    if (mode === 'svg' && lowerTag === 'style') {
      if (!selfClosing) {
        inSvgStyle = true
        svgStyleBuf = ''
      }
      continue
    }

    if (!allowedTags.has(lowerTag)) {
      continue
    }

    // Filter and serialize allowed attributes
    const safeAttrs: string[] = []
    let hasExternalAnchor = false
    let hasRel = false
    let hasTarget = false
    let hasInputType = false
    let hasInputDisabled = false

    for (const attr of attrs) {
      const lowerAttr = attr.name.toLowerCase()
      if (lowerAttr.startsWith('on')) continue
      if (lowerAttr === 'srcdoc' || lowerAttr === 'formaction') continue
      if (!allowedAttrs.has(lowerAttr)) continue

      if (lowerAttr === 'href' || lowerAttr === 'xlink:href') {
        const trimmedVal = attr.value.trim()
        if (mode === 'svg') {
          if (!LOCAL_FRAGMENT_RE.test(trimmedVal)) continue
        } else {
          if (!SAFE_HREF_RE.test(trimmedVal)) continue
          if (lowerTag === 'a' && /^https?:\/\//i.test(trimmedVal)) {
            hasExternalAnchor = true
          }
        }
        safeAttrs.push(`${attr.name}="${escapeAttrValue(trimmedVal)}"`)
        continue
      }

      if (lowerAttr === 'style') {
        const safeCss = stripUnsafeCss(attr.value, mode === 'svg').trim()
        if (!safeCss) continue
        safeAttrs.push(`style="${escapeAttrValue(safeCss)}"`)
        continue
      }

      if (lowerTag === 'input') {
        if (lowerAttr === 'type') {
          hasInputType = true
          safeAttrs.push('type="checkbox"')
          continue
        }
        if (lowerAttr === 'disabled') {
          hasInputDisabled = true
          safeAttrs.push('disabled')
          continue
        }
      }

      if (lowerTag === 'a' && lowerAttr === 'rel') hasRel = true
      if (lowerTag === 'a' && lowerAttr === 'target') hasTarget = true

      if (!attr.hasValue) {
        safeAttrs.push(attr.name)
      } else {
        safeAttrs.push(`${attr.name}="${escapeAttrValue(attr.value)}"`)
      }
    }

    if (lowerTag === 'a' && hasExternalAnchor) {
      if (!hasTarget) safeAttrs.push('target="_blank"')
      if (!hasRel) safeAttrs.push('rel="noopener noreferrer"')
    }
    if (lowerTag === 'input') {
      if (!hasInputType) safeAttrs.push('type="checkbox"')
      if (!hasInputDisabled) safeAttrs.push('disabled')
    }

    const attrStr = safeAttrs.length > 0 ? ` ${safeAttrs.join(' ')}` : ''
    const isVoid = VOID_TAGS.has(lowerTag)
    if (selfClosing || isVoid) {
      out.push(`<${rawTagName}${attrStr}${selfClosing ? ' /' : ''}>`)
    } else {
      out.push(`<${rawTagName}${attrStr}>`)
      openStack.push(lowerTag)
    }
  }

  // Close any remaining unclosed allowed tags
  while (openStack.length > 0) {
    out.push(`</${openStack.pop()!}>`)
  }

  return out.join('')
}

/**
 * Sanitizes HTML produced by Markdown, Highlight.js, KaTeX, and search highlighters
 * before binding to `v-html`.
 */
export function sanitizeMarkdownHtml(html: string): string {
  if (!html) return ''
  if (ensureDomPurifyHooks()) {
    return DOMPurify.sanitize(html, {
      ALLOWED_TAGS: [...MARKDOWN_ALLOWED_TAGS],
      ALLOWED_ATTR: [...MARKDOWN_ALLOWED_ATTR],
      FORBID_TAGS: [...MARKDOWN_FORBID_TAGS],
      FORBID_ATTR: ['srcdoc', 'formaction', 'xlink:href'],
      ALLOW_DATA_ATTR: false,
      RETURN_TRUSTED_TYPE: false,
    })
  }
  return tokenizeAndSanitize(html, 'markdown')
}

/**
 * Sanitizes Mermaid SVG output before mounting into `v-html`.
 * Strictly blocks `<foreignObject>`, `<script>`, `<iframe>`, `on*`, external `href`/`xlink:href`,
 * and non-fragment CSS `url(...)`.
 */
export function sanitizeMermaidSvg(svg: string): string {
  if (!svg) return ''
  if (ensureDomPurifyHooks()) {
    return DOMPurify.sanitize(svg, {
      USE_PROFILES: { svg: true, svgFilters: true },
      ADD_TAGS: ['style'],
      FORBID_TAGS: [...MERMAID_FORBID_TAGS],
      FORBID_ATTR: ['srcdoc', 'formaction'],
      ALLOW_DATA_ATTR: false,
      RETURN_TRUSTED_TYPE: false,
    })
  }
  return tokenizeAndSanitize(svg, 'svg')
}
