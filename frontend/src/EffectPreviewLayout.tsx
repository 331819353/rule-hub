import { Columns2, Eye, PencilLine } from 'lucide-react'
import { useId, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from 'react'
import { Button } from './ui'

/** 编辑页的三种视图：只编辑、编辑与预览并排、只看预览。 */
export type EditorView = 'edit' | 'split' | 'preview'

const viewKey = 'rulehub.editor-view'
/** 内容区达到此宽度才提供并排：两栏各约 470px，再窄时表单字段会被挤到换行。 */
const splitMinWidth = 960

/** 读取上次选择的编辑方式。只记住「并排」，「预览」是临时查看，下次打开仍从编辑开始。 */
function storedView(): EditorView {
  try {
    return window.localStorage.getItem(viewKey) === 'split' ? 'split' : 'edit'
  } catch {
    return 'edit'
  }
}

/**
 * 管理编辑页当前视图。bar 指向页签栏，用于测量内容区宽度，并在切换时定位滚动。
 * 宽度不足时「并排」按「编辑」显示，恢复宽度后自动还原，不改动用户的选择。
 */
export function useEditorView(bar: RefObject<HTMLElement | null>) {
  const [choice, setChoice] = useState<EditorView>(storedView)
  const [canSplit, setCanSplit] = useState(true)
  const view = choice === 'split' && !canSplit ? 'edit' : choice
  // 编辑与预览长度不同，各自记住滚动位置，看完预览可回到刚才编辑的字段。编辑与并排互切时留在原处。
  const scrolls = useRef<{ editor?: number; preview?: number }>({})
  const shown = useRef(view)

  useLayoutEffect(() => {
    const element = bar.current
    if (!element) return
    const measure = () => setCanSplit(element.getBoundingClientRect().width >= splitMinWidth)
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(element)
    return () => observer.disconnect()
  }, [bar])

  useLayoutEffect(() => {
    const previous = shown.current
    shown.current = view
    if (previous === view || previous !== 'preview' && view !== 'preview') return
    const saved = scrolls.current[view === 'preview' ? 'preview' : 'editor']
    // 首次进入预览时从内容开头看起；页签栏吸顶时以其后内容的顶部为准，并留出卡片间距。
    const content = bar.current?.nextElementSibling
    const start = content && bar.current
      ? window.scrollY + content.getBoundingClientRect().top - bar.current.getBoundingClientRect().bottom - 16 : window.scrollY
    window.scrollTo({ top: saved ?? Math.min(window.scrollY, Math.max(0, start)), behavior: 'instant' })
  }, [bar, view])

  function setView(next: EditorView) {
    scrolls.current[view === 'preview' ? 'preview' : 'editor'] = window.scrollY
    setChoice(next)
    if (next === 'preview') return
    try {
      window.localStorage.setItem(viewKey, next)
    } catch {
      // 浏览器禁用本地存储时只在本次打开期间生效。
    }
  }

  return { view, canSplit, setView }
}

/** 视图切换，位于页签栏右端。stale 表示预览早于当前规则，在「预览」上以圆点提示。 */
export function EditorViewSwitch({ view, canSplit, setView, stale }: {
  view: EditorView; canSplit: boolean; setView: (view: EditorView) => void; stale?: boolean
}) {
  const staleId = useId()
  return <div className="preview-view-switch editor-view-switch" role="group" aria-label="编辑视图">
    <Button className="compact-button" aria-pressed={view === 'edit'} onClick={() => setView('edit')}>
      <PencilLine size={15} aria-hidden="true" />编辑</Button>
    {canSplit && <Button className="compact-button" aria-pressed={view === 'split'} onClick={() => setView('split')}>
      <Columns2 size={15} aria-hidden="true" />并排</Button>}
    <Button className="compact-button" aria-pressed={view === 'preview'} aria-describedby={stale ? staleId : undefined} onClick={() => setView('preview')}>
      <Eye size={15} aria-hidden="true" />预览{stale && <span className="view-stale-dot" aria-hidden="true" />}</Button>
    {stale && <span className="sr-only" id={staleId}>预览待更新</span>}
  </div>
}

/** 按当前视图排列编辑区与预览。两者始终挂载，切换不会丢失草稿、已填参数或正在生成的预览。 */
export function EffectPreviewLayout({ children, view, editorLabel = '主题编辑', preview }: {
  children: ReactNode
  view: EditorView
  editorLabel?: string
  preview: (visible: boolean) => ReactNode
}) {
  return <div className="topic-preview-layout" data-view={view}>
    <section className="topic-screen" hidden={view === 'preview'} aria-label={editorLabel}>{children}</section>
    <aside className="topic-screen" hidden={view === 'edit'} aria-label="效果预览">{preview(view !== 'edit')}</aside>
  </div>
}
