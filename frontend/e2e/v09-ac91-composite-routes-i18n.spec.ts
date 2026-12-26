import { expect, test, type Page } from '@playwright/test'

const local = new URL(process.env.E2E_BASE_URL || 'http://127.0.0.1:3000')
if (local.hostname !== '127.0.0.1' || local.protocol !== 'http:') throw new Error('Expected a loopback Vite server')
test.use({ baseURL: local.origin, serviceWorkers: 'block' })

const admin = {
  id: 43, username: 'fixture-admin', email: 'admin@example.test', role: 'admin',
  balance: 0, concurrency: 1, status: 'active'
}
const group = {
  id: 43, name: 'AC91', platform: 'composite', status: 'active', rate_multiplier: 1,
  subscription_type: 'standard', account_count: 1,
  created_at: '2026-12-16T00:00:00Z', updated_at: '2026-12-16T00:00:00Z'
}
const saved = {
  id: 1, group_id: 43, public_model: 'vision', match_type: 'exact', target_platform: 'openai',
  upstream_model: 'vision-v2', endpoint: 'images', priority: 7, enabled: true, notes: ''
}
const endpoints = ['any', 'messages', 'count_tokens', 'responses', 'chat_completions', 'embeddings', 'images', 'gemini']
const rawKey = /\b(?:admin|common|groups|errors|table|pagination|nav)\.[a-zA-Z0-9_.-]+/

async function mockGroups(page: Page, locale: 'zh' | 'en') {
  const external: string[] = []
  const consoleErrors: string[] = []
  const pageErrors: string[] = []
  const writes: string[] = []
  const routes = [saved]
  page.on('console', message => {
    if (message.type() === 'error') consoleErrors.push(message.text())
  })
  page.on('pageerror', error => pageErrors.push(error.message))
  await page.addInitScript(({ user, language }) => {
    localStorage.setItem('auth_token', 'synthetic-admin-token')
    localStorage.setItem('auth_user', JSON.stringify(user))
    localStorage.setItem('sub2api_locale', language)
    localStorage.setItem('admin_guide_43_admin_v4_interactive', 'true')
  }, { user: admin, language: locale })
  const base = '/api/v1/admin/groups/43/composite-routes'
  await page.context().route('**/*', async route => {
    const request = route.request()
    const { origin, pathname } = new URL(request.url())
    if (origin !== local.origin) {
      external.push(origin)
      return route.abort('blockedbyclient')
    }
    const reply = (data: unknown) => route.fulfill({ json: { code: 0, message: 'success', data } })
    if (pathname === '/setup/status') return reply({ needs_setup: false })
    if (!pathname.startsWith('/api/')) return route.continue()
    const method = request.method()
    if (pathname === base + '/preview' && method === 'POST') {
      const { model } = request.postDataJSON()
      if (model === 'unavailable') {
        // Business error in the API envelope keeps Chromium's HTTP console clean.
        const message = locale === 'zh' ? '预览服务暂不可用' : 'Preview service unavailable'
        return route.fulfill({ json: { code: 503, message, data: null } })
      }
      if (model === 'unknown') return reply({ matched: false, source: 'none', rule: null })
      const rule = routes.find(item => item.public_model === model) ?? null
      return reply({
        matched: true, source: rule ? 'route' : 'detector', rule,
        target_platform: 'openai', upstream_model: rule?.upstream_model ?? model
      })
    }
    if (method !== 'GET') writes.push(method + ' ' + pathname)
    if (pathname === base && method === 'POST') {
      const created = { ...request.postDataJSON(), id: 2, group_id: group.id }
      routes.push(created)
      return reply(created)
    }
    if (pathname === base + '/2' && method === 'PUT') {
      routes[1] = { ...routes[1], ...request.postDataJSON() }
      return reply(routes[1])
    }
    if (pathname === base + '/2' && method === 'DELETE') {
      routes.splice(1, 1)
      return reply({ id: 2, deleted: true })
    }
    if (method !== 'GET') return route.abort()
    switch (pathname) {
      case '/api/v1/auth/me': return reply(admin)
      case '/api/v1/settings/public': return reply({ site_name: 'AC91', custom_menu_items: [] })
      case '/api/v1/admin/groups': return reply({ items: [group], total: 1, page: 1, page_size: 20, pages: 1 })
      case '/api/v1/admin/groups/all': return reply([group])
      case '/api/v1/admin/groups/usage-summary':
      case '/api/v1/admin/groups/capacity-summary':
      case '/api/v1/announcements': return reply([])
      case base: return reply(routes)
      default: return reply({})
    }
  })
  return { external, consoleErrors, pageErrors, writes, base }
}

async function checkRendered(page: Page, locale: 'zh' | 'en') {
  const surfaces = page.locator('[role="dialog"]:visible, [role="alert"]:visible, [role="status"]:visible, [aria-live="polite"]:visible')
  const strings = await surfaces.evaluateAll(roots => roots.flatMap(root => {
    const nodes = [root, ...root.querySelectorAll('[aria-label], [title], [placeholder]')]
    const attrs = nodes.flatMap(node => ['aria-label', 'title', 'placeholder'].map(name => node.getAttribute(name)))
    return [(root as HTMLElement).innerText, ...attrs, ...Array.from(root.querySelectorAll('option'), option => option.text)]
  }))
  const rendered = strings.join('\n')
  expect(rendered).not.toMatch(rawKey)
  if (locale === 'en') expect(rendered).not.toMatch(/[一-鿿]/)
  else expect(rendered).toMatch(/[一-鿿]/)
}

for (const locale of ['zh', 'en'] as const) {
  test('AC91 composite routes in ' + locale, async ({ page }) => {
    const { external, consoleErrors, pageErrors, writes, base } = await mockGroups(page, locale)
    const zh = locale === 'zh'
    const action = page.getByTestId('composite-routes-action')
    const dialog = page.getByRole('dialog', { name: zh ? '聚合分组路由：AC91' : 'Composite routes: AC91' })
    const byId = (name: string) => dialog.getByTestId('composite-' + name)
    await page.goto('/admin/groups')
    await expect(action).toHaveAccessibleName(zh ? '路由' : 'Routes', { timeout: 15000 })
    await expect(action).toHaveAttribute('title', zh ? '路由' : 'Routes')
    await action.click()
    await expect(dialog.locator('[data-route-id="1"]')).toContainText('vision-v2')
    await expect(dialog).toContainText(zh ? '已保存路由' : 'Saved routes')
    await expect(byId('route-form')).toContainText(zh ? '添加路由' : 'Add route')
    const labels = zh
      ? ['任意端点', 'Messages', 'Count Tokens', 'Responses', 'Chat Completions', 'Embeddings', 'Images', 'Gemini 原生']
      : ['Any endpoint', 'Messages', 'Count tokens', 'Responses', 'Chat completions', 'Embeddings', 'Images', 'Gemini native']
    for (const name of ['route-endpoint', 'preview-endpoint']) {
      const options = byId(name).locator('option')
      await expect(options).toHaveText(labels)
      expect(await options.evaluateAll(nodes => nodes.map(node => node.getAttribute('value')))).toEqual(endpoints)
    }
    await checkRendered(page, locale)

    // Submit directly to reach Vue validation even with the native required attribute.
    await byId('route-form').dispatchEvent('submit')
    await expect(byId('route-error-public-model')).toHaveText(zh ? '请输入公开模型。' : 'Public model is required.')
    expect(writes).toEqual([])
    await checkRendered(page, locale)
    await byId('route-public-model').fill('new-model')
    await byId('route-endpoint').selectOption('chat_completions')
    await byId('route-save').click()
    const success = byId('routes-success')
    await expect(success).toHaveText(zh ? '聚合路由已创建' : 'Composite route created')
    await expect(dialog.locator('[data-route-id="2"]')).toContainText('new-model')
    await checkRendered(page, locale)
    await byId('route-edit-2').click()
    await expect(byId('route-form')).toContainText(zh ? '编辑路由' : 'Edit route')
    await expect(byId('route-public-model')).toHaveValue('new-model')
    await expect(byId('route-endpoint')).toHaveValue('chat_completions')
    await checkRendered(page, locale)
    await byId('route-public-model').fill('edited-model')
    await byId('route-save').click()
    await expect(success).toHaveText(zh ? '聚合路由已更新' : 'Composite route updated')
    await expect(dialog.locator('[data-route-id="2"]')).toContainText('edited-model')
    await checkRendered(page, locale)

    const confirm = page.getByRole('dialog', { name: zh ? '删除聚合路由' : 'Delete composite route' })
    await byId('route-delete-2').click()
    await expect(confirm).toContainText(zh ? '确定删除模型“edited-model”的路由吗？' : 'Delete the route for “edited-model”?')
    await checkRendered(page, locale)
    await confirm.getByRole('button', { name: zh ? '取消' : 'Cancel', exact: true }).click()
    await expect(confirm).toBeHidden()
    expect(writes).toEqual(['POST ' + base, 'PUT ' + base + '/2'])
    await byId('route-delete-2').click()
    await expect(confirm).toBeVisible()
    await checkRendered(page, locale)
    await confirm.getByRole('button', { name: zh ? '删除' : 'Delete', exact: true }).click()
    await expect(confirm).toBeHidden()
    await expect(success).toHaveText(zh ? '聚合路由已删除' : 'Composite route deleted')
    await expect(dialog.locator('[data-route-id="2"]')).toHaveCount(0)
    await checkRendered(page, locale)

    await byId('preview-endpoint').selectOption('images')
    for (const [model, source, detail] of [
      ['vision', zh ? '显式路由' : 'Explicit route', 'preview-rule'],
      ['detected', zh ? '平台识别' : 'Platform detection', 'preview-no-rule'],
      ['unknown', zh ? '未匹配' : 'No match', 'preview-unmatched']
    ]) {
      await byId('preview-model').fill(model)
      await byId('preview-run').click()
      await expect(byId(detail)).toBeVisible()
      await expect(byId('preview-result')).toHaveAttribute('data-matched', String(model !== 'unknown'))
      await expect(byId('preview-result').locator('.badge').nth(1)).toHaveText(source)
      await checkRendered(page, locale)
    }
    await byId('preview-model').fill('unavailable')
    await byId('preview-run').click()
    await expect(byId('routes-error')).toHaveText(zh ? '预览服务暂不可用' : 'Preview service unavailable')
    await checkRendered(page, locale)
    await byId('routes-close').click()
    await expect(dialog).toBeHidden()

    await page.getByRole('button', { name: zh ? '切换语言' : 'Change language' }).click()
    await page.getByRole('button', { name: zh ? 'English' : '中文', exact: true }).click()
    await expect(action).toHaveAccessibleName(zh ? 'Routes' : '路由')
    await action.click()
    await expect(page.getByTestId('composite-routes-editor')).toContainText(zh ? 'Saved routes' : '已保存路由')
    await expect(page.locator('[data-route-id="1"]')).toBeVisible()
    await checkRendered(page, zh ? 'en' : 'zh')
    expect(writes).toEqual(['POST ' + base, 'PUT ' + base + '/2', 'DELETE ' + base + '/2'])
    expect(consoleErrors).toEqual([])
    expect(pageErrors).toEqual([])
    expect(external).toEqual([])
  })
}
