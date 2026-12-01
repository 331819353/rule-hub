// Only carry these two fields between views. Connection details and secrets stay in ConnectionForm.
export const databases = {
  postgresql: { label: 'PostgreSQL', port: '5432' }, mysql: { label: 'MySQL', port: '3306' },
  oracle: { label: 'Oracle', port: '1521' }, starrocks: { label: 'StarRocks', port: '9030' },
} as const
export type DatabaseConnector = keyof typeof databases
export type SourceDraft = { name: string; connectorType: DatabaseConnector | 'api' }

export function wantsSourceCreation(prompt: string) {
  return /(?:新建|创建|新增|添加|接入|配置)[^。！？\n]*?(?:数据源|数据库连接|API\s*连接)/i.test(prompt) || /数据源[^。！？\n]*?(?:新建|创建|新增|添加)/.test(prompt)
}

export function sourceDraftFromPrompt(prompt: string): SourceDraft {
  const types = ([...Object.keys(databases), 'api'] as SourceDraft['connectorType'][]).filter(type =>
    (type === 'postgresql' ? /postgres(?:ql)?/i : new RegExp(type,'i')).test(prompt))
  // Only lift an explicitly delimited display name, not the rest of the prompt or a connection string.
  const name = /(?:名为|名称为|叫做|名字叫|命名为|名称[：:])\s*[「“"]([\p{L}\p{N} _-]{1,100})[」”"]/u.exec(prompt)?.[1]?.trim() ?? ''
  return { name, connectorType: types.length === 1 ? types[0] : 'postgresql' }
}
