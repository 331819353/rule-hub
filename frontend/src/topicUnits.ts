import { textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import type { useLoad } from './ui'

export type UnitVersions = ReturnType<typeof useLoad<PublishedResource[]>>

export function newTopicSection(unit: PublishedResource, usedCodes?: Set<string>): JsonObject {
  const base = unit.code.replace(/[^A-Za-z0-9_-]/g, '_').replace(/^_+|_+$/g, '') || 'section'
  let sectionCode = base
  if (usedCodes?.has(sectionCode)) {
    let seq = 2
    while (usedCodes.has(`${base}_${seq}`)) seq++
    sectionCode = `${base}_${seq}`
  }
  usedCodes?.add(sectionCode)
  const isRule = unit.kind === 'rule-configurations'
  return {
    sectionCode,
    title: textValue(unit.config?.name).trim() || '未命名分析单元',
    sceneCode: unit.code,
    sceneVersion: unit.version,
    ...(isRule ? { ruleConfiguration: true, followCurrent: true } : {}),
  }
}

export function topicUnitName(section: JsonObject, index: number) {
  return textValue(section.title).trim() || textValue(section.sceneCode) || '单元 ' + (index + 1)
}

export function topicUnitVersion(versions: PublishedResource[], section: JsonObject) {
  return topicUnitReleases(versions, section).find(version =>
    section.followCurrent || section.sceneVersion === 0 ? version.status === 'current' : version.version === section.sceneVersion)
}

export function topicUnitReleases(versions: PublishedResource[], section: JsonObject) {
  const kind = section.ruleConfiguration ? 'rule-configurations' : 'scenes'
  return versions.filter(version => version.kind === kind && version.code === section.sceneCode)
}
