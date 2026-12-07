import { Copy, ExternalLink, Link2 } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { APIError, admin, external, stripBase, withBase, type JsonObject } from './api'
import { Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, PageHead, TableScroll, useLoad } from './ui'

type Parameter = {
  name: string; label?: string; type: string; required: boolean; description?: string; shape?: string; inputFormat?: string
  default?: unknown; enum?: unknown[]; min?: unknown; max?: unknown; sectionCodes?: string[]
}
type Field = { path: string; type: string; description: string }
type Section = { code: string; title: string; datasets?: Array<{ id: string; name: string; grain?: string }>; fields?: Field[]
  parameterGroups?: Array<{ datasetId: string; parameters: string[] }> }
type Operation = {
  title: string; method: 'GET' | 'POST'; path: string; parameterEndpoint?: string; parameters?: Parameter[]
  constraints?: Array<{ left: string; operator: string; right: string }>; notes: string[]; fields: Field[]; sections?: Section[]
}
type TopicDocument = { name: string; topicCode: string; topicVersion: number; operations: Operation[] }
type ManagedDocument = { document: TopicDocument; sharePath: string }

function ResponseFields({ fields, label }: { fields: Field[]; label: string }) {
  return <TableScroll label={label}><table>
    <thead><tr><th scope="col">字段</th><th scope="col">类型</th><th scope="col">说明</th></tr></thead>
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
        {parameter.default !== undefined && <div>默认值 <code>{JSON.stringify(parameter.default)}</code></div>}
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
  if (parameter.default !== undefined) return parameter.default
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
  if (parameter.shape === 'list') return [value]
  if (parameter.shape === 'range') return { min: value }
  return value
}

function DocumentContent({ document }: { document: TopicDocument }) {
  const codeId = useId()
  const codeInput = useRef<HTMLInputElement>(null)
  const [copyFeedback, setCopyFeedback] = useState('')

  const apiBase = new URL(withBase('/'), window.location.origin).href

  async function copyTopicCode() {
    try {
      await navigator.clipboard.writeText(document.topicCode)
      setCopyFeedback('已复制分析主题编码。')
    } catch {
      codeInput.current?.focus()
      codeInput.current?.select()
      setCopyFeedback('已选中分析主题编码，可手动复制。')
    }
  }

  return <div className="card-stack topic-api-document">
    <Card title={document.name} actions={<Badge>主题 v{document.topicVersion}</Badge>}>
      <div className="fields">
        <div className="topic-api-meta">
          <div className="topic-api-code-field">
            <div className="actions topic-api-toolbar">
              <label className="field" htmlFor={codeId}><span>分析主题编码</span>
                <input id={codeId} ref={codeInput} className="topic-api-code" value={document.topicCode}
                  readOnly onFocus={event => event.currentTarget.select()} />
              </label>
              <Button onClick={() => void copyTopicCode()}><Copy size={16} aria-hidden="true" />复制主题编码</Button>
            </div>
            {copyFeedback && <small className="topic-api-feedback" role="status">{copyFeedback}</small>}
          </div>
          <p className="topic-api-path">接口基址 <code>{apiBase}</code></p>
        </div>
        <Guidance className="topic-api-auth">
          <p>调用时请使用获准访问该主题结论接口的 API Key。返回内容取决于服务账号的数据授权范围。</p>
          <code>X-API-Key: &lt;API_KEY&gt;</code>
        </Guidance>
      </div>
    </Card>
    {document.operations.map(operation => {
      const parameters = operation.parameters ?? []
      const example: JsonObject = { params: Object.fromEntries(parameters.map(parameter => [parameter.name, exampleValue(parameter)])) }
      return <Card key={`${operation.method} ${operation.path}`} title={operation.title} className="topic-api-operation" actions={
        <p className="topic-api-path"><Badge tone={operation.method === 'POST' ? 'primary' : 'neutral'}>{operation.method}</Badge><code>{operation.path}</code></p>
      }>
        <div className="fields">
          {(operation.notes.length > 0 || operation.parameterEndpoint) && <div className="topic-api-operation-notes">
            {operation.notes.length > 0 && <div>{operation.notes.map(note => <p className="muted" key={note}>{note}</p>)}</div>}
            {operation.parameterEndpoint && <p className="topic-api-path">读取参数定义 <code>GET {operation.parameterEndpoint}</code></p>}
          </div>}
          <div className="topic-api-contract">
            {operation.method === 'POST' && <div className="fields">
              <h3>请求参数</h3>
              {parameters.length > 0 ? <ParameterTable parameters={parameters} /> : <p className="muted">此接口的 params 对象可以为空。</p>}
              {operation.constraints?.map(({ left, right }) => <p className="muted" key={`${left}/${right}`}><code>{left}</code> 须早于或小于 <code>{right}</code>。</p>)}
              <h3>请求格式示例</h3>
              <p className="muted">{parameters.length ? '在 params 中按编码分别传值，选填参数可省略。' : '发送 JSON 请求体。'}</p>
              <pre className="topic-api-example">{JSON.stringify(example, null, 2)}</pre>
            </div>}
            <div className="fields">
              <h3>返回字段</h3>
              <ResponseFields fields={operation.fields} label={operation.title + '返回字段'} />
            </div>
          </div>
          {!!operation.sections?.length && <div className="fields">
            <h3>章节和数据清单</h3>
            {operation.sections.map(section => <section key={section.code} className="fields topic-api-section">
              <h4>{section.title} <code>{section.code}</code></h4>
              {section.parameterGroups?.map((group, index) => <p key={index}>数据集 <code>{group.datasetId}</code> 将
                {' '}<code>{group.parameters.join(' → ')}</code> 中已传入的值按此顺序以英文逗号拼接。</p>)}
              {!!section.datasets?.length && <ul>{section.datasets.map(dataset => <li key={dataset.id}>
                {dataset.name && `${dataset.name} `}<code>{dataset.id || '默认数据集'}</code>
                {dataset.grain === 'day' ? ' · 日度' : dataset.grain === 'month' ? ' · 月度' : ''}
              </li>)}</ul>}
              {!!section.fields?.length && <ResponseFields fields={section.fields} label={section.title + '明细字段'} />}
            </section>)}
          </div>}
        </div>
      </Card>
    })}
  </div>
}

export function TopicAPIDocumentPanel({ path, csrf, version }: { path: string; csrf: string; version: number | null }) {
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
    <Card title="接口文档" actions={!share && <Button disabled={!available || busy || result.loading}
      onClick={() => void updateShare('POST')}><Link2 size={16} aria-hidden="true" />生成分享链接</Button>}>
      <ErrorNotice error={result.error} retry={result.reload} />
      <ErrorNotice error={error} />
      {result.loading && <Loading label="正在读取已发布接口" />}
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
        <p className="muted" id={shareId + '-note'}>持有链接的人可查看当前发布版本的接口文档。</p>
      </div>}
      {feedback && <p className="topic-api-feedback" role="status">{feedback}</p>}
      {document && !available && <Empty>发布开启结论输出的主题后，此处会自动生成接口文档。</Empty>}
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
    <PageHead title="接口文档" />
    {unavailable ? <Card><Empty>接口文档链接无效或已撤销。</Empty></Card>
      : result.loading ? <Loading label="正在读取接口文档" />
      : result.error ? <ErrorNotice error={result.error} retry={result.reload} />
      : result.data && <DocumentContent document={result.data} />}
  </main>
}
