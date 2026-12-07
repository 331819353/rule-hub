import { Pencil, Plus, Trash2 } from 'lucide-react'
import { useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { admin, collect, recordPath, textValue } from './api'
import { OwnerTransfer } from './WorkspaceAdmin'
import { formatParameterValue, parameterShapes, parameterTypeLabel, parameterTypes, parseShapedParameter, rangeParameterTypes, type ParameterAsset, type ParameterShape, type ParameterType } from './parameterAssetConfig'
import { Button, Card, ConfirmAction, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, Success, TableScroll, TextArea, TextInput, useLoad } from './ui'

const blankParameter = { name: '', code: '', description: '', type: 'string' as ParameterType, shape: 'scalar' as ParameterShape, defaultText: '' }

export function ParameterAssets({ base, csrf, canManage, canTransfer, navigation }: {
  base: string; csrf: string; canManage: boolean; canTransfer: boolean; navigation: ReactNode
}) {
  const path = base + '/parameter-assets'
  const result = useLoad(signal => collect<ParameterAsset>('/catalog/parameter-assets', signal), '/catalog/parameter-assets')
  const [filter, setFilter] = useState('')
  const [current, setCurrent] = useState<ParameterAsset>()
  const [form, setForm] = useState(blankParameter)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  const dialog = useRef<HTMLDialogElement>(null)
  const headingId = useId()
  const term = filter.trim().toLowerCase()
  const visible = result.data?.filter(item => [item.name, item.code, item.description].some(value => value.toLowerCase().includes(term)))

  // Load the stored value into the editor, preserving zero and false as text.
  function open(item?: ParameterAsset) {
    setCurrent(item)
    setForm(item ? { ...item, shape: item.shape ?? 'scalar', defaultText: formatParameterValue(item.default, item.shape ?? 'scalar') } : blankParameter)
    setError(undefined)
    dialog.current?.showModal()
  }

  // Submit blank defaults as null so the same form can clear a saved value.
  async function save(event: FormEvent) {
    event.preventDefault()
    if (busy || !canManage || !form.name.trim()) return
    setBusy(true)
    setError(undefined)
    const details = { name: form.name.trim(), description: form.description.trim() }
    try {
      const raw = form.type === 'string' && form.shape === 'scalar' ? form.defaultText : form.defaultText.trim()
      let defaultValue: unknown = raw
      if (!raw.trim()) defaultValue = null
      else if (form.shape !== 'scalar') {
        try {
          defaultValue = parseShapedParameter(raw, form.shape, form.type)
        } catch (problem) {
          throw new Error(problem instanceof SyntaxError ? '请检查默认值的 JSON 格式。' : textValue((problem as Error).message))
        }
      }
      const parameter = await admin<ParameterAsset>(current ? (current.scope ? recordPath(current.scope) + '/parameter-assets' : path) + '/' + encodeURIComponent(current.parameterId) : path, {
        method: current ? 'PUT' : 'POST', csrf,
        body: { ...details, code: form.code.trim(), type: form.type, shape: form.shape, default: defaultValue },
      })
      dialog.current?.close()
      setFeedback('已保存「' + parameter.name + '」。')
      result.reload()
    } catch (problem) {
      setError(problem)
    } finally {
      setBusy(false)
    }
  }

  return <>
    <PageHead title="资产管理" actions={canManage && <Button primary aria-haspopup="dialog" onClick={() => open()}><Plus size={17} />新增参数</Button>} />
    {navigation}
    <Card title="参数管理" actions={<SearchInput label="筛选参数" placeholder="按名称、编码或说明筛选" value={filter} onChange={event => setFilter(event.target.value)} />}>
      {feedback && <Success>{feedback}</Success>}
      {result.loading && <Loading label="正在读取参数" />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {visible?.length ? <TableScroll label="参数列表"><table className="management-list-table">
        <thead><tr><th scope="col">名称</th><th scope="col">编码</th><th scope="col">类型</th><th scope="col">默认值</th><th scope="col">说明</th>
          {canManage && <th scope="col">操作</th>}</tr></thead>
        <tbody>{visible.map(item => <tr key={(item.scope ?? base) + '/' + item.parameterId}>
          <th scope="row" className="management-description">{item.name}</th><td data-label="编码" className="management-description"><code>{item.code}</code></td><td data-label="类型">{parameterTypeLabel(item)}</td>
          <td data-label="默认值" className="management-description">{formatParameterValue(item.default, item.shape) || '—'}</td><td data-label="说明" className="management-description row-description">{item.description || '—'}</td>
          {canManage && <td className="row-actions"><div className="actions management-table-actions"><Button className="compact-button" aria-label={'编辑' + item.name} aria-haspopup="dialog" onClick={() => open(item)}><Pencil size={15} />编辑</Button>
            <DeleteParameter item={item} path={item.scope ? recordPath(item.scope) : base} csrf={csrf} disabled={busy}
              onDelete={() => { setFeedback('已删除「' + item.name + '」。'); result.reload() }} />
            {canTransfer && <OwnerTransfer base={item.scope ? recordPath(item.scope) : base} kind="parameter-assets"
              code={item.parameterId} ownerId={item.ownerId} csrf={csrf} compact onTransfer={result.reload} />}
          </div></td>}
        </tr>)}</tbody>
      </table></TableScroll> : visible && <Empty>{term ? '没有符合条件的参数。' : '还没有参数。'}</Empty>}
    </Card>
    {canManage && <dialog ref={dialog} className="dialog dialog-panes" aria-labelledby={headingId} onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="dialog-form" aria-busy={busy} onSubmit={event => void save(event)}>
        <h2 id={headingId}>{current ? '编辑参数' : '新增参数'}</h2>
        <div className="fields dialog-body">
          <ErrorNotice error={error} />
          {current && <p className="field-hint">修改编码、类型或入参形态会影响已引用此参数的调用方，已发布版本不会自动更新。</p>}
          <div className="field-grid management-pair">
            <TextInput label="名称" required value={form.name} readOnly={busy}
              onChange={event => setForm({ ...form, name: event.target.value })} />
            <TextInput label="编码" required value={form.code} maxLength={64} pattern="[A-Za-z0-9][A-Za-z0-9_\-]*"
              readOnly={busy} hint="编码是主题的调用入参名，修改后调用方需使用新编码。"
              onChange={event => setForm({ ...form, code: event.target.value })} />
          </div>
          <div className="field-grid management-pair">
            <Select label="类型" disabled={busy} value={form.type} onChange={event => {
              const type = event.target.value as ParameterType
              const shape = form.shape === 'range' && !rangeParameterTypes.includes(type) ? 'scalar' : form.shape
              setForm({ ...form, type, shape, defaultText: type === 'boolean' && shape === 'scalar' ? '' : form.defaultText })
            }}>
              {Object.entries(parameterTypes).map(([type, name]) => <option key={type} value={type}>{name}</option>)}
            </Select>
            <Select label="入参形态" disabled={busy} value={form.shape}
              onChange={event => {
                const shape = event.target.value as ParameterShape
                setForm({ ...form, shape, defaultText: form.type === 'boolean' && shape === 'scalar' ? '' : form.defaultText })
              }}>
              {Object.entries(parameterShapes).map(([shape, name]) => <option key={shape} value={shape}
                disabled={shape === 'range' && !rangeParameterTypes.includes(form.type)}>{name}</option>)}
            </Select>
          </div>
          {form.type === 'boolean' && form.shape === 'scalar'
            ? <Select label="默认值" name="default" disabled={busy} value={form.defaultText}
              onChange={event => setForm({ ...form, defaultText: event.target.value })}>
              <option value="">未设置</option><option value="true">是</option><option value="false">否</option>
            </Select>
            : <TextInput label="默认值" name="default" readOnly={busy} value={form.defaultText}
              hint={defaultHint(form.type, form.shape)} onChange={event => setForm({ ...form, defaultText: event.target.value })} />}
          <TextArea label="说明" value={form.description} rows={3} readOnly={busy}
            onChange={event => setForm({ ...form, description: event.target.value })} />
        </div>
        <div className="dialog-actions">
          <Button disabled={busy} onClick={() => dialog.current?.close()}>取消</Button>
          <Button primary type="submit" busy={busy} disabled={!form.name.trim()}>{busy ? '正在保存…' : '保存'}</Button>
        </div>
      </form>
    </dialog>}
  </>
}

// Give list and range defaults the same input syntax as the preview editor.
function defaultHint(type: ParameterType, shape: ParameterShape) {
  const shapeHint = shape === 'list' ? '多个值用逗号分隔，例如 冰箱,洗衣机,空调。' : shape === 'range' ? '输入下界,上界，或包含 min、max 的 JSON 对象。' : ''
  const formatHint = type === 'date' ? '日期格式为 YYYY-MM-DD。' : type === 'timestamp' ? '时间戳使用 RFC3339 或本地日期时间。' : ''
  return '预览未填写此参数时使用。' + shapeHint + formatHint
}

function DeleteParameter({ item, path, csrf, disabled, onDelete }: {
  item: ParameterAsset; path: string; csrf: string; disabled?: boolean; onDelete: () => void
}) {
  return <ConfirmAction compact danger disabled={disabled}
    title={'删除参数「' + item.name + '」'} label={'删除参数 ' + item.name}
    description="被分析单元、主题或已发布规则配置使用的参数无法删除；请先解除引用。删除后编码可被重新使用。"
    confirmLabel="删除" pendingLabel="正在删除…"
    action={async () => { await admin(path + '/parameter-assets/' + encodeURIComponent(item.parameterId), { method: 'DELETE', csrf }); onDelete() }}>
    <Trash2 size={15} />删除
  </ConfirmAction>
}
