// @vitest-environment node
import { spawnSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const scriptPath = fileURLToPath(new URL('../../../scripts/check-i18n.mjs', import.meta.url))
const locales = 'src/i18n/locales'
const editor = 'src/components/admin/group/CompositeRoutesEditor.vue'
const validation = 'src/components/admin/group/compositeRouteValidation.ts'
const groups = 'src/views/admin/GroupsView.vue'
const key = 'admin.groups.compositeRoutes.title'
const english = "export default { admin: { groups: { compositeRoutes: { title: 'Routes', models: 'No models | {count} model | {count} models' } } }, list: [`Value`, { text: \"{'{'}literal{'}'}\" }] }"
const chinese = "export default { admin: { groups: { compositeRoutes: { title: '路由', models: '已观测 {count} 个模型' } } }, list: ['值', { text: '文字' }] }"

function check(files: Record<string, string> = {}, baseline: object = {}) {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ac91-i18n-'))
  try {
    const baselinePath = path.join(tmpDir, 'baseline.json')
    fs.writeFileSync(baselinePath, JSON.stringify(baseline))
    const fixture = {
      [locales + '/en.ts']: english,
      [locales + '/zh.ts']: chinese,
      [locales + '/de.ts']: 'export default {}',
      [locales + '/fr.ts']: 'export default {}',
      [locales + '/ru.ts']: 'export default {}',
      [editor]: `<template>
        <!-- 中文注释 {{ t('admin.ignored') }} -->
        <button :title="$t('admin.groups.compositeRoutes.title')">{{ t('list.0') }}</button>
      </template>
      <script setup lang="ts">
        // 中文注释 t('admin.ignored')
        const label = t('admin.groups.compositeRoutes.title')
      </script>`,
      [validation]: "/* 中文注释 */ const sample = \"t('admin.ignored')\"",
      ...files
    }
    for (const [filename, contents] of Object.entries(fixture)) {
      const target = path.join(tmpDir, filename)
      fs.mkdirSync(path.dirname(target), { recursive: true })
      fs.writeFileSync(target, contents)
    }
    const result = spawnSync(process.execPath, [
      scriptPath, '--root', tmpDir, '--baseline', baselinePath, '--skip-vitest'
    ], { encoding: 'utf8' })
    if (result.error) throw result.error
    return { status: result.status, output: result.stdout + result.stderr }
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true })
  }
}

describe('check:i18n CLI', () => {
  it('accepts plural unions, escaped braces, arrays and comments, excluding tests and dynamic keys', () => {
    const result = check({
      'src/__tests__/ignored.ts': "t('admin.ignored')",
      'src/ignored.spec.ts': "const label = '中文'",
      'src/ignored.test.ts': "const label = '中文'",
      'src/dynamic.ts': "t('admin.' + variable)"
    })
    expect(result.status, result.output).toBe(0)
  })

  it.each([
    ['zh', chinese.replace("title: '路由',", ''), 'missingInZh: ' + key],
    ['en', english.replace("title: 'Routes',", ''), 'missingInEn: ' + key],
    ['zh', chinese.replace('{count}', '{total}'), 'placeholderMismatches: admin.groups.compositeRoutes.models'],
    ['en', english.replace("'Routes'", "''"), 'emptyValues: en:' + key],
    ['zh', chinese.replace("title: '路由'", "title: '路由', title: '重复'"), 'duplicate key ' + key],
    ['en', english.replace("'Routes'", 'unknownValue'), 'unsupported value at ' + key]
  ])('rejects %s locale drift %#', (locale, contents, diagnostic) => {
    const result = check({ [locales + '/' + locale + '.ts']: contents })
    expect(result.status).toBe(1)
    expect(result.output).toContain(diagnostic)
  })

  it.each(['en/index.ts', 'es.ts'])('rejects locale entry %s', extra => {
    const result = check({ [locales + '/' + extra]: '' })
    expect(result.status).toBe(1)
    expect(result.output).toContain('locale layout')
  })

  it.each([
    [editor, "<template><template #inner>OK</template><button :title=\"t('admin.groups.compositeRoutes.missingKey')\" /></template>"],
    [validation, "$t('admin.groups.compositeRoutes.missingKey')"]
  ])('finds missing static references in %s', (filename, contents) => {
    const result = check({ [filename]: contents })
    expect(result.status).toBe(1)
    expect(result.output).toContain('missingReferences: ' + filename + ':admin.groups.compositeRoutes.missingKey')
  })

  it.each([
    [editor, '<template><button>新增路由</button></template>'],
    [editor, '<script setup>const text = "中文"</script>'],
    [validation, 'const text = `prefix ${id} 中文`'],
    ['src/example.tsx', "const text = '新增'"]
  ])('rejects hardcoded Chinese in %s', (filename, contents) => {
    const result = check({ [filename]: contents })
    expect(result.status).toBe(1)
    expect(result.output).toContain('hardcodedChinese: ' + filename)
  })

  it('keeps the GroupsView route action outside its legacy allowance', () => {
    const result = check({
      [groups]: '<template><button data-testid="composite-routes-action">路由</button></template>'
    }, { hardcodedChinese: { [groups]: 1 } })
    expect(result.status).toBe(1)
    expect(result.output).toContain('composite route')
  })

  it('allows reductions and rejects added occurrences of the same historical issue', () => {
    const baseline = {
      missingReferences: { 'src/legacy.ts:common.legacy': 1 },
      hardcodedChinese: { 'src/legacy.ts': 1 },
      missingInZh: ['admin.old']
    }
    const legacy = "t('common.legacy', '旧文案')\n"
    expect(check({ 'src/legacy.ts': legacy }, baseline).status).toBe(0)
    const result = check({ 'src/legacy.ts': legacy.repeat(2) }, baseline)
    expect(result.status).toBe(1)
    expect(result.output).toContain('missingReferences: src/legacy.ts:common.legacy (2 > 1)')
    expect(result.output).toContain('hardcodedChinese: src/legacy.ts (2 > 1)')
  })

  it.each([
    { missingInZh: [key] },
    { missingReferences: { [editor + ':common.legacy']: 1 } },
    { hardcodedChinese: { [validation]: 1 } }
  ])('rejects protected entries even if unused: %j', baseline => {
    const result = check({}, baseline)
    expect(result.status).toBe(1)
    expect(result.output).toContain('baseline: protected T43 entry')
  })
})
