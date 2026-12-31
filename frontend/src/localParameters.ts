export type SceneLocalParameter = { localParameterId: string; name: string; type: string; values: unknown[] }

// Include the current values wherever a dataset selects a reference, including read-only views.
export function localParameterLabel(parameter: SceneLocalParameter) {
  const values = parameter.values.map(value => String(value ?? '')).filter(Boolean)
  const sample = values.slice(0, 3).join('、') + (values.length > 3 ? '…' : '')
  return (parameter.name || '未命名局部参数') + (sample ? '（' + sample + '）' : '')
}
