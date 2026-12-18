import { ArrowDown, Maximize2, Minimize2, PanelRightOpen, X } from 'lucide-react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Button } from './ui'

export function EffectPreviewLayout({ children, editorTab, editorLabel = '主题编辑', framed = true, preview }: {
  children: ReactNode
  editorTab: string
  editorLabel?: string
  /** 编辑区是否带外框。内容本身是带边框的卡片时关闭，避免卡片边框贴着外框。 */
  framed?: boolean
  preview: (closeAction: ReactNode, visible: boolean) => ReactNode
}) {
  const previewId = useId()
  const editor = useRef<HTMLElement>(null)
  const previewScreen = useRef<HTMLElement>(null)
  const restorePreview = useRef<HTMLButtonElement>(null)
  // 阅读模式仅切换网格。编辑器保留挂载，草稿、历史记录和预览请求不受影响。
  const [expanded, setExpanded] = useState(false)
  const [visible, setVisible] = useState(true)

  useEffect(() => { setExpanded(false); editor.current?.scrollTo(0, 0) }, [editorTab])

  function goTo(screen: HTMLElement | null) {
    screen?.scrollIntoView({ block: 'start', inline: 'nearest' })
    screen?.focus({ preventScroll: true })
  }

  return <div className="topic-preview-layout" data-preview-open={visible} data-reading={expanded} data-editor-framed={framed} data-editor-tab={editorTab}>
    {!visible ? <div className="topic-preview-toolbar">
      <Button ref={restorePreview} className="compact-button" aria-label="恢复效果预览" title="展开效果预览"
        aria-expanded={false} aria-controls={previewId} onClick={() => {
          setVisible(true)
          window.requestAnimationFrame(() => goTo(previewScreen.current))
        }}><PanelRightOpen size={17} aria-hidden="true" />展开效果预览</Button>
    </div> : <div className="topic-preview-toolbar topic-preview-jump">
      <Button className="compact-button" onClick={() => goTo(previewScreen.current)}>
        <ArrowDown size={16} aria-hidden="true" />跳至效果预览
      </Button>
    </div>}
    <section className="topic-screen" hidden={expanded} aria-label={editorLabel} ref={editor} tabIndex={-1}>
      {children}
    </section>
    <aside className="topic-screen" aria-label="效果预览" id={previewId} ref={previewScreen} tabIndex={-1} hidden={!visible}>
      {preview(
        <>
        <Button className="icon-button" aria-pressed={expanded} aria-label={expanded ? '还原预览' : '放大预览'}
          onClick={() => setExpanded(value => !value)}>
          {expanded ? <Minimize2 size={17} aria-hidden /> : <Maximize2 size={17} aria-hidden />}
        </Button>
        <Button className="icon-button" title="关闭预览" aria-label="关闭预览" onClick={() => {
          setExpanded(false)
          setVisible(false)
          window.requestAnimationFrame(() => restorePreview.current?.focus())
        }}><X size={17} aria-hidden="true" /></Button></>,
        visible,
      )}
    </aside>
  </div>
}
