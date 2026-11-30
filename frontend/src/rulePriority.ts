import type { JsonObject } from './api'

// Historical drafts use descending weights, with source order breaking ties.
export function rulesInPriorityOrder(rules: JsonObject[]) {
  return [...rules].sort((left, right) => Number(right.weight ?? 0) - Number(left.weight ?? 0))
}

// Equal weights let existing API consumers follow the list for any group size.
export function withListPriority(rules: JsonObject[]) {
  return rules.map(rule => ({ ...rule, weight: 50 }))
}
