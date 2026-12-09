export type InlineHtmlTag = 'span' | 'strong' | 'em' | 'u' | 's' | 'mark'

export type InlineHtmlStyle = {
  color?: string
  backgroundColor?: string
  fontWeight?: string
  fontStyle?: string
  textDecoration?: string
  fontSize?: string
  fontFamily?: string
  padding?: string
  borderRadius?: string
}

export type InlineHtmlElement = {
  tag: InlineHtmlTag
  className?: string
  style?: InlineHtmlStyle
  children: InlineHtmlNode[]
}

export type InlineHtmlNode = string | InlineHtmlElement

const MAX_DEPTH = 12
const HEX_COLOR = /^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$/
const RGB_COLOR = /^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})(?:\s*,\s*(0|1|0?\.\d+))?\s*\)$/
const FONT_SIZE = /^(?:(\d{1,2}(?:\.\d)?)(px)|(\d(?:\.\d{1,2})?)(em|rem)|small|medium|large|x-large)$/
const PADDING = /^(\d{1,2})px(?:\s+(\d{1,2})px)?$/
const BORDER_RADIUS = /^(\d{1,3})px$/

const ALLOWED_CLASSES = new Set([
  'badge', 'tag', 'line', 'heading', 'emphasis', 'muted', 'info', 'warning', 'critical', 'met', 'below',
])

const ALLOWED_COLORS = new Set([
  'black', 'white', 'red', 'green', 'blue', 'orange', 'gray', 'grey', 'purple', 'yellow',
  'teal', 'navy', 'maroon', 'crimson', 'darkred', 'darkgreen', 'darkblue', 'gold', 'indigo',
  'coral', 'brown', 'olive', 'cyan', 'magenta',
])

const ALLOWED_FONT_WEIGHTS = new Set(['normal', 'bold', '400', '500', '600', '700', '800'])
const ALLOWED_DECORATIONS = new Set(['none', 'underline', 'line-through'])

const ALLOWED_FONTS: Record<string, string> = {
  'sans-serif': 'sans-serif',
  serif: 'serif',
  monospace: 'monospace',
  'pingfang sc': 'PingFang SC',
  'microsoft yahei': 'Microsoft YaHei',
  simsun: 'SimSun',
  simhei: 'SimHei',
  kaiti: 'KaiTi',
  fangsong: 'FangSong',
  'noto sans sc': 'Noto Sans SC',
  'noto serif sc': 'Noto Serif SC',
  helvetica: 'Helvetica',
  arial: 'Arial',
  georgia: 'Georgia',
  'times new roman': 'Times New Roman',
  'courier new': 'Courier New',
}

const DANGEROUS_BLOCK_TAGS = new Set(['script', 'style', 'iframe', 'object', 'embed', 'svg', 'math'])

/**
 * Block-level tags the model may use for layout. They are never rendered as
 * real block elements; each becomes a `<span>` carrying a layout class that
 * CSS displays as its own line, so paragraphs, sub-headings and list items
 * keep their line structure while the output stays within the inline allowlist.
 */
const BLOCK_LAYOUT_CLASSES: Record<string, string> = {
  p: 'report-line',
  div: 'report-line',
  section: 'report-line',
  article: 'report-line',
  blockquote: 'report-line report-quote',
  h1: 'report-line report-heading',
  h2: 'report-line report-heading',
  h3: 'report-line report-heading',
  h4: 'report-line report-heading',
  h5: 'report-line report-heading',
  h6: 'report-line report-heading',
  li: 'report-line report-item',
}

/** List containers only group items; their own tags carry no output. */
const TRANSPARENT_TAGS = new Set(['ul', 'ol'])

/** Line-level classes: elements carrying one start on a new line. */
const LINE_CLASS = /(?:^|\s)report-(?:line|heading|item|quote)(?:\s|$)/

/** Reports whether a parsed node is rendered on its own line. */
function isLineNode(node: InlineHtmlNode | undefined): node is InlineHtmlElement {
  return typeof node === 'object' && Boolean(node.className && LINE_CLASS.test(node.className))
}

/** Merges two class lists, keeping the first occurrence of each token. */
function mergeClassNames(...lists: Array<string | undefined>): string | undefined {
  const out: string[] = []
  for (const list of lists) {
    for (const token of list?.split(/\s+/) ?? []) {
      if (token && !out.includes(token)) out.push(token)
    }
  }
  return out.length ? out.join(' ') : undefined
}

/**
 * Removes the whitespace (including source newlines) that only separates
 * line-level elements, so `<p>a</p>\n<p>b</p>` does not render an extra blank
 * line under `white-space: pre-line`. Text inside a line keeps its newlines.
 */
function trimAroundLines(nodes: InlineHtmlNode[]): InlineHtmlNode[] {
  const out: InlineHtmlNode[] = []
  nodes.forEach((node, index) => {
    if (typeof node !== 'string') {
      out.push({ ...node, children: trimAroundLines(node.children) })
      return
    }
    let text = node
    if (index === 0 || isLineNode(nodes[index - 1])) text = text.replace(/^[ \t]*\n\s*/, '')
    if (index === nodes.length - 1 || isLineNode(nodes[index + 1])) text = text.replace(/\s*\n[ \t]*$/, '')
    if ((index === 0 || isLineNode(nodes[index - 1])) && (index === nodes.length - 1 || isLineNode(nodes[index + 1])) && !text.trim()) return
    if (text) out.push(text)
  })
  return out
}

function canonicalTag(name: string): InlineHtmlTag | undefined {
  switch (name.toLowerCase()) {
    case 'span': return 'span'
    case 'strong':
    case 'b': return 'strong'
    case 'em':
    case 'i': return 'em'
    case 'u': return 'u'
    case 's':
    case 'del': return 's'
    case 'mark': return 'mark'
    default: return undefined
  }
}

function decodeEntities(text: string): string {
  if (!text.includes('&')) return text
  return text.replace(/&(?:#x([0-9a-fA-F]+)|#(\d+)|([a-zA-Z]+));/g, (full, hex, dec, named) => {
    if (hex) {
      const code = Number.parseInt(hex, 16)
      return Number.isFinite(code) && code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : full
    }
    if (dec) {
      const code = Number.parseInt(dec, 10)
      return Number.isFinite(code) && code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : full
    }
    switch (named) {
      case 'lt': return '<'
      case 'gt': return '>'
      case 'amp': return '&'
      case 'quot': return '"'
      case 'apos': return "'"
      case 'nbsp': return '\u00a0'
      default: return full
    }
  })
}

function isValidColor(raw: string): boolean {
  const v = raw.trim()
  if (HEX_COLOR.test(v)) return true
  const lower = v.toLowerCase()
  if (ALLOWED_COLORS.has(lower)) return true
  const m = RGB_COLOR.exec(lower)
  if (!m) return false
  for (const ch of [m[1], m[2], m[3]]) {
    const n = Number(ch)
    if (!Number.isInteger(n) || n < 0 || n > 255) return false
  }
  if (m[4] !== undefined) {
    const a = Number(m[4])
    if (!Number.isFinite(a) || a < 0 || a > 1) return false
  }
  return true
}

function sanitizeFontSize(raw: string): string | undefined {
  const v = raw.trim().toLowerCase()
  const m = FONT_SIZE.exec(v)
  if (!m) return undefined
  if (m[2] === 'px') {
    const n = Number(m[1])
    return n >= 11 && n <= 24 ? v : undefined
  }
  if (m[4] === 'em' || m[4] === 'rem') {
    const n = Number(m[3])
    return n >= 0.75 && n <= 1.5 ? v : undefined
  }
  return v
}

function sanitizeFontFamily(raw: string): string | undefined {
  const out: string[] = []
  for (const part of raw.split(',')) {
    const cleaned = part.trim().replace(/^["']|["']$/g, '')
    if (!cleaned) continue
    const canonical = ALLOWED_FONTS[cleaned.toLowerCase()]
    if (!canonical) continue
    out.push(canonical.includes(' ') ? `'${canonical}'` : canonical)
    if (out.length >= 4) break
  }
  return out.length ? out.join(', ') : undefined
}

function sanitizePadding(raw: string): string | undefined {
  const v = raw.trim().toLowerCase()
  const m = PADDING.exec(v)
  if (!m) return undefined
  const p1 = Number(m[1])
  if (!Number.isInteger(p1) || p1 < 0 || p1 > 8) return undefined
  if (!m[2]) return `${p1}px`
  const p2 = Number(m[2])
  if (!Number.isInteger(p2) || p2 < 0 || p2 > 14) return undefined
  return `${p1}px ${p2}px`
}

function sanitizeBorderRadius(raw: string): string | undefined {
  const v = raw.trim().toLowerCase()
  const m = BORDER_RADIUS.exec(v)
  if (!m) return undefined
  const n = Number(m[1])
  return Number.isInteger(n) && n >= 0 && n <= 999 ? `${n}px` : undefined
}

function sanitizeClassNames(raw: string | undefined): string | undefined {
  if (!raw) return undefined
  const seen = new Set<string>()
  const out: string[] = []
  for (const token of raw.toLowerCase().split(/\s+/)) {
    if (ALLOWED_CLASSES.has(token) && !seen.has(token)) {
      seen.add(token)
      out.push('report-' + token)
    }
  }
  return out.length ? out.join(' ') : undefined
}

function sanitizeInlineStyle(raw: string | undefined): InlineHtmlStyle | undefined {
  if (!raw) return undefined
  const style: InlineHtmlStyle = {}
  let hasAny = false
  for (const decl of raw.split(';')) {
    const trimmed = decl.trim()
    if (!trimmed) continue
    const sep = trimmed.indexOf(':')
    if (sep <= 0) continue
    const prop = trimmed.slice(0, sep).trim().toLowerCase()
    const val = trimmed.slice(sep + 1).trim()
    switch (prop) {
      case 'color':
        if (isValidColor(val)) { style.color = val; hasAny = true }
        break
      case 'background-color':
        if (isValidColor(val)) { style.backgroundColor = val; hasAny = true }
        break
      case 'font-weight': {
        const lv = val.toLowerCase()
        if (ALLOWED_FONT_WEIGHTS.has(lv)) { style.fontWeight = lv; hasAny = true }
        break
      }
      case 'font-style': {
        const lv = val.toLowerCase()
        if (lv === 'normal' || lv === 'italic') { style.fontStyle = lv; hasAny = true }
        break
      }
      case 'text-decoration': {
        const lv = val.toLowerCase()
        if (ALLOWED_DECORATIONS.has(lv)) { style.textDecoration = lv; hasAny = true }
        break
      }
      case 'font-size': {
        const clean = sanitizeFontSize(val)
        if (clean) { style.fontSize = clean; hasAny = true }
        break
      }
      case 'font-family': {
        const clean = sanitizeFontFamily(val)
        if (clean) { style.fontFamily = clean; hasAny = true }
        break
      }
      case 'padding': {
        const clean = sanitizePadding(val)
        if (clean) { style.padding = clean; hasAny = true }
        break
      }
      case 'border-radius': {
        const clean = sanitizeBorderRadius(val)
        if (clean) { style.borderRadius = clean; hasAny = true }
        break
      }
    }
  }
  return hasAny ? style : undefined
}

function parseAttributes(raw: string): Record<string, string> {
  const attrs: Record<string, string> = {}
  let i = 0
  const n = raw.length
  while (i < n) {
    while (i < n && /[\s/]/.test(raw[i])) i++
    if (i >= n) break
    const start = i
    while (i < n && !/[=\s/]/.test(raw[i])) i++
    const name = raw.slice(start, i).toLowerCase()
    while (i < n && /\s/.test(raw[i])) i++
    let val = ''
    if (i < n && raw[i] === '=') {
      i++
      while (i < n && /\s/.test(raw[i])) i++
      if (i < n && (raw[i] === '"' || raw[i] === "'")) {
        const quote = raw[i++]
        const vstart = i
        while (i < n && raw[i] !== quote) i++
        val = decodeEntities(raw.slice(vstart, i))
        if (i < n && raw[i] === quote) i++
      } else {
        const vstart = i
        while (i < n && !/\s/.test(raw[i])) i++
        val = decodeEntities(raw.slice(vstart, i))
      }
    }
    if (name) attrs[name] = val
  }
  return attrs
}

function findTagEnd(s: string, start: number): number {
  let quote = ''
  for (let i = start; i < s.length; i++) {
    const c = s[i]
    if (quote) {
      if (c === quote) quote = ''
      continue
    }
    if (c === '"' || c === "'") {
      quote = c
      continue
    }
    if (c === '>') return i
  }
  return -1
}

function replaceMarkdownBoldOutsideTags(input: string): string {
  if (!input.includes('**')) return input
  let out = ''
  let i = 0
  const n = input.length
  while (i < n) {
    if (input[i] === '<') {
      const end = findTagEnd(input, i + 1)
      if (end !== -1 && i + 1 < end && /[A-Za-z/!]/.test(input[i + 1])) {
        out += input.slice(i, end + 1)
        i = end + 1
        continue
      }
    }
    const nextRel = input.indexOf('<', i + 1)
    const chunk = nextRel === -1 ? input.slice(i) : input.slice(i, nextRel)
    i = nextRel === -1 ? n : nextRel
    out += chunk.replace(/\*\*([^*\r\n<>]+?)\*\*/g, (match, inner: string) => (
      inner.trim() ? `<strong>${inner}</strong>` : match
    ))
  }
  return out
}

/**
 * Parses model-authored conclusion text into a safe node tree. Inline styling
 * tags are allowlisted; block tags become line-level spans; `<br>` and source
 * newlines are kept as `\n` for the renderer's `white-space: pre-line`.
 */
export function parseInlineHtml(input: string): InlineHtmlNode[] {
  if (!input) return []
  const text = replaceMarkdownBoldOutsideTags(input)
  if (!text.includes('<')) return [text]

  const root: InlineHtmlNode[] = []
  const stack: InlineHtmlElement[] = []
  // Source tag names parallel to `stack`, used to pair closing tags.
  const sources: string[] = []
  let discardTag = ''
  let discardDepth = 0

  const currentChildren = () => (stack.length ? stack[stack.length - 1].children : root)
  const pushText = (seg: string) => {
    if (!seg || discardTag) return
    const decoded = decodeEntities(seg)
    const target = currentChildren()
    if (target.length && typeof target[target.length - 1] === 'string') {
      target[target.length - 1] = (target[target.length - 1] as string) + decoded
    } else {
      target.push(decoded)
    }
  }

  let i = 0
  const n = text.length
  while (i < n) {
    if (text[i] !== '<') {
      const next = text.indexOf('<', i)
      if (next === -1) {
        pushText(text.slice(i))
        break
      }
      pushText(text.slice(i, next))
      i = next
      continue
    }

    if (text.startsWith('<!--', i)) {
      const commentEnd = text.indexOf('-->', i + 4)
      i = commentEnd === -1 ? n : commentEnd + 3
      continue
    }

    let pos = i + 1
    let closing = false
    if (pos < n && text[pos] === '/') {
      closing = true
      pos++
    }
    if (pos >= n || !/[A-Za-z]/.test(text[pos])) {
      pushText('<')
      i++
      continue
    }
    const nameStart = pos
    while (pos < n && /[A-Za-z0-9-]/.test(text[pos])) pos++
    if (pos < n && !/[>/\s]/.test(text[pos])) {
      pushText('<')
      i++
      continue
    }
    const end = findTagEnd(text, pos)
    if (end === -1) {
      pushText('<')
      i++
      continue
    }

    const tagName = text.slice(nameStart, pos).toLowerCase()
    let rawAttrs = text.slice(pos, end).trim()
    const selfClosing = !closing && rawAttrs.endsWith('/')
    if (selfClosing) rawAttrs = rawAttrs.slice(0, -1).trim()
    i = end + 1

    if (discardTag) {
      if (tagName === discardTag) {
        if (closing) {
          discardDepth--
          if (discardDepth <= 0) {
            discardTag = ''
            discardDepth = 0
          }
        } else if (!selfClosing) {
          discardDepth++
        }
      }
      continue
    }

    if (DANGEROUS_BLOCK_TAGS.has(tagName)) {
      if (!closing && !selfClosing) {
        discardTag = tagName
        discardDepth = 1
      }
      continue
    }

    // <br> is an explicit line break; rendered via `white-space: pre-line`.
    if (tagName === 'br') {
      pushText('\n')
      continue
    }
    if (TRANSPARENT_TAGS.has(tagName)) continue

    const blockClass = BLOCK_LAYOUT_CLASSES[tagName]
    const canonical = blockClass ? 'span' : canonicalTag(tagName)
    if (!canonical) continue

    if (closing) {
      // Match on the source tag name so `</p>` never closes an inner <span>.
      for (let k = stack.length - 1; k >= 0; k--) {
        if (sources[k] === tagName || (!blockClass && !BLOCK_LAYOUT_CLASSES[sources[k]] && stack[k].tag === canonical)) {
          stack.length = k
          sources.length = k
          break
        }
      }
      continue
    }

    if (selfClosing || stack.length >= MAX_DEPTH) continue

    const attrs = parseAttributes(rawAttrs)
    const className = mergeClassNames(blockClass, sanitizeClassNames(attrs.class))
    const style = sanitizeInlineStyle(attrs.style)
    const node: InlineHtmlElement = {
      tag: canonical,
      ...(className ? { className } : {}),
      ...(style ? { style } : {}),
      children: [],
    }
    currentChildren().push(node)
    stack.push(node)
    sources.push(tagName)
  }

  return trimAroundLines(root)
}

function collectPlainText(nodes: InlineHtmlNode[]): string {
  let out = ''
  for (const node of nodes) {
    out += typeof node === 'string' ? node : collectPlainText(node.children)
  }
  return out
}

export function stripInlineHtml(input: string): string {
  if (!input) return ''
  return collectPlainText(parseInlineHtml(input))
}
