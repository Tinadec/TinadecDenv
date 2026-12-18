import { describe, expect, it } from 'vitest'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import { extractCallCardFromPayload, messageAlignmentForLayout } from './chatLayout'
import { highlightCodeAsync, resolveAllowlistedLanguage } from './codeHighlight'
import { parseMarkdownBlocks, renderInlineMarkdown } from './markdown'
import { sanitizeMarkdownHtml, sanitizeMermaidSvg, stripUnsafeCss } from './sanitizeHtml'
import {
  buildVirtualRowKey,
  computeAnchorScrollTop,
  detectPrependCount,
  estimateMessageRowHeight,
  shouldTriggerLoadOlder,
} from './virtualStream'
import toolTraceSfc from './AgentToolTraceCard.vue?raw'
import composerSfc from './DenvComposer.vue?raw'
import diffApprovalSfc from './InlineDiffApprovalCard.vue?raw'
import linkPreviewSfc from './LinkPreviewCard.vue?raw'
import markdownRenderSfc from './MarkdownRender.vue?raw'
import mermaidBlockSfc from './MermaidBlock.vue?raw'
import messageItemSfc from './DenvMessageItem.vue?raw'
import messageStreamSfc from './DenvMessageStream.vue?raw'
import topicPanelSfc from './DenvTopicPanel.vue?raw'

function makeMsg(overrides: Partial<MessageDto> = {}): MessageDto {
  return {
    id: 'msg_1',
    channel_id: 'chn_1',
    conversation_id: 'cnv_1',
    seq: 1,
    sender_kind: 'user',
    sender_id: 'usr_1',
    client_msg_id: 'cli_1',
    kind: 'text',
    body_text: 'hello',
    payload_json: {},
    created_at: 1_700_000_000_000,
    ...overrides,
  }
}

describe('@denv/chat-kit Phase 2 Pillar 3.1: DOMPurify HTML & Mermaid SVG XSS Sanitization', () => {
  it('strips scripts, iframes, foreignObject, event handlers, dangerous hrefs, and CSS url() from Markdown HTML', () => {
    const hostile = [
      '<p onclick="alert(1)">Hello</p>',
      '<script>alert("xss")</script>',
      '<iframe src="https://evil.example"></iframe>',
      '<foreignObject><body xmlns="http://www.w3.org/1999/xhtml"><img src=x onerror=alert(1)></body></foreignObject>',
      '<a href="javascript:alert(1)" onmouseover="evil()">bad link</a>',
      '<span style="background:url(https://evil.example/leak.png); color:red">styled</span>',
      '<a href="https://tinadec.dev">safe link</a>',
    ].join('')

    const clean = sanitizeMarkdownHtml(hostile)
    expect(clean).not.toContain('<script')
    expect(clean).not.toContain('<iframe')
    expect(clean).not.toContain('foreignObject')
    expect(clean).not.toContain('onclick')
    expect(clean).not.toContain('onmouseover')
    expect(clean).not.toContain('onerror')
    expect(clean).not.toContain('javascript:')
    expect(clean).not.toContain('https://evil.example/leak.png')
    expect(clean).toContain('Hello')
    expect(clean).toContain('href="https://tinadec.dev"')
  })

  it('strips Mermaid SVG XSS vectors (foreignObject, script, on*, external xlink:href, external CSS url) while preserving local markers', () => {
    const hostileSvg = [
      '<svg viewBox="0 0 100 100">',
      '<style>.edge { background: url(https://evil.example/p.png); marker-end: url(#arrowhead); }</style>',
      '<script>alert(1)</script>',
      '<foreignObject width="100" height="100"><div><img src=x onerror=alert(1) /></div></foreignObject>',
      '<a xlink:href="javascript:alert(1)"><text onclick="alert(2)">Click</text></a>',
      '<g><path d="M0 0 L10 10" style="marker-end: url(#arrowhead)" onload="alert(3)" /></g>',
      '</svg>',
    ].join('')

    const clean = sanitizeMermaidSvg(hostileSvg)
    expect(clean).not.toContain('<script')
    expect(clean).not.toContain('foreignObject')
    expect(clean).not.toContain('javascript:')
    expect(clean).not.toContain('onclick')
    expect(clean).not.toContain('onload')
    expect(clean).not.toContain('onerror')
    expect(clean).not.toContain('https://evil.example/p.png')
    expect(clean).toContain('url(#arrowhead)')
    expect(clean).toContain('<path')
  })

  it('strips dangerous CSS expressions and external URLs via stripUnsafeCss', () => {
    expect(stripUnsafeCss('background: url(https://evil/a.png); width: expression(alert(1));')).not.toContain('evil')
    expect(stripUnsafeCss('background: url(https://evil/a.png); width: expression(alert(1));')).not.toContain('expression')
    expect(stripUnsafeCss('marker-end: url(#arrow-1)', true)).toContain('url(#arrow-1)')
    expect(stripUnsafeCss('marker-end: url(https://evil/#arrow)', true)).not.toContain('evil')
  })

  it('fails closed on nested, malformed, and unclosed XSS payloads without regex tag-stripping bypasses', () => {
    // Nested `<scr<script>ipt>` reconstruction attack
    const nested = sanitizeMarkdownHtml('<scr<script>ipt>alert(1)</script><p>ok</p>')
    expect(nested).not.toContain('<script')
    expect(nested).not.toContain('alert(1)')
    expect(nested).toContain('<p>ok</p>')

    // Unclosed tag reaching EOF
    const unclosedImg = sanitizeMarkdownHtml('<p>safe</p><img src=x onerror=alert(1)')
    expect(unclosedImg).not.toContain('<img')
    expect(unclosedImg).not.toContain('onerror')
    expect(unclosedImg).toContain('<p>safe</p>')

    // `>` inside quoted attribute value must NOT prematurely close tag and leak `onerror`
    const quotedGt = sanitizeMarkdownHtml('<a href="https://tinadec.dev" title="a > b" onclick="alert(1)">ok</a>')
    expect(quotedGt).not.toContain('onclick')
    expect(quotedGt).toContain('href="https://tinadec.dev"')

    // Unclosed/broken SVG foreignObject & nested script in Mermaid SVG
    const brokenSvg = sanitizeMermaidSvg('<svg viewBox="0 0 10 10"><fore<foreignObject>ignObject><img src=x onerror=alert(1)></svg>')
    expect(brokenSvg).not.toContain('foreignObject')
    expect(brokenSvg).not.toContain('onerror')
    expect(brokenSvg).not.toContain('<img')
  })
})

describe('@denv/chat-kit Phase 2 Pillar 3.1: KaTeX Currency Shielding, Multi-URL Autolink & Lazy Highlight.js', () => {
  it('shields currency amounts, escaped dollars, whitespace dollars, and code spans from false KaTeX parsing', () => {
    const cases = [
      'Price is $100 today',
      'Total is USD $100 for the license',
      'Compare $5 and $10 plans',
      'Literal $ foo $ should not render math',
      'Escaped \\$x + y$ stays literal',
      'Code span `$E = mc^2$` stays literal',
    ]
    for (const input of cases) {
      const html = renderInlineMarkdown(input)
      expect(html, `Input "${input}" must NOT trigger KaTeX`).not.toContain('class="katex')
      expect(html, `Input "${input}" must NOT wrap md-inline-math`).not.toContain('md-inline-math')
    }
    expect(renderInlineMarkdown('Escaped \\$x stays')).toContain('$x stays')
  })

  it('renders block $$...$$ and valid inline $...$ KaTeX formulas safely', () => {
    const inlineHtml = renderInlineMarkdown('Einstein wrote $E = mc^2$ in 1905.')
    expect(inlineHtml).toContain('md-inline-math')
    expect(inlineHtml).toContain('katex')

    const blocks = parseMarkdownBlocks('$$\n\\sum_{i=1}^{n} i = \\frac{n(n+1)}{2}\n$$\n\nParagraph after.')
    expect(blocks.some((b) => b.kind === 'math' && b.html.includes('katex'))).toBe(true)
    expect(blocks.some((b) => b.kind === 'prose' && b.html.includes('Paragraph after.'))).toBe(true)
  })

  it('auto-links ALL bare http(s) URLs on the same line (fixes missing /g regex bug)', () => {
    const html = renderInlineMarkdown('Docs: https://a.example/one and https://b.example/two plus https://c.example/three.')
    expect(html).toContain('href="https://a.example/one"')
    expect(html).toContain('href="https://b.example/two"')
    expect(html).toContain('href="https://c.example/three"')
    const linkMatches = html.match(/<a\b/g) ?? []
    expect(linkMatches.length).toBe(3)
  })

  it('routes ```mermaid fences to mermaid blocks and highlights allowlisted languages lazily via highlight.js/lib/core', async () => {
    const blocks = parseMarkdownBlocks('```mermaid\ngraph TD\n  A-->B\n```')
    expect(blocks).toHaveLength(1)
    expect(blocks[0]!.kind).toBe('mermaid')

    expect(resolveAllowlistedLanguage('ts')).toBe('typescript')
    expect(resolveAllowlistedLanguage('golang')).toBe('go')
    expect(resolveAllowlistedLanguage('py')).toBe('python')
    expect(resolveAllowlistedLanguage('cs')).toBe('csharp')
    expect(resolveAllowlistedLanguage('diff')).toBe('diff')
    expect(resolveAllowlistedLanguage('../evil-lang')).toBeNull()

    const tsHighlighted = await highlightCodeAsync('const x: number = 42 // <script>alert(1)</script>', 'ts')
    expect(tsHighlighted).toContain('hljs-')
    expect(tsHighlighted).not.toContain('<script>')

    const unknownFallback = await highlightCodeAsync('<img src=x onerror=alert(1)>', 'unknown-lang')
    expect(unknownFallback).not.toContain('<img')
    expect(unknownFallback).toContain('&lt;img')
  })
})

describe('@denv/chat-kit Phase 2 Pillar 1.1: Virtual Scroll Keys, Prepend Detection & Anchor Restoration', () => {
  it('builds composite scope-isolated virtual keys and detects prepended history pages accurately', () => {
    const msg = makeMsg({ id: 'm_10', conversation_id: 'cnv_a', seq: 10 })
    const k1 = buildVirtualRowKey('https://s1.example', 'cnv_a', msg)
    const k2 = buildVirtualRowKey('https://s2.example', 'cnv_a', msg)
    expect(k1).not.toBe(k2)
    expect(k1).toContain('10')
    expect(k1).toContain('m_10')

    expect(detectPrependCount(['m5', 'm6', 'm7'], ['m1', 'm2', 'm3', 'm4', 'm5', 'm6', 'm7'])).toBe(4)
    expect(detectPrependCount(['m1', 'm2'], ['m1', 'm2', 'm3'])).toBe(0)
    expect(detectPrependCount([], ['m1', 'm2'])).toBe(0)
  })

  it('restores exact viewport anchor offset after prepending and async row height expansion', () => {
    // Anchor message was 34px below container top; after prepend + async image expansion it sits at itemTop = 1480px
    expect(computeAnchorScrollTop(1480, 34)).toBe(1446)
    expect(computeAnchorScrollTop(10, 50)).toBe(0)

    expect(shouldTriggerLoadOlder(80, true, false)).toBe(true)
    expect(shouldTriggerLoadOlder(80, false, false)).toBe(false)
    expect(shouldTriggerLoadOlder(80, true, true)).toBe(false)
    expect(shouldTriggerLoadOlder(400, true, false)).toBe(false)

    const tallMsg = makeMsg({ body_text: '```ts\nconst a = 1\n```\n$$x^2$$', payload_json: { attachments: [{ id: 'a1' }] } })
    const shortMsg = makeMsg({ body_text: 'hi' })
    expect(estimateMessageRowHeight(tallMsg, 'compact', false)).toBeGreaterThan(estimateMessageRowHeight(shortMsg, 'compact', true))
  })
})

describe('@denv/chat-kit Phase 2 SFC Security & Architecture Contracts', () => {
  it('enforces ZERO v-html in AgentToolTraceCard, InlineDiffApprovalCard, and LinkPreviewCard, and zero PWA store imports', () => {
    const plainOnlySfcs: Array<[string, string]> = [
      ['AgentToolTraceCard.vue', toolTraceSfc],
      ['InlineDiffApprovalCard.vue', diffApprovalSfc],
      ['LinkPreviewCard.vue', linkPreviewSfc],
    ]
    for (const [name, src] of plainOnlySfcs) {
      expect(src, `${name} MUST NEVER bind v-html`).not.toMatch(/v-html\s*=/)
      expect(src, `${name} must not import PWA stores`).not.toMatch(
        /useWorkspaceStore|from ['"].*stores\/|from ['"]pinia['"]|apps\/client-web/,
      )
      expect(src, `${name} must guard svg flex-shrink`).toContain('flex-shrink: 0;')
    }

    expect(toolTraceSfc).toContain('停止生成')
    expect(toolTraceSfc).toContain("emit('cancel'")
    expect(diffApprovalSfc).toContain('diff-risk-badge')
    expect(diffApprovalSfc).toContain('diff-lock-status')
    expect(diffApprovalSfc).toContain("emit('approve'")
    expect(diffApprovalSfc).toContain("emit('reject'")
    expect(linkPreviewSfc).toContain('/api/v1/links/unfurl-image/')
    expect(linkPreviewSfc).toContain('referrerpolicy="no-referrer"')
  })

  it('verifies MermaidBlock strict security, MarkdownRender KaTeX/collapse/sanitizer, and DenvMessageStream virtualization', () => {
    expect(mermaidBlockSfc).toContain("securityLevel: 'strict'")
    expect(mermaidBlockSfc).toContain('htmlLabels: false')
    expect(mermaidBlockSfc).toContain('sanitizeMermaidSvg')
    expect(mermaidBlockSfc).toContain("import('mermaid')")

    expect(markdownRenderSfc).toContain('katex/dist/katex.min.css')
    expect(markdownRenderSfc).toContain('sanitizeMarkdownHtml')
    expect(markdownRenderSfc).toContain('CODE_COLLAPSE_LINE_THRESHOLD = 25')
    expect(markdownRenderSfc).toContain('markdown-code-toggle')
    expect(markdownRenderSfc).toContain("import('./MermaidBlock.vue')")

    expect(messageStreamSfc).toContain('@tanstack/vue-virtual')
    expect(messageStreamSfc).toContain('useVirtualizer')
    expect(messageStreamSfc).toContain('measureElement')
    expect(messageStreamSfc).toContain('ResizeObserver')
    expect(messageStreamSfc).toContain('captureAnchor')
    expect(messageStreamSfc).toContain('restoreAnchor')
    expect(messageStreamSfc).toContain('overflow-anchor: none')
  })

  it('verifies Wave 1 P0 UX fixes: bubble right-alignment, discoverable Call Card, and zero P2P composer button', () => {
    // Fix #1: Bubble self-message right alignment
    expect(messageStreamSfc).toMatch(/\.denv-virtual-row\s*\{[\s\S]*?display:\s*flex;[\s\S]*?flex-direction:\s*column;/)
    expect(messageItemSfc).toMatch(/\.denv-msg-row\.layout-bubble\.align-end:not\(\.is-system\)\s*\{[\s\S]*?align-self:\s*flex-end;[\s\S]*?margin-left:\s*auto;/)
    expect(messageAlignmentForLayout('usr_self', 'usr_self', 'bubble')).toBe('end')
    expect(messageAlignmentForLayout('usr_peer', 'usr_self', 'bubble')).toBe('start')
    expect(messageAlignmentForLayout('usr_self', 'usr_self', 'compact')).toBe('start')

    // Fix #2: Call Card extraction, active/ended UI, emits, and zero engineer jargon
    const activeCard = extractCallCardFromPayload({
      call_card: {
        room_id: 'room_1',
        meeting_id: 'mtg_1',
        mode: 'video',
        status: 'active',
        initiator_id: 'usr_a',
        initiator_name: 'Alice',
        participants: [{ user_id: 'usr_a', display_name: 'Alice' }, { user_id: 'usr_b', display_name: 'Bob' }],
        started_at: 1_700_000_000_000,
      },
    })
    expect(activeCard).toMatchObject({
      room_id: 'room_1',
      meeting_id: 'mtg_1',
      mode: 'video',
      status: 'active',
      initiator_name: 'Alice',
    })
    expect(activeCard?.participants).toHaveLength(2)

    const endedCard = extractCallCardFromPayload({
      call_card: {
        room_id: 'room_1',
        mode: 'audio',
        status: 'ended',
        initiator_id: 'usr_a',
        initiator_name: 'Alice',
        participants: [],
        started_at: 1_700_000_000_000,
        duration_sec: 125,
        note_id: 'note_42',
      },
    })
    expect(endedCard).toMatchObject({ status: 'ended', duration_sec: 125, note_id: 'note_42' })

    expect(messageItemSfc).toContain('data-testid="msg-call-card"')
    expect(messageItemSfc).toContain('加入通话')
    expect(messageItemSfc).toContain('回到通话')
    expect(messageItemSfc).toContain('查看 AI 纪要')
    expect(messageItemSfc).toContain("emit('join-call', resolvedCallCard)")
    expect(messageItemSfc).toContain("emit('open-meeting-note', resolvedCallCard)")
    expect(messageItemSfc).not.toMatch(/Pion SFU|External SFU|Built-in Extractor/i)
    expect(messageStreamSfc).toContain("emit('join-call'")
    expect(messageStreamSfc).toContain("emit('open-meeting-note'")
    expect(topicPanelSfc).toContain("emit('join-call'")
    expect(topicPanelSfc).toContain("emit('open-meeting-note'")

    // Fix #3: Zero P2P button/prop/slot in DenvComposer
    expect(composerSfc).not.toMatch(/p2pEnabled|p2pLabel|p2p-trigger|p2p-action|P2P 直传|P2P transfer/i)
  })
})
