export type ConclusionSectionLayout = 'paragraphs' | 'bullets' | 'table'

export type ConclusionStreamDelta =
  | { type: 'title'; delta: string }
  | { type: 'section_heading'; index: number; delta: string }
  | { type: 'section_layout'; index: number; layout: ConclusionSectionLayout }
  | { type: 'section_item'; index: number; itemIndex: number; delta: string }
  | { type: 'section_column'; index: number; columnIndex: number; delta: string }
  | { type: 'section_cell'; index: number; rowIndex: number; columnIndex: number; delta: string }

type ObjectFrame = {
  kind: 'object'
  state: 'key_or_end' | 'colon' | 'value' | 'comma_or_end'
  currentKey?: string
}

type ArrayFrame = {
  kind: 'array'
  state: 'value_or_end' | 'comma_or_end'
  index: number
}

type ContainerFrame = ObjectFrame | ArrayFrame

type ActiveTarget =
  | { kind: 'title' }
  | { kind: 'section_heading'; index: number }
  | { kind: 'section_layout'; index: number; buffer: string }
  | { kind: 'section_item'; index: number; itemIndex: number }
  | { kind: 'section_column'; index: number; columnIndex: number }
  | { kind: 'section_cell'; index: number; rowIndex: number; columnIndex: number }

type StringMode =
  | { role: 'key'; buffer: string }
  | { role: 'value'; target: ActiveTarget | null; pendingDelta: string }

const validLayouts = new Set<string>(['paragraphs', 'bullets', 'table'])

function isWhitespace(ch: string): boolean {
  return ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r'
}

function isHexDigit(ch: string): boolean {
  const code = ch.charCodeAt(0)
  return (code >= 48 && code <= 57) || (code >= 65 && code <= 70) || (code >= 97 && code <= 102)
}

/**
 * Incremental JSON parser for submit_unit_conclusion / submit_topic_conclusion
 * tool-call arguments. Extracts only public conclusion fields (title, sections)
 * token-by-token as chunks arrive, ignoring internal fields like references/tones.
 */
export class ConclusionStreamParser {
  private readonly stack: ContainerFrame[] = []
  private stringMode: StringMode | null = null
  private inEscape = false
  private unicodeDigits: string | null = null
  private pendingHighSurrogate: number | null = null
  private inPrimitive = false
  private rootStarted = false
  private broken = false

  constructor(private readonly onDelta: (delta: ConclusionStreamDelta) => void) {}

  push(chunk: string): void {
    if (this.broken || !chunk) return

    for (let i = 0; i < chunk.length; i++) {
      const ch = chunk[i]
      if (this.stringMode) {
        this.consumeStringChar(ch)
        if (this.broken) return
        continue
      }

      if (this.inPrimitive) {
        if (isWhitespace(ch) || ch === ',' || ch === '}' || ch === ']') {
          this.inPrimitive = false
          this.finishValue()
          if (isWhitespace(ch)) continue
        } else {
          continue
        }
      }

      if (isWhitespace(ch)) continue

      if (!this.rootStarted) {
        if (ch === '{') {
          this.rootStarted = true
          this.stack.push({ kind: 'object', state: 'key_or_end' })
        } else {
          this.broken = true
        }
        continue
      }

      const top = this.stack.at(-1)
      if (!top) {
        this.broken = true
        return
      }

      if (top.kind === 'object') {
        this.consumeObjectChar(top, ch)
      } else {
        this.consumeArrayChar(top, ch)
      }
      if (this.broken) return
    }

    this.flushPendingDelta()
  }

  finish(): void {
    if (this.broken) return
    this.flushPendingSurrogate()
    this.flushPendingDelta()
  }

  private consumeObjectChar(frame: ObjectFrame, ch: string): void {
    if (frame.state === 'key_or_end') {
      if (ch === '}') {
        this.stack.pop()
        this.finishValue()
      } else if (ch === '"') {
        this.stringMode = { role: 'key', buffer: '' }
      } else {
        this.broken = true
      }
      return
    }

    if (frame.state === 'colon') {
      if (ch === ':') {
        frame.state = 'value'
      } else {
        this.broken = true
      }
      return
    }

    if (frame.state === 'value') {
      this.startValue(ch)
      return
    }

    // comma_or_end
    if (ch === ',') {
      frame.currentKey = undefined
      frame.state = 'key_or_end'
    } else if (ch === '}') {
      this.stack.pop()
      this.finishValue()
    } else {
      this.broken = true
    }
  }

  private consumeArrayChar(frame: ArrayFrame, ch: string): void {
    if (frame.state === 'value_or_end') {
      if (ch === ']') {
        this.stack.pop()
        this.finishValue()
      } else {
        this.startValue(ch)
      }
      return
    }

    // comma_or_end
    if (ch === ',') {
      frame.index++
      frame.state = 'value_or_end'
    } else if (ch === ']') {
      this.stack.pop()
      this.finishValue()
    } else {
      this.broken = true
    }
  }

  private startValue(ch: string): void {
    if (ch === '"') {
      this.stringMode = {
        role: 'value',
        target: this.resolveStringTarget(),
        pendingDelta: '',
      }
      return
    }
    if (ch === '{') {
      this.stack.push({ kind: 'object', state: 'key_or_end' })
      return
    }
    if (ch === '[') {
      this.stack.push({ kind: 'array', state: 'value_or_end', index: 0 })
      return
    }
    if (ch === '-' || (ch >= '0' && ch <= '9') || ch === 't' || ch === 'f' || ch === 'n') {
      this.inPrimitive = true
      return
    }
    this.broken = true
  }

  private finishValue(): void {
    const parent = this.stack.at(-1)
    if (!parent) return
    if (parent.kind === 'object') {
      parent.state = 'comma_or_end'
    } else {
      parent.state = 'comma_or_end'
    }
  }

  private resolveStringTarget(): ActiveTarget | null {
    // 1. Root: { "title": "..." }
    if (this.stack.length === 1) {
      const f0 = this.stack[0]
      if (f0.kind === 'object' && f0.currentKey === 'title') {
        return { kind: 'title' }
      }
      return null
    }

    // All section paths start with root.sections[sectionIndex]
    const f0 = this.stack[0]
    const f1 = this.stack[1]
    const f2 = this.stack[2]
    if (
      !f0 || f0.kind !== 'object' || f0.currentKey !== 'sections' ||
      !f1 || f1.kind !== 'array' ||
      !f2 || f2.kind !== 'object'
    ) {
      return null
    }

    const sectionIndex = f1.index

    // 2. sections[i].heading / sections[i].layout
    if (this.stack.length === 3) {
      if (f2.currentKey === 'heading') {
        return { kind: 'section_heading', index: sectionIndex }
      }
      if (f2.currentKey === 'layout') {
        return { kind: 'section_layout', index: sectionIndex, buffer: '' }
      }
      return null
    }

    const f3 = this.stack[3]
    // 3. sections[i].items[itemIndex] / sections[i].columns[columnIndex]
    if (this.stack.length === 4 && f3.kind === 'array') {
      if (f2.currentKey === 'items') {
        return { kind: 'section_item', index: sectionIndex, itemIndex: f3.index }
      }
      if (f2.currentKey === 'columns') {
        return { kind: 'section_column', index: sectionIndex, columnIndex: f3.index }
      }
      return null
    }

    const f4 = this.stack[4]
    // 4. sections[i].rows[rowIndex][columnIndex]
    if (
      this.stack.length === 5 &&
      f2.currentKey === 'rows' &&
      f3.kind === 'array' &&
      f4.kind === 'array'
    ) {
      return {
        kind: 'section_cell',
        index: sectionIndex,
        rowIndex: f3.index,
        columnIndex: f4.index,
      }
    }

    return null
  }

  private consumeStringChar(ch: string): void {
    if (this.unicodeDigits !== null) {
      if (!isHexDigit(ch)) {
        this.broken = true
        return
      }
      this.unicodeDigits += ch
      if (this.unicodeDigits.length === 4) {
        const codeUnit = Number.parseInt(this.unicodeDigits, 16)
        this.unicodeDigits = null
        this.appendCodeUnit(codeUnit)
      }
      return
    }

    if (this.inEscape) {
      this.inEscape = false
      switch (ch) {
        case '"':
        case '\\':
        case '/':
          this.flushPendingSurrogate()
          this.appendDecoded(ch)
          return
        case 'b':
          this.flushPendingSurrogate()
          this.appendDecoded('\b')
          return
        case 'f':
          this.flushPendingSurrogate()
          this.appendDecoded('\f')
          return
        case 'n':
          this.flushPendingSurrogate()
          this.appendDecoded('\n')
          return
        case 'r':
          this.flushPendingSurrogate()
          this.appendDecoded('\r')
          return
        case 't':
          this.flushPendingSurrogate()
          this.appendDecoded('\t')
          return
        case 'u':
          this.unicodeDigits = ''
          return
        default:
          this.broken = true
          return
      }
    }

    if (ch === '\\') {
      this.inEscape = true
      return
    }

    if (ch === '"') {
      this.flushPendingSurrogate()
      const mode = this.stringMode!
      this.stringMode = null
      if (mode.role === 'key') {
        const parent = this.stack.at(-1)
        if (!parent || parent.kind !== 'object') {
          this.broken = true
          return
        }
        parent.currentKey = mode.buffer
        parent.state = 'colon'
      } else {
        if (mode.target?.kind === 'section_layout') {
          const layout = mode.target.buffer.trim()
          if (validLayouts.has(layout)) {
            this.onDelta({
              type: 'section_layout',
              index: mode.target.index,
              layout: layout as ConclusionSectionLayout,
            })
          }
        } else {
          this.emitPending(mode)
        }
        this.finishValue()
      }
      return
    }

    this.flushPendingSurrogate()
    this.appendDecoded(ch)
  }

  private appendCodeUnit(codeUnit: number): void {
    if (this.pendingHighSurrogate !== null) {
      const high = this.pendingHighSurrogate
      this.pendingHighSurrogate = null
      if (codeUnit >= 0xdc00 && codeUnit <= 0xdfff) {
        this.appendDecoded(String.fromCharCode(high, codeUnit))
        return
      }
      this.appendDecoded(String.fromCharCode(high))
    }
    if (codeUnit >= 0xd800 && codeUnit <= 0xdbff) {
      this.pendingHighSurrogate = codeUnit
      return
    }
    this.appendDecoded(String.fromCharCode(codeUnit))
  }

  private flushPendingSurrogate(): void {
    if (this.pendingHighSurrogate === null) return
    const high = this.pendingHighSurrogate
    this.pendingHighSurrogate = null
    this.appendDecoded(String.fromCharCode(high))
  }

  private appendDecoded(text: string): void {
    const mode = this.stringMode
    if (!mode || !text) return
    if (mode.role === 'key') {
      mode.buffer += text
      return
    }
    if (!mode.target) return
    if (mode.target.kind === 'section_layout') {
      mode.target.buffer += text
      return
    }
    mode.pendingDelta += text
  }

  private flushPendingDelta(): void {
    const mode = this.stringMode
    if (!mode || mode.role !== 'value') return
    this.emitPending(mode)
  }

  private emitPending(mode: Extract<StringMode, { role: 'value' }>): void {
    if (!mode.target || !mode.pendingDelta || mode.target.kind === 'section_layout') return
    const delta = mode.pendingDelta
    mode.pendingDelta = ''
    switch (mode.target.kind) {
      case 'title':
        this.onDelta({ type: 'title', delta })
        return
      case 'section_heading':
        this.onDelta({ type: 'section_heading', index: mode.target.index, delta })
        return
      case 'section_item':
        this.onDelta({
          type: 'section_item',
          index: mode.target.index,
          itemIndex: mode.target.itemIndex,
          delta,
        })
        return
      case 'section_column':
        this.onDelta({
          type: 'section_column',
          index: mode.target.index,
          columnIndex: mode.target.columnIndex,
          delta,
        })
        return
      case 'section_cell':
        this.onDelta({
          type: 'section_cell',
          index: mode.target.index,
          rowIndex: mode.target.rowIndex,
          columnIndex: mode.target.columnIndex,
          delta,
        })
        return
    }
  }
}
