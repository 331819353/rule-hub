import { FilePenLine, ChartNoAxesCombined, ChevronDown, Play, RefreshCw, Workflow } from 'lucide-react'
import { createPortal } from 'react-dom'
import { useEffect, useEffectEvent, useId, useMemo, useRef, useState, type Dispatch, type ReactNode, type SetStateAction } from 'react'
import { admin, arrayValue, textValue, type JsonObject, type Resource, type SourceTable } from './api'
import { ChartView, RuleEffectResults, type PreviewHistoryMeta, type PreviewHistoryResponse, type RulePreviewRunRequest, type UnitConclusionResponse } from './EffectResult'
import { ParameterInputs, makeParams } from './Preview'
import { parameterAssetDefault, parameterDeclaration, unitParameterBindings, type ParameterAsset } from './parameterAssetConfig'
import { ChainButton, ProcessedData } from './ProcessingChains'
import { datasetAPIParameterIds, sceneDatasetNames, sceneDatasets, type SceneEditProps } from './SceneFields'
import { RuleBuilder, RuleMappingView, structuredRules, useRuleMapping } from './RuleBuilder'
import { Badge, Button, Card, Empty, Guidance, Loading, useLoad } from './ui'

/** 分析单元效果预览的内容：结论、经算子链路处理后的数据、图形卡片。 */
export type UnitPreviewView = 'conclusion' | 'data' | 'chart'

/** 效果预览的说明，收在标题旁的问号提示中，每条一行。 */
export const previewHelp = [
  '· 预览基于分析单元最新保存草稿的全量数据，无需先发布。',
  '· 打开页面时显示上次生成的预览。标题旁出现「待更新」时，表示规则在那之后有变更，点击「重新编排」更新。',
  '· 「重新编排」按当前规则映射的算子链路重新加工数据，并生成结论与数据。',
  '· 「图形卡片」由加工后的数据自动生成：已分组的结果按分组绘制，两个维度的结果分组对比，逐条明细先汇总；数据相同的卡片合并。',
  '· 卡片类型按数据选择：三期以上的时间用折线图，数值与比率并存用组合图，构成用饼图，变动分解用瀑布图，其余用柱状图或条形图；也可在设计思路中指定，修改后重新编排生效。',
].join('\n')

/** 汇总预览可填写的参数：单元绑定的参数与接口入参引用的参数，默认值先取数据集中设置的，再取参数资产的。 */
function collectUnitPreviewDeclarations(config: JsonObject, catalogAssets?: ParameterAsset[]): JsonObject[] {
  const datasets = sceneDatasets(config)
  const selections = [...unitParameterBindings(config)]
  const boundIds = new Set(selections.map(item => item.parameterId))
  for (const ds of datasets) {
    for (const id of datasetAPIParameterIds(ds)) {
      if (!boundIds.has(id)) {
        boundIds.add(id)
        selections.push({ parameterId: id, bindings: [] })
      }
    }
  }
  const unified = selections.flatMap(item => {
    const asset = catalogAssets?.find(parameter => parameter.parameterId === item.parameterId)
    if (!asset) return []
    const declaration = parameterDeclaration(asset, undefined, item.bindings)
    const fieldDefault = (item.bindings ?? []).find(binding => binding.default != null)?.default
    const apiDefault = datasets.flatMap(ds => ds.apiInputParams ?? [])
      .find(param => param.defaults && Object.hasOwn(param.defaults, item.parameterId))?.defaults?.[item.parameterId]
    const datasetDefault = fieldDefault ?? apiDefault
    if (datasetDefault != null) {
      Object.assign(declaration, parameterAssetDefault(
        { ...asset, default: datasetDefault },
        declaration.shape as ParameterAsset['shape'],
        textValue(declaration.inputFormat) || undefined,
      ))
    }
    return [declaration]
  })
  const legacy = arrayValue<JsonObject>(config.parameterBindings)
  return [
    ...legacy.map(parameter => {
      const shared = unified.find(item => item.name === parameter.name)
      const asset = catalogAssets?.find(item => item.parameterId === shared?.parameterId)
      return shared ? {
        ...parameter,
        label: parameter.label || shared.label,
        description: parameter.description || shared.description,
        ...parameterAssetDefault(asset, undefined, textValue(parameter.inputFormat)),
      } : parameter
    }),
    ...unified.filter(item => !legacy.some(parameter => parameter.name === item.name)),
  ].filter(item => textValue(item.name))
}

/**
 * 分析单元的规则配置：逐项点选规则，平台实时映射为算子链路，运行后在效果预览中查看结论与数据。
 * 规则以保存的配置为准，运行前有未保存的改动会先保存；尚未创建的单元先创建，再在新页面自动运行。
 */
export function RuleConfigurationFlow({ base, config, change, readOnly, savedConfig, path, csrf, draftRevision, canPreview, previewUnavailable, tables, assets, openTab, actions, canRun, saveBeforeRun, autoRun, sharedPreview, previewTarget, previewActionsTarget, previewView = 'conclusion', onPreviewStale, onChainPublished, openPreview, loadFieldValues }: Omit<SceneEditProps, 'change'> & {
  base: string
  change: Dispatch<SetStateAction<JsonObject>>
  savedConfig?: JsonObject
  path: string
  csrf: string
  draftRevision: number
  canPreview: boolean
  previewUnavailable?: string
  tables?: SourceTable[]
  assets?: ReturnType<typeof useLoad<ParameterAsset[]>>
  /** 前往其他页签；没有编辑权限时不提供。 */
  openTab?: (tab: 'overview' | 'rules' | 'scope') => void
  actions?: ReactNode
  /** 可以运行（不要求已保存）：有编辑与预览权限。 */
  canRun?: boolean
  /** 运行前保存当前表单；新建时会跳转到正式地址，返回 undefined，由 autoRun 在跳转后继续。 */
  saveBeforeRun?: (config: JsonObject) => Promise<Resource | undefined>
  /** 跳转后自动继续一次运行。 */
  autoRun?: boolean
  /** 规则结论预览改由外层共用的效果预览面板展示，不在规则配置页内另起一张卡片。 */
  sharedPreview?: boolean
  /** 共用面板中预留的挂载点；尚未挂载时暂不渲染预览内容。 */
  previewTarget?: HTMLElement | null
  /** 共用面板标题栏中放置「重新编排」按钮的挂载点。 */
  previewActionsTarget?: HTMLElement | null
  /** 共用面板当前展示的内容：结论、加工后的数据或图形卡片。 */
  previewView?: UnitPreviewView
  /** 当前展示的预览是否早于最新规则；共用面板据此在标题旁提示。 */
  onPreviewStale?: (stale: boolean) => void
  /** 编排完成并自动补发链路后通知外层刷新版本与链路状态。 */
  onChainPublished?: (chain: { version: number; unitVersion: number }) => void
  /** 切换到效果预览视图。 */
  openPreview?: () => void
  /** 读取结果表某个字段的实际取值，供规则的比较值点选。 */
  loadFieldValues?: (tableId: string, fieldId: string, signal: AbortSignal) => Promise<unknown[]>
}) {
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewHistory, setPreviewHistory] = useState<{ data: UnitConclusionResponse; generatedAt?: string; meta?: PreviewHistoryMeta }>()
  const [previewHistoryLoading, setPreviewHistoryLoading] = useState(false)
  const [previewRunning, setPreviewRunning] = useState(false)
  const [previewRun, setPreviewRun] = useState<RulePreviewRunRequest>()
  const [previewParamValues, setPreviewParamValues] = useState<Record<string, string>>({})
  const nextPreviewRunId = useRef(1)
  const previewId = useId()

  // Load persisted historical preview once per rule configuration so reopening
  // shows the previous result immediately without generating a new one.
  useEffect(() => {
    setPreviewRun(undefined)
    setPreviewRunning(false)
    if (!canPreview) {
      setPreviewHistory(undefined)
      setPreviewHistoryLoading(false)
      return
    }
    const controller = new AbortController()
    setPreviewHistoryLoading(true)
    // 在读取前收起。读取期间可能已点击编排，返回「没有历史」时不能再收起，否则会藏住进度与结果。
    setPreviewOpen(false)
    // 打开页面时接回仍在进行或尚未取回结果的编排。
    setPreviewRun({ id: nextPreviewRunId.current++, input: '', refresh: false, attach: true })
    admin<PreviewHistoryResponse<UnitConclusionResponse>>(path + '/rule-conclusion-preview', { signal: controller.signal })
      .then(response => {
        if (controller.signal.aborted) return
        if (response.exists && response.result) {
          setPreviewHistory({ data: response.result, generatedAt: response.generatedAt, meta: response.meta })
          setPreviewOpen(true)
        } else {
          setPreviewHistory(undefined)
        }
      })
      .catch(() => {
        if (!controller.signal.aborted) setPreviewHistory(undefined)
      })
      .finally(() => {
        if (!controller.signal.aborted) setPreviewHistoryLoading(false)
      })
    return () => controller.abort()
  }, [path, canPreview])
  const pickedRules = structuredRules(config)
  const pickedKey = JSON.stringify([config.ruleMode, pickedRules])
  const { mapping, error: mappingError, loading: mappingLoading } = useRuleMapping(base, csrf, config, pickedRules.length > 0)
  // 映射结果属于当前这份规则时才用来判断能否编排，避免沿用改动之前的结果。
  const mappedRules = mapping && !mappingLoading ? mapping.rules.filter(item => item.ref).length : 0
  const draftsEdited = savedConfig !== undefined && JSON.stringify([savedConfig.ruleMode, structuredRules(savedConfig)]) !== pickedKey
  const active = pickedRules.filter(rule => rule.enabled)
  const complete = mappedRules > 0 && !mapping?.issues.length
  const datasets = sceneDatasets(config, tables)
  const datasetNames = sceneDatasetNames(datasets, tables)
  // 点「运行规则」时未保存的改动会先保存，再按保存后的修订运行；设计思路影响结论的写法，改动后同样先保存。
  const needsSave = draftRevision === 0 || draftsEdited || !canPreview || textValue(config.analysisMarkdown).trim() !== textValue(savedConfig?.analysisMarkdown).trim()
  const storedRules = canPreview && complete && !draftsEdited && draftRevision > 0
  const previewDeclarations = useMemo(() => collectUnitPreviewDeclarations(config, assets?.data), [config, assets?.data])
  const parsedPreviewParams = useMemo(() => makeParams(previewDeclarations, previewParamValues, arrayValue<JsonObject>(config.parameterConstraints)), [previewDeclarations, previewParamValues, config.parameterConstraints])
  const extraPreviewFields = {
    ...(parsedPreviewParams.params && Object.keys(parsedPreviewParams.params).length > 0 ? { params: parsedPreviewParams.params } : {}),
  }
  /** 运行请求：规则以保存的配置为准，由服务端映射链路，请求中不带草稿。 */
  const runInput = (revision: number) => JSON.stringify({ draftRevision: revision, drafts: { logic: [], style: [] }, useDrafts: true, ...extraPreviewFields })
  const previewInput = storedRules && !parsedPreviewParams.error ? runInput(draftRevision) : undefined
  const ruleSnapshot = useRef(config)
  ruleSnapshot.current = config
  /** 按指定修订运行规则：切到效果预览并开始编排。 */
  const startRun = useEffectEvent((revision: number) => {
    openPreview?.()
    setPreviewOpen(true)
    setPreviewRun({ id: nextPreviewRunId.current++, refresh: Boolean(previewHistory), input: runInput(revision) })
  })

  /**
   * 「运行规则」：一步看到结果。有未保存的改动先保存；尚未创建的单元先创建（没有填写名称时按数据集取一个），
   * 创建后页面跳转到正式地址，由 autoRun 在新页面继续运行。
   */
  async function runRules() {
    let revision = draftRevision
    if (needsSave) {
      if (!saveBeforeRun) return
      const current = ruleSnapshot.current
      const named = textValue(current.name).trim() ? current
        : { ...current, name: (datasetNames.get(pickedRules.find(rule => rule.enabled)?.datasetId ?? '') ?? '').replace(/^数据集 \d+ · /, '').slice(0, 30) + ' 规则分析' }
      const saved = await saveBeforeRun({ ...named, ruleMode: 'structured' }).catch(() => undefined)
      if (!saved?.draftRevision) return
      revision = saved.draftRevision
    }
    startRun(revision)
  }

  // 新建后跳转过来的页面：自动继续刚才点下的运行，只执行一次。
  const autoStarted = useRef(false)
  useEffect(() => {
    if (!autoRun || autoStarted.current || !canPreview || draftRevision === 0) return
    autoStarted.current = true
    startRun(draftRevision)
  }, [autoRun, canPreview, draftRevision])

  // 展示的是历史预览且规则或修订已变化：在标题旁标出「待更新」，不占用正文空间。
  const previewStale = !!previewHistory && !previewRunning &&
    (draftsEdited || !!previewHistory.meta?.draftRevision && previewHistory.meta.draftRevision !== draftRevision)
  useEffect(() => { onPreviewStale?.(previewStale) }, [onPreviewStale, previewStale])
  const report = previewHistory?.data.unitConclusion
  // 预览操作与内容：独立使用时放进「效果预览」卡片，共用时挂到外层效果预览面板。
  const previewActions = <>
        {canPreview && <ChainButton items={report?.processedDatasets ?? []} verification={report?.verification} datasetNames={datasetNames} design={previewHistory?.data.processingDesign} title={report?.title?.replace(/<[^>]+>/g, '') || '分析单元'} running={previewRunning} />}
        {!readOnly && canPreview && <Button primary={!previewHistory} className="compact-button" busy={previewRunning}
          disabled={!previewInput || previewRunning || !datasets.some(dataset => dataset.tableId)}
          tooltip={draftRevision === 0 ? '创建分析单元后可编排' : draftsEdited ? '草稿正在自动保存，保存后可编排'
            : complete ? undefined : active.length ? '请先修正无法映射的规则' : '请先添加并启用规则'}
          onClick={() => {
            if (!previewInput) return
            setPreviewOpen(true)
            setPreviewRun({ id: nextPreviewRunId.current++, input: previewInput, refresh: Boolean(previewHistory) })
          }}>
          {!previewRunning && <RefreshCw size={16} aria-hidden="true" />}{previewRunning ? '正在编排…' : previewHistory ? '重新编排' : '开始编排'}
        </Button>}
        {/* 共用面板自带关闭与放大，不再另放收起按钮。 */}
        {!sharedPreview && (previewOpen || previewHistory) && <Button className="compact-button"
          aria-expanded={previewOpen} aria-controls={previewId} disabled={!canPreview}
          onClick={() => setPreviewOpen(open => !open)}>
          {previewOpen ? '收起预览' : '查看历史预览'}<ChevronDown size={16} aria-hidden="true" />
        </Button>}
  </>
  // 有历史预览或正在编排时始终保留结果区：期间修改规则不能中断进行中的编排。
  const keepResults = !!previewHistory || previewRunning
  const previewBody = <>
        {(canPreview && previewDeclarations.length > 0) && <div className="preview-parameters" role="group" aria-label="预览参数">
          <ParameterInputs declarations={previewDeclarations} values={previewParamValues} setValues={setPreviewParamValues} />
          {parsedPreviewParams.error && <Guidance tone="warning">{parsedPreviewParams.error}</Guidance>}
        </div>}
        {!canPreview && <Empty>{previewUnavailable ?? '当前账号没有此分析单元的预览权限。'}</Empty>}
        {canPreview && !previewOpen && !previewHistoryLoading && !previewHistory && <Empty>尚未生成效果预览，点击「开始编排」生成。</Empty>}
        {canPreview && previewHistoryLoading && !previewOpen && <Loading label="正在读取历史预览" />}
        {/* 数据页列出经算子链路处理后的数据；来自同一次编排，与结论一致。 */}
        {canPreview && previewOpen && previewView === 'data' && (previewRunning ? <Loading label="正在编排算子链路，完成后显示加工后的数据" />
          : !report ? <Empty>尚未生成效果预览，生成后可查看加工后的数据。</Empty>
          : !report.processedDatasets?.length ? <Empty>本次预览没有经过算子链路加工，没有加工后的数据。</Empty>
          : <ProcessedData items={report.processedDatasets} />)}
        {/* 图形卡片由同一次编排的加工结果生成，没有保存加工结果时取自结论中的表格，与对外接口的图形卡片规则一致。 */}
        {canPreview && previewOpen && previewView === 'chart' && (previewRunning ? <Loading label="正在编排算子链路，完成后显示图形卡片" />
          : !report ? <Empty>尚未生成效果预览，生成后可查看图形卡片。</Empty>
          : <ChartView charts={previewHistory?.data.charts} notes={previewHistory?.data.chartNotes} />)}
        {/* 结论区始终挂载，切换内容不会中断正在生成的预览。 */}
        <div id={previewId} hidden={!previewOpen || previewView !== 'conclusion'}>
          {(previewOpen || previewHistory || previewRun) && <>
            {!datasets.length && !keepResults ? <Empty>当前分析单元还没有数据集。</Empty>
              : !previewInput && !keepResults ? <Empty>{!active.length ? '添加并启用规则后可预览结论。'
                : draftRevision === 0 ? '创建分析单元后可预览结论。'
                : draftsEdited ? '草稿正在自动保存，保存后可预览结论。'
                : !complete ? '请先修正无法映射的规则。'
                : '正在准备规则预览。'}</Empty>
              : <RuleEffectResults path={path} csrf={csrf}
                history={previewHistory}
                historyLoading={previewHistoryLoading}
                runRequest={previewRun}
                onRunningChange={running => { setPreviewRunning(running); if (running) setPreviewOpen(true) }}
                onComplete={(data, generatedAt) => {
                  setPreviewHistory({ data, generatedAt, meta: { draftRevision: data.draftRevision ?? draftRevision } })
                  if (data.publishedChain) onChainPublished?.(data.publishedChain)
                }}
                onSettled={id => setPreviewRun(current => current?.id === id ? undefined : current)}
                datasets={datasets.map(dataset => ({
                  id: dataset.datasetId, name: datasetNames.get(dataset.datasetId) ?? dataset.datasetId,
                  status: !dataset.tableId ? 'unconfigured' : 'ready',
                }))} />}
          </>}
        </div>
  </>

  return <div className="rule-flow">
    <Card icon={FilePenLine} title="规则配置" actions={<>
      {actions}
      {/* 一步看到结果：保存（或创建）后切到效果预览并运行，不需要另外找预览与编排的入口。 */}
      {!readOnly && (canPreview || !!canRun && !!saveBeforeRun) && <Button primary className="compact-button" busy={previewRunning}
        disabled={!complete || previewRunning || Boolean(parsedPreviewParams.error)}
        tooltip={!active.length ? '请先添加并启用规则' : mappingLoading ? '正在检查规则' : !complete ? '请先补全标出问题的规则' : needsSave ? '将先保存再运行' : undefined}
        onClick={() => void runRules()}>{!previewRunning && <Play size={16} aria-hidden="true" />}{previewRunning ? '正在运行…' : '运行规则'}</Button>}
    </>}>
      <RuleBuilder config={config} readOnly={!!readOnly} tables={tables} mapping={mapping} openDataScope={openTab && (() => openTab('scope'))} loadFieldValues={loadFieldValues}
        change={next => change({ ...next, ruleMode: 'structured' })} />
    </Card>
    <div className="rule-flow-results" data-has-results="false" data-preview-collapsed={sharedPreview || !previewOpen}>
      <Card icon={Workflow} title="算子链路映射" className="rule-flow-optimized"
        help={'规则保存后由平台自动映射为算子链路。\n这里实时显示当前规则映射出的加工步骤；点击「开始编排」后，平台按这些步骤在全量数据上计算并生成结论。'}
        status={mappingLoading && pickedRules.length > 0 ? <Badge tone="processing">映射中</Badge> : undefined}>
        <RuleMappingView mapping={mapping} loading={mappingLoading} error={mappingError} count={pickedRules.filter(rule => rule.enabled).length}
          title={textValue(config.name) || '分析单元'} />
      </Card>
      {!sharedPreview && <Card icon={ChartNoAxesCombined} title="效果预览" help={previewHelp} status={previewStale && <Badge tone="warning">待更新</Badge>} className="rule-flow-preview" actions={previewActions}>
        {previewBody}
      </Card>}
    </div>
    {sharedPreview && previewActionsTarget && createPortal(previewActions, previewActionsTarget)}
    {sharedPreview && previewTarget && createPortal(<div className="rule-flow-preview rule-shared-preview">
      {previewBody}
    </div>, previewTarget)}
  </div>
}
