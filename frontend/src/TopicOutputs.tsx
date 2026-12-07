import { objectValue, type JsonObject } from './api'
import { Card } from './ui'

export function TopicOutputs({ config, change, readOnly, canPublish }: {
  config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean; canPublish: boolean
}) {
  const settings = objectValue(config.outputs)

  return <Card title="对外输出">
    <div className="choice-grid topic-output-options">
      <label className="check">
        <input type="checkbox" checked={settings.conclusions === true} disabled={readOnly || !canPublish}
          onChange={event => change({ ...config, outputs: { conclusions: event.target.checked } })} />结论
      </label>
    </div>
  </Card>
}
