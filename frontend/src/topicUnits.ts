import { textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import type { useLoad } from './ui'

export type UnitVersions = ReturnType<typeof useLoad<PublishedResource[]>>

/** 添加入口列出当前发布且未停用的分析单元。规则随单元发布，单元版本即可执行的章节。 */
export function publishedTopicUnits(versions: PublishedResource[]) {
  return versions.filter(unit => unit.kind === 'scenes' && unit.status === 'current' && !unit.disabled)
    .sort((a, b) => textValue(a.config?.name).localeCompare(textValue(b.config?.name), 'zh-CN', { numeric: true }))
}

/** 章节引用的分析单元编码，用于避免同一单元被重复添加。 */
export function topicSectionUnitCode(section: JsonObject) {
  return textValue(section.sceneCode)
}

/** 按单元编码生成章节标识。若其他章节已自定义为该编码，追加序号以保留原标识。 */
export function newTopicSection(unit: PublishedResource, usedCodes?: Set<string>): JsonObject {
  if (unit.kind !== 'scenes' || unit.status !== 'current') throw new Error('请选择已发布的分析单元。')
  const base = unit.code.replace(/[^A-Za-z0-9_-]/g, '_').replace(/^_+|_+$/g, '') || 'section'
  let sectionCode = base
  if (usedCodes?.has(sectionCode)) {
    let seq = 2
    while (usedCodes.has(`${base}_${seq}`)) seq++
    sectionCode = `${base}_${seq}`
  }
  usedCodes?.add(sectionCode)
  return {
    sectionCode,
    title: textValue(unit.config?.name).trim() || '未命名分析单元',
    sceneCode: unit.code,
    sceneVersion: 0,
    followCurrent: true,
  }
}

export function topicUnitName(section: JsonObject, index: number) {
  return textValue(section.title).trim() || textValue(section.sceneCode) || '单元 ' + (index + 1)
}

/**
 * 章节实际使用的单元版本。主题跟随最新版本；最新版本还没有对应的算子链路时，
 * 使用最新链路所依据的版本（由服务端在 chain.unitVersion 给出）。旧版本快照仍按指定版本回显。
 */
export function topicUnitVersion(versions: PublishedResource[], section: JsonObject) {
  const releases = topicUnitReleases(versions, section)
  if (!section.followCurrent && section.sceneVersion !== 0) return releases.find(version => version.version === section.sceneVersion)
  const current = releases.find(version => version.status === 'current')
  return releases.find(version => version.version === current?.chain?.unitVersion) ?? current
}

export function topicUnitReleases(versions: PublishedResource[], section: JsonObject) {
  return versions.filter(version => version.kind === 'scenes' && version.code === section.sceneCode)
}
