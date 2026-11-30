import { ChevronDown } from 'lucide-react'
import { useEffect, useId, useRef, useState, type Dispatch, type ReactNode, type SetStateAction } from 'react'
import { admin, arrayValue, textValue, type JsonObject, type SourceTable } from './api'
import { published } from './ConfigFields'
import { DatasetRulePreview, type RulePreviewView } from './EffectResult'
import { PreviewProcessingNotice, previewProcessingFailed, withPreviewConnectionRecovery } from './previewProcessing'
import { RuleSummary } from './RuleSummary'
import { SceneAgentRules, sceneDatasetNames, sceneDatasets, type SceneDataset, type SceneEditProps } from './SceneFields'
import { appliesToDataset, boundDatasetIds, describeDatasetScope, type RuleDatasetScope } from './ruleDatasetScope'
import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, Select, useLoad } from './ui'

type RuleCard = RuleDatasetScope & { title: string; instruction: string; sourceRuleIds: string[] }
type Optimization = {
  draftFingerprint: string
  summary?: string
  logicCards: RuleCard[]
  styleCards: RuleCard[]
  changes: string[]
  conflicts: { sourceRuleIds: string[]; message: string }[]
}
type OptimizationResponse = Optimization | { fallback: { mode: 'original-drafts' } }

function ruleDrafts(config: JsonObject) {
  return { logic: arrayValue<JsonObject>(config.agentLogicRules), style: arrayValue<JsonObject>(config.agentStyleRules) }
}

function RuleSteps({ cards, datasetNames }: {
  cards: RuleCard[]
  datasetNames: Map<string, string>
}) {
  return <ol className="rule-flow-steps">{cards.map((card, index) => <li key={index}>
    <div className="rule-flow-text">{card.instruction}</div>
    <small>{describeDatasetScope(card, datasetNames)}</small>
  </li>)}</ol>
}

function copyRuleDrafts(source: JsonObject, target: JsonObject) {
  const sourceDatasets = sceneDatasets(source)
  const targetDatasets = sceneDatasets(target)
  function mappedId(id: string) {
    const from = sourceDatasets.find(dataset => dataset.datasetId === id)
    if (!from) throw new Error('源规则引用了已移除的数据集，请先核对作用范围。')
    const compatible = targetDatasets.filter(dataset => dataset.sourceId === from.sourceId && dataset.tableId === from.tableId)
    const match: SceneDataset | undefined = compatible.find(dataset => dataset.datasetId === id) ??
      (compatible.length === 1 ? compatible[0] : undefined)
    if (!match) throw new Error('当前单元无法唯一匹配源规则的数据集，请检查作用范围。')
    return match.datasetId
  }
  function copy(group: JsonObject[], prefix: string) {
    return withListPriority(rulesInPriorityOrder(group).map(rule => {
      const scope = rule as RuleDatasetScope
      const included = boundDatasetIds(scope).map(mappedId)
      const excluded = (scope.excludedDatasetIds ?? []).map(mappedId)
      return {
        ...rule, ruleId: prefix + crypto.randomUUID().slice(0, 12), datasetId: undefined,
        datasetIds: included.length ? included : undefined, excludedDatasetIds: excluded.length ? excluded : undefined,
      }
    }))
  }
  const drafts = ruleDrafts(source)
  return { agentLogicRules: copy(drafts.logic, 'logic_'), agentStyleRules: copy(drafts.style, 'style_') }
}

function RuleDraftReuse({ base, path, config, change, empty }: {
  base: string; path: string; config: JsonObject; change: Dispatch<SetStateAction<JsonObject>>; empty: boolean
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const title = useId()
  const [open, setOpen] = useState(false)
  const [source, setSource] = useState('')
  const [error, setError] = useState<unknown>()
  const versions = useLoad(signal => open ? published(base, 'rule-configurations', signal) : Promise.resolve([]),
    open ? base + '/rule-reuse/' + path : '')
  const options = versions.data?.filter(version => {
    if (version.status !== 'current' || path.endsWith('/' + encodeURIComponent(version.code)) || !version.config) return false
    const { logic, style } = ruleDrafts(version.config)
    return logic.length + style.length > 0
  }) ?? []
  const selected = options.find(item => item.code === source)
  return <>
    {empty && <Button aria-haspopup="dialog" onClick={() => { setSource(''); setError(undefined); setOpen(true); dialog.current?.showModal() }}>复用已发布规则</Button>}
    <dialog className="dialog" aria-labelledby={title} ref={dialog} onClose={() => setOpen(false)}>
      <h2 id={title}>复用已发布规则</h2>
      {versions.loading && <Loading label="正在读取已发布规则" />}
      <ErrorNotice error={error ?? versions.error} />
      {options.length > 0 && <Select label="来源规则配置" value={source} onChange={event => { setSource(event.target.value); setError(undefined) }}>
        <option value="">请选择来源</option>
        {options.map(option => <option key={option.code} value={option.code}>{textValue(option.config?.name)} · v{option.version}</option>)}
      </Select>}
      {!versions.loading && !versions.error && options.length === 0 && <Empty>暂无可复用的已发布规则。</Empty>}
      <div className="dialog-actions">
        <Button onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary disabled={!selected?.config} onClick={() => {
          if (!selected?.config) return
          try {
            const copied = copyRuleDrafts(selected.config, config)
            change(current => ({ ...current, ...copied, ruleOptimization: undefined }))
            dialog.current?.close()
          } catch (problem) {
            setError(problem)
          }
        }}>导入规则草稿</Button>
      </div>
    </dialog>
  </>
}

export function RuleConfigurationFlow({ base, config, change, readOnly, savedConfig, path, csrf, draftRevision, unitVersion, canPreview, previewUnavailable, tables, openDataScope, actions }: Omit<SceneEditProps, 'change'> & {
  base: string
  change: Dispatch<SetStateAction<JsonObject>>
  savedConfig?: JsonObject
  path: string
  csrf: string
  draftRevision: number
  unitVersion: number
  canPreview: boolean
  previewUnavailable?: string
  tables?: SourceTable[]
  openDataScope?: () => void
  actions?: ReactNode
}) {
  const [optimizationResult, setOptimizationResult] = useState<{ key: string } & ({ status: 'fallback' } | { status: 'error'; error: unknown })>()
  const [previewCollapsed, setPreviewCollapsed] = useState(false)
  const [previewView, setPreviewView] = useState<RulePreviewView>('data')
  const previewId = useId()

  const drafts = ruleDrafts(config)
  const draftKey = JSON.stringify(drafts)
  const optimizationKey = JSON.stringify([path, unitVersion, draftRevision, draftKey])
  const active = [...drafts.logic, ...drafts.style].filter(rule => rule.enabled === true)
  const complete = active.length > 0 && active.every(rule => textValue(rule.instruction).trim())
  const optimization = config.ruleOptimization as Optimization | undefined
  const steps = optimization ? [...optimization.logicCards, ...optimization.styleCards] : []
  const datasets = sceneDatasets(config, tables)
  const explicitDatasets = Array.isArray(config.datasets)
  const datasetNames = sceneDatasetNames(datasets, tables)
  const missingScope = [...drafts.logic, ...drafts.style].some(rule => {
    const scope = rule as RuleDatasetScope
    return [...boundDatasetIds(scope), ...scope.excludedDatasetIds ?? []].some(id => !datasetNames.has(id))
  })
  const draftLabels = new Map([
    ...rulesInPriorityOrder(drafts.logic).map((rule, i) => [textValue(rule.ruleId), '逻辑草稿 ' + (i + 1)] as const),
    ...rulesInPriorityOrder(drafts.style).map((rule, i) => [textValue(rule.ruleId), '样式草稿 ' + (i + 1)] as const),
  ])
  const conflictedIds = new Set(optimization?.conflicts.flatMap(conflict => conflict.sourceRuleIds))
  const conflictedRules = active.filter(rule => conflictedIds.has(textValue(rule.ruleId)))
  const settled = canPreview && optimizationResult?.key === optimizationKey ? optimizationResult : undefined
  const usingDrafts = !optimization && settled?.status === 'fallback'
  const optimizationUnavailable = settled?.status === 'error' && previewProcessingFailed(settled.error)
  const readyForPreview = !active.length || (complete && (optimization || usingDrafts || optimizationUnavailable))
  const previewInput = canPreview && readyForPreview && !missingScope
    ? JSON.stringify({ draftRevision, drafts, ...(optimization ? { optimization } : { sampleOnly: true }) }) : undefined
  const shouldOptimize = canPreview && !readOnly && complete && !missingScope && !optimization && !settled
  const ruleProps = { config, change, readOnly, savedConfig, draft: true, tables, openDataScope }

  useEffect(() => {
    if (!shouldOptimize) return
    const controller = new AbortController()
    const { signal } = controller
    setOptimizationResult(undefined)
    const timer = window.setTimeout(async () => {
      try {
        const body = { draftRevision, drafts: JSON.parse(draftKey) }
        const data = await withPreviewConnectionRecovery(() => admin<OptimizationResponse>(path + '/rule-optimization', {
          method: 'POST', csrf, signal, body,
        }), signal)
        if (signal.aborted) return
        if ('fallback' in data) {
          setOptimizationResult({ key: optimizationKey, status: 'fallback' })
          return
        }
        change(previous => {
          if (previous.ruleOptimization || JSON.stringify(ruleDrafts(previous)) !== draftKey) return previous
          return { ...previous, ruleOptimization: data }
        })
      } catch (error) {
        if (!signal.aborted) setOptimizationResult({ key: optimizationKey, status: 'error', error })
      }
    }, 800)
    return () => {
      window.clearTimeout(timer)
      controller.abort()
    }
  }, [shouldOptimize, path, csrf, draftRevision, draftKey, optimizationKey, change])

  return <div className="rule-flow">
    <Card title="规则草稿" actions={<>
      {!readOnly && <RuleDraftReuse base={base} path={path} config={config} change={change} empty={!drafts.logic.length && !drafts.style.length} />}
      {actions}
    </>}>
      <div className="adaptive-grid rule-configuration-groups" data-stacked={Math.abs(drafts.logic.length - drafts.style.length) > 1 || undefined}>
        <SceneAgentRules {...ruleProps} style={false} />
        <SceneAgentRules {...ruleProps} style />
      </div>
      {missingScope ? <Guidance tone="warning" className="spaced">请在对应草稿的作用范围中清除已移除的数据集。</Guidance>
        : active.length > 0 && !complete && <Guidance className="spaced">填写所有启用的草稿后可润色规则。</Guidance>}
    </Card>
    <div className="rule-flow-results" data-has-results={Boolean(optimization)} data-preview-collapsed={previewCollapsed}>
      <Card title="规则润色" className="rule-flow-optimized" actions={optimization
        ? optimization.conflicts.length ? <Badge tone="warning">待处理冲突</Badge> : <Badge tone="success">已润色</Badge>
        : usingDrafts ? <Badge tone="warning">保留原草稿</Badge> : undefined}>
        {shouldOptimize && !settled && <Loading label="正在润色规则" />}
        {usingDrafts && <Guidance><p role="status">使用当前草稿预览。</p></Guidance>}
        {settled?.status === 'error' && !optimization && <PreviewProcessingNotice error={settled.error}
          fallback="本次润色暂未生成，当前规则草稿已保留。" />}
        {optimization ? <>
          {optimization.summary?.trim() ? <RuleSummary text={optimization.summary} />
            : steps.length > 0 && <RuleSteps cards={steps} datasetNames={datasetNames} />}
          {!!optimization.conflicts.length && <div className="rule-flow-conflicts spaced" role="status">
            <h3>待确认的冲突</h3>
            <p>按下方问题修改相关草稿，再重新优化。</p>
            <ul className="rule-flow-notes">{optimization.conflicts.map((item, i) => <li key={i}>
              <strong>{item.sourceRuleIds.map(id => draftLabels.get(id)).join('、')}</strong> · {item.message}
            </li>)}</ul>
          </div>}
          {!optimization.summary?.trim() && !steps.length && !optimization.conflicts.length && <Empty>暂无已润色的规则。</Empty>}
        </> : !shouldOptimize && !settled && <Empty>{!canPreview ? previewUnavailable ?? '当前账号无法润色此规则配置。'
          : missingScope ? '修正草稿的数据集范围后可自动润色。' : '填写规则草稿后，将自动润色。'}</Empty>}
      </Card>
      <Card title="效果预览" className="rule-flow-preview" actions={<Button className="compact-button"
        aria-expanded={!previewCollapsed} aria-controls={previewId} onClick={() => setPreviewCollapsed(!previewCollapsed)}>
        {previewCollapsed ? '展开预览' : '收起预览'}<ChevronDown size={16} aria-hidden="true" />
      </Button>}>
        <div id={previewId} hidden={previewCollapsed}>
          <div className="topic-results-header">
            <nav className="topic-result-tabs" aria-label="规则效果预览内容">
              <Button aria-pressed={previewView === 'data'} onClick={() => setPreviewView('data')}>数据</Button>
              <Button aria-pressed={previewView === 'conclusions'} onClick={() => setPreviewView('conclusions')}>结论</Button>
            </nav>
          </div>
          {!canPreview ? <Empty>{previewUnavailable ?? '当前账号没有此分析单元的预览权限。'}</Empty>
            : !datasets.length ? <Empty>当前分析单元还没有数据集。</Empty>
            : missingScope ? <Empty>请先修正规则草稿引用的数据集。</Empty>
            : !previewInput && settled?.status === 'error' ? <PreviewProcessingNotice error={settled.error} fallback="当前无法预览规则。" />
            : !previewInput ? <Empty>{!complete ? '请先补全已启用的规则草稿。' : '正在准备规则预览。'}</Empty>
            : <div className="rule-preview-datasets spaced" role="region" aria-label={previewView === 'data' ? '规则预览数据' : '规则预览结论'}>{datasets.map(dataset => {
              const name = datasetNames.get(dataset.datasetId) ?? dataset.datasetId
              const hasConflict = conflictedRules.some(rule => appliesToDataset(rule as RuleDatasetScope, dataset.datasetId))
              return <section key={dataset.datasetId}>
                <h3>{name}</h3>
                {!dataset.tableId ? <Empty>此数据集还没有配置结果表。</Empty>
                  : hasConflict ? <Empty>解决适用于此数据集的规则冲突后，预览将自动渲染。</Empty>
                  : <DatasetRulePreview key={unitVersion} path={path + '/rule-application-preview'} csrf={csrf} input={previewInput}
                    datasetId={explicitDatasets ? dataset.datasetId : undefined} name={name} view={previewView} />}
              </section>
            })}</div>}
        </div>
      </Card>
    </div>
  </div>
}
