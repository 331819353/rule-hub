import type { ConclusionStreamDelta } from './conclusion-stream-parser.js'

/** Public {title, sections} conclusion, as delivered in message_end. */
export type PublicConclusionSection = {
  heading: string
  layout: string
  items?: string[]
  columns?: string[]
  rows?: string[][]
}

export type PublicConclusion = { title: string; sections: PublicConclusionSection[] }

/**
 * Converts model text to the HTML answer: inline HTML authored by the model is
 * kept as is (callers sanitize with their allowlist), and source newlines
 * become <br> so line breaks survive HTML rendering. A newline is a single
 * character, so converting delta by delta gives the same result as converting
 * the whole string.
 */
function answerText(text: string): string {
  return text.replace(/\r\n?/g, '\n').replace(/\n/g, '<br>')
}

/**
 * Turns the structured conclusion deltas (title, section heading/layout,
 * item, column and cell text, in the order the model writes them) into HTML
 * fragments. Concatenating every fragment returned by push() and finish()
 * gives a well-formed HTML answer:
 *
 *   <h3>title</h3>
 *   <section><h4>heading</h4><p>item</p>…</section>            (paragraphs)
 *   <section><h4>heading</h4><ul><li>item</li>…</ul></section> (bullets)
 *   <section><h4>heading</h4><table><thead><tr><th>…</th></tr></thead>
 *     <tbody><tr><td>…</td></tr></tbody></table></section>     (table)
 *
 * Tags are opened when their first text arrives and closed when the model
 * moves on to another field, so a caller can render the concatenation at any
 * moment (browsers tolerate the still-open tail).
 */
export class ConclusionHtmlStream {
  private titleOpen = false
  private section = -1
  private sectionOpen = false
  private headingOpen = false
  private layout = ''
  private container: '' | 'ul' | 'table' = ''
  private item = -1
  private itemTag: '' | 'p' | 'li' = ''
  private theadOpen = false
  private headerCell = -1
  private thOpen = false
  private tbodyOpen = false
  private row = -1
  private rowOpen = false
  private cell = -1
  private tdOpen = false

  /** Returns the HTML fragment for one structured delta. */
  push(delta: ConclusionStreamDelta): string {
    switch (delta.type) {
      case 'title': {
        let out = this.closeSection()
        if (!this.titleOpen) {
          out += '<h3>'
          this.titleOpen = true
        }
        return out + answerText(delta.delta)
      }
      case 'section_heading': {
        let out = this.enterSection(delta.index)
        if (!this.headingOpen) {
          out += this.closeContainer() + '<h4>'
          this.headingOpen = true
        }
        return out + answerText(delta.delta)
      }
      case 'section_layout': {
        const out = this.enterSection(delta.index) + this.closeHeading()
        this.layout = delta.layout
        return out
      }
      case 'section_item': {
        let out = this.enterSection(delta.index) + this.closeHeading()
        const tag = this.layout === 'bullets' ? 'li' : 'p'
        if (tag === 'li' && this.container !== 'ul') {
          out += this.closeContainer() + '<ul>'
          this.container = 'ul'
        }
        if (delta.itemIndex !== this.item || !this.itemTag) {
          out += this.closeItem() + `<${tag}>`
          this.item = delta.itemIndex
          this.itemTag = tag
        }
        return out + answerText(delta.delta)
      }
      case 'section_column': {
        let out = this.enterSection(delta.index) + this.closeHeading() + this.openTable()
        if (this.tbodyOpen) return out + answerText(delta.delta)
        if (!this.theadOpen) {
          out += '<thead><tr>'
          this.theadOpen = true
        }
        if (delta.columnIndex !== this.headerCell || !this.thOpen) {
          if (this.thOpen) out += '</th>'
          out += '<th>'
          this.thOpen = true
          this.headerCell = delta.columnIndex
        }
        return out + answerText(delta.delta)
      }
      case 'section_cell': {
        let out = this.enterSection(delta.index) + this.closeHeading() + this.openTable() + this.closeThead()
        if (!this.tbodyOpen) {
          out += '<tbody>'
          this.tbodyOpen = true
        }
        if (delta.rowIndex !== this.row || !this.rowOpen) {
          out += this.closeRow() + '<tr>'
          this.rowOpen = true
          this.row = delta.rowIndex
          this.cell = -1
        }
        if (delta.columnIndex !== this.cell || !this.tdOpen) {
          if (this.tdOpen) out += '</td>'
          out += '<td>'
          this.tdOpen = true
          this.cell = delta.columnIndex
        }
        return out + answerText(delta.delta)
      }
    }
  }

  /** Closes every tag still open; call once after the last delta. */
  finish(): string {
    return this.closeTitle() + this.closeSection()
  }

  private closeTitle(): string {
    if (!this.titleOpen) return ''
    this.titleOpen = false
    return '</h3>'
  }

  /** Moves to section `index`, closing the previous section first. */
  private enterSection(index: number): string {
    if (this.sectionOpen && index === this.section) return ''
    const out = this.closeTitle() + this.closeSection() + '<section>'
    this.section = index
    this.sectionOpen = true
    this.layout = ''
    return out
  }

  private closeHeading(): string {
    if (!this.headingOpen) return ''
    this.headingOpen = false
    return '</h4>'
  }

  private closeItem(): string {
    if (!this.itemTag) return ''
    const out = `</${this.itemTag}>`
    this.itemTag = ''
    return out
  }

  private openTable(): string {
    if (this.container === 'table') return ''
    const out = this.closeContainer() + '<table>'
    this.container = 'table'
    return out
  }

  private closeThead(): string {
    if (!this.theadOpen) return ''
    let out = this.thOpen ? '</th>' : ''
    out += '</tr></thead>'
    this.thOpen = false
    this.theadOpen = false
    return out
  }

  private closeRow(): string {
    let out = ''
    if (this.tdOpen) out += '</td>'
    if (this.rowOpen) out += '</tr>'
    this.tdOpen = false
    this.rowOpen = false
    return out
  }

  /** Closes the open paragraph, list or table of the current section. */
  private closeContainer(): string {
    let out = this.closeItem()
    if (this.container === 'ul') out += '</ul>'
    if (this.container === 'table') {
      out += this.closeThead() + this.closeRow()
      if (this.tbodyOpen) out += '</tbody>'
      out += '</table>'
    }
    this.container = ''
    this.item = -1
    this.headerCell = -1
    this.tbodyOpen = false
    this.row = -1
    this.cell = -1
    return out
  }

  private closeSection(): string {
    if (!this.sectionOpen) return ''
    const out = this.closeHeading() + this.closeContainer() + '</section>'
    this.sectionOpen = false
    return out
  }
}

/**
 * Renders a complete conclusion as the HTML answer by replaying it through
 * the stream emitter, so message_end's answer has exactly the markup a caller
 * gets by concatenating the streamed message fragments.
 */
export function conclusionAnswerHtml(conclusion: PublicConclusion): string {
  const stream = new ConclusionHtmlStream()
  let out = ''
  if (conclusion.title) out += stream.push({ type: 'title', delta: conclusion.title })
  conclusion.sections.forEach((section, index) => {
    out += stream.push({ type: 'section_heading', index, delta: section.heading })
    const layout = section.layout === 'table' || section.layout === 'bullets' ? section.layout : 'paragraphs'
    out += stream.push({ type: 'section_layout', index, layout })
    if (layout === 'table') {
      section.columns?.forEach((column, columnIndex) => {
        out += stream.push({ type: 'section_column', index, columnIndex, delta: column })
      })
      section.rows?.forEach((row, rowIndex) => row.forEach((cell, columnIndex) => {
        out += stream.push({ type: 'section_cell', index, rowIndex, columnIndex, delta: cell })
      }))
    } else {
      section.items?.forEach((item, itemIndex) => {
        out += stream.push({ type: 'section_item', index, itemIndex, delta: item })
      })
    }
  })
  return out + stream.finish()
}
