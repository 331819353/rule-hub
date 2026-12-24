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

/** 地址中用于判断动画方向的部分：路径层级、当前页签。 */
function place(href: string) {
  const url = new URL(href, window.location.origin)
  return { path: url.pathname, depth: url.pathname.split('/').filter(Boolean).length, tab: url.searchParams.get('tab') }
}

/**
 * 页面切换动画，方向对应用户去了哪里：进入下级从右侧滑入，返回上级从左侧滑入，同级页面自下浮起；
 * 只切换页签时顶部不动，编辑内容按页签的先后左右滑入。
 * 新建内容首次自动保存只更换地址，不播放动画，避免打断正在输入的内容。
 */
export function usePageMotion(href: string) {
  const ref = useRef<HTMLElement>(null)
  const last = useRef<string>(undefined)
  useLayoutEffect(() => {
    const node = ref.current
    const before = last.current === undefined ? undefined : place(last.current)
    last.current = href
    if (!node || !before) return
    const ms = duration(node, '--motion-medium')
    const next = place(href)
    if (!ms || before.path !== next.path && before.path.endsWith('/new') && next.depth === before.depth) return
    let targets: HTMLElement[] = [node]
    let offset = next.depth > before.depth ? '20px 0' : next.depth < before.depth ? '-20px 0' : '0 10px'
    if (before.path === next.path) {
      const tabs = [...node.querySelectorAll<HTMLAnchorElement>('.editor-tabbar .route-tabs a')]
        .map(link => new URL(link.href).searchParams.get('tab'))
      if (!tabs.length || before.tab === next.tab) return
      const back = tabs.indexOf(next.tab) < Math.max(0, tabs.indexOf(before.tab))
      offset = back ? '-20px 0' : '20px 0'
      // 并排视图中预览没有变化，只移动编辑一侧。
      const editor = node.querySelector<HTMLElement>('.editor-tabbar ~ .topic-preview-layout > section')
      targets = editor ? [editor] : [...node.querySelectorAll<HTMLElement>(':scope > .editor-tabbar ~ :not(dialog)')]
    }
    const animations = targets.map(target => target.animate(
      [{ opacity: 0, translate: offset }, { opacity: 1, translate: '0 0' }],
      { duration: ms, easing: 'cubic-bezier(.16,1,.3,1)' }))
    return () => animations.forEach(animation => animation.cancel())
  }, [href])
  return ref
}

/** 逐行动画只用于较短的列表，超过此数量时直接显示，避免大量元素同时合成。 */
const animatedRows = 80

/**
 * 列表行动画：首次出现时依次浮现；筛选、排序、删除后，留下的行从原位置滑到新位置；新增的行短暂高亮。
 * 每次渲染后比较各行的布局位置。offsetTop 不受动画位移影响，连续操作时从正确的目标位置计算。
 */
export function useListMotion(ref: RefObject<HTMLElement | null>, selector: string) {
  const previous = useRef<Map<HTMLElement, { x: number; y: number }>>(undefined)
  const width = useRef(0)
  useLayoutEffect(() => {
    const node = ref.current
    if (!node) return
    // 窗口或侧栏改变宽度会让卡片换列，这不是列表操作，直接到位。
    const resized = width.current > 0 && width.current !== node.clientWidth
    width.current = node.clientWidth
    const rows = [...node.querySelectorAll<HTMLElement>(selector)].filter(row => row.offsetParent)
    const places = new Map(rows.map(row => [row, { x: row.offsetLeft, y: row.offsetTop }]))
    const before = previous.current
    previous.current = places
    const ms = duration(node, '--motion-medium')
    if (!ms || resized || rows.length > animatedRows) return
    const easing = 'cubic-bezier(.16,1,.3,1)'
    rows.forEach((row, index) => {
      const from = before?.get(row)
      const to = places.get(row)!
      if (!before?.size) {
        // 只错开首屏的前几行，后面的行同时出现，不让用户等待。
        row.animate([{ opacity: 0, translate: '0 8px' }, { opacity: 1, translate: '0 0' }],
          { duration: ms, delay: Math.min(index, 8) * 28, easing, fill: 'backwards' })
      } else if (!from) {
        row.animate([{ opacity: 0, translate: '0 -8px' }, { opacity: 1, translate: '0 0' }], { duration: ms, easing })
        row.animate([{ backgroundColor: 'var(--accent-soft)' }, { backgroundColor: 'transparent' }], { duration: ms * 4, easing: 'ease-out' })
      } else if (from.x !== to.x || from.y !== to.y) {
        row.animate([{ translate: `${from.x - to.x}px ${from.y - to.y}px` }, { translate: '0 0' }], { duration: ms, easing })
      }
    })
  })
}

/** 测量选中项在自身容器内的位置，窗口、侧栏、标签换行时同步更新指示条。 */
export function useIndicator<T extends HTMLElement>(ref: RefObject<T | null>, active: string) {
  useLayoutEffect(() => {
    const group = ref.current
    const item = group?.querySelector<HTMLElement>('[aria-current="page"],[aria-pressed="true"]')
    if (!group || !item) return
    function place() {
      if (!group || !item) return
      // 首次出现或从隐藏恢复时直接就位。只有用户切换选项才需要看到滑动。
      const still = !parseFloat(group.style.getPropertyValue('--item-width'))
      if (still) group.dataset.still = ''
      group.style.setProperty('--item-x', item.offsetLeft + 'px')
      group.style.setProperty('--item-y', item.offsetTop + 'px')
      group.style.setProperty('--item-width', item.offsetWidth + 'px')
      group.style.setProperty('--item-height', item.offsetHeight + 'px')
      if (still) {
        // 先让浏览器按无过渡样式完成一次计算，再恢复过渡。
        void getComputedStyle(group, '::before').transform
        void getComputedStyle(group, '::after').transform
        delete group.dataset.still
      }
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
