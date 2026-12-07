export const databases = {
  postgresql: { label: 'PostgreSQL', port: '5432' }, mysql: { label: 'MySQL', port: '3306' },
  oracle: { label: 'Oracle', port: '1521' }, starrocks: { label: 'StarRocks', port: '9030' },
} as const
export type DatabaseConnector = keyof typeof databases
