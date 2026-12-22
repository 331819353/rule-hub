import { ChevronDown } from 'lucide-react'
import { Children, useEffect, useRef, useState, type ReactNode } from 'react'
import { Button } from './ui'

/**
 * 页头「更多」菜单，收纳移交、复制、停用、删除等低频操作，没有可用操作时不显示。
 * 菜单项会自带确认弹窗，因此收起时只隐藏按钮、不卸载内容，操作结果提示仍留在页头。
 */
export function MoreActions({ children }: { children: ReactNode }) {
  const root = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState(false)

  useEffect(() => {
    if (!open) return
    // 确认弹窗是菜单的子节点，点击弹窗不会触发收起，关闭后焦点能回到原菜单项。
    function closeOutside(event: Event) {
      if (event.target instanceof Node && !root.current?.contains(event.target)) setOpen(false)
    }
    document.addEventListener('pointerdown', closeOutside)
    document.addEventListener('focusin', closeOutside)
    return () => {
      document.removeEventListener('pointerdown', closeOutside)
      document.removeEventListener('focusin', closeOutside)
    }
  }, [open])

  if (!Children.toArray(children).length) return null
  return <div className="more-actions" data-open={open} ref={root} onKeyDown={event => {
    // 弹窗内的 Escape 只关闭弹窗。
    if (event.key !== 'Escape' || !open || event.target instanceof Element && event.target.closest('dialog')) return
    event.preventDefault()
    setOpen(false)
    root.current?.querySelector<HTMLElement>('.more-actions-trigger')?.focus()
  }}>
    <Button className="more-actions-trigger" aria-expanded={open} onClick={() => setOpen(value => !value)}>
      更多<ChevronDown size={16} aria-hidden="true" /></Button>
    <div className="more-actions-menu" role="group" aria-label="更多操作">{children}</div>
  </div>
}
