import { createHash } from 'node:crypto'
import { isDeepStrictEqual } from 'node:util'
import { obj, str } from '@earendil-works/pi-schema'
import { executeSandbox, SandboxCapacityError } from './calculation.js'

export const reducerPrefix = '/*rulehub:batch-v1*/'
export type Row = Record<string, unknown>
export type DataCheck = { rows: Row[]; expected: Row[] }
type Recipe = { script: string; checks: DataCheck[]; cardinality?: string; dataset?: string }
export type StepInput = { rows: Row[]; state: unknown; offset: number; done: boolean; dataset: string }

/** A recipe freezes both executable code and its independent acceptance cases. */
export function freezeRecipe(script: string, checks: DataCheck[], cardinality: string, dataset = 'd1'): string {
  // Keep the exported source executable for existing whole-dataset callers.
  // Its comment carries the pinned transition and cases for incremental replay.
  const contract = JSON.stringify({ script, checks, cardinality, dataset }).replaceAll('\u2028', '\\u2028').replaceAll('\u2029', '\\u2029')
  const replay = '({rows})=>{const dataset=' + JSON.stringify(dataset) + ';const step=(' + script + '\n);let state=null,records=[];' +
    'if(rows.length){const part=step({rows,state,offset:0,done:false,dataset});state=part.state;records=part.records;}' +
    'const last=step({rows:[],state,offset:rows.length,done:true,dataset});return {records:records.concat(last.records),conclusions:[]};}'
  return reducerPrefix + '//' + contract + '\n' + replay
}

/** Decodes the versioned recipe only after the caller verifies its release hash. */
export function readRecipe(source: string): Recipe {
  const encoded = source.slice(reducerPrefix.length)
  const recipe = JSON.parse(encoded.startsWith('//') ? encoded.slice(2).split('\n', 1)[0] : encoded) as Recipe
  if (typeof recipe.script !== 'string' || !Array.isArray(recipe.checks) || !recipe.checks.length) throw new Error('分块脚本缺少已发布的验证样例')
  return recipe
}

/** Checks the record contract before any chunk can become a cached result. */
export function validRecord(row: unknown): row is Row {
  return !!row && typeof row === 'object' && !Array.isArray(row) && Object.entries(row).every(([k, v]) =>
    k.trim() && (v === null || ['string', 'number', 'boolean'].includes(typeof v) ||
      Array.isArray(v) && v.every(x => typeof x === 'string')))
}

/** Runs one deterministic transition with a bounded, serializable accumulator.
 * Only final report steps return a report. Data reducers may emit records early. */
export async function executeStep(script: string, mode: 'data' | 'report', step: StepInput, signal: AbortSignal) {
  const value = await executeSandbox(script, step, signal, true, true)
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('分块函数须返回对象')
  const out = value as Row
  if (mode === 'report' && step.done) {
    if (!out.report || typeof out.report !== 'object') throw new Error('最后一步须返回 {report}')
    return { report: out.report }
  }
  if (out.state === undefined) throw new Error('每个分块须返回可序列化的 state，初始值为 null')
  if (Buffer.byteLength(JSON.stringify(out.state)) > 1024 * 1024) throw new SandboxCapacityError('中间状态超出 1 MiB，请保留精简的分组累计值、候选或证据行号')
  if (mode === 'report') return { state: out.state }
  if (!Array.isArray(out.records) || !out.records.every(validRecord)) throw new Error('数据分块须返回 {state,records}，records 每项为有效字段对象')
  return { state: out.state, records: out.records as Row[] }
}

/** Replays a small authorized sample using the same transition as full queries.
 * Changing boundaries must not change totals, rank, output order or filters. */
export async function trialData(script: string, rows: Row[], signal: AbortSignal, width: number, dataset = 'd1') {
  let state: unknown = null
  const records: Row[] = []
  for (let offset = 0; offset < rows.length; offset += width) {
    const step = await executeStep(script, 'data', { dataset, rows: rows.slice(offset, offset + width), state, done: false, offset }, signal)
    state = step.state
    records.push(...step.records!)
  }
  const end = await executeStep(script, 'data', { dataset, rows: [], state, done: true, offset: rows.length }, signal)
  return records.concat(end.records!)
}

/** Independently compares expected rows and two different partitionings. On a
 * mismatch, return a field and row position without exposing source literals. */
export async function verifyRecipe(script: string, checks: DataCheck[], rows: Row[], signal: AbortSignal, cardinality: string, dataset = 'd1') {
  const checkCount = (input: number, output: number) => {
    if (cardinality === 'one-per-input' && input !== output || cardinality === 'at-most-one-per-input' && output > input) {
      throw new Error('加工粒度 ' + cardinality + '：实际输入 ' + input + ' 行、输出 ' + output + ' 行；请排查额外汇总行、丢行或重复。')
    }
  }
  for (const [i, check] of [...checks, { rows: [], expected: [] }].entries()) {
    const actual = await trialData(script, check.rows, signal, Math.max(1, check.rows.length), dataset)
    checkCount(check.rows.length, actual.length)
    if (!isDeepStrictEqual(actual, check.expected)) {
      const pos = actual.findIndex((r, n) => !isDeepStrictEqual(r, check.expected[n]))
      const field = pos < 0 ? '' : Object.keys({ ...actual[pos], ...check.expected[pos] }).find(k => !isDeepStrictEqual(actual[pos]?.[k], check.expected[pos]?.[k]))
      throw new Error('业务样例 ' + (i + 1) + ' 预期 ' + check.expected.length + ' 行，实际 ' + actual.length + ' 行' + (field ? '，差异字段 ' + field : '') + '。请核对类型、空值和边界。')
    }
    if (check.rows.length > 1 && !isDeepStrictEqual(actual, await trialData(script, check.rows, signal, 1, dataset))) throw new Error('改变分块边界后业务样例结果变化，请修正跨块累计或最终输出')
  }
  const whole = await trialData(script, rows, signal, Math.max(rows.length, 1), dataset)
  checkCount(rows.length, whole.length)
  if (rows.length > 1 && !isDeepStrictEqual(whole, await trialData(script, rows, signal, Math.ceil(rows.length / 2), dataset))) throw new Error('实际样本分块与整块的结果不一致，请检查全局排序、汇总或行号')
  return whole
}

/** Profiles field shapes and nulls. Real input values remain inside the sandbox. */
export function profileRows(rows: Row[]) {
  const fields = new Map<string, { present: number; nulls: number; blanks: number; numericText: number; types: Set<string> }>()
  for (const row of rows) for (const [key, value] of Object.entries(row)) {
    const field = fields.get(key) ?? { present: 0, nulls: 0, blanks: 0, numericText: 0, types: new Set<string>() }
    field.present++
    if (value == null) field.nulls++
    else {
      field.types.add(Array.isArray(value) ? 'array' : typeof value)
      if (typeof value === 'string' && !value.trim()) field.blanks++
      else if (typeof value === 'string' && /^[+-]?\d+(\.\d+)?$/.test(value.trim())) field.numericText++
    }
    fields.set(key, field)
  }
  return Object.fromEntries([...fields].map(([k, f]) => [k, { ...f, missing: rows.length - f.present, types: [...f.types] }]))
}

/** Provides an on-demand structural diagnostic for a failing batch or sample. */
export function inspectDataTool(samples: Map<string, Row[]>) {
  return { name: 'inspect_data', label: '排查字段与缺失值', description: '按数据集 id 检查样本字段、类型、空值和十进制文本计数。', parameters: obj({ dataset: str() }),
    execute: async (_id: string, { dataset }: { dataset: string }) => {
      const rows = samples.get(dataset)
      return { content: [{ type: 'text' as const, text: JSON.stringify(rows ? { rows: rows.length, fields: profileRows(rows) } : { available: [...samples.keys()] }) }], details: null }
    } }
}

/** The step response authenticates which function ran, independently of its output. */
export function stepDigest(script: string) { return createHash('sha256').update(script).digest('hex') }
