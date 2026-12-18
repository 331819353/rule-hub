import { Download, Paperclip } from 'lucide-react'
import { useContext, useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Button, ErrorNotice, FormValidityContext, HelpTip, RemoveButton } from './ui'

const markdownMaxBytes = 256 * 1024
const markdownExtension = /\.(md|markdown|txt)$/i

type SavedFile = { id: string; name: string; size: number; href: string }

type Props = {
  value: string
  onChange: (value: string) => void
  readOnly: boolean
  canEdit?: boolean
  hint?: string
  renderPreview?: (value: string) => ReactNode
  savedFiles?: SavedFile[]
  removeFile?: (id: string) => void
}

export function DesignMarkdown({ value, onChange, readOnly, canEdit = !readOnly, hint, renderPreview, savedFiles = [], removeFile }: Props) {
  const id = useId()
  const fileInput = useRef<HTMLInputElement>(null)
  const fileRead = useRef(0)
  const current = useRef({ onChange, readOnly })
  current.current = { onChange, readOnly }
  const [problem, setProblem] = useState<Error>()
  const [loading, setLoading] = useState(false)
  const [showPreview, setShowPreview] = useState(false)
  const report = useContext(FormValidityContext)
  const oversized = new TextEncoder().encode(value).length > markdownMaxBytes
  // 说明收在标题旁的问号提示中，只有超出大小时才在输入框下方显示错误。
  const message = oversized ? '设计思路不能超过 256 KiB。' : undefined
  const preview = !!renderPreview && (!canEdit || showPreview)

  useEffect(() => {
    report(id, oversized || loading)
    return () => report(id, false)
  }, [id, report, oversized, loading])
  useEffect(() => () => { fileRead.current++ }, [])

  async function importMarkdown(name: string, size: number, read: () => Promise<ArrayBuffer>) {
    if (current.current.readOnly) return
    const request = ++fileRead.current
    setProblem(undefined)
    if (!markdownExtension.test(name) || size > markdownMaxBytes) {
      setLoading(false)
      setProblem(new Error(size > markdownMaxBytes ? '设计思路文件不能超过 256 KiB。' : '请选择 .md、.markdown 或 .txt 文件。'))
      return
    }

    setLoading(true)
    try {
      const content = new TextDecoder('utf-8', { fatal: true }).decode(await read())
      if (request === fileRead.current && !current.current.readOnly) {
        current.current.onChange(content)
        setShowPreview(false)
      }
    } catch {
      if (request === fileRead.current) setProblem(new Error('无法读取文件，请确认文件可访问且使用 UTF-8 编码。'))
    } finally {
      if (request === fileRead.current) setLoading(false)
    }
  }

  return <div className="subsection design-markdown">
    <div className="field">
      <div className="inline-heading">
        <span className="field-label">{preview ? <span>设计思路（Markdown）</span> : <label htmlFor={id}>设计思路（Markdown）</label>}<HelpTip text={hint} label="设计思路说明" /></span>
        {canEdit && <div className="actions" data-control-size="small">
          {renderPreview && <Button className="compact-button" aria-pressed={preview} onClick={() => setShowPreview(!showPreview)}>
            {preview ? '编辑 Markdown' : '预览 Markdown'}
          </Button>}
          {!readOnly && <Button className="icon-button" aria-label="导入设计思路文件"
            title="导入 UTF-8 Markdown 或文本文件，替换当前正文（最多 256 KiB）" busy={loading} onClick={() => fileInput.current?.click()}>
            <Paperclip size={17} aria-hidden="true" />
          </Button>}
        </div>}
      </div>
      {!readOnly && <input ref={fileInput} type="file" hidden accept=".md,.markdown,.txt" onChange={event => {
        const file = event.currentTarget.files?.[0]
        event.currentTarget.value = ''
        if (file) void importMarkdown(file.name, file.size, () => file.arrayBuffer())
      }} />}
      {preview && !oversized && renderPreview(value)}
      {!preview && <textarea id={id} rows={6} value={value} className="monospace" readOnly={readOnly || loading}
        aria-invalid={oversized} aria-describedby={message ? id + '-hint' : undefined}
        onChange={event => { setProblem(undefined); onChange(event.target.value) }} />}
      {message && <small id={id + '-hint'}>{message}</small>}
    </div>
    <ErrorNotice error={problem} />
    {savedFiles.length > 0 && <>
      <h4>已保存的附件</h4>
      <ul className="topic-attachments">
        {savedFiles.map(file => <li key={file.id}>
          <a href={file.href} download={file.name}><Download size={16} aria-hidden="true" />{file.name}</a>
          {!readOnly && <div className="actions" data-control-size="small">
            {markdownExtension.test(file.name) && file.size <= markdownMaxBytes && <Button className="compact-button" disabled={loading}
              aria-label={'导入附件正文 ' + file.name} onClick={() => void importMarkdown(file.name, file.size, async () => {
                const response = await fetch(file.href, { cache: 'no-store' })
                if (!response.ok) throw new Error('无法读取附件。')
                return response.arrayBuffer()
              })}>导入正文</Button>}
            {removeFile && <RemoveButton name={'移除附件 ' + file.name} onClick={() => removeFile(file.id)} />}
          </div>}
        </li>)}
      </ul>
    </>}
  </div>
}
