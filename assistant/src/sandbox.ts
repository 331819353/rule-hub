import { performance } from 'node:perf_hooks'
import { getQuickJS } from 'quickjs-emscripten'

/** Distinguishes a resource limit (eligible for a smaller batch) from a data or script defect. */
export class SandboxCapacityError extends Error {}

/** Runs a synchronous function in a fresh QuickJS context. Whole-dataset queries
 * have a larger bounded heap and time budget than small step batches. */
export async function executeSandbox(script: string, input: object, signal: AbortSignal, deterministic: boolean, wholeDataset = false): Promise<unknown> {
  if (typeof script !== 'string' || !script.trim() || Buffer.byteLength(script) > 12 * 1024) {
    throw new Error('提供长度不超过 12 KB 的 JavaScript 函数表达式')
  }
  const vm = await getQuickJS()
  signal.throwIfAborted()
  using runtime = vm.newRuntime({ memoryLimitBytes: (wholeDataset ? 128 : 12) * 1024 * 1024, maxStackSizeBytes: 256 * 1024 })
  using context = runtime.newContext()
  const deadline = performance.now() + (wholeDataset ? 2000 : 200)
  runtime.setInterruptHandler(() => signal.aborted || performance.now() >= deadline)
  // The VM receives JSON values, with no host functions, modules or credentials.
  const encoded = JSON.stringify(JSON.stringify(input))
  const restrictions = deterministic
    ? 'Object.defineProperty(globalThis, "Date", {value: undefined}); Object.defineProperty(Math, "random", {value: undefined});'
    : ''
  using output = context.evalCode(`"use strict";${restrictions}((data, stringify) => {
    const calculate = (${script}\n);
    return stringify(calculate(data));
  })(JSON.parse(${encoded}), JSON.stringify)`, 'sandbox.js', { type: 'global' })
  if (!output.alive || output.error || context.typeof(output.value) !== 'string') {
    signal.throwIfAborted()
    const fault = output.error ? context.dump(output.error) : undefined
    if (performance.now() >= deadline || /out of memory|interrupted|stack overflow/i.test(String(fault?.message))) {
      throw new SandboxCapacityError('脚本执行失败，沙箱资源不足，请缩小分块或精简中间状态')
    }
    const kind = ['TypeError','RangeError','SyntaxError','ReferenceError'].includes(fault?.name) ? fault.name : '数据或脚本异常'
    throw new Error('脚本执行失败（' + kind + '），请排查字段类型、空值及返回结构')
  }
  const json = context.getString(output.value)
  if (Buffer.byteLength(json) > (wholeDataset ? 4 * 1024 * 1024 : 120 * 1024)) throw new SandboxCapacityError('脚本输出超出上限')
  return JSON.parse(json)
}
