import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountTestModal from '../AccountTestModal.vue'

const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getAvailableModels
    }
  }
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const messages: Record<string, string> = {
    'admin.accounts.imagePromptDefault': 'Generate a cute orange cat astronaut sticker on a clean pastel background.'
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.accounts.imageReceived' && params?.count) {
          return `received-${params.count}`
        }
        return (messages[key] || key) + (params?.mode ? `:${params.mode}` : '')
      }
    })
  }
})

function createStreamResponse(lines: string[]) {
  const encoder = new TextEncoder()
  const chunks = lines.map((line) => encoder.encode(line))
  let index = 0

  return {
    ok: true,
    body: {
      getReader: () => ({
        read: vi.fn().mockImplementation(async () => {
          if (index < chunks.length) {
            return { done: false, value: chunks[index++] }
          }
          return { done: true, value: undefined }
        })
      })
    }
  } as Response
}

function mountModal(platform = 'gemini') {
  return mount(AccountTestModal, {
    props: {
      show: false,
      account: {
        id: 42,
        name: 'Gemini Image Test',
        platform,
        type: 'apikey',
        status: 'active'
      }
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: { template: '<div class="select-stub"></div>' },
        TextArea: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
        },
        Icon: true
      }
    }
  })
}

describe('AccountTestModal', () => {
  beforeEach(() => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-2.0-flash', display_name: 'Gemini 2.0 Flash' },
      { id: 'gemini-2.5-flash-image', display_name: 'Gemini 2.5 Flash Image' },
      { id: 'gemini-3.1-flash-image', display_name: 'Gemini 3.1 Flash Image' }
    ])
    copyToClipboard.mockReset()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: vi.fn((key: string) => (key === 'auth_token' ? 'test-token' : null)),
        setItem: vi.fn(),
        removeItem: vi.fn(),
        clear: vi.fn()
      },
      configurable: true
    })
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gemini-2.5-flash-image"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('gemini 图片模型测试会携带提示词并渲染图片预览', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a tiny orange cat astronaut')

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gemini-3.1-flash-image',
      prompt: 'draw a tiny orange cat astronaut'
    })

    const preview = wrapper.find('img[alt="test-image-1"]')
    expect(preview.exists()).toBe(true)
    expect(preview.attributes('src')).toBe('data:image/png;base64,QUJD')
    wrapper.unmount()
  })

  it.each(['text', 'image', 'video', 'search'])('describes the selected Grok %s request without claiming it sent a fixed prompt', async (mode) => {
    const fetchMock = vi.mocked(fetch)
    fetchMock.mockResolvedValueOnce(createStreamResponse([
      'data: {"type":"test_start"}\n',
      'data: {"type":"test_complete","success":true}\n'
    ]))
    const wrapper = mountModal('grok')
    await wrapper.setProps({ show: true })
    await wrapper.get('select[name=mode]').setValue(mode)
    const namespace = 'admin.accounts.accountTestMedia'
    const modeLabel = `${namespace}.modes.${mode}`
    expect(wrapper.text()).toContain(`${namespace}.modeSummary:${modeLabel}`)
    expect(wrapper.text()).not.toContain('admin.accounts.testPrompt')

    await wrapper.get('textarea').setValue('custom fixture prompt')
    await wrapper.findAll('button').find(button => button.text().includes('admin.accounts.startTest'))!.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain(`${namespace}.sendingModeRequest:${modeLabel}`)
    expect(wrapper.text()).not.toContain('admin.accounts.sendingTestMessage')
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toMatchObject({ mode, prompt: 'custom fixture prompt' })
    wrapper.unmount()
  })

  it('renders every bounded Grok image event and still drops unbounded or non-raster ones', async () => {
    const fetchMock = vi.mocked(fetch)
    fetchMock.mockResolvedValueOnce(createStreamResponse([
      'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
      'data: {"type":"image","image_url":"https://fixture.invalid/unsafe.png","mime_type":"image/png"}\n',
      'data: {"type":"image","image_url":"data:image/svg+xml;base64,QUJD","mime_type":"image/svg+xml"}\n',
      'data: {"type":"image","image_url":"data:image/jpeg;base64,REVG","mime_type":"image/jpeg"}\n',
      'data: {"type":"test_complete","success":true}\n',
    ]))
    const wrapper = mountModal('grok')
    await wrapper.setProps({ show: true })
    await wrapper.get('select[name=mode]').setValue('image')
    await wrapper.findAll('button').find(button => button.text().includes('admin.accounts.startTest'))!.trigger('click')
    await flushPromises()

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toMatchObject({ mode: 'image' })
    const previews = wrapper.findAll('img[alt^="test-image-"]')
    expect(previews.map((img) => img.attributes('src'))).toEqual([
      'data:image/png;base64,QUJD',
      'data:image/jpeg;base64,REVG',
    ])
    expect(wrapper.text()).toContain('received-1')
    expect(wrapper.text()).toContain('received-2')
    wrapper.unmount()
  })

  it('sends Grok video mode with the selected first frame and removes the preview on mode changes', async () => {
    const fetchMock = vi.mocked(fetch)
    fetchMock.mockResolvedValueOnce(createStreamResponse([
      'data: {"type":"video","video_url":"https://fixture.invalid/unsafe.mp4","mime_type":"video/mp4"}\n',
      'data: {"type":"video","video_url":"data:video/mp4;base64,QUJD","mime_type":"video/mp4"}\n',
      'data: {"type":"test_complete","success":true}\n',
    ]))
    const wrapper = mountModal('grok')
    await wrapper.setProps({ show: true })
    const mode = wrapper.get('select[name=mode]')
    expect(wrapper.get('label[for="' + mode.attributes('id') + '"]').exists()).toBe(true)
    await mode.setValue('video')
    const png = 'iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR4nGMw7liFFTEMLQkAwgZZQeqvPaYAAAAASUVORK5CYII='
    const file = new File([Uint8Array.from(atob(png), byte => byte.charCodeAt(0))], 'first-frame.png', { type: 'image/png' })
    const picker = wrapper.get('input[type=file]')
    Object.defineProperty(picker.element, 'files', { configurable: true, value: [file] })
    await picker.trigger('change')
    await expect.poll(() => wrapper.find('img').exists()).toBe(true)
    await wrapper.get('input[name=model_id]').setValue('  grok-imagine-video  ')
    await wrapper.get('textarea').setValue(' animate this ')
    await wrapper.findAll('button').find(button => button.text().includes('admin.accounts.startTest'))!.trigger('click')
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      mode: 'video', model_id: 'grok-imagine-video', prompt: 'animate this', image_data_url: `data:image/png;base64,${png}`,
    })
    expect(wrapper.get('video').attributes('src')).toBe('data:video/mp4;base64,QUJD')
    expect(wrapper.get('video').attributes()).toHaveProperty('controls')
    expect(wrapper.find('input[type=url]').exists()).toBe(false)
    await mode.setValue('search')
    expect(wrapper.find('video').exists()).toBe(false)
    expect(wrapper.find('input[name=model_id], input[type=file]').exists()).toBe(false)
    expect(wrapper.get<HTMLTextAreaElement>('textarea').element.value).toBe('')
    fetchMock.mockResolvedValueOnce(createStreamResponse(['data: {"type":"test_complete","success":true}']))
    await wrapper.findAll('button').find(button => button.text().includes('admin.accounts.startTest'))!.trigger('click')
    await flushPromises()
    expect(JSON.parse(String(fetchMock.mock.calls[1][1]?.body))).toEqual({ mode: 'search', prompt: '' })
    wrapper.unmount()
  })

  it('aborts a replaced account stream and ignores its late preview', async () => {
    const fetchMock = vi.mocked(fetch)
    let resolve!: (value: Response) => void
    fetchMock.mockReturnValueOnce(new Promise<Response>(done => { resolve = done }))
    const wrapper = mountModal('grok')
    await wrapper.setProps({ show: true })
    await wrapper.get('select').setValue('video')
    await wrapper.findAll('button').find(button => button.text().includes('admin.accounts.startTest'))!.trigger('click')
    expect(wrapper.get<HTMLSelectElement>('select').element.disabled).toBe(true)
    await wrapper.setProps({ account: { ...wrapper.props('account')!, id: 43 } })
    expect(fetchMock.mock.calls[0][1]?.signal?.aborted).toBe(true)
    resolve(createStreamResponse(['data: {"type":"video","video_url":"data:video/mp4;base64,QUJD","mime_type":"video/mp4"}\n']))
    await flushPromises()
    expect(wrapper.find('video').exists()).toBe(false)
    expect(wrapper.get<HTMLSelectElement>('select').element.value).toBe('text')
    expect(wrapper.get<HTMLSelectElement>('select').element.disabled).toBe(false)
    wrapper.unmount()
  })

  it('AC134: renders Antigravity mapped models with display_name and falls back to model id when blank', async () => {
    getAvailableModels.mockResolvedValueOnce([
      { id: 'claude-sonnet-4-6', display_name: 'Claude Sonnet 4.6 (Mapped)' },
      { id: 'gemini-3-flash', display_name: '   ' }
    ])
    const wrapper = mount(AccountTestModal, {
      props: {
        show: false,
        account: {
          id: 99,
          name: 'Antigravity Account',
          platform: 'antigravity',
          type: 'oauth',
          status: 'active'
        }
      } as any,
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          Select: {
            props: ['options', 'modelValue', 'valueKey', 'labelKey'],
            template: `
              <div data-testid="model-select">
                <div v-for="opt in options" :key="opt[valueKey]" :data-model-id="opt[valueKey]">
                  {{ opt[labelKey] }}
                </div>
              </div>
            `
          },
          TextArea: true,
          Icon: true
        }
      }
    })

    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(wrapper.get('[data-model-id="claude-sonnet-4-6"]').text()).toBe('Claude Sonnet 4.6 (Mapped)')
    expect(wrapper.get('[data-model-id="gemini-3-flash"]').text()).toBe('gemini-3-flash')
    wrapper.unmount()
  })
})
