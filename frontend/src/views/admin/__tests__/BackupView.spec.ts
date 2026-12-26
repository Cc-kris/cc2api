import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import BackupView from '../BackupView.vue'
import type { StepUpController } from '@/composables/useStepUp'

const {
  showSuccess,
  showError,
  showWarning,
  getS3Config,
  updateS3Config,
  getImageStorageConfig,
  getSchedule,
  listBackups,
  getBackup,
  createBackup,
  getDownloadURL,
  deleteBackup,
  stepUpVerify,
} = vi.hoisted(() => ({
  showSuccess: vi.fn(),
  showError: vi.fn(),
  showWarning: vi.fn(),
  getS3Config: vi.fn(),
  updateS3Config: vi.fn(),
  getImageStorageConfig: vi.fn(),
  getSchedule: vi.fn(),
  listBackups: vi.fn(),
  getBackup: vi.fn(),
  createBackup: vi.fn(),
  getDownloadURL: vi.fn(),
  deleteBackup: vi.fn(),
  stepUpVerify: vi.fn(),
}))

vi.mock('@/api', () => ({
  adminAPI: {
    backup: {
      getS3Config,
      updateS3Config,
      testS3Connection: vi.fn(),
      getImageStorageConfig,
      updateImageStorageConfig: vi.fn(),
      testImageStorageConnection: vi.fn(),
      getSchedule,
      updateSchedule: vi.fn(),
      listBackups,
      getBackup,
      createBackup,
      getDownloadURL,
      restoreBackup: vi.fn(),
      deleteBackup,
    },
  },
  totpAPI: {
    stepUp: stepUpVerify,
    verifyStepUp: stepUpVerify,
  },
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({ showSuccess, showError, showWarning, showInfo: vi.fn() }),
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'zh-CN' } }),
}))

enableAutoUnmount(afterEach)

let capturedController: StepUpController | null = null

function mountBackupView() {
  capturedController = null
  return mount(BackupView, {
    global: {
      stubs: {
        TotpStepUpDialog: {
          props: ['controller'],
          setup(props: { controller: StepUpController }) {
            capturedController = props.controller
            return {}
          },
          template: '<div data-test="step-up-dialog" />',
        },
      },
    },
  })
}

describe('BackupView step-up & presigned download (V08-AC74, V08-AC104)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getS3Config.mockResolvedValue({
      endpoint: 'https://s3.example.com',
      region: 'auto',
      bucket: 'backups',
      access_key_id: 'AKIA123',
      secret_access_key: '',
      prefix: 'backups/',
      force_path_style: false,
    })
    getImageStorageConfig.mockResolvedValue({
      config: {
        enabled: false,
        reuse_backup_s3: true,
        bucket: '',
        prefix: 'images/',
        public_base_url: '',
        presign_expiry_hours: 12,
        max_download_bytes: 1048576,
        endpoint: '',
        region: 'auto',
        access_key_id: '',
        secret_access_key: '',
        force_path_style: false,
      },
      secret_configured: false,
    })
    getSchedule.mockResolvedValue({
      enabled: false,
      cron_expr: '0 2 * * *',
      retain_days: 14,
      retain_count: 10,
    })
    listBackups.mockResolvedValue({
      items: [
        {
          id: 'bk-1',
          status: 'completed',
          trigger_type: 'manual',
          size_bytes: 1024,
          created_at: '2026-12-07T00:00:00Z',
        },
      ],
    })
  })

  it('retries saveS3Config after TOTP verification and silently resets loading on cancel (V08-AC74)', async () => {
    const wrapper = mountBackupView()
    await flushPromises()
    expect(capturedController).not.toBeNull()

    // First attempt: STEP_UP_REQUIRED -> verify -> retry succeeds
    updateS3Config
      .mockRejectedValueOnce({ status: 403, code: 'STEP_UP_REQUIRED' })
      .mockResolvedValueOnce({ ok: true })

    const saveBtn = wrapper.findAll('button').find((b) => b.text().includes('common.save'))!
    await saveBtn.trigger('click')
    await flushPromises()

    expect(capturedController!.visible.value).toBe(true)
    expect(updateS3Config).toHaveBeenCalledTimes(1)

    capturedController!.onVerified()
    await flushPromises()

    expect(updateS3Config).toHaveBeenCalledTimes(2)
    expect(showSuccess).toHaveBeenCalledWith('admin.backup.s3.saved')
    expect(showError).not.toHaveBeenCalled()
    expect((saveBtn.element as HTMLButtonElement).disabled).toBe(false)

    // Second attempt: STEP_UP_REQUIRED -> cancel -> silent exit, no error/success toast, loading reset
    showSuccess.mockClear()
    showError.mockClear()
    updateS3Config.mockClear()
    updateS3Config.mockRejectedValueOnce({ status: 403, code: 'STEP_UP_REQUIRED' })

    await saveBtn.trigger('click')
    await flushPromises()
    expect(capturedController!.visible.value).toBe(true)

    capturedController!.onCancel()
    await flushPromises()

    expect(updateS3Config).toHaveBeenCalledTimes(1)
    expect(showSuccess).not.toHaveBeenCalled()
    expect(showError).not.toHaveBeenCalled()
    expect((saveBtn.element as HTMLButtonElement).disabled).toBe(false)
  })

  it('silently resets loading when createBackup step-up is cancelled (V08-AC104)', async () => {
    const wrapper = mountBackupView()
    await flushPromises()

    createBackup.mockRejectedValueOnce({ status: 403, code: 'STEP_UP_REQUIRED' })
    const createBtn = wrapper.findAll('button').find((b) =>
      b.text().includes('admin.backup.operations.createBackup')
    )!
    await createBtn.trigger('click')
    await flushPromises()

    expect(capturedController!.visible.value).toBe(true)
    capturedController!.onCancel()
    await flushPromises()

    expect(showError).not.toHaveBeenCalled()
    expect(showWarning).not.toHaveBeenCalled()
    expect((createBtn.element as HTMLButtonElement).disabled).toBe(false)
  })

  it('downloads presigned backup via same-page noopener anchor instead of window.open (V08-AC104)', async () => {
    const wrapper = mountBackupView()
    await flushPromises()

    const openSpy = vi.spyOn(window, 'open').mockImplementation(() => null)
    const clickSpy = vi.fn()
    const origCreateElement = document.createElement.bind(document)
    let createdAnchor: HTMLAnchorElement | null = null
    const createSpy = vi.spyOn(document, 'createElement').mockImplementation((tagName: string) => {
      const el = origCreateElement(tagName)
      if (tagName.toLowerCase() === 'a') {
        createdAnchor = el as HTMLAnchorElement
        createdAnchor.click = clickSpy
      }
      return el
    })

    getDownloadURL.mockResolvedValueOnce({ url: 'https://s3.example.com/backups/db.sql.gz?response-content-disposition=attachment' })
    const downloadBtn = wrapper.findAll('button').find((b) =>
      b.text().includes('admin.backup.actions.download')
    )!
    await downloadBtn.trigger('click')
    await flushPromises()

    expect(openSpy).not.toHaveBeenCalled()
    expect(createdAnchor).not.toBeNull()
    expect(createdAnchor!.href).toContain('https://s3.example.com/backups/db.sql.gz')
    expect(createdAnchor!.rel).toBe('noopener')
    expect(clickSpy).toHaveBeenCalledTimes(1)

    createSpy.mockRestore()
    openSpy.mockRestore()
  })

  it('cleans up polling timers on unmount and ignores late poll responses', async () => {
    vi.useFakeTimers()
    listBackups.mockResolvedValueOnce({
      items: [
        {
          id: 'bk-running',
          status: 'running',
          triggered_by: 'manual',
          size_bytes: 0,
          started_at: '2026-12-07T00:00:00Z',
        },
      ],
    })
    let resolvePoll: (v: unknown) => void = () => {}
    getBackup.mockReturnValueOnce(new Promise((r) => { resolvePoll = r }))

    const wrapper = mountBackupView()
    await flushPromises()

    await vi.advanceTimersByTimeAsync(2000)
    expect(getBackup).toHaveBeenCalledTimes(1)

    wrapper.unmount()

    // Late poll response resolves after unmount — must NOT toast or restart polling
    resolvePoll({
      id: 'bk-running',
      status: 'completed',
      triggered_by: 'manual',
      size_bytes: 1024,
      started_at: '2026-12-07T00:00:00Z',
    })
    await flushPromises()
    await vi.advanceTimersByTimeAsync(10000)

    expect(getBackup).toHaveBeenCalledTimes(1)
    expect(showSuccess).not.toHaveBeenCalled()
    vi.useRealTimers()
  })

  it('passes deleteArchived: true when deleting a monthly archive backup', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)
    listBackups.mockResolvedValueOnce({
      items: [
        {
          id: 'bk-archive-1',
          status: 'completed',
          triggered_by: 'scheduled',
          size_bytes: 2048,
          started_at: '2026-12-01T02:00:00Z',
          monthly_archive: { month: '2026-12', dates: ['2026-12-01'], retain_count: 12 },
        },
      ],
    })
    deleteBackup.mockResolvedValueOnce(undefined)

    const wrapper = mountBackupView()
    await flushPromises()
    expect(wrapper.find('[data-testid="backup-archive-badge"]').exists()).toBe(true)

    const delBtn = wrapper.findAll('button').find((b) => b.text() === 'common.delete')!
    await delBtn.trigger('click')
    await flushPromises()

    expect(deleteBackup).toHaveBeenCalledWith('bk-archive-1', { deleteArchived: true })
    confirmSpy.mockRestore()
  })
})
