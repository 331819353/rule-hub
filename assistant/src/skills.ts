import { existsSync, readFileSync, statSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

export const ALLOWED_SKILLS = ['rule-configuration', 'analysis-topic', 'recompute', 'arbitration'] as const
export type SkillName = (typeof ALLOWED_SKILLS)[number]

export type LoadedSkill = {
  name: SkillName
  description: string
  instructions: string
  path: string
}

export function isSkillName(value: unknown): value is SkillName {
  return typeof value === 'string' && (ALLOWED_SKILLS as readonly string[]).includes(value)
}

function isDirectory(path: string): boolean {
  try {
    return statSync(path).isDirectory()
  } catch {
    return false
  }
}

export function resolveSkillsDir(overrideDir?: string): string {
  const explicit = overrideDir?.trim() || process.env.RULEHUB_PI_SKILLS_DIR?.trim()
  if (explicit) {
    const resolved = resolve(explicit)
    if (!isDirectory(resolved)) {
      throw new Error(`Configured skills directory does not exist: ${resolved}`)
    }
    return resolved
  }

  const moduleDir = dirname(fileURLToPath(import.meta.url))
  const candidates = [
    resolve(moduleDir, '../../skills'),
    resolve(moduleDir, '../skills'),
    resolve(process.cwd(), 'skills'),
    resolve(process.cwd(), '../skills'),
  ]

  for (const candidate of candidates) {
    if (isDirectory(candidate) && existsSync(join(candidate, 'rule-configuration', 'SKILL.md'))) {
      return candidate
    }
  }
  for (const candidate of candidates) {
    if (isDirectory(candidate)) return candidate
  }

  throw new Error(`Unable to locate skills directory (searched: ${candidates.join(', ')})`)
}

export function parseSkillMarkdown(raw: string, expectedName: SkillName): Omit<LoadedSkill, 'path'> {
  const normalized = raw.replace(/^\uFEFF/, '').replace(/\r\n/g, '\n')
  let description = ''
  let body = normalized

  if (normalized.startsWith('---\n')) {
    const end = normalized.indexOf('\n---\n', 4)
    if (end !== -1) {
      const frontmatter = normalized.slice(4, end)
      body = normalized.slice(end + 5)
      let declaredName: string | undefined
      for (const line of frontmatter.split('\n')) {
        const match = /^([A-Za-z0-9_-]+)\s*:\s*(.*)$/.exec(line.trim())
        if (!match) continue
        const key = match[1]
        const value = match[2].trim().replace(/^['"]|['"]$/g, '')
        if (key === 'name') declaredName = value
        if (key === 'description') description = value
      }
      if (declaredName && declaredName !== expectedName) {
        throw new Error(`Skill frontmatter name "${declaredName}" does not match requested skill "${expectedName}"`)
      }
    }
  }

  const instructions = body.trim()
  if (!instructions) {
    throw new Error(`Skill "${expectedName}" SKILL.md has empty instructions`)
  }
  return { name: expectedName, description, instructions }
}

export function loadSkill(name: SkillName, overrideDir?: string): LoadedSkill {
  const skillsDir = resolveSkillsDir(overrideDir)
  const filePath = join(skillsDir, name, 'SKILL.md')
  if (!existsSync(filePath)) {
    throw new Error(`Skill file not found for "${name}": ${filePath}`)
  }
  const raw = readFileSync(filePath, 'utf8')
  const parsed = parseSkillMarkdown(raw, name)
  return { ...parsed, path: filePath }
}
