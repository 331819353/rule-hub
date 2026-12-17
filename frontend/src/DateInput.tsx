import { CalendarDays, ChevronLeft, ChevronRight } from 'lucide-react'
import { type KeyboardEvent, useId, useLayoutEffect, useRef, useState } from 'react'
import { HelpTip } from './ui'

const weekdays = ['一', '二', '三', '四', '五', '六', '日']

function calendarDate(year: number, month: number, day: number) {
  const date = new Date(0)
  date.setHours(12, 0, 0, 0)
  date.setFullYear(year, month, day)
  return date
}

function dateValue(date: Date) {
  return [String(date.getFullYear()).padStart(4, '0'), String(date.getMonth() + 1).padStart(2, '0'), String(date.getDate()).padStart(2, '0')].join('-')
}

function initialDate(value: string) {
  const [year, month, day] = value.split('-').map(Number)
  const parsed = calendarDate(year, month - 1, day)
  return dateValue(parsed) === value ? parsed : new Date()
}

function moveMonth(date: Date, delta: number) {
  const lastDay = calendarDate(date.getFullYear(), date.getMonth() + delta + 1, 0)
  lastDay.setDate(Math.min(date.getDate(), lastDay.getDate()))
  return lastDay
}

export function DateInput({ label, value, required, readOnly, hint, inputFormat, onValueChange }: {
  label: string
  value: string
  required?: boolean
  readOnly?: boolean
  hint?: string
  inputFormat?: 'YYYYMMDD' | 'YYYY/MM/DD'
  onValueChange: (value: string) => void
}) {
  const id = useId()
  const panel = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const activeDay = useRef<HTMLButtonElement>(null)
  const focusMovedDay = useRef(false)
  const iso = inputFormat === 'YYYYMMDD' ? value.replace(/^(\d{4})(\d{2})(\d{2})$/, '$1-$2-$3') : value.replaceAll('/', '-')
  const [cursor, setCursor] = useState(() => initialDate(iso))
  useLayoutEffect(() => {
    if (focusMovedDay.current) {
      activeDay.current?.focus()
      focusMovedDay.current = false
    }
  }, [cursor])
  const custom = !readOnly && typeof HTMLElement !== 'undefined' && 'showPopover' in HTMLElement.prototype
  const year = cursor.getFullYear()
  const month = cursor.getMonth()
  const days = calendarDate(year, month + 1, 0).getDate()
  const leading = (calendarDate(year, month, 1).getDay() + 6) % 7
  const today = dateValue(new Date())

  function pick(next: string) {
    onValueChange(inputFormat === 'YYYYMMDD' ? next.replaceAll('-', '') : inputFormat === 'YYYY/MM/DD' ? next.replaceAll('-', '/') : next)
    panel.current?.hidePopover()
    trigger.current?.focus()
  }

  function onCalendarKey(event: KeyboardEvent<HTMLDivElement>) {
    const day = cursor.getDate()
    const offset = (cursor.getDay() + 6) % 7
    const deltas: Record<string, number> = { ArrowRight: 1, ArrowLeft: -1, ArrowDown: 7, ArrowUp: -7, Home: -offset, End: 6 - offset }
    let next: Date
    if (event.key === 'PageDown' || event.key === 'PageUp') {
      next = moveMonth(cursor, (event.shiftKey ? 12 : 1) * (event.key === 'PageDown' ? 1 : -1))
    } else if (event.key in deltas) {
      next = calendarDate(year, month, day + deltas[event.key])
    } else return
    event.preventDefault()
    if (next.getFullYear() < 1 || !Number.isFinite(next.getTime())) return
    focusMovedDay.current = true
    setCursor(next)
  }

  return <div className="field date-field">
    <span className="field-label">
      <label htmlFor={id}>{label}{required && <span className="required" aria-hidden="true"> *</span>}</label>
      <HelpTip text={hint} label={label + '说明'} />
    </span>
    <div className="date-control" data-picker={custom || undefined}>
      <input id={id} type={inputFormat ? 'text' : 'date'} required={required} readOnly={readOnly} value={value} aria-label={label}
        inputMode={inputFormat === 'YYYYMMDD' ? 'numeric' : undefined} placeholder={inputFormat}
        aria-describedby={hint ? id + '-hint' : undefined} onChange={event => onValueChange(event.target.value)} />
      {custom && <button type="button" ref={trigger} className="calendar-trigger" aria-label={'选择日期，' + label}
        popoverTarget={id + '-calendar'} aria-haspopup="dialog" onClick={() => setCursor(initialDate(iso))}>
        <CalendarDays size={17} aria-hidden="true" />
      </button>}
    </div>
    {hint && <small id={id + '-hint'} className="sr-only">{hint}</small>}
    {custom && <div popover="auto" className="calendar-panel" ref={panel} id={id + '-calendar'}
      role="dialog" aria-label={label + '日期选择'} onToggle={event => {
        if (event.newState === 'open') activeDay.current?.focus({ preventScroll: true })
      }}>
      <div className="calendar-heading">
        <button className="button icon-button" type="button" title="上个月" aria-label="上个月" disabled={year === 1 && month === 0}
          onClick={() => setCursor(moveMonth(cursor, -1))}><ChevronLeft size={16} /></button>
        <strong aria-live="polite">{year} 年 {month + 1} 月</strong>
        <button className="button icon-button" type="button" title="下个月" aria-label="下个月"
          onClick={() => setCursor(moveMonth(cursor, 1))}><ChevronRight size={16} /></button>
      </div>
      <div className="calendar-week" aria-hidden="true">{weekdays.map(day => <span key={day}>{day}</span>)}</div>
      <div className="calendar-days" key={year + '-' + month} role="group" aria-label="日期" onKeyDown={onCalendarKey}>
        {Array.from({ length: days }, (_, index) => {
          const day = index + 1
          const date = dateValue(calendarDate(year, month, day))
          const active = cursor.getDate() === day
          return <button key={day} type="button" ref={active ? activeDay : undefined} tabIndex={active ? 0 : -1}
            aria-label={date} aria-pressed={date === iso} aria-current={date === today ? 'date' : undefined}
            style={day === 1 ? { gridColumnStart: leading + 1 } : undefined} onClick={() => pick(date)}>{day}</button>
        })}
      </div>
      <div className="calendar-actions">
        <button className="text-button" type="button" onClick={() => pick('')}>清除</button>
        <button className="text-button" type="button" onClick={() => pick(today)}>今天</button>
      </div>
    </div>}
  </div>
}
