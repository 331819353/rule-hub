import { admin, arrayValue, collect, getTables, objectValue, textValue, type JsonObject, type Resource, type ResourceType, type ServiceType, type Version } from './api'
import { ticketConstraints, versionName } from './templates'
import { SceneAnalysis, datasetAlias, type SceneDataset } from './SceneFields'
import { rulesInPriorityOrder } from './rulePriority'
import { topicUnitVersion } from './topicUnits'
import { AddButton, ErrorNotice, JsonField, Loading, RemoveButton, Select, TextArea, TextInput, useLoad } from './ui'

import { ConstraintEditor, ParameterEditor } from './RuleEditor'

type EditProps = { config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean }

function setProperty(object: JsonObject, name: string, value: unknown): JsonObject {
  if (value !== undefined) return { ...object, [name]: value }
  const next = { ...object }
  delete next[name]
  return next
}

export function Property({ config, change, name, label, readOnly, kind, optional }: EditProps & { name: string; label: string; kind?: 'object' | 'array'; optional?: boolean }) {
  return <JsonField key={name} label={label} value={config[name]} readOnly={readOnly} kind={kind} optional={optional}
    onChange={value => change(setProperty(config, name, value))} />
}

export function OverviewFields({ config, change, readOnly, type, code, setCode, isNew }: EditProps & {
  type: ResourceType; code: string; setCode: (code: string) => void; isNew: boolean
}) {
  return <div className="fields">
    <div className="field-grid">
      {type !== 'scenes' && <TextInput label="编码" value={code} readOnly={readOnly || !isNew} required pattern="[a-zA-Z0-9_-]+" autoComplete="off" onChange={event => setCode(event.target.value)} />}
      <TextInput label="名称" value={textValue(config.name)} readOnly={readOnly} required maxLength={120} onChange={event => change({ ...config, name: event.target.value })} />
      {type === 'scenes' && <TextInput label="标签" hint="使用逗号分隔标签" value={arrayValue<string>(config.tags).join(', ')} readOnly={readOnly}
        onChange={event => change({ ...config, tags: event.target.value.split(/[,，]/).map(tag => tag.trimStart()) })}
        onBlur={event => {
          const tags = event.target.value.split(/[,，]/).map(tag => tag.trim()).filter(Boolean)
          if (tags.join(', ') !== arrayValue<string>(config.tags).join(', ')) change({ ...config, tags })
        }} />}
    </div>
    <TextArea label="业务说明" value={textValue(config.description)} readOnly={readOnly} rows={3} onChange={event => change({ ...config, description: event.target.value })} />
    {type === 'scenes' && <SceneAnalysis config={config} change={change} readOnly={readOnly} />}
  </div>
}

export type PublishedResource = Version & { kind: ResourceType; code: string }

export async function published(base: string, kind: ResourceType, signal: AbortSignal): Promise<PublishedResource[]> {
  const list = await collect<Resource>(base + '/' + kind, signal)
  return (await Promise.all(list.filter(item => item.currentVersion).map(async item => {
    const path = base + '/' + kind + '/' + encodeURIComponent(item.code) + '/versions'
    const versions = await collect<Version>(path, signal)
    return Promise.all(versions.filter(version => version.status !== 'retired').map(async version => {
      const detail = version.config ? version : await admin<Version>(path + '/' + version.version, { signal })
      return { ...detail, kind, code: item.code }
    }))
  }))).flat()
}

function versionKey(code: string, version: unknown) {
  return code && version ? code + ':' + version : ''
}

function unitVersionKey(binding: JsonObject) {
  const key = versionKey(textValue(binding.sceneCode), binding.followCurrent ? 'current' : binding.sceneVersion)
  return key ? (binding.ruleConfiguration ? 'rules/' : 'unit/') + key : ''
}

function releaseKey(release: PublishedResource, followCurrent = false) {
  return unitVersionKey({ sceneCode: release.code, sceneVersion: release.version, ruleConfiguration: release.kind === 'rule-configurations', followCurrent })
}

function selectedRelease(targets: PublishedResource[], key: string) {
  return targets.find(item => releaseKey(item) === key || item.status === 'current' && releaseKey(item, true) === key)
}

function scenePublicRules(config?: JsonObject) {
  return [
    ...arrayValue<JsonObject>(config?.logicRules), ...arrayValue<JsonObject>(config?.styleRules),
    ...rulesInPriorityOrder(arrayValue<JsonObject>(config?.agentLogicRules)),
    ...rulesInPriorityOrder(arrayValue<JsonObject>(config?.agentStyleRules)),
  ]
}

type OutputSkill = { id: string; name: string; version: number; outputType: 'data' | 'conclusions' }

export function ServiceFields({ config, change, readOnly, base, type }: EditProps & { base: string; type: ServiceType }) {
  const rule = type === 'rule-services'
  const conclusions = type === 'conclusion-services'
  const versions = useLoad(signal => rule ? Promise.resolve([]) : published(base, 'topics', signal), base + '/' + type + '/targets')
  const scenes = useLoad(signal => Promise.all([
    published(base, 'rule-configurations', signal), published(base, 'scenes', signal),
  ]).then(groups => groups.flat()), base + '/' + type + '/scenes')
  const tables = useLoad(signal => rule ? Promise.resolve([]) : getTables(base, signal), base + '/' + type + '/tables')
  const skills = useLoad(signal => rule ? Promise.resolve([]) : collect<OutputSkill>(base + '/output-skills', signal), base + '/' + type + '/skills')
  const targets = (rule ? scenes.data : versions.data) ?? []
  const ruleScenes = arrayValue<JsonObject>(config.scenes)
  const dataSections = arrayValue<JsonObject>(config.sections)
  const topicParameters = config.useTopicParameters === true
  const topicKey = versionKey(textValue(config.topicCode), config.topicFollowCurrent ? 'current' : config.topicVersion)
  const selectedTopic = targets.find(item => versionKey(item.code, item.version) === topicKey ||
    item.status === 'current' && versionKey(item.code, 'current') === topicKey)

  function parameters(configs: (JsonObject | undefined)[]) {
    const map = new Map<string, JsonObject>()
    for (const config of configs) {
      for (const binding of arrayValue<JsonObject>(config?.parameterBindings)) {
        const { fieldId, operator, transform, ...param } = binding
        void fieldId
        void operator
        void transform
        map.set(textValue(param.name), param)
      }
    }
    return [...map.values()]
  }

  function visibleColumns(scene: JsonObject | undefined, datasetId = '') {
    const datasets = arrayValue<JsonObject>(scene?.datasets)
    const index = datasetId ? datasets.findIndex(dataset => dataset.datasetId === datasetId) : 0
    const dataset = datasets[index]
    if (dataset && (index > 0 || dataset.tableId !== objectValue(scene?.dataScope).tableId)) {
      return (tables.data?.find(table => table.tableId === dataset.tableId)?.fields ?? [])
        .map(field => ({ fieldId: field.fieldId, label: field.alias }))
    }
    return arrayValue<JsonObject>(scene?.columns).filter(column => column.visible === true)
  }

  // A dataset keeps its configured alias; the result table name is only the
  // fallback, so a rename of the table never leaks into another unit's output.
  function datasetName(scene: JsonObject | undefined, id: string, fallback = '默认数据集') {
    const datasets = arrayValue<JsonObject>(scene?.datasets)
    const index = datasets.findIndex(dataset => textValue(dataset.datasetId) === id)
    const dataset = datasets[index] ?? datasets[0]
    const tableId = textValue(dataset?.tableId) || objectValue(scene?.dataScope).tableId
    return datasetAlias(dataset as SceneDataset) || tables.data?.find(item => item.tableId === tableId)?.name || fallback
  }

  function packageDatasets(scene?: PublishedResource) {
    return scene?.rulePackage?.datasets.map(dataset => ({
      datasetId: dataset.datasetId, publicFieldIds: dataset.fieldIds,
    })) ?? []
  }

  function fill(topic: PublishedResource, followCurrent: boolean) {
    const sections = arrayValue<JsonObject>(topic.config?.sections)
    const sectionScenes = sections.map(section => topicUnitVersion(scenes.data ?? [], section))
    const parametersFromScenes = parameters(sectionScenes.map(scene => scene?.config))
    const ticketDates = ['startDate', 'endDateExclusive'].every(name => parametersFromScenes.some(parameter => parameter.name === name))
    change({
      ...config,
      topicCode: topic.code,
      topicVersion: topic.version,
      topicFollowCurrent: followCurrent,
      parameters: topicParameters ? [] : parametersFromScenes,
      ...(topicParameters ? { parameterConstraints: [] } : ticketDates ? { parameterConstraints: ticketConstraints } : {}),
      sections: sections.map((section, index) => {
        const scene = sectionScenes[index]
        const prior = topic.code === config.topicCode ? dataSections.find(item => item.sectionCode === section.sectionCode) : undefined
        return prior ?? {
          sectionCode: section.sectionCode,
          publicFieldIds: conclusions ? [] : visibleColumns(scene?.config).map(column => column.fieldId),
          datasets: topicParameters ? [] : packageDatasets(scene),
        }
      }),
    })
  }

  function updateRuleScene(index: number, version: PublishedResource | undefined, followCurrent: boolean) {
    const next = ruleScenes.map((item, position) => {
      if (index !== position) return item
      const matchingRules = scenePublicRules(version?.config)
      const enabled = matchingRules.filter(rule => rule.enabled === true).map(rule => textValue(rule.ruleId))
      return { sceneCode: version?.code || '', sceneVersion: version?.version || 0, ruleConfiguration: version?.kind === 'rule-configurations',
        followCurrent, publicRuleIds: version?.code === item.sceneCode
          ? arrayValue<string>(item.publicRuleIds).filter(id => enabled.includes(id)) : enabled }
    })
    const boundConfigs = next.map(item => selectedRelease(targets, unitVersionKey(item))?.config)
    const clauses = arrayValue<JsonObject>(version?.config?.parameterConstraints)
    change({ ...config, scenes: next, parameters: parameters(boundConfigs), ...(clauses.length ? { parameterConstraints: clauses } : {}) })
  }

  return <div className="fields">
    {(versions.loading || scenes.loading || tables.loading) && <Loading label="正在读取可用发布版本" />}
    <ErrorNotice error={versions.error} retry={versions.reload} />
    <ErrorNotice error={scenes.error} retry={scenes.reload} />
    <ErrorNotice error={tables.error} retry={tables.reload} />
    <ErrorNotice error={skills.error} retry={skills.reload} />
    {rule ? <>
      <div className="inline-heading"><h3>公开分析单元和规则</h3>{!readOnly && <AddButton onClick={() => change({
        ...config, scenes: [...ruleScenes, { sceneCode: '', sceneVersion: 0, publicRuleIds: [] }],
      })}>添加分析单元</AddButton>}</div>
      {ruleScenes.length === 0 && <p className="muted">添加已发布分析单元，选取允许对外读取的规则。</p>}
      {ruleScenes.length > 0 && <div className="adaptive-grid service-binding-grid">{ruleScenes.map((scene, index) => {
        const key = unitVersionKey(scene)
        const selected = selectedRelease(targets, key)
        const selectableRules = scenePublicRules(selected?.config).filter(item => item.enabled === true)
        const allowed = arrayValue<string>(scene.publicRuleIds)
        return <div className="editor-item" key={index}>
          <div className="inline-heading"><h4>{textValue(scene.sceneCode) || '待选择分析单元'}</h4>{!readOnly && <RemoveButton name="移除分析单元" onClick={() => change({ ...config, scenes: ruleScenes.filter((_, position) => position !== index) })} />}</div>
          <Select label="规则配置版本" value={key} disabled={readOnly} onChange={event => updateRuleScene(index,
            selectedRelease(targets, event.target.value), event.target.value.endsWith(':current'))}>
            <option value="">选择分析单元版本</option>
            {key && !selected && <option value={key}>{key}（当前不可选）</option>}
            {targets.filter(target => target.kind === 'rule-configurations' || target === selected).flatMap(target => [
              ...(target.status === 'current' && target.kind === 'rule-configurations'
                ? [<option value={releaseKey(target, true)} key={releaseKey(target, true)}>{versionName(target.code, target.config)} · 跟随当前发布版本（v{target.version}）</option>] : []),
              <option value={releaseKey(target)} key={releaseKey(target)}>{versionName(target.code, target.config)} · 指定 v{target.version}{target.kind === 'scenes' ? '（旧绑定）' : ''}</option>,
            ])}
          </Select>
          {selected?.rulePackage && <p className="muted">此版本已校验 {selected.rulePackage.scriptCount} 份脚本，按公开规则和调用方数据权限提供。</p>}
          {selectableRules.length > 0 && <div className="choice-grid" role="group" aria-label="可公开规则">{selectableRules.map(item => {
            const id = textValue(item.ruleId)
            return <label className="check" key={id}><input type="checkbox" disabled={readOnly} checked={allowed.includes(id)} onChange={event => change({
              ...config,
              scenes: ruleScenes.map((binding, position) => position === index ? {
                ...binding, publicRuleIds: event.target.checked ? [...allowed, id] : allowed.filter(value => value !== id),
              } : binding),
            })} />{textValue(item.name) || id}</label>
          })}</div>}
        </div>
      })}</div>}
    </> : <>
      <Select label="分析主题发布版本" value={topicKey} disabled={readOnly || scenes.loading || tables.loading} onChange={event => {
        const follow = event.target.value.endsWith(':current')
        const topic = targets.find(item => versionKey(item.code, follow ? 'current' : item.version) === event.target.value &&
          (!follow || item.status === 'current'))
        if (topic) fill(topic, follow)
        else change({ ...config, topicCode: '', topicVersion: 0, topicFollowCurrent: false, sections: [] })
      }}>
        <option value="">选择分析主题发布版本</option>
        {topicKey && !selectedTopic && <option value={topicKey}>{topicKey}（当前不可选）</option>}
        {targets.flatMap(target => [
          ...(target.status === 'current' ? [<option value={versionKey(target.code, 'current')} key={versionKey(target.code, 'current')}>{versionName(target.code, target.config)} · 跟随当前发布版本（v{target.version}）</option>] : []),
          <option value={versionKey(target.code, target.version)} key={versionKey(target.code, target.version)}>{versionName(target.code, target.config)} · 指定 v{target.version}</option>,
        ])}
      </Select>
      {type === 'data-services' && config.managedByTopic !== true && <label className="check">
        <input type="checkbox" checked={topicParameters} disabled={readOnly} onChange={event => change({
          ...config, useTopicParameters: event.target.checked || undefined,
          ...(event.target.checked ? { parameters: [], parameterConstraints: [], dataSkill: undefined,
            sections: dataSections.map(section => ({ ...section, datasets: [] })) } : {}),
        })} />沿用主题检索参数，提供明细查询
      </label>}
      {!topicParameters && skills.data && <div className="field-grid">{(conclusions ? ['data', 'conclusions'] : ['data']).map(output => {
        const options = skills.data?.filter(skill => skill.outputType === output) ?? []
        const key = output === 'data' ? 'dataSkill' : 'conclusionSkill'
        return <Select key={key} label={output === 'data' ? '数据处理 Skill' : '结论 Skill'}
          value={textValue(config[key]) || options[0]?.id || ''} disabled={readOnly}
          onChange={event => change({ ...config, [key]: event.target.value })}>
          {options.map(item => <option key={item.id} value={item.id}>{item.name} · v{item.version}</option>)}
        </Select>
      })}</div>}
      {dataSections.length > 0 && <div className="adaptive-grid service-binding-grid">{dataSections.map((section, index) => {
        const binding = arrayValue<JsonObject>(selectedTopic?.config?.sections).find(item => item.sectionCode === section.sectionCode)
        const scene = binding && topicUnitVersion(scenes.data ?? [], binding)
        const columns = visibleColumns(scene?.config)
        const ids = arrayValue<string>(section.publicFieldIds)
        const resultDatasets = arrayValue<JsonObject>(section.datasets)
        return <div className="editor-item" key={textValue(section.sectionCode) || index}>
          <h4>{textValue(binding?.title) || textValue(section.sectionCode)}</h4>
          {!conclusions && (columns.length ? <div className="choice-grid" role="group" aria-label="可公开列">{columns.map(column => {
            const id = textValue(column.fieldId)
            return <label className="check" key={id}><input type="checkbox" disabled={readOnly} checked={ids.includes(id)} onChange={event => change({
              ...config,
              sections: dataSections.map((item, position) => position === index ? {
                ...item, publicFieldIds: event.target.checked ? [...ids, id] : ids.filter(value => value !== id),
              } : item),
            })} />{textValue(column.label) || id}</label>
          })}</div> : <p className="muted">{ids.join('、') || '暂无可公开的列。'}</p>)}
          {!conclusions && resultDatasets.length === 0 && arrayValue<JsonObject>(scene?.config?.datasets).slice(1).map(dataset => {
            const id = textValue(dataset.datasetId)
            const entries = arrayValue<JsonObject>(section.detailDatasets)
            const selected = arrayValue<string>(entries.find(item => item.datasetId === id)?.publicFieldIds)
            return <fieldset className="management-options choice-grid" key={id}><legend>{datasetName(scene?.config, id)} · 明细公开列</legend>
              {visibleColumns(scene?.config, id).map(column => {
                const field = textValue(column.fieldId)
                return <label className="check" key={field}><input type="checkbox" checked={selected.includes(field)} disabled={readOnly}
                  onChange={event => {
                    const fields = event.target.checked ? [...selected, field] : selected.filter(value => value !== field)
                    const next = entries.filter(item => item.datasetId !== id)
                    if (fields.length) next.push({ datasetId: id, publicFieldIds: fields })
                    change({ ...config, sections: dataSections.map((entry, n) => n === index ? { ...entry, detailDatasets: next } : entry) })
                  }} />{textValue(column.label) || field}</label>
              })}
            </fieldset>
          })}
          {!topicParameters && <label className="check"><input type="checkbox" checked={resultDatasets.length > 0}
            disabled={readOnly || (!scene?.rulePackage && resultDatasets.length === 0)} onChange={event => change({
              ...config, sections: dataSections.map((item, position) => position === index ? {
                ...item, datasets: event.target.checked ? packageDatasets(scene) : [], detailDatasets: event.target.checked ? undefined : item.detailDatasets,
              } : item),
            })} />{conclusions ? '使用已校验的数据生成结论' : '提供已校验的处理后数据'}</label>}
          {resultDatasets.length > 0 && <ul className="muted rule-flow-notes">
            {resultDatasets.map(dataset => {
              const id = textValue(dataset.datasetId)
              const name = datasetName(scene?.config, id)
              const fields = visibleColumns(scene?.config, id).filter(column => arrayValue<string>(dataset.publicFieldIds).includes(textValue(column.fieldId)))
              return <li key={id}>{name} · {fields.map(column => textValue(column.label)).join('、')}</li>
            })}
          </ul>}
        </div>
      })}</div>}
    </>}
    {!topicParameters && <><ParameterEditor value={config.parameters} readOnly={readOnly} scopeKey={type === 'rule-services' ? 'sceneCodes' : 'sectionCodes'}
      change={parameters => change({ ...config, parameters })} />
    <ConstraintEditor value={config.parameterConstraints} parameters={arrayValue<JsonObject>(config.parameters)} readOnly={readOnly}
      change={parameterConstraints => change({ ...config, parameterConstraints })} /></>}
  </div>
}
