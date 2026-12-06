import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { mockRequests, scenario } from '../helpers/mock'
import { seed } from '../helpers/seed'
import { openAccountTest } from '../helpers/v07-ui'

const ZH = 'zh-CN' as const

test('V07-UI-27 账号测试弹窗：选中文本模型并跑通真实连接测试', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07tst', platform: 'openai' })

  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountTest(page, s.account.name)

  // The picker is filled by GET /admin/accounts/:id/models (live discovery), and
  // defaults to the first catalog entry when no Sonnet-looking model exists.
  const trigger = dialog.locator('button.select-trigger').first()
  await expect(trigger).not.toContainText('选择测试模型', { timeout: 30000 })
  await screenshot(page, testInfo, 'v07-ui-27-test-modal-ready')

  await dialog.getByRole('button', { name: '开始测试' }).click()
  await expect(dialog.getByText('测试完成！')).toBeVisible({ timeout: 30000 })
  await expect(dialog.getByText(/已连接到 API/)).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-27-test-complete')

  // The test drove a real upstream call through the page action.
  const calls = await mockRequests()
  expect(
    calls.some((r) => String(r.path || '').endsWith('/v1/chat/completions') || String(r.path || '').endsWith('/v1/responses')),
  ).toBe(true)
})

test('V07-UI-28 账号测试弹窗：选择图像模型后渲染生成的图片', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07imgt', platform: 'openai' })
  // The discovery order puts the image model first so the picker selects it,
  // which reveals the prompt field and routes the test to image generation.
  await scenario(s.upstreamKey, {
    models: ['gpt-image-1', 'gpt-6-astra'],
    images: 1,
    images_b64: true,
  })

  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountTest(page, s.account.name)

  const trigger = dialog.locator('button.select-trigger').first()
  await expect(trigger).not.toContainText('选择测试模型', { timeout: 30000 })
  // Image models expose the prompt textarea and prefill a default prompt.
  const prompt = dialog.locator('textarea').first()
  await expect(prompt).toBeVisible({ timeout: 30000 })
  await expect(prompt).not.toHaveValue('')
  await screenshot(page, testInfo, 'v07-ui-28-image-test-ready')

  await dialog.getByRole('button', { name: '开始测试' }).click()
  const image = dialog.locator('img[alt="test-image-1"]')
  await expect(image).toBeVisible({ timeout: 30000 })
  await expect(image).toHaveAttribute('src', /^data:image\/png;base64,/)
  await expect(dialog.getByText('测试完成！')).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-28-image-rendered')

  const calls = await mockRequests()
  expect(calls.some((r) => String(r.path || '').endsWith('/images/generations'))).toBe(true)
})
