import { expect, test } from '@playwright/test'
import { readFile } from 'node:fs/promises'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { gatewayOpenAITry, openaiChatBody } from '../helpers/api'
import { scenario } from '../helpers/mock'
import { scalar, sql } from '../helpers/db'
import { seed } from '../helpers/seed'
import { chooseFromListbox, rowByText } from '../helpers/v07-ui'

const ZH = 'zh-CN' as const

test('V07-UI-17 用量页面：原生压缩徽标与请求类别筛选', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07cmp', platform: 'openai' })
  await scenario(s.upstreamKey, { stream: false })
  for (let i = 0; i < 2; i++) {
    const r = await gatewayOpenAITry({
      path: '/v1/chat/completions',
      apiKey: s.key.key,
      body: openaiChatBody('gpt-5.4'),
    })
    expect(r.status, r.text).toBe(200)
  }
  await expect
    .poll(() => Number(scalar(`select count(*) from usage_logs where api_key_id=${s.key.id}`)), { timeout: 20000 })
    .toBe(2)
  // Fixture: mark the newest row as a native compaction v2 request. The flag is
  // captured by the Responses ingress; rendering and filtering are what this
  // page test verifies.
  sql(`update usage_logs set native_compaction_v2=true where id=(select max(id) from usage_logs where api_key_id=${s.key.id})`)

  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/usage')
  await expect(page.locator('[data-test="usage-content-ready"]')).toBeVisible()

  const filter = page.getByText('请求类别', { exact: true }).locator('..').locator('button.select-trigger')
  await chooseFromListbox(page, filter, '仅原生压缩')
  // The admin table shows every user's requests and this database persists across
  // the desktop and mobile projects, so another project's seeded row can carry the
  // same flag. Scope the badge to this key's row instead of counting globally.
  const row = rowByText(page, s.key.name)
  const badge = row.getByTestId('native-compaction-badge')
  await expect(badge).toHaveCount(1)
  await expect(badge).toContainText('压缩')
  await screenshot(page, testInfo, 'v07-ui-17-compaction-only')

  await chooseFromListbox(page, filter, '全部请求')
  await expect(badge).toHaveCount(1)
  // This key has two requests, so two rows match the key name; assert the badge row itself.
  await expect(row.filter({ has: page.getByTestId('native-compaction-badge') })).toBeVisible()
})

test('V07-UI-18 密钥弹窗：使用真实 API Key 拉取并下载 Codex 模型目录', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07cat',
    platform: 'openai',
    group: {
      models_list_config: { enabled: true, models: ['gpt-6-astra', 'gpt-5.5'] },
    },
  })
  await login(page, s.email, s.password, ZH)
  await navigate(page, '/keys')

  const row = rowByText(page, s.key.name).first()
  await row.scrollIntoViewIfNeeded()
  await row.getByRole('button', { name: '使用密钥' }).click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()

  const catalog = dialog.getByTestId('codex-model-catalog')
  await catalog.scrollIntoViewIfNeeded()
  await expect(catalog).toBeVisible()
  const fetch = catalog.getByTestId('codex-model-catalog-fetch')
  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) => r.request().method() === 'GET' && new URL(r.url()).pathname.endsWith('/v1/models'),
    ),
    fetch.click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(catalog).toContainText('已获取 2 个模型')
  await screenshot(page, testInfo, 'v07-ui-18-codex-catalog-ready')

  const downloaded = page.waitForEvent('download')
  await catalog.getByRole('button', { name: '下载目录' }).click()
  const file = await (await downloaded).path()
  expect(file).not.toBeNull()
  const manifest = JSON.parse(await readFile(file!, 'utf8'))
  expect(manifest.models.map((m: any) => m.slug ?? m.id)).toEqual(['gpt-6-astra', 'gpt-5.5'])
})
