import { collect, permitted, recordPath, type Resource } from './api'

/** 可单独对外提供服务的对象，与服务端 release_subjects.go 的类别对应。 */
export type SubjectKind = 'topic' | 'unit' | 'dataset'

/** 各类对象的名称、目录与管理路径。 */
export const subjectKinds: Array<{ id: SubjectKind; name: string; resource: string; note: string }> = [
  { id: 'dataset', name: '数据集', resource: 'datasets', note: '只提供数据' },
  { id: 'unit', name: '分析单元', resource: 'scenes', note: '提供数据、结论与图形卡片' },
  { id: 'topic', name: '分析主题', resource: 'topics', note: '组合多个单元，提供数据、结论与图形卡片' },
]

export function subjectName(kind: SubjectKind) {
  return subjectKinds.find(item => item.id === kind)!.name
}

/** 对象标识：主题直接使用编码，单元与数据集加前缀，因此同名编码互不冲突。 */
export function subjectKey(kind: SubjectKind, code: string) {
  return kind === 'topic' ? code : `${kind}:${code}`
}

/** 从对象标识取回类别与编码。 */
export function splitSubject(key: string): { kind: SubjectKind; code: string } {
  const at = key.indexOf(':')
  const kind = key.slice(0, at)
  return at > 0 && (kind === 'unit' || kind === 'dataset') ? { kind, code: key.slice(at + 1) } : { kind: 'topic', code: key }
}

/** 调用记录与授权列表中的对象说明，如「分析单元 sales」。 */
export function subjectText(key: string) {
  const { kind, code } = splitSubject(key)
  return `${subjectName(kind)} ${code}`
}

/** 目录中的一个对象，T 为发行版的类型。 */
export type Subject<T = unknown> = {
  kind: SubjectKind; key: string; code: string; name: string; description?: string; scope: string
  version?: number; apiCallable: boolean; publishable: boolean; releases: T[]
  /** 管理接口中该对象的路径，发行版与接口文档都在其下。 */
  path: string
  /** 该对象自身的页面。 */
  page: string
}

type DatasetEntry = {
  asset: { code: string; name: string; description?: string; revision: number; table: { tableId: string } }
  scope?: string; editable?: boolean; apiCallable?: boolean; releases?: unknown[]
}

/** 读取一类对象的目录。数据集目录含全部修订，只保留每个编码的最新修订。 */
export async function loadSubjects<T>(kind: SubjectKind, base: string, signal: AbortSignal, capabilities?: string[]): Promise<Subject<T>[]> {
  const { resource } = subjectKinds.find(item => item.id === kind)!
  const root = (scope?: string) => (scope ? recordPath(scope) : base) + '/' + resource
  if (kind === 'dataset') {
    const latest = new Map<string, DatasetEntry>()
    for (const entry of await collect<DatasetEntry>('/catalog/datasets', signal)) {
      const id = (entry.scope ?? '') + '/' + entry.asset.code
      if ((latest.get(id)?.asset.revision ?? 0) < entry.asset.revision) latest.set(id, entry)
    }
    return [...latest.values()].map(({ asset, scope, editable, apiCallable, releases }) => ({
      kind, key: subjectKey(kind, asset.code), code: asset.code, name: asset.name || asset.code, description: asset.description, scope: scope ?? '',
      version: asset.revision, apiCallable: !!apiCallable, publishable: !!editable, releases: (releases ?? []) as T[],
      path: root(scope) + '/' + encodeURIComponent(asset.code), page: root(scope) + '?id=' + encodeURIComponent(asset.table.tableId),
    }))
  }
  const items = await collect<Resource & { releases?: unknown[] }>('/catalog/' + resource, signal)
  return items.map(item => {
    const path = root(item.scope) + '/' + encodeURIComponent(item.code)
    return {
      kind, key: subjectKey(kind, item.code), code: item.code, name: item.name || item.code, description: item.description, scope: item.scope ?? '',
      version: item.currentVersion ?? undefined, apiCallable: !!item.apiCallable,
      publishable: permitted(item.capabilities ?? capabilities, kind === 'unit' ? 'scene.publish' : 'topic.publish'),
      releases: (item.releases ?? []) as T[], path, page: path,
    }
  })
}

/** 读取三类对象的目录。 */
export async function loadAllSubjects<T>(base: string, signal: AbortSignal, capabilities?: string[]) {
  return (await Promise.all(subjectKinds.map(({ id }) => loadSubjects<T>(id, base, signal, capabilities)))).flat()
}
