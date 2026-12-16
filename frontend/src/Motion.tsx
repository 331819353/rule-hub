import { useLayoutEffect, useRef, type RefObject } from 'react'

/** 读取当前主题的毫秒数，让脚本动画跟随 CSS 变量和用户的减弱动态偏好。 */
export function duration(element: HTMLElement, token: string) {
  if (window.matchMedia('(prefers-reduced-motion: reduce), print').matches) return 0
  // CSS 压缩器会把 900ms 改写为 .9s。WAAPI 与帧插值都需要毫秒数。
  const raw = getComputedStyle(element).getPropertyValue(token).trim()
  const time = parseFloat(raw)
  if (!Number.isFinite(time) || time <= 0) return 0
  return raw.endsWith('ms') ? time : raw.endsWith('s') ? time * 1000 : 0
}

/** 首次进入视口才标记卡片。未加载脚本、打印与不支持观察器时内容始终可读。 */
export function useReveal<T extends HTMLElement>() {
  const ref = useRef<T>(null)
  useLayoutEffect(() => {
    const node = ref.current
    if (!node || !window.IntersectionObserver || !duration(node, '--motion-medium')) return
    // 首屏在绘制前设好入场状态，屏外内容等实际进入可见区再播放。
    const bounds = node.getBoundingClientRect()
    if (bounds.bottom > 0 && bounds.top < window.innerHeight && bounds.width && bounds.height && !node.closest('.topic-screen,dialog,.table-scroll')) {
      node.dataset.revealed = 'true'
      return
    }
    const observer = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting) return
      node.dataset.revealed = 'true'
      observer.disconnect()
    })
    observer.observe(node)
    return () => observer.disconnect()
  }, [])
  return ref
}

/** 在同一主区域内切换，保留表单、滚动容器、焦点和原有的路由守卫。 */
export function usePageMotion(href: string) {
  const ref = useRef<HTMLElement>(null)
  useLayoutEffect(() => {
    const node = ref.current
    if (!node) return
    const ms = duration(node, '--motion-normal')
    if (!ms) return
    const animation = node.animate([{opacity: .45}, {opacity: 1}], {duration: ms, easing:'ease-out'})
    return () => animation.cancel()
  }, [href])
  return ref
}

/** 测量选中项在自身容器内的位置，窗口、侧栏、标签换行时同步更新指示条。 */
export function useIndicator<T extends HTMLElement>(ref: RefObject<T | null>, active: string) {
  useLayoutEffect(() => {
    const group = ref.current
    const item = group?.querySelector<HTMLElement>('[aria-current="page"],[aria-pressed="true"]')
    if (!group || !item) return
    function place() {
      if (!group || !item) return
      group.style.setProperty('--item-x', item.offsetLeft + 'px')
      group.style.setProperty('--item-y', item.offsetTop + 'px')
      group.style.setProperty('--item-width', item.offsetWidth + 'px')
      group.style.setProperty('--item-height', item.offsetHeight + 'px')
    }
    place()
    const observer = new ResizeObserver(place)
    observer.observe(group)
    observer.observe(item)
    for (const child of group.children) observer.observe(child)
    return () => observer.disconnect()
  }, [ref, active])
}

/** 可见数值独立插值。真实文本负责布局、复制、读屏与打印，保留调用方的最终格式和精度。 */
export function AnimatedNumber({ value, digits = 0, format = {}, unit = '' }: {
  value: number | string
  digits?: number
  format?: Intl.NumberFormatOptions
  unit?: string
}) {
  const ref = useRef<HTMLSpanElement>(null)
  const previous = useRef<number | undefined>(undefined)
  const formatter = new Intl.NumberFormat('zh-CN', {minimumFractionDigits: digits, maximumFractionDigits: digits, ...format})
  const final = typeof value === 'string' ? value : formatter.format(value)
  const options = JSON.stringify(format)
  useLayoutEffect(() => {
    const node = ref.current
    if (!node) return
    const ms = duration(node, '--motion-number')
    const from = previous.current ?? 0
    if (!window.IntersectionObserver || !ms || typeof value !== 'number' || !Number.isFinite(value) || value === from ||
        !Number.isSafeInteger(Math.round(value * 10 ** digits)) || Math.abs(from) > Number.MAX_SAFE_INTEGER) {
      previous.current = typeof value === 'number' && Number.isSafeInteger(Math.round(value * 10 ** digits)) ? value : undefined
      return
    }
    const target = value
    const display = new Intl.NumberFormat('zh-CN', {minimumFractionDigits: digits, maximumFractionDigits: digits, ...JSON.parse(options)})
    let frame = 0
    let started = false
    const media = window.matchMedia('(prefers-reduced-motion: reduce), print')
    // 只有伪元素参与过渡，取消动画时移除中间帧，下一次刷新从上次有效值出发。
    function finish() {
      cancelAnimationFrame(frame)
      delete node!.dataset.frame
    }
    function play() {
      started = true
      const start = performance.now()
      function draw(now: number) {
        const t = Math.max(0, (now - start) / ms)
        if (t >= 1 || media.matches) return finish()
        node!.dataset.frame = display.format(target - (target - from) * (1 - t) ** 3)
        frame = requestAnimationFrame(draw)
      }
      draw(start)
    }
    // 观察器回调可能在首帧之后，先锁定初值，避免短暂闪出最终值。
    node.dataset.frame = display.format(from)
    const observer = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting) return
      observer.disconnect()
      play()
    })
    observer.observe(node)
    media.addEventListener('change', finish)
    return () => {
      observer.disconnect()
      media.removeEventListener('change', finish)
      finish()
      if (started) previous.current = target
    }
  }, [value, digits, options])
  return <><span ref={ref} className="animated-number"><span>{final}</span></span>{unit && <small className="number-unit">{unit}</small>}</>
}
