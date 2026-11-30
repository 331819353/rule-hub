import { Pencil, Plus } from 'lucide-react'
import { useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { admin, collect, recordPath } from './api'
import { OwnerTransfer } from './WorkspaceAdmin'
import { parameterShapes, parameterTypeLabel, parameterTypes, rangeParameterTypes, type ParameterAsset, type ParameterShape, type ParameterType } from './parameterAssetConfig'
import { Button, Card, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, Success, TableScroll, TextArea, TextInput, useLoad } from './ui'

const blankParameter = { name: '', code: '', description: '', type: 'string' as ParameterType, shape: undefined as ParameterShape | undefined }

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

  function open(item?: ParameterAsset) {
    setCurrent(item)
    setForm(item ? { ...item, shape: item.shape } : blankParameter)
    setError(undefined)
    dialog.current?.showModal()
  }

  async function save(event: FormEvent) {
    event.preventDefault()
    if (busy || !canManage || !form.name.trim()) return
    setBusy(true)
    setError(undefined)
    const details = { name: form.name.trim(), description: form.description.trim() }
    try {
      const parameter = await admin<ParameterAsset>(current ? (current.scope ? recordPath(current.scope) + '/parameter-assets' : path) + '/' + encodeURIComponent(current.parameterId) : path, {
        method: current ? 'PUT' : 'POST', csrf, body: current ? details : { ...details, code: form.code.trim(), type: form.type, shape: form.shape },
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
      {visible?.length ? <TableScroll label="参数列表"><table>
        <thead><tr><th scope="col">名称</th><th scope="col">编码</th><th scope="col">类型</th><th scope="col">说明</th>
          {canManage && <th scope="col">操作</th>}</tr></thead>
        <tbody>{visible.map(item => <tr key={(item.scope ?? base) + '/' + item.parameterId}>
          <th scope="row" className="management-description">{item.name}</th><td className="management-description"><code>{item.code}</code></td><td>{parameterTypeLabel(item)}</td><td className="management-description">{item.description || '—'}</td>
          {canManage && <td><div className="actions management-table-actions"><Button className="compact-button" aria-label={'编辑' + item.name} aria-haspopup="dialog" onClick={() => open(item)}><Pencil size={15} />编辑</Button>
            {canTransfer && <OwnerTransfer base={item.scope ? recordPath(item.scope) : base} kind="parameter-assets"
              code={item.parameterId} ownerId={item.ownerId} csrf={csrf} compact onTransfer={result.reload} />}
          </div></td>}
        </tr>)}</tbody>
      </table></TableScroll> : visible && <Empty>{term ? '没有符合条件的参数。' : '还没有参数。'}</Empty>}
    </Card>
    {canManage && <dialog ref={dialog} className="dialog" aria-labelledby={headingId} onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="fields" aria-busy={busy} onSubmit={event => void save(event)}>
        <h2 id={headingId}>{current ? '编辑参数' : '新增参数'}</h2>
        <ErrorNotice error={error} />
        <div className="field-grid management-pair">
          <TextInput label="名称" required value={form.name} readOnly={busy}
            onChange={event => setForm({ ...form, name: event.target.value })} />
          <TextInput label="编码" required value={form.code} maxLength={64} pattern="[A-Za-z0-9][A-Za-z0-9_\-]*"
            readOnly={busy || !!current} hint="编码用于主题的调用入参。创建后固定。"
            onChange={event => setForm({ ...form, code: event.target.value })} />
        </div>
        <div className="field-grid management-pair">
          <Select label="类型" disabled={busy || !!current} value={form.type} onChange={event => {
            const type = event.target.value as ParameterType
            setForm({ ...form, type, shape: form.shape === 'range' && !rangeParameterTypes.includes(type) ? undefined : form.shape })
          }}>
            {Object.entries(parameterTypes).map(([type, name]) => <option key={type} value={type}>{name}</option>)}
          </Select>
          <Select label="入参形态" disabled={busy || !!current} value={form.shape ?? 'scalar'}
            onChange={event => setForm({ ...form, shape: event.target.value as ParameterShape })}>
            {Object.entries(parameterShapes).map(([shape, name]) => <option key={shape} value={shape}
              disabled={shape === 'range' && !rangeParameterTypes.includes(form.type)}>{name}</option>)}
          </Select>
        </div>
        <TextArea label="说明" value={form.description} rows={3} readOnly={busy}
          onChange={event => setForm({ ...form, description: event.target.value })} />
        <div className="dialog-actions">
          <Button disabled={busy} onClick={() => dialog.current?.close()}>取消</Button>
          <Button primary type="submit" busy={busy} disabled={!form.name.trim()}>{busy ? '正在保存…' : '保存'}</Button>
        </div>
      </form>
    </dialog>}
  </>
}
