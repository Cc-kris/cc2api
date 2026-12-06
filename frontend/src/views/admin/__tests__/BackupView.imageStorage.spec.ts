import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'

import BackupView from '../BackupView.vue'
import type { ImageStorageConfig } from '@/api/admin/backup'

// V07-AC10: 后台「图片存储」设置支持复用备份 S3 配置或独立配置。
// 只验证真实绑定与真实 i18n key，不发明行为。
const {
  showSuccess,
  showError,
  getS3Config,
  getImageStorageConfig,
  updateImageStorageConfig,
  testImageStorageConnection,
  getSchedule,
  listBackups,
} = vi.hoisted(() => ({
  showSuccess: vi.fn(),
  showError: vi.fn(),
  getS3Config: vi.fn(),
  getImageStorageConfig: vi.fn(),
  updateImageStorageConfig: vi.fn(),
  testImageStorageConnection: vi.fn(),
  getSchedule: vi.fn(),
  listBackups: vi.fn(),
}))

vi.mock('@/api', () => ({
  adminAPI: {
    backup: {
      getS3Config,
      updateS3Config: vi.fn(),
      testS3Connection: vi.fn(),
      getImageStorageConfig,
      updateImageStorageConfig,
      testImageStorageConnection,
      getSchedule,
      updateSchedule: vi.fn(),
      listBackups,
      getBackup: vi.fn(),
      createBackup: vi.fn(),
      getDownloadURL: vi.fn(),
      restoreBackup: vi.fn(),
      deleteBackup: vi.fn(),
    },
  },
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({ showSuccess, showError, showWarning: vi.fn(), showInfo: vi.fn() }),
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal()),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'zh-CN' } }),
}))

const BASE_CONFIG: ImageStorageConfig = {
  enabled: false,
  reuse_backup_s3: true,
  bucket: 'images-bucket',
  prefix: 'images/',
  public_base_url: 'https://cdn.example.com',
  presign_expiry_hours: 12,
  max_download_bytes: 1048576,
  endpoint: '',
  region: 'auto',
  access_key_id: '',
  secret_access_key: '',
  force_path_style: false,
}

function imageCard(wrapper: VueWrapper): VueWrapper {
  const card = wrapper.findAll('.card').find((c) => c.text().includes('admin.backup.imageStorage.title'))
  if (!card) throw new Error('image storage card not found')
  return card
}

function inputForLabel(labelWrapper: ReturnType<VueWrapper['find']>): HTMLInputElement | null {
  const el = labelWrapper.element as HTMLElement
  const own = el.querySelector('input')
  if (own) return own as HTMLInputElement
  return (el.parentElement?.querySelector('input') as HTMLInputElement | null) ?? null
}

function fieldInput(card: VueWrapper, labelKey: string): HTMLInputElement | null {
  const label = card.findAll('label').find((l) => l.text() === labelKey)
  return label ? inputForLabel(label) : null
}

function buttonByText(card: VueWrapper, text: string) {
  const button = card.findAll('button').find((b) => b.text() === text)
  if (!button) throw new Error(`button ${text} not found`)
  return button
}

async function mountView(imageConfig: ImageStorageConfig, secretConfigured: boolean) {
  getImageStorageConfig.mockResolvedValue({ config: imageConfig, secret_configured: secretConfigured })
  const wrapper = mount(BackupView)
  await flushPromises()
  return wrapper
}

describe('BackupView image storage', () => {
  beforeEach(() => {
    showSuccess.mockReset()
    showError.mockReset()
    getS3Config.mockReset().mockResolvedValue({
      endpoint: '',
      region: 'auto',
      bucket: 'backup-bucket',
      access_key_id: '',
      secret_access_key: '',
      prefix: 'backups/',
      force_path_style: false,
    })
    getImageStorageConfig.mockReset()
    updateImageStorageConfig.mockReset().mockImplementation(async (config) => config)
    testImageStorageConnection.mockReset().mockResolvedValue({ ok: true, message: 'ok' })
    getSchedule.mockReset().mockResolvedValue({
      enabled: false,
      cron_expr: '0 2 * * *',
      retain_days: 14,
      retain_count: 10,
    })
    listBackups.mockReset().mockResolvedValue({ items: [] })
  })

  it('hides independent S3 fields and shows bucket inherited placeholder when reusing backup S3', async () => {
    const wrapper = await mountView({ ...BASE_CONFIG, reuse_backup_s3: true }, false)
    const card = imageCard(wrapper)

    for (const key of [
      'admin.backup.s3.endpoint',
      'admin.backup.s3.region',
      'admin.backup.s3.accessKeyId',
      'admin.backup.s3.secretAccessKey',
      'admin.backup.s3.forcePathStyle',
    ]) {
      expect(fieldInput(card, key)).toBeNull()
    }

    const bucket = fieldInput(card, 'admin.backup.imageStorage.bucket')
    expect(bucket?.placeholder).toBe('admin.backup.imageStorage.bucketInherited')
  })

  it('shows independent S3 fields and clears the bucket placeholder after disabling reuse', async () => {
    const wrapper = await mountView({ ...BASE_CONFIG, reuse_backup_s3: true }, false)
    let card = imageCard(wrapper)

    expect(fieldInput(card, 'admin.backup.imageStorage.reuseBackupS3')?.checked).toBe(true)

    // 直接操作图片存储卡里的复用开关
    const reuseInput = card.findAll('label').find((l) => l.text() === 'admin.backup.imageStorage.reuseBackupS3')!.find('input')
    await reuseInput.setValue(false)
    await flushPromises()

    card = imageCard(wrapper)
    for (const key of [
      'admin.backup.s3.endpoint',
      'admin.backup.s3.region',
      'admin.backup.s3.accessKeyId',
      'admin.backup.s3.secretAccessKey',
      'admin.backup.s3.forcePathStyle',
    ]) {
      expect(fieldInput(card, key)).not.toBeNull()
    }
    expect(fieldInput(card, 'admin.backup.imageStorage.bucket')?.placeholder).toBe('')
  })

  it('shows the secret configured placeholder without echoing the stored secret', async () => {
    const wrapper = await mountView({ ...BASE_CONFIG, reuse_backup_s3: false }, true)
    const card = imageCard(wrapper)
    const secret = fieldInput(card, 'admin.backup.s3.secretAccessKey')

    expect(secret?.placeholder).toBe('admin.backup.s3.secretConfigured')
    expect(secret?.value).toBe('')
  })

  it('leaves the secret placeholder empty when no secret is configured', async () => {
    const wrapper = await mountView({ ...BASE_CONFIG, reuse_backup_s3: false }, false)
    const card = imageCard(wrapper)
    const secret = fieldInput(card, 'admin.backup.s3.secretAccessKey')

    expect(secret?.placeholder).toBe('')
    expect(secret?.value).toBe('')
  })

  it('saves the image storage form through updateImageStorageConfig', async () => {
    const wrapper = await mountView({ ...BASE_CONFIG, reuse_backup_s3: true }, false)
    const card = imageCard(wrapper)

    const enabled = card.findAll('label').find((l) => l.text() === 'admin.backup.imageStorage.enabled')!.find('input')
    await enabled.setValue(true)
    await card.find('input[placeholder="admin.backup.imageStorage.bucketInherited"]').setValue('custom-bucket')

    await buttonByText(card, 'common.save').trigger('click')
    await flushPromises()

    expect(updateImageStorageConfig).toHaveBeenCalledTimes(1)
    expect(updateImageStorageConfig).toHaveBeenCalledWith({
      ...BASE_CONFIG,
      enabled: true,
      reuse_backup_s3: true,
      bucket: 'custom-bucket',
      secret_access_key: '',
    })
    expect(showSuccess).toHaveBeenCalledWith('admin.backup.imageStorage.saved')
  })

  it('tests the image storage connection and reports success', async () => {
    const wrapper = await mountView({ ...BASE_CONFIG, reuse_backup_s3: true }, false)
    const card = imageCard(wrapper)

    await buttonByText(card, 'admin.backup.s3.testConnection').trigger('click')
    await flushPromises()

    expect(testImageStorageConnection).toHaveBeenCalledTimes(1)
    expect(showSuccess).toHaveBeenCalledWith('ok')
    expect(showError).not.toHaveBeenCalled()
  })

  it('tests the image storage connection and reports failure', async () => {
    testImageStorageConnection.mockResolvedValue({ ok: false, message: '' })
    const wrapper = await mountView({ ...BASE_CONFIG, reuse_backup_s3: true }, false)
    const card = imageCard(wrapper)

    await buttonByText(card, 'admin.backup.s3.testConnection').trigger('click')
    await flushPromises()

    expect(testImageStorageConnection).toHaveBeenCalledTimes(1)
    expect(showError).toHaveBeenCalledWith('admin.backup.s3.testFailed')
    expect(showSuccess).not.toHaveBeenCalled()
  })
})
