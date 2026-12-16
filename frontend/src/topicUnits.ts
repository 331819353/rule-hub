import { textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import type { useLoad } from './ui'

export type UnitVersions = ReturnType<typeof useLoad<PublishedResource[]>>

/** 添加入口只列出有唯一生效规则的当前单元。按规则发布时绑定的单元版本核对，
 * 避免把尚未发布的改绑、旧规则或已停用的资源当作可执行的章节。 */
export function publishedTopicUnits(versions: PublishedResource[]) {
  return versions.filter(unit => {
    if (unit.kind !== 'scenes' || unit.status !== 'current' || unit.disabled) return false
    const rule = topicUnitRule(versions, unit)
    return rule && !rule.disabled && rule.config?.analysisUnitVersion === unit.version
  }).sort((a, b) => textValue(a.config?.name).localeCompare(textValue(b.config?.name), 'zh-CN', { numeric: true }))
}

/** 从发布记录读取实际绑定，允许单元与规则的编码、版本号不同。重复数据交由服务端报错。 */
export function topicUnitRule(versions: PublishedResource[], unit: PublishedResource | undefined) {
  if (!unit || unit.kind !== 'scenes') return undefined
  const matches = versions.filter(item => item.kind === 'rule-configurations' && item.status === 'current' &&
    item.config?.analysisUnitCode === unit.code)
  return matches.length === 1 ? matches[0] : undefined
}

/** 旧章节的 sceneCode 存的是规则编码。按实际引用版本还原单元，避免同名单元被重复选中。 */
export function topicSectionUnitCode(versions: PublishedResource[], section: JsonObject) {
  if (!section.ruleConfiguration) return textValue(section.sceneCode)
  const rule = topicUnitVersion(versions, section)
  return textValue(rule?.config?.analysisUnitCode)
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
    sceneVersion: unit.version,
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
