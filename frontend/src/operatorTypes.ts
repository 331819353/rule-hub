/** 算子可用性与应用样式均由本次编制返回，前端只负责分组和选取。 */
export type OperatorEntry = {
  method: string; stage: string; name: string; description: string; parameters: string; application: string
  /** 业务用途类别键，名称由后端 operatorCategories 提供。 */
  category?: string
  /** 逐个参数的说明与示例效果；自订与组合算子没有登记。 */
  arguments?: { name: string; note?: string; optional?: boolean; repeat?: boolean }[] | null
  effect?: string
  execution?: {strategy:string; global?:boolean; key?:string; ordered?:boolean; spill?:boolean}
}

/** 算子业务用途类别，与后端 operatorCategories 一致。 */
export type OperatorCategory = { key: string; name: string; description: string }
