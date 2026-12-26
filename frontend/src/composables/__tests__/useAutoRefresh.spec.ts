import { describe, it, expect, vi, beforeEach } from 'vitest'
import { defineComponent, h, nextTick } from 'vue'
import { mount } from '@vue/test-utils'
import { useAutoRefresh } from '@/composables/useAutoRefresh'

// useAutoRefresh 依赖 localStorage；每个用例注入独立 store。
function installLocalStorage(initial?: string) {
  const data = new Map<string, string>()
  if (initial !== undefined) data.set('k', initial)
  const storage = {
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => { data.set(key, value) },
    removeItem: (key: string) => { data.delete(key) },
  }
  vi.stubGlobal('localStorage', storage)
  return storage
}

function mountComposable(options: Parameters<typeof useAutoRefresh>[0]) {
  let exposed!: ReturnType<typeof useAutoRefresh>
  const Comp = defineComponent({
    setup() {
      exposed = useAutoRefresh(options)
      return () => h('div')
    },
  })
  return { wrapper: mount(Comp), api: () => exposed }
}

describe('useAutoRefresh saved preference (V09-AC139)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.unstubAllGlobals()
  })

  it('falls back to defaultEnabled when nothing was ever saved', () => {
    installLocalStorage()
    const { api } = mountComposable({
      storageKey: 'k',
      defaultInterval: 30,
      defaultEnabled: true,
      onRefresh: () => {},
    })
    expect(api().enabled.value).toBe(true)
  })

  it('restores a saved disabled preference over defaultEnabled', async () => {
    installLocalStorage(JSON.stringify({ enabled: false, interval_seconds: 60 }))
    const { api } = mountComposable({
      storageKey: 'k',
      intervals: [30, 60, 120] as const,
      defaultInterval: 30,
      defaultEnabled: true,
      onRefresh: () => {},
    })
    expect(api().enabled.value).toBe(false)
    expect(api().intervalSeconds.value).toBe(60)
  })

  it('restores a saved enabled preference', () => {
    installLocalStorage(JSON.stringify({ enabled: true, interval_seconds: 30 }))
    const { api } = mountComposable({
      storageKey: 'k',
      defaultInterval: 30,
      onRefresh: () => {},
    })
    expect(api().enabled.value).toBe(true)
  })

  it('setEnabled(enabled.value) keeps the saved state instead of forcing it on', () => {
    installLocalStorage(JSON.stringify({ enabled: false, interval_seconds: 30 }))
    const onRefresh = vi.fn()
    const { api } = mountComposable({
      storageKey: 'k',
      defaultInterval: 30,
      defaultEnabled: true,
      onRefresh,
    })

    // 挂载时调用方用 autoRefresh.setEnabled(autoRefresh.enabled.value)：
    // 保存过关闭的用户必须保持关闭。
    api().setEnabled(api().enabled.value)
    expect(api().enabled.value).toBe(false)

    vi.advanceTimersByTime(120_000)
    expect(onRefresh).not.toHaveBeenCalled()
  })

  it('default false keeps the historical opt-in behaviour', () => {
    installLocalStorage()
    const { api } = mountComposable({
      storageKey: 'k',
      defaultInterval: 30,
      onRefresh: () => {},
    })
    expect(api().enabled.value).toBe(false)
  })

  it('setEnabled(true) persists the choice', async () => {
    const storage = installLocalStorage()
    const { api } = mountComposable({
      storageKey: 'k',
      defaultInterval: 30,
      onRefresh: () => {},
    })
    api().setEnabled(true)
    await nextTick()
    expect(storage.getItem('k')).toBe(JSON.stringify({ enabled: true, interval_seconds: 30 }))
  })
})