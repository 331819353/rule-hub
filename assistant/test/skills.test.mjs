import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { ALLOWED_SKILLS, isSkillName, loadSkill, parseSkillMarkdown, resolveSkillsDir } from '../dist/skills.js'

test('loads rule-configuration and analysis-topic skills from repo skills/', () => {
  assert.deepEqual([...ALLOWED_SKILLS], ['rule-configuration', 'analysis-topic', 'recompute', 'arbitration'])
  assert.equal(isSkillName('rule-configuration'), true)
  assert.equal(isSkillName('analysis-topic'), true)
  assert.equal(isSkillName('page-help'), false)
  assert.equal(isSkillName(null), false)

  const dir = resolveSkillsDir()
  assert.ok(dir.endsWith('/skills'))

  const ruleSkill = loadSkill('rule-configuration')
  assert.equal(ruleSkill.name, 'rule-configuration')
  assert.ok(ruleSkill.description.length > 0)
  assert.match(ruleSkill.instructions, /get_unit_context/)
  assert.match(ruleSkill.instructions, /query_dataset/)
  assert.match(ruleSkill.instructions, /process_dataset/)
  assert.match(ruleSkill.instructions, /ruleRef/)
  assert.match(ruleSkill.instructions, /submit_unit_conclusion/)
  assert.match(ruleSkill.instructions, /expectedSections/)
  assert.match(ruleSkill.instructions, /简体中文/)
  assert.match(ruleSkill.instructions, /安全白名单行内 HTML/)

  const topicSkill = loadSkill('analysis-topic')
  assert.equal(topicSkill.name, 'analysis-topic')
  assert.ok(topicSkill.description.length > 0)
  assert.match(topicSkill.instructions, /get_topic_context/)
  assert.match(topicSkill.instructions, /get_unit_conclusions/)
  assert.match(topicSkill.instructions, /submit_topic_conclusion/)
  assert.match(topicSkill.instructions, /defaultDesign/)
  assert.match(topicSkill.instructions, /expectedSections/)
  assert.match(topicSkill.instructions, /不是要输出的文本/)
  assert.doesNotMatch(topicSkill.instructions, /严禁擅作主张/)
  assert.match(ruleSkill.instructions, /不是要输出的文本/)
  assert.match(ruleSkill.instructions, /确定要展示的结构层级/)
  assert.match(topicSkill.instructions, /确定要展示的结构层级/)
  assert.match(topicSkill.instructions, /简体中文/)
  assert.match(topicSkill.instructions, /安全白名单行内 HTML/)

  const recomputeSkill = loadSkill('recompute')
  assert.equal(recomputeSkill.name, 'recompute')
  assert.ok(recomputeSkill.description.length > 0)
  assert.match(recomputeSkill.instructions, /get_recompute_context/)
  assert.match(recomputeSkill.instructions, /run_sql/)
  assert.match(recomputeSkill.instructions, /submit_recomputation/)
  assert.match(recomputeSkill.instructions, /record_recomputation/)
  const arbitrationSkill = loadSkill('arbitration')
  assert.equal(arbitrationSkill.name, 'arbitration')
  assert.match(arbitrationSkill.instructions, /get_arbitration_context/)
  assert.match(arbitrationSkill.instructions, /submit_verdicts/)
  assert.match(recomputeSkill.instructions, /不接受手写数字/)
})

test('parseSkillMarkdown handles frontmatter, BOM, CRLF, and mismatches', () => {
  const parsed = parseSkillMarkdown('\uFEFF---\r\nname: rule-configuration\r\ndescription: "Unit skill"\r\n---\r\n# Body\r\nHello', 'rule-configuration')
  assert.equal(parsed.name, 'rule-configuration')
  assert.equal(parsed.description, 'Unit skill')
  assert.equal(parsed.instructions, '# Body\nHello')

  assert.throws(
    () => parseSkillMarkdown('---\nname: other-skill\n---\nBody', 'rule-configuration'),
    /does not match/,
  )
  assert.throws(
    () => parseSkillMarkdown('---\nname: rule-configuration\n---\n   \n', 'rule-configuration'),
    /empty instructions/,
  )
})

test('resolveSkillsDir and loadSkill fail clearly on missing directory or skill file', () => {
  assert.throws(() => resolveSkillsDir('/nonexistent/rulehub/skills'), /does not exist/)
  const emptyDir = mkdtempSync(join(tmpdir(), 'rulehub-empty-skills-'))
  try {
    assert.throws(() => loadSkill('rule-configuration', emptyDir), /Skill file not found/)
  } finally {
    rmSync(emptyDir, { recursive: true, force: true })
  }
})
