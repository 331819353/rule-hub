import { objectValue, type JsonObject } from './api'
import { Card } from './ui'

const outputs = [
  ['rules', '规则'],
  ['conclusions', '结论'],
] as const

export function TopicOutputs({ config, change, readOnly, canPublish }: {
  config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean; canPublish: boolean
}) {
  const { data: _legacyDataOutput, ...settings } = objectValue(config.outputs)

  return <Card title="对外输出">
    <div className="choice-grid topic-output-options">{outputs.map(([key, label]) => <label className="check" key={key}>
      <input type="checkbox" checked={settings[key] === true} disabled={readOnly || !canPublish}
        onChange={event => change({ ...config, outputs: { ...settings, [key]: event.target.checked } })} />{label}
    </label>)}</div>
  </Card>
}
