import { textValue, type JsonObject } from './api'

export const sampleParams = {
  region: 'east',
  startDate: '2026-11-01',
  endDateExclusive: '2026-11-08',
}

export const sampleParameterLabels: Record<string, string> = {
  region: '地区',
  startDate: '开始日期',
  endDateExclusive: '结束日期（不含）',
}

export const ticketConstraints = [{ left: 'startDate', operator: 'lt', right: 'endDateExclusive' }]

export function versionName(code: string, config?: JsonObject) {
  const name = textValue(config?.name)
  return name && name !== code ? name + ' · ' + code : code
}
