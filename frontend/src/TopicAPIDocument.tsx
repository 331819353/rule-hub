import { BookOpen, FileCode2, Copy, ExternalLink, Link2 } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { APIError, admin, external, stripBase, withBase, type JsonObject } from './api'
import { PLATFORM_TITLE } from './Brand'
import { formatListExampleValue, formatParameterValue } from './parameterAssetConfig'
import { subjectName, type SubjectKind } from './subjects'
import { Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, PageHead, TableScroll, useLoad } from './ui'

type Parameter = {
  name: string; label?: string; type: string; required: boolean; description?: string; shape?: string; inputFormat?: string
  default?: unknown; enum?: unknown[]; min?: unknown; max?: unknown; sectionCodes?: string[]
}
type Field = { path: string; type: string; description: string }
type Section = { code: string; title: string; parameterGroups?: Array<{ datasetId: string; parameters: string[] }> }
type Operation = {
  title: string; method: 'GET' | 'POST'; path: string; responseContentType?: string; parameterEndpoint?: string; parameters?: Parameter[]
  /** 请求体中与 params 同级的字段（结论接口的 refresh），格式与 parameters 相同。 */
  bodyFields?: Parameter[]
  constraints?: Array<{ left: string; operator: string; right: string }>; notes: string[]; fields: Field[]; sections?: Section[]; output?: 'conclusions' | 'data' | 'charts'
}
type TopicDocument = { kind: SubjectKind; name: string; topicCode: string; topicVersion: number; operations: Operation[] }
type ManagedDocument = { document: TopicDocument; sharePath: string }

const legacyFieldPattern = /(?:^|\.)(?:evidence|datasets|failedDatasets|partialDatasets|sourceRowCount|serviceVersion|topicVersion|topicCode|queriedAt|requestId|complete|outputType|skills|unitConclusion|unitConclusionStatus|topicConclusionStatus)$/i

const defaultSSEFields: Field[] = [
  { path: 'data.event = message', type: 'SSE / object', description: '唯一的事件类型，answer 为结论 HTML。综合多个单元的结论核对通过后才一次推送全文，等待期间只有心跳，其余情况边撰写边推送；不要假定事件的条数与大小。按到达顺序拼接即得完整结论；连接关闭即结束，运行时错误也以 message 推送提示。' },
]

const sseResponseExample = [
  'data: {"event":"message","answer":"<h3>分析"}',
  '',
  'data: {"event":"message","answer":"结论</h3><section><h4>核心"}',
  '',
  'data: {"event":"message","answer":"结论</h4><p>关键业务"}',
  '',
  'data: {"event":"message","answer":"结论摘要…"}',
  '',
  'data: {"event":"message","answer":"</p></section>"}',
].join('\n')

/** 数据接口的响应示例：第一页，另有两页可凭 executionId 读取。 */
const dataResponseExample = JSON.stringify({
  requestId: 'req-…', executionId: 'run_…', expiresAt: '2030-01-02T00:00:00Z', serviceVersion: 1, topicVersion: 1, title: '主题名称',
  datasets: [{
    resultId: 'sales.1', sectionCode: 'sales', sectionTitle: '销售', name: '区域汇总',
    columns: [{ field: 'region', name: '区域', type: 'string' }, { field: 'amount', name: '金额', type: 'decimal' }],
    rows: [{ region: '华东', amount: '1280.50' }], total: 230, page: 1, pageSize: 100, totalPages: 3,
  }],
}, null, 2)
const chartResponseExample = JSON.stringify({
  requestId: 'req-…', executionId: 'run_…', expiresAt: '2030-01-02T00:00:00Z', serviceVersion: 1, topicVersion: 1, title: '主题名称',
  charts: [{
    sectionCode: 'sales', sectionTitle: '销售', dataset: '区域汇总', title: '各区域的指标对比', cardType: 'combo', kind: 'bar', categoryName: '区域',
    categories: ['华东', '华南'],
    series: [
      { field: 'actual', name: '实际', unit: '万元', kind: 'bar', axis: 'left', panel: 0, selected: true, data: [1280.5, 960] },
      { field: 'rate', name: '完成率', unit: '%', kind: 'line', axis: 'right', panel: 0, selected: true, data: [102.4, 87.3] },
    ],
    html: '<section class="rh-chart-card">…</section>',
  }],
}, null, 2)

const chartEmbedExample = `const { charts } = await response.json()
for (const chart of charts) {
  const card = document.createElement('div')
  card.innerHTML = chart.html
  container.append(card)
}`

/** 按对象类别给出数据接口的响应示例：单元使用自己的编码字段，数据集没有章节且只有一个集合。 */
function responseExample(kind: SubjectKind, output: 'data' | 'charts') {
  if (kind === 'dataset') return JSON.stringify({
    requestId: 'req-…', executionId: 'run_…', expiresAt: '2030-01-02T00:00:00Z', serviceVersion: 1, datasetVersion: 1, title: '数据集名称',
    datasets: [{
      resultId: 'data', name: '数据集名称', columns: [{ field: 'region', name: '区域', type: 'string' }, { field: 'amount', name: '金额', type: 'decimal' }],
      rows: [{ region: '华东', amount: '1280.50' }], total: 230, page: 1, pageSize: 100, totalPages: 3,
    }],
  }, null, 2)
  const example = output === 'data' ? dataResponseExample : chartResponseExample
  return kind === 'unit' ? example.replace('"topicVersion"', '"unitVersion"').replace('主题名称', '单元名称') : example
}

function isSSEOperation(operation: Operation) {
  return operation.responseContentType?.includes('text/event-stream') || operation.path.endsWith('/conclusions')
}

function buildCurlExample(apiBase: string, operation: Operation, example: JsonObject, sse: boolean) {
  const tokenUrl = new URL('api/v1/auth/token', apiBase).href
  const url = new URL(operation.path.replace(/^\//, ''), apiBase).href
  const payload = JSON.stringify(example)
  return [
    '# 1. 使用长期账号密码换取临时访问票据（Bearer Token）',
    `ACCESS_TOKEN=$(curl -sS -X POST '${tokenUrl}' \\`,
    `  -H 'Content-Type: application/json' \\`,
    `  -d '{"username":"<USERNAME>","password":"<PASSWORD>"}' | jq -r '.accessToken')`,
    '',
    sse ? '# 2. 携带票据流式获取结论（SSE）' : '# 2. 携带票据调用接口',
    `curl ${sse ? '-N ' : ''}-X ${operation.method} '${url}' \\`,
    `  -H "Authorization: Bearer \${ACCESS_TOKEN}" \\`,
    ...(sse ? [`  -H 'Accept: text/event-stream' \\`] : []),
    `  -H 'Content-Type: application/json' \\`,
    `  -d '${payload.replaceAll("'", "'\\''")}'`,
  ].join('\n')
}

/** 凭首次返回的执行编号读取指定数据集合的第二页。 */
function buildPageExample(apiBase: string, operation: Operation) {
  const url = new URL(operation.path.replace(/^\//, ''), apiBase).href
  return [
    `curl '${url}/<EXECUTION_ID>?resultId=<RESULT_ID>&page=2&pageSize=100' \\`,
    `  -H "Authorization: Bearer \${ACCESS_TOKEN}"`,
  ].join('\n')
}

function ResponseFields({ fields, label }: { fields: Field[]; label: string }) {
  return <TableScroll label={label}><table>
    <thead><tr><th scope="col">事件 / 字段</th><th scope="col">类型</th><th scope="col">说明</th></tr></thead>
    <tbody>{fields.map(field => <tr key={field.path}>
      <th scope="row"><code>{field.path}</code></th><td>{field.type}</td><td>{field.description}</td>
    </tr>)}</tbody>
  </table></TableScroll>
}

// Keep the exact request key in the row header and show its business name and
// description alongside the wire format taken from the published contract.
function ParameterTable({ parameters }: { parameters: Parameter[] }) {
  return <TableScroll label="请求参数"><table>
    <thead><tr><th scope="col">参数</th><th scope="col">类型与格式</th><th scope="col">必填</th><th scope="col">说明</th></tr></thead>
    <tbody>{parameters.map(parameter => <tr key={parameter.name}>
      <th scope="row"><code>{parameter.name}</code></th>
      <td>{[parameter.type, parameter.shape, parameter.inputFormat].filter(Boolean).join(' · ')}</td>
      <td>{parameter.required && parameter.default === undefined ? '是' : '否'}</td>
      <td>{parameter.label && <strong>{parameter.label}</strong>}
        {parameter.description && parameter.description !== parameter.label && <div>{parameter.description}</div>}
        {parameter.default !== undefined && <div>默认值 <code>{parameter.shape === 'list' ? formatParameterValue(parameter.default, 'list') : JSON.stringify(parameter.default)}</code></div>}
        {!!parameter.enum?.length && <div>可选值 <code>{parameter.enum.map(value => JSON.stringify(value)).join('、')}</code></div>}
        {parameter.min !== undefined && <div>最小值 <code>{JSON.stringify(parameter.min)}</code></div>}
        {parameter.max !== undefined && <div>最大值 <code>{JSON.stringify(parameter.max)}</code></div>}
        {!!parameter.sectionCodes?.length && <div>适用章节 {parameter.sectionCodes.join('、')}</div>}
      </td>
    </tr>)}</tbody>
  </table></TableScroll>
}

// Use published defaults where available, then generate a value in the declared
// wire format so optional inputs can be copied from the same example as required ones.
function exampleValue(parameter: Parameter): unknown {
  if (parameter.default !== undefined) {
    return parameter.shape === 'list' ? formatListExampleValue(parameter.default) : parameter.default
  }
  let value = parameter.enum?.[0] ?? parameter.min ?? parameter.max
  if (value === undefined) {
    switch (parameter.type) {
      case 'date': value = parameter.inputFormat === 'YYYYMMDD' ? '20300101' : parameter.inputFormat === 'YYYY/MM/DD' ? '2030/01/01' : '2030-01-01'; break
      case 'timestamp': value = parameter.inputFormat === 'epochSeconds' ? '1893456000'
        : parameter.inputFormat === 'epochMilliseconds' ? '1893456000000' : '2030-01-01T00:00:00+08:00'; break
      case 'integer': value = 1; break
      case 'decimal': value = '1.00'; break
      case 'boolean': value = true; break
      default: value = '<' + parameter.name + '>'; break
    }
  }
  if (parameter.shape === 'list') return formatListExampleValue([value])
  if (parameter.shape === 'range' || parameter.shape === 'filter' && ['date', 'timestamp', 'integer', 'decimal'].includes(parameter.type)) return { min: value }
  return value
}

function DocumentContent({ document }: { document: TopicDocument }) {
  const codeId = useId()
  const codeInput = useRef<HTMLInputElement>(null)
  const [copyFeedback, setCopyFeedback] = useState('')
  const [copiedCurl, setCopiedCurl] = useState('')
  const kindName = subjectName(document.kind)

  const apiBase = new URL(withBase('/'), window.location.origin).href

  async function copyTopicCode() {
    try {
      await navigator.clipboard.writeText(document.topicCode)
      setCopyFeedback(`已复制${kindName}编码。`)
    } catch {
      codeInput.current?.focus()
      codeInput.current?.select()
      setCopyFeedback(`已选中${kindName}编码，可手动复制。`)
    }
  }

  async function copyCurl(key: string, command: string) {
    try {
      await navigator.clipboard.writeText(command)
      setCopiedCurl(key)
    } catch {
      setCopiedCurl('')
    }
  }

  return <div className="card-stack topic-api-document">
    <Card icon={BookOpen} title={document.name} actions={<Badge>{kindName} v{document.topicVersion}</Badge>}>
      <div className="fields">
        <div className="topic-api-meta">
          <div className="topic-api-code-field">
            <div className="actions topic-api-toolbar">
              <label className="field" htmlFor={codeId}><span>{kindName}编码</span>
                <input id={codeId} ref={codeInput} className="topic-api-code" value={document.topicCode}
                  readOnly onFocus={event => event.currentTarget.select()} />
              </label>
              <Button onClick={() => void copyTopicCode()}><Copy size={16} aria-hidden="true" />复制编码</Button>
            </div>
            {copyFeedback && <small className="topic-api-feedback" role="status">{copyFeedback}</small>}
          </div>
          <p className="topic-api-path">接口基址 <code>{apiBase}</code></p>
        </div>
        <Guidance className="topic-api-auth">
          <p>接口采用<strong>长期账号密码换票</strong>鉴权（无固定过期天数，直至手动撤销）：</p>
          <p>1. 调用 <code>POST /api/v1/auth/token</code> 提交 <code>{'{"username":"<USERNAME>","password":"<PASSWORD>"}'}</code>，获取临时访问票据 <code>accessToken</code>（默认 1 小时有效，到期可重新换票）。</p>
          <p>2. 调用各接口时在请求头携带 <code>Authorization: Bearer &lt;ACCESS_TOKEN&gt;</code>（兼容 <code>X-API-Key: &lt;ACCESS_TOKEN&gt;</code>）。{document.kind === 'dataset' ? '数据集只提供数据接口，返回 JSON，支持分页。' : <>结论、数据、图形卡片是各自独立的接口：结论以 SSE（<code>text/event-stream</code>）流式输出，数据与图形卡片返回 JSON，数据支持分页。</>}</p>
        </Guidance>
      </div>
    </Card>
    {document.operations.map(operation => {
      const parameters = operation.parameters ?? []
      const sse = isSSEOperation(operation)
      const example: JsonObject = {
        params: Object.fromEntries(parameters.filter(parameter => document.kind !== 'dataset' || parameter.required || parameter.shape !== 'filter').map(parameter => [parameter.name, exampleValue(parameter)])),
        // 与 params 同级的字段按默认值写进示例，调用方照抄即可看到它的位置与写法。
        ...Object.fromEntries((operation.bodyFields ?? []).map(field => [field.name, exampleValue(field)])),
        ...(operation.output === 'data' ? { page: 1, pageSize: 100 } : {}),
      }
      const opKey = `${operation.method} ${operation.path}`
      const curlCommand = buildCurlExample(apiBase, operation, example, sse)
      const visibleFields = sse
        ? operation.fields.filter(field => !legacyFieldPattern.test(field.path))
        : operation.fields
      const fields = sse && !visibleFields.length ? defaultSSEFields : visibleFields
      return <Card icon={FileCode2} key={opKey} title={operation.title} className="topic-api-operation" actions={
        <p className="topic-api-path">
          <Badge tone={operation.method === 'POST' ? 'primary' : 'neutral'}>{operation.method}</Badge>
          {sse && <Badge>SSE · text/event-stream</Badge>}
          <code>{operation.path}</code>
        </p>
      }>
        <div className="fields">
          {(operation.notes.length > 0 || operation.parameterEndpoint || sse) && <div className="topic-api-operation-notes">
            <div>
              {operation.notes.map(note => <p className="muted" key={note}>{note}</p>)}
              {sse && <p className="muted">流式响应头为 <code>Content-Type: text/event-stream; charset=utf-8</code>，生成期间发送心跳注释 <code>: keep-alive</code>，只推送 <code>message</code> 事件（单行 <code>data:</code> JSON），<code>answer</code> 为结论 HTML，可能一条即为全文，也可能分多条到达，按序拼接即可，连接关闭即结束；校验失败（400/401/403/404/409/429）仍在建流前返回 JSON 错误。</p>}
            </div>
            {operation.parameterEndpoint && <p className="topic-api-path">读取参数定义 <code>GET {operation.parameterEndpoint}</code></p>}
          </div>}
          <div className="topic-api-contract">
            {operation.method === 'POST' && <div className="fields">
              <h3>请求参数</h3>
              {parameters.length > 0 ? <ParameterTable parameters={parameters} /> : <p className="muted">此接口的 params 对象可以为空。</p>}
              {!!operation.bodyFields?.length && <>
                <h3>请求体其他字段</h3>
                <p className="muted">以下字段与 <code>params</code> 同级，不放在 <code>params</code> 内。</p>
                <ParameterTable parameters={operation.bodyFields} />
              </>}
              {operation.constraints?.map(({ left, right }) => <p className="muted" key={`${left}/${right}`}><code>{left}</code> 须早于或小于 <code>{right}</code>。</p>)}
              <h3>请求格式示例</h3>
              <p className="muted">{parameters.length ? '在 params 中按编码分别传值，清单参数支持英文或中文逗号分隔（如 a,b,c），选填参数可省略。' : '发送 JSON 请求体。'}</p>
              <pre className="topic-api-example">{JSON.stringify(example, null, 2)}</pre>
              <div className="inline-heading">
                <h3>{sse ? 'cURL 流式调用示例' : 'cURL 调用示例'}</h3>
                <Button className="compact-button" onClick={() => void copyCurl(opKey, curlCommand)}>
                  <Copy size={14} aria-hidden="true" />{copiedCurl === opKey ? '已复制 cURL' : '复制 cURL'}
                </Button>
              </div>
              <pre className="topic-api-code-block">{curlCommand}</pre>
              {operation.output === 'data' && <>
                <h3>翻页示例</h3>
                <p className="muted">把首次返回的 <code>executionId</code> 与 <code>resultId</code> 填入，读取其余各页。</p>
                <pre className="topic-api-code-block">{buildPageExample(apiBase, operation)}</pre>
              </>}
            </div>}
            <div className="fields">
              <h3>{sse ? 'SSE 返回事件与结论字段' : '返回字段'}</h3>
              <ResponseFields fields={fields} label={operation.title + (sse ? ' SSE 返回事件与结论字段' : '返回字段')} />
              {sse && <>
                <h3>SSE 响应示例</h3>
                <p className="muted">以下为分多条到达的情形，一次推送时只有一条。不附带证据明细或内部元信息。</p>
                <pre className="topic-api-code-block">{sseResponseExample}</pre>
              </>}
              {(operation.output === 'data' || operation.output === 'charts') && <>
                <h3>响应示例</h3>
                <pre className="topic-api-code-block">{responseExample(document.kind, operation.output)}</pre>
                {operation.output === 'charts' && <>
                  <h3>嵌入示例</h3>
                  <p className="muted">每张图各有一张完整卡片，可全部展示，也可只取其中几张。</p>
                  <pre className="topic-api-code-block">{chartEmbedExample}</pre>
                </>}
              </>}
            </div>
          </div>
          {!!operation.sections?.length && <div className="fields">
            <h3>可选章节清单</h3>
            <p className="muted">如需仅获取单个分析单元的结果，可在请求体传入对应的 <code>sectionCode</code>。</p>
            {operation.sections.map(section => <section key={section.code} className="fields topic-api-section">
              <h4>{section.title} <code>{section.code}</code></h4>
              {section.parameterGroups?.map((group, index) => <p key={index}>数据集 <code>{group.datasetId}</code> 将
                {' '}<code>{group.parameters.join(' → ')}</code> 中已传入的值按此顺序以英文逗号拼接。</p>)}
            </section>)}
          </div>}
        </div>
      </Card>
    })}
  </div>
}

/** 对外接口文档：内容取自当前生效的发行版，version 变化时重新读取。 */
export function TopicAPIDocumentPanel({ path, csrf, version }: {
  path: string; csrf: string; version: number | null
}) {
  const endpoint = path + '/api-document'
  const result = useLoad(signal => admin<ManagedDocument>(endpoint, { signal }), endpoint + ':' + version)
  const [busy, setBusy] = useState(false)
  const [feedback, setFeedback] = useState('')
  const [error, setError] = useState<unknown>()
  const shareId = useId()
  const document = result.data?.document
  const available = !!document?.operations.length
  const share = result.data?.sharePath ? new URL(withBase(result.data.sharePath), window.location.origin).href : ''

  async function updateShare(method: 'POST' | 'DELETE') {
    setBusy(true)
    setError(undefined)
    setFeedback('')
    try {
      await admin(endpoint, { method, csrf, body: {} })
      result.reload()
      setFeedback(method === 'POST' ? '分享链接已生成。' : '分享链接已撤销。')
    } catch (problem) {
      setError(problem)
    } finally {
      setBusy(false)
    }
  }

  return <div className="card-stack">
    <Card icon={BookOpen} title="接口文档" actions={!share && <Button disabled={!available || busy || result.loading}
      onClick={() => void updateShare('POST')}><Link2 size={16} aria-hidden="true" />生成分享链接</Button>}>
      <ErrorNotice error={result.error} retry={result.reload} />
      <ErrorNotice error={error} />
      {result.loading && <Loading shape="detail" label="正在读取已发布接口" />}
      {share && <div className="topic-api-share">
        <div className="actions topic-api-toolbar">
          <label className="field" htmlFor={shareId}><span>分享链接</span>
            <input id={shareId} value={share} readOnly aria-describedby={shareId + '-note'} onFocus={event => event.currentTarget.select()} />
          </label>
          <div className="actions">
            <a className="button" href={share} target="_blank" rel="noreferrer"><ExternalLink size={16} aria-hidden="true" />打开分享页</a>
            <Button disabled={busy} onClick={async () => {
              try { await navigator.clipboard.writeText(share); setFeedback('分享链接已复制。') }
              catch { setFeedback('可选中链接手动复制。') }
            }}><Copy size={16} aria-hidden="true" />复制链接</Button>
            <Button data-danger disabled={busy || result.loading} onClick={() => void updateShare('DELETE')}>撤销分享链接</Button>
          </div>
        </div>
        <p className="muted" id={shareId + '-note'}>持有链接的人可查看当前生效发行版的接口文档。</p>
      </div>}
      {feedback && <p className="topic-api-feedback" role="status">{feedback}</p>}
      {document && !available && <Empty>发布发行版后，此处会自动生成接口文档。</Empty>}
    </Card>
    {available && document && <DocumentContent document={document} />}
  </div>
}

export function SharedTopicAPIDocument() {
  const [token, setToken] = useState(() => window.location.hash.slice(1))
  useEffect(() => {
    const update = () => setToken(window.location.hash.slice(1))
    window.addEventListener('hashchange', update)
    return () => window.removeEventListener('hashchange', update)
  }, [])
  const valid = /^[A-Za-z0-9_-]{43}$/.test(token)
  const result = useLoad(signal => valid ? external<TopicDocument>(stripBase(window.location.pathname), { token, signal })
    : Promise.resolve(undefined), window.location.pathname + '#' + token)
  const unavailable = !valid || result.error instanceof APIError && result.error.status === 404

  return <main className="shared-topic-api-document">
    <PageHead title={`${PLATFORM_TITLE} · 对外接口文档`}
      description={result.data ? `${result.data.name}（v${result.data.topicVersion}）` : '对外数据、结论与图形卡片接口'}
      actions={<a className="button" href={withBase('/topics')}>进入{PLATFORM_TITLE}</a>} />
    {unavailable ? <Card><Empty>接口文档链接无效或已撤销。</Empty></Card>
      : result.loading ? <Loading shape="detail" label="正在读取接口文档" />
      : result.error ? <ErrorNotice error={result.error} retry={result.reload} />
      : result.data && <DocumentContent document={result.data} />}
  </main>
}
