import { ChevronDown } from 'lucide-react'
import { useCallback, useEffect, useId, useRef, useState, type Dispatch, type MutableRefObject, type ReactNode, type SetStateAction } from 'react'
import { adminPreviewStream, arrayValue, textValue, type JsonObject, type SourceTable } from './api'
import { published } from './ConfigFields'
import { RuleEffectResults } from './EffectResult'
import { PreviewProcessingNotice, withPreviewConnectionRecovery } from './previewProcessing'
import { RuleSummary } from './RuleSummary'
import { appendPiActivity, PiAgentActivity, type PiActivity } from './PiAgentActivity'
import { SceneAgentRules, sceneDatasetNames, sceneDatasets, type SceneDataset, type SceneEditProps } from './SceneFields'
import { analysisUnitSelection, ruleDraftValues } from './Resources'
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
  validationNotes?: string[]
  conflicts: { sourceRuleIds: string[]; message: string }[]
  /** Advisory findings from checking rule wording against registered fields. Never blocking. */
  fieldNotes?: { sourceRuleIds: string[]; datasetIds?: string[]; message: string }[]
}
type OptimizationResponse = Optimization | { fallback: { mode: 'original-drafts' } }
type OptimizationState = PolishScope & { pages: PiActivity[] } &
  ({ status: 'running' | 'complete' | 'fallback' } | { status: 'error'; error: unknown })
// The rules a stored polish was generated from. A polish answer that no longer
// matches the form means the rules changed after it was produced.
const polishedRules = new WeakMap<object, { revision: number; rules: string }>()
// The save button stores the draft and then polishes the revision it stored. The
// request receives the config to persist: a polish answer that no longer matches
// its rules is dropped, because the server would discard a stale one anyway.
export type RuleSave = (request: (config: JsonObject) => Promise<JsonObject>, signal: AbortSignal) => Promise<void>

export function ruleDrafts(config: JsonObject) {
  return { logic: arrayValue<JsonObject>(config.agentLogicRules), style: arrayValue<JsonObject>(config.agentStyleRules) }
}

function unsignedDraftKey(config: JsonObject) {
  // Clearing a rejected optimization does not change the rules or unit binding.
  return JSON.stringify(ruleDraftValues(config, false))
}

// A polish answer belongs to the stored revision and the rules it was generated
// from, so a later edit is recognised as an answer that still has to be polished.
type PolishScope = { revision: number; rules: string }

function polishScope(revision: number, rules: string): PolishScope {
  return { revision, rules }
}

// Show the exact scope validated by the platform beside each instruction.
function RuleSteps({ cards, datasetNames }: { cards: RuleCard[]; datasetNames: Map<string, string> }) {
  return <ol className="rule-flow-steps">{cards.map((card, index) => <li key={index}>
    <div className="rule-flow-text">{card.instruction}</div>
    <small>{describeDatasetScope(card, datasetNames)}</small>
  </li>)}</ol>
}

// Explain which rules drive each dataset's processing and the combined conclusion.
function ConclusionRuleScopes({ optimization, datasets, datasetNames }: {
  optimization: Optimization; datasets: SceneDataset[]; datasetNames: Map<string, string>
}) {
  return <details className="rule-flow-disclosure spaced">
    <summary>各数据集的加工规则与结论样式</summary>
    {datasets.map(({ datasetId }) => {
      const logic = optimization.logicCards.filter(card => appliesToDataset(card, datasetId))
      const style = optimization.styleCards.filter(card => appliesToDataset(card, datasetId))
      return <section key={datasetId} className="spaced">
        <h4>{datasetNames.get(datasetId) ?? datasetId}</h4>
        {([['逻辑规则', logic], ['样式规则', style]] as const).map(([label, cards]) => cards.length > 0 &&
          <div key={label}><strong>{label}</strong>
            <ol>{cards.map((rule, index) => <li key={index}>{rule.instruction}</li>)}</ol>
          </div>)}
        {!logic.length && !style.length && <p className="muted">此数据集没有适用的草稿规则。</p>}
      </section>
    })}
  </details>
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

export function RuleConfigurationFlow({ base, config, change, readOnly, savedConfig, path, csrf, draftRevision, canPreview, previewUnavailable, tables, openDataScope, actions, saveBridge }: Omit<SceneEditProps, 'change'> & {
  base: string
  change: Dispatch<SetStateAction<JsonObject>>
  savedConfig?: JsonObject
  path: string
  csrf: string
  draftRevision: number
  saveBridge?: MutableRefObject<RuleSave | undefined>
  canPreview: boolean
  previewUnavailable?: string
  tables?: SourceTable[]
  openDataScope?: () => void
  actions?: ReactNode
}) {
  const [optimizationResult, setOptimizationResult] = useState<OptimizationState>()
  // Polish is advice. A declined result stays visible as a suggestion for the
  // rules it was generated from, and the drafts run as written.
  const [declinedPolish, setDeclinedPolish] = useState<{ rules: string; result: Optimization }>()
  const declinedRules = useRef<string | undefined>(undefined)
  // A stored draft is polished at most once per opened revision, so re-renders
  // while the request runs or after its result arrives cannot start it again.
  const autoPolished = useRef(false)
  const previewRecovery = useRef<(PolishScope & { rejected: Optimization }) | undefined>(undefined)
  const activePolish = useRef<AbortController | undefined>(undefined)
  const [openedPreview, setOpenedPreview] = useState<string>()
  const previewId = useId()
  const drafts = ruleDrafts(config)
  const draftKey = JSON.stringify(drafts)
  // An open preview belongs to the snapshot the reader explicitly requested.
  const previewScope = JSON.stringify([path, draftRevision, unsignedDraftKey(config)])
  const previewOpen = openedPreview === previewScope
  useEffect(() => { setOpenedPreview(undefined) }, [previewScope])
  const savedDraftKey = savedConfig && JSON.stringify(ruleDrafts(savedConfig))
  const draftsEdited = savedDraftKey !== undefined && savedDraftKey !== draftKey
  const active = [...drafts.logic, ...drafts.style].filter(rule => rule.enabled === true)
  const complete = active.length > 0 && active.every(rule => textValue(rule.instruction).trim())
  // A stored polish only describes the rules it was generated from. Once the form
  // changes, the old answer is stale and the rules wait for the next save.
  const settledScope = (() => {
    const polished = config.ruleOptimization
    if (!polished || typeof polished !== 'object') return
    const origin = polishedRules.get(polished)
    if (origin?.revision === draftRevision) return origin
    // A reopened editor receives its stored cards and drafts together. Keep that
    // association so a valid saved result can be previewed immediately.
    if (savedConfig?.ruleOptimization === polished && savedDraftKey !== undefined) return polishScope(draftRevision, savedDraftKey)
  })()
  const stalePolish = !!config.ruleOptimization && settledScope?.rules !== draftKey
  const optimization = (stalePolish ? undefined : config.ruleOptimization) as Optimization | undefined
  const declined = !optimization && declinedPolish?.rules === draftKey ? declinedPolish.result : undefined
  declinedRules.current = declined ? draftKey : undefined
  // The polish result on display: the adopted one, or the declined suggestion.
  const shown = optimization ?? declined
  const steps = shown ? [...shown.logicCards, ...shown.styleCards] : []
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
  // A polish result with conflicts is not adopted: the drafts run as written.
  const conflicted = !!optimization?.conflicts.length
  const settled = canPreview && optimizationResult &&
    optimizationResult.revision === draftRevision && optimizationResult.rules === draftKey ? optimizationResult : undefined
  const usingDrafts = !optimization && settled?.status === 'fallback'
  // Polishing needs a stored draft: the unsaved editor form has no revision the
  // server accepts, so edits are polished only when the save button stores them.
  const polishable = canPreview && !readOnly && complete && !missingScope && draftRevision > 0
  const shouldPolish = polishable && !draftsEdited && !stalePolish && !optimization && !declined && !settled && !autoPolished.current
  // Without an adopted polish result (declined, failed, conflicting or never
  // run), the stored drafts are previewed as written. Only a running polish waits.
  const draftPreview = canPreview && complete && !missingScope && !draftsEdited && !stalePolish && draftRevision > 0 &&
    !shouldPolish && settled?.status !== 'running'
  const previewInput = !canPreview || !complete || missingScope ? undefined
    : optimization && !conflicted ? JSON.stringify({ draftRevision, drafts, optimization })
    : draftPreview ? JSON.stringify({ draftRevision, drafts, useDrafts: true }) : undefined
  const ruleProps = { config, change, readOnly, savedConfig, draft: true, tables, openDataScope }
  const ruleSnapshot = useRef(config)
  ruleSnapshot.current = config
  // The draft revision this flow opened with, before any save moved it on.
  const loadedRevision = useRef(draftRevision)

  // Polish the snapshot for this revision on load, after saving, or when its
  // preview rejects the cached result. A late response cannot replace newer edits.
  const polish = useCallback(async (revision: number, parentSignal?: AbortSignal, before = ruleSnapshot.current) => {
    if (parentSignal?.aborted) return
    activePolish.current?.abort()
    const controller = activePolish.current = new AbortController()
    const signal = parentSignal ? AbortSignal.any([parentSignal, controller.signal]) : controller.signal
    const body = { draftRevision: revision, drafts: ruleDrafts(before) }
    const sent = polishScope(revision, JSON.stringify(body.drafts))
    // Keep history local to this request. Aborted runs cannot append to a newer
    // revision, and a connection that already delivered progress is not replayed.
    const pages: PiActivity[] = []
    setOptimizationResult({ ...sent, status: 'running', pages: [] })
    try {
      const data = await withPreviewConnectionRecovery(() => adminPreviewStream<OptimizationResponse, PiActivity>(path + '/rule-optimization', {
        method: 'POST', csrf, signal, body,
      }, event => {
        if (signal.aborted) return
        appendPiActivity(pages, event)
        setOptimizationResult({ ...sent, status: 'running', pages: [...pages] })
      }), signal, () => pages.length === 0)
      if (signal.aborted) return
      if ('fallback' in data) {
        setOptimizationResult({ ...sent, status: 'fallback', pages })
        return
      }
      setOptimizationResult({ ...sent, status: 'complete', pages })
      polishedRules.set(data, sent)
      change(current => unsignedDraftKey(current) === unsignedDraftKey(before) &&
        (!current.ruleOptimization || current.ruleOptimization === before.ruleOptimization)
        ? { ...current, ruleOptimization: data } : current)
    } catch (error) {
      if (!signal.aborted) setOptimizationResult({ ...sent, status: 'error', error, pages })
    } finally {
      if (activePolish.current === controller) activePolish.current = undefined
    }
  }, [path, csrf, change])

  // All dataset previews share one repair for this draft. Discard only the
  // rejected cards. If the replacement also fails, retain the original rules for editing.
  const refreshStaleOptimization = useCallback(() => {
    if (!polishable || !optimization) return false
    const current = ruleSnapshot.current
    if (current.ruleOptimization !== optimization || JSON.stringify(ruleDrafts(current)) !== draftKey) return true
    const previous = previewRecovery.current
    const alreadyRetried = previous?.revision === draftRevision && previous.rules === draftKey
    if (alreadyRetried && previous.rejected === optimization) return true
    const scope = polishScope(draftRevision, draftKey)
    previewRecovery.current = { ...scope, rejected: optimization }
    autoPolished.current = true
    change(latest => latest.ruleOptimization === optimization ? { ...latest, ruleOptimization: undefined } : latest)
    if (alreadyRetried) {
      setOptimizationResult(last => ({ ...scope, status: 'fallback',
        pages: last?.rules === draftKey && last.revision === draftRevision ? last.pages : [] }))
    } else {
      void polish(draftRevision, undefined, current)
    }
    return true
  }, [polishable, optimization, draftRevision, draftKey, change, polish])

  useEffect(() => {
    if (!shouldPolish) return
    // Only the draft the editor opened with is polished here. Edits and the
    // revisions a save creates are polished by the save bridge, so typing can
    // never turn into a request.
    if (draftRevision !== loadedRevision.current) return
    // Start once after mount settles, including development's effect replay.
    // Changing progress does not cancel or restart the live request.
    let disposed = false
    queueMicrotask(() => {
      if (disposed || autoPolished.current) return
      autoPolished.current = true
      void polish(draftRevision)
    })
    return () => { disposed = true }
  }, [shouldPolish, draftRevision, polish])
  useEffect(() => () => activePolish.current?.abort(), [path])

  // Decline the polish: the drafts run as written and the result stays visible
  // as a suggestion. The cleared result is stored with the next save.
  const declinePolish = useCallback(() => {
    if (!optimization) return
    setDeclinedPolish({ rules: draftKey, result: optimization })
    change(current => current.ruleOptimization === optimization ? { ...current, ruleOptimization: undefined } : current)
  }, [optimization, draftKey, change])

  // Adopt a declined suggestion again. It was generated from these exact rules,
  // so it is recorded as current for this revision.
  const adoptPolish = useCallback(() => {
    if (!declined) return
    polishedRules.set(declined, polishScope(draftRevision, draftKey))
    setDeclinedPolish(undefined)
    change(current => JSON.stringify(ruleDrafts(current)) === draftKey ? { ...current, ruleOptimization: declined } : current)
  }, [declined, draftRevision, draftKey, change])

  // Saving goes through the flow so a single click stores the draft and then
  // polishes exactly the revision it stored. A polish failure is reported in the
  // polish card and never blocks the save itself.
  useEffect(() => {
    if (!saveBridge) return
    // The stored revision is the one just saved, so the polish request asks the
    // server for exactly that draft.
    const canPolishOnSave = polishable
    const stored = draftRevision
    saveBridge.current = async (request, signal) => {
      const current = ruleSnapshot.current
      const keepPolish = settledScope?.rules === JSON.stringify(ruleDrafts(current))
      const payload = keepPolish ? current : { ...current, ruleOptimization: undefined }
      const storedConfig = await request(payload)
      // A declined polish is not requested again for the same rules.
      if (!canPolishOnSave || declinedRules.current === JSON.stringify(ruleDrafts(storedConfig))) return
      // The save stores exactly the rules on the form, so they are what the new
      // revision has to be polished from.
      await polish(stored + 1, signal, storedConfig)
    }
    return () => { saveBridge.current = undefined }
  }, [saveBridge, polish, polishable, draftRevision, settledScope?.rules])

  return <div className="rule-flow">
    <Card title="规则草稿" actions={<>
      {!readOnly && <RuleDraftReuse base={base} path={path} config={config} change={change} empty={!drafts.logic.length && !drafts.style.length} />}
      {actions}
    </>}>
      {!readOnly && <details><summary>排序、分组与公式写法</summary><ul>
        <li>直接写想看的指标，例如「按品类统计成交额和购买人数」。效果预览会根据可用数据确定字段和统计口径。</li>
        <li>多字段排序可写「按金额降序，再按区域升序，只取前 10 条」。自定义顺序可写「按状态自定义顺序 [高、中、低] 排序」。</li>
        <li>「按区域、种类分组，统计金额合计与平均值，含各级小计和总计」会输出明细和汇总。仅需总计可写「统计全表的金额合计」。</li>
        <li>可写「按品类分组，统计客户去重计数、金额中位数、单价按销量加权平均」。跨源合计时，在分组规则前加「跨数据集」，并选择参与的数据集。</li>
        <li>命名公式可写「销售额 = 单价 * 数量」。按组计算占比用 SHARE(销售额, 区域)，移动平均用 MOVING_AVG(销售额, 3, 日期, 区域)。将函数赋给一个列名即可预览。</li>
        <li>分组后可写「只保留金额合计超过 10 万的组」或「按金额平均值降序，只取前 5 组」。</li>
      </ul></details>}
      <div className="adaptive-grid rule-configuration-groups" data-stacked={Math.abs(drafts.logic.length - drafts.style.length) > 1 || undefined}>
        <SceneAgentRules {...ruleProps} style={false} />
        <SceneAgentRules {...ruleProps} style />
      </div>
      {missingScope ? <Guidance tone="warning" className="spaced">请在对应草稿的作用范围中清除已移除的数据集。</Guidance>
        : active.length > 0 && !complete ? <Guidance className="spaced">填写所有启用的草稿后可润色规则。</Guidance>
        : stalePolish ? <Guidance tone="warning" className="spaced">草稿已修改，保存草稿后将重新润色规则。</Guidance> : null}
    </Card>
    <div className="rule-flow-results" data-has-results={Boolean(shown)} data-preview-collapsed={!previewOpen}>
      <Card title="规则润色" className="rule-flow-optimized" actions={<>
        {optimization ? conflicted ? <Badge tone="warning">含冲突建议</Badge> : <Badge tone="success">已采用润色</Badge>
          : declined ? <Badge>未采用</Badge>
          : usingDrafts ? <Badge tone="warning">保留原草稿</Badge> : null}
        {!readOnly && optimization && !conflicted && <Button className="compact-button" onClick={declinePolish}>不采用润色</Button>}
        {!readOnly && declined && <Button className="compact-button" onClick={adoptPolish}>采用润色</Button>}
      </>}>
        {settled?.status === 'running' && <PiAgentActivity key={settled.revision} pages={settled.pages} running task="润色" />}
        {usingDrafts && <Guidance><p role="status">润色未生成，效果预览与发布按原草稿执行。</p></Guidance>}
        {settled?.status === 'error' && !shown && <PreviewProcessingNotice error={settled.error}
          fallback="本次润色暂未生成，效果预览与发布按原草稿执行。" />}
        {declined && <Guidance className="spaced"><p role="status">已不采用润色，效果预览与发布按原草稿执行；以下润色结果仅作参考。</p></Guidance>}
        {shown ? <>
          {shown.summary?.trim() ? <>
            <RuleSummary text={shown.summary} />
            {!!steps.length && <details className="rule-flow-disclosure">
              <summary>查看规则适用范围</summary>
              <RuleSteps cards={steps} datasetNames={datasetNames} />
            </details>}
          </> : steps.length > 0 && <RuleSteps cards={steps} datasetNames={datasetNames} />}
          {!!shown.fieldNotes?.length && <details className="rule-flow-disclosure" open={!shown.conflicts.length || undefined}>
            <summary>字段核对提示（{shown.fieldNotes.length}）</summary>
            <ul className="rule-flow-notes">{shown.fieldNotes.map((item, i) => <li key={i}>
              <strong>{item.sourceRuleIds.map(id => draftLabels.get(id)).join('、')}</strong>
              {!!item.datasetIds?.length && <> · {item.datasetIds.map(id => datasetNames.get(id) ?? id).join('、')}</>} · {item.message}
            </li>)}</ul>
          </details>}
          {!!shown.validationNotes?.length && <details className="rule-flow-disclosure">
            <summary>校验建议（{shown.validationNotes.length}）</summary>
            <ul className="rule-flow-notes">{shown.validationNotes.map((note, index) => <li key={index}>{note}</li>)}</ul>
          </details>}
          {!!shown.conflicts.length && <div className="rule-flow-conflicts spaced" role="status">
            <h3>冲突建议</h3>
            <p>以下仅为建议，不影响保存和发布：存在冲突时，效果预览与发布按原草稿执行。如需采纳，请修改相关草稿后保存。</p>
            <ul className="rule-flow-notes">{shown.conflicts.map((item, i) => <li key={i}>
              <strong>{item.sourceRuleIds.map(id => draftLabels.get(id)).join('、')}</strong> · {item.message}
            </li>)}</ul>
          </div>}
          {!shown.summary?.trim() && !steps.length && !shown.conflicts.length && <Empty>暂无已润色的规则。</Empty>}
        </> : !shouldPolish && !settled && <Empty>{!canPreview ? previewUnavailable ?? '当前账号无法润色此规则配置。'
          : missingScope ? '修正草稿的数据集范围后可润色规则。'
          : draftsEdited || stalePolish ? '草稿已修改，保存草稿后将重新润色规则。'
          : polishable ? '正在准备润色规则。' : '填写规则草稿后，保存草稿时将润色规则。'}</Empty>}
        {settled && settled.status !== 'running' && settled.pages.length > 0 &&
          <details className="rule-flow-disclosure"><summary>查看本次润色进度</summary>
            <div className="rule-disclosure-content"><PiAgentActivity key={settled.revision} pages={settled.pages} running={false} task="润色" /></div>
          </details>}
      </Card>
      <Card title="效果预览" className="rule-flow-preview" actions={<Button className="compact-button"
        aria-expanded={previewOpen} aria-controls={previewId} disabled={!canPreview}
        onClick={() => setOpenedPreview(previewOpen ? undefined : previewScope)}>
        {previewOpen ? '收起预览' : '开始预览'}<ChevronDown size={16} aria-hidden="true" />
      </Button>}>
        {!canPreview && <Empty>{previewUnavailable ?? '当前账号没有此分析单元的预览权限。'}</Empty>}
        <div id={previewId} hidden={!previewOpen}>
          {previewOpen && <>
            {optimization && !conflicted && datasets.length > 0 &&
              <ConclusionRuleScopes optimization={optimization} datasets={datasets} datasetNames={datasetNames} />}
            {!datasets.length ? <Empty>当前分析单元还没有数据集。</Empty>
              : missingScope ? <Empty>请先修正规则草稿引用的数据集。</Empty>
              : !previewInput && settled?.status === 'error' ? <PreviewProcessingNotice error={settled.error} fallback="当前无法预览规则。" />
              : !previewInput && settled?.status === 'running' && previewRecovery.current?.revision === draftRevision &&
                previewRecovery.current.rules === draftKey ? <Loading label="正在按当前草稿刷新效果预览" />
              : !previewInput ? <Empty>{!active.length ? '添加规则后可预览结论。'
                : !complete ? '请先补全已启用的规则草稿。'
                : draftsEdited || stalePolish || draftRevision === 0 ? '保存草稿后可预览结论。'
                : '正在准备规则预览。'}</Empty>
              : <RuleEffectResults key={previewInput} path={path} csrf={csrf} input={previewInput} explicitDatasets={explicitDatasets}
                onStaleOptimization={refreshStaleOptimization} datasets={datasets.map(dataset => ({
                  id: dataset.datasetId, name: datasetNames.get(dataset.datasetId) ?? dataset.datasetId,
                  status: !dataset.tableId ? 'unconfigured' : 'ready',
                }))} />}
          </>}
        </div>
      </Card>
    </div>
  </div>
}
