import { useState } from 'react'
import { Button, Select } from './ui'

export type ChainDictionary = {
  parameters?: Record<string, { label: string; type: string; shape?: string; hasDefault?: boolean }>
  apiInputs?: Record<string, string[]>
}

export type ChainBinding = {
  name?: string; dataset: string; method: string; path?: string; type?: string
  defaulted?: boolean; fixed?: boolean; required?: boolean
}

/** 提供服务端已授权的参数和查询位置。用户决定引用位置，编辑器不会自动改写其他来源和本地过滤。 */
export function ChainParameters({ dictionary, names, insert, disabled }: {
  dictionary: ChainDictionary; names: Record<string, string>; insert: (v:string) => void; disabled?:boolean
}) {
  const [code,setCode]=useState('')
  const [index,setIndex]=useState(0)
  const [format,setFormat]=useState('')
  const items=Object.entries(dictionary.parameters ?? {}).sort(([a],[b])=>a.localeCompare(b))
  const [key,param]=items.find(([id])=>id===code) ?? items[0] ?? []
  const options=Object.entries(dictionary.apiInputs ?? {}).flatMap(([id,paths])=>paths.map(path=>({id,path})))
  const dest=options[index] ?? options[0]
  const formats = param?.shape==='range' ? [] : [
    ...(['date','timestamp'].includes(param?.type) ? ['YYYY-MM-DD','YYYYMMDD','YYYY-MM','YYYYMM','YYYY','YYYY/MM/DD'] : []),
    ...(param?.shape==='list'?['csv']:[]),
  ]
  const reference='param('+JSON.stringify(key)+')'
  const call=dest ? '.input('+JSON.stringify(dest.path)+','+(key?reference:'""')+
    (format && formats.includes(format)?','+JSON.stringify(format):'')+')':''
  return <details className="chain-parameters">
    <summary>引用参数与 API 入参</summary>
    <p>选中链中的值及引号后插入参数。API 入参放在对应的 datasource 后，每个分支分别配置。明细筛选仍在取数后执行。</p>
    {key ? <div className="chain-parameter-controls">
      <Select label="统一参数" value={key} onChange={e=>{setCode(e.target.value);setFormat('')}}>
        {items.map(([id,p])=><option key={id} value={id}>{p.label} · {id} · {p.type}{p.shape?' / '+p.shape:''}{p.hasDefault?' · 有默认值':''}</option>)}
      </Select>
      <Button type="button" disabled={disabled} onClick={()=>insert(reference)}>插入参数引用</Button>
    </div> : <p>可在参数库中创建业务参数，再从此处引用。</p>}
    {dest ? <>
      <div className="chain-parameter-controls">
        <Select label="来源与查询位置" value={options.indexOf(dest)} onChange={e=>setIndex(Number(e.target.value))}>
          {options.map(({id,path},i)=><option key={i} value={i}>{names[id] || id} · {path}</option>)}
        </Select>
        {!!formats.length&&<Select label="发送格式" value={format} onChange={e=>setFormat(e.target.value)}>
          <option value="">保留类型</option>
          {formats.map(f=><option value={f} key={f}>{f==='csv'?'逗号拼接':f}</option>)}
        </Select>}
        <Button type="button" disabled={disabled} onClick={()=>insert(call)}>插入 API 入参</Button>
      </div>
      <code>{call}</code>
      <small>如需转换编码，第三个参数可填写对照表，例如 {'{"华东":"E","华南":"S"}'}。未匹配时停止取数。</small>
    </> : <small>可用数据集中没有未绑定的 API 查询位置。仍可在筛选、换算、阈值和截取项数中引用参数。</small>}
    <small>示例　{'.filter("区域",param("region")).group("城市").sum("金额").rank("desc").limit(param("topN",5))'}</small>
  </details>
}

/** 展示使用位置和取值来源，避免在验证记录中回显调用者的输入。 */
export function BindingReport({bindings}:{bindings?:ChainBinding[]}) {
  if(!bindings?.length)return null
  return <details className="chain-parameters">
    <summary>参数使用明细 · {bindings.length} 处</summary>
    <ul>{bindings.map((b,i)=><li key={i}>
      <code>{b.name ?? '固定值'}</code> {b.type} → {b.dataset} · {b.method} {b.path}
      {b.fixed?' · 固定配置':b.defaulted?' · 使用默认值':' · 本次传入'}
    </li>)}</ul>
  </details>
}
