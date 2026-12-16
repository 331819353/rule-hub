import { objectValue, type JsonObject } from './api'
import { Badge, Card, Guidance } from './ui'

export function TopicOutputs({ config, change, readOnly, canPublish, code }: {
  config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean; canPublish: boolean; code?: string
}) {
  const settings = objectValue(config.outputs)
  const enabled = settings.conclusions === true
  const endpointCode = code?.trim() || '{主题编码}'

  return <Card className="output-contract" title="对外输出" actions={<Badge tone={enabled ? 'success' : 'neutral'}>{enabled ? '已开启结论接口' : '仅内部预览'}</Badge>}>
    <div className="fields">
      <p className="muted">配置当前分析主题发布后是否对外暴露标准结论 SSE 流式接口，供外部业务系统或 Agent 通过 API Key 换票调用。</p>
      <label className="check">
        <input type="checkbox" checked={enabled} disabled={readOnly || !canPublish}
          onChange={event => change({ ...config, outputs: { conclusions: event.target.checked } })} />
        <span><strong>对外开放结论流式接口（结论）</strong></span>
      </label>
      {enabled ? <Guidance>
        <p>发布版本后将自动开放结论流式接口 <code>POST /api/v1/topics/{endpointCode}/conclusions</code> 及参数契约接口 <code>GET /api/v1/topics/{endpointCode}/conclusions/parameters</code>。</p>
        <p>可在「接口文档」页签复制调用示例与外部分享链接，并在「平台管理 → API Key」中将此主题授权给调用方账号（底层数据集权限随主题自动放行）。</p>
      </Guidance> : <Guidance tone="warning">
        <p><strong>当前未开启对外结论接口。</strong>保存并发布后，此主题仅可在平台内预览，外部 API Key 将无法订阅或调用此主题，对应的对外接口文档也会停用。</p>
      </Guidance>}
    </div>
  </Card>
}
