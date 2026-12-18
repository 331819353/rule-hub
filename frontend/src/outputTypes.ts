/** 对外接口的输出类型，与请求体 type 的取值一致。结论为默认类型，始终开放。 */
export const outputTypes = [
  { id: 'conclusion', name: '结论', note: '智能体按设计思路撰写，不填 type 时的默认类型' },
  { id: 'data', name: '数据', note: '各单元经规则加工后的数据集合' },
  { id: 'chart', name: '图表', note: '由加工后的数据生成的图表数据' },
] as const

export function outputTypeNames(types: string[]) {
  return outputTypes.filter(type => types.includes(type.id)).map(type => type.name).join('、')
}
