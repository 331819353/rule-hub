import { textValue, type JsonObject } from './api'

export const ticketConstraints = [{ left: 'startDate', operator: 'lt', right: 'endDateExclusive' }]

export function versionName(code: string, config?: JsonObject) {
  const name = textValue(config?.name)
  return name && name !== code ? name + ' · ' + code : code
}
