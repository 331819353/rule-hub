/** 发行版可开放的三种输出，各对应一个独立的对外接口。结论始终开放。 */
export const outputTypes = [
  { id: 'conclusion', name: '结论', note: 'POST /conclusions，智能体按设计思路撰写，流式返回' },
  { id: 'data', name: '数据', note: 'POST /data，各单元经规则加工后的数据集合，支持分页' },
  { id: 'chart', name: '图形卡片', note: 'POST /charts，由加工后的数据生成的图形卡片，可直接嵌入' },
] as const

export function outputTypeNames(types: string[]) {
  return outputTypes.filter(type => types.includes(type.id)).map(type => type.name).join('、')
}
