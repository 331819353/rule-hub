import { textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import type { useLoad } from './ui'

export type UnitVersions = ReturnType<typeof useLoad<PublishedResource[]>>

export function newTopicSection(unit: PublishedResource): JsonObject {
  return { sectionCode: 'section_' + crypto.randomUUID().slice(0, 8),
    title: textValue(unit.config?.name).trim() || '未命名分析单元',
    sceneCode: unit.code, sceneVersion: unit.version, ruleConfiguration: true }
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
