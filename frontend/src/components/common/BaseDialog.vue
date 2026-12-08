<template>
  <Teleport to="body">
    <Transition name="modal">
      <div
        v-if="show"
        class="modal-overlay"
        :style="zIndexStyle"
        :aria-labelledby="dialogId"
        role="dialog"
        aria-modal="true"
        @click.self="handleClose"
      >
        <!-- Modal panel -->
        <div ref="dialogRef" :class="['modal-content', widthClasses]" @click.stop>
          <!-- Header -->
          <div class="modal-header">
            <h3 :id="dialogId" class="modal-title">
              {{ title }}
            </h3>
            <button
              @click="emit('close')"
              class="-mr-2 rounded-xl p-2 text-gray-400 transition-colors hover:bg-gray-100 hover:text-gray-600 dark:text-dark-500 dark:hover:bg-dark-700 dark:hover:text-dark-300"
              aria-label="Close modal"
            >
              <Icon name="x" size="md" />
            </button>
          </div>

          <!-- Body -->
          <div ref="modalBodyRef" class="modal-body">
            <slot></slot>
          </div>

          <!-- Footer -->
          <div v-if="$slots.footer" class="modal-footer">
            <slot name="footer"></slot>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script lang="ts">
// 模块级共享状态必须放在 <script setup> 之外。写在 <script setup> 里的
// 顶层变量是"每个实例一份"：多个对话框会各持一个栈，栈顶判断和标题 ID
// 计数都会失效。
let dialogIdCounter = 0

function nextDialogTitleId(): string {
  return `modal-title-${++dialogIdCounter}`
}

// 打开的对话框栈（按打开顺序）。只有栈顶实例处理 Tab 与 Escape。
const openDialogStack: symbol[] = []

// 嵌套对话框共享 body 滚动锁：任一对话框打开就锁定，最后一个关闭才解锁。
let bodyScrollLockCount = 0

function lockBodyScroll(): void {
  bodyScrollLockCount += 1
  if (bodyScrollLockCount === 1) document.body.classList.add('modal-open')
}

function unlockBodyScroll(): void {
  bodyScrollLockCount = Math.max(0, bodyScrollLockCount - 1)
  if (bodyScrollLockCount === 0) document.body.classList.remove('modal-open')
}
</script>

<script setup lang="ts">
import { computed, watch, onMounted, onUnmounted, ref, nextTick } from 'vue'
import Icon from '@/components/icons/Icon.vue'

const dialogId = nextDialogTitleId()
// 每个实例独立的身份，用于在共享栈里标识自己。
const dialogInstance = Symbol('dialog')

// 焦点管理
const dialogRef = ref<HTMLElement | null>(null)
const modalBodyRef = ref<HTMLElement | null>(null)
let previousActiveElement: HTMLElement | null = null
let scrollLocked = false
let stackRegistered = false

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(', ')

// display:none 不会被继承，getComputedStyle(child) 仍返回子元素自己的
// display；必须沿祖先链逐级检查，才能排除 v-show 隐藏的整个区块。
function isHiddenWithin(root: HTMLElement, el: HTMLElement): boolean {
  let node: HTMLElement | null = el
  while (node) {
    const style = getComputedStyle(node)
    if (style.display === 'none' || style.visibility === 'hidden') return true
    if (node === root) break
    node = node.parentElement
  }
  return false
}

// 与浏览器一致：一个 name 组有选中项时，Tab 只进入选中项；整组都未选中
// 时，该组的 radio 仍然是 Tab 站。
function isTabbableRadio(root: HTMLElement, el: HTMLElement): boolean {
  const input = el as HTMLInputElement
  if (input.tagName !== 'INPUT' || input.type !== 'radio') return true
  if (input.checked || !input.name) return true
  const group = root.querySelectorAll<HTMLInputElement>('input[type="radio"]')
  return !Array.from(group).some((radio) => radio.name === input.name && radio.checked)
}

function isDisabled(el: HTMLElement): boolean {
  if ((el as HTMLButtonElement).disabled === true) return true
  return el.matches(':disabled')
}

// 正 tabindex 在原生的 Tab 序里排在最前（按数值升序），0 / 缺省按文档顺序。
function inTabOrder(nodes: HTMLElement[]): HTMLElement[] {
  if (!nodes.some((node) => node.tabIndex > 0)) return nodes
  const positive = nodes.filter((node) => node.tabIndex > 0).sort((a, b) => a.tabIndex - b.tabIndex)
  const rest = nodes.filter((node) => node.tabIndex <= 0)
  return [...positive, ...rest]
}

function tabbableIn(root: HTMLElement): HTMLElement[] {
  const candidates = Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR))
  const visible = candidates.filter((el) => {
    if (isDisabled(el)) return false
    if (isHiddenWithin(root, el)) return false
    return isTabbableRadio(root, el)
  })
  return inTabOrder(visible)
}

type DialogWidth = 'narrow' | 'normal' | 'wide' | 'extra-wide' | 'full'

interface Props {
  show: boolean
  title: string
  width?: DialogWidth
  closeOnEscape?: boolean
  closeOnClickOutside?: boolean
  zIndex?: number
}

interface Emits {
  (e: 'close'): void
}

const props = withDefaults(defineProps<Props>(), {
  width: 'normal',
  closeOnEscape: true,
  closeOnClickOutside: false,
  zIndex: 50
})

const emit = defineEmits<Emits>()

// Custom z-index style (overrides the default z-50 from CSS)
const zIndexStyle = computed(() => {
  return props.zIndex !== 50 ? { zIndex: props.zIndex } : undefined
})

const widthClasses = computed(() => {
  // Width guidance: narrow=confirm/short prompts, normal=standard forms,
  // wide=multi-section forms or rich content, extra-wide=analytics/tables,
  // full=full-screen or very dense layouts.
  const widths: Record<DialogWidth, string> = {
    narrow: 'max-w-md',
    normal: 'max-w-lg',
    wide: 'w-full sm:max-w-2xl md:max-w-3xl lg:max-w-4xl',
    'extra-wide': 'w-full sm:max-w-3xl md:max-w-4xl lg:max-w-5xl xl:max-w-6xl',
    full: 'w-[96vw] max-w-none'
  }
  return widths[props.width]
})

const handleClose = () => {
  if (props.closeOnClickOutside) {
    emit('close')
  }
}

const handleEscape = (event: KeyboardEvent) => {
  if (!props.show || props.closeOnEscape !== true || event.key !== 'Escape') return
  // 嵌套对话框只关闭栈顶，避免一次 Escape 关掉整叠对话框。
  if (openDialogStack[openDialogStack.length - 1] !== dialogInstance) return
  emit('close')
}

// 保持键盘焦点留在对话框内。没有这段逻辑时，Tab 会在最后一个控件后
// 跳到背景页面，违反 aria-modal 的语义，键盘用户会丢失上下文。
const handleTab = (event: KeyboardEvent) => {
  if (!props.show || event.key !== 'Tab') return
  const root = dialogRef.value
  if (!root) return
  // 只有最上层对话框处理 Tab；嵌套对话框（如确认框）各自独立工作。
  if (openDialogStack[openDialogStack.length - 1] !== dialogInstance) return
  const active = document.activeElement as HTMLElement | null
  const focusInside = !!active && active !== document.body && root.contains(active)
  const nodes = tabbableIn(root)
  if (!nodes.length) return
  const first = nodes[0]
  const last = nodes[nodes.length - 1]
  // 焦点在对话框外（含步骤切换后落到 body）时，下一次 Tab 直接收回到边界控件。
  if (!focusInside) {
    event.preventDefault()
    ;(event.shiftKey ? last : first).focus()
    return
  }
  if (event.shiftKey) {
    if (active === first) {
      event.preventDefault()
      last.focus()
    }
  } else if (active === last) {
    event.preventDefault()
    first.focus()
  }
}

function enterDialog(): void {
  // 保存触发焦点（可能是 body，表示对话框由程序打开）。
  previousActiveElement = document.activeElement instanceof HTMLElement ? document.activeElement : null
  if (!scrollLocked) {
    lockBodyScroll()
    scrollLocked = true
  }
  if (!stackRegistered) {
    openDialogStack.push(dialogInstance)
    stackRegistered = true
  }

  // 等待 DOM 更新后把焦点放进对话框。
  void nextTick(() => {
    if (!props.show) return
    if (modalBodyRef.value) {
      modalBodyRef.value.scrollTop = 0
    }
    // 同一 tick 内又打开了更上层对话框时，把首焦点留给它。
    if (openDialogStack[openDialogStack.length - 1] !== dialogInstance) return
    const root = dialogRef.value
    if (root) tabbableIn(root)[0]?.focus()
  })
}

function leaveDialog(): void {
  // 关闭前先判断自己是否栈顶：关闭被覆盖的下层对话框时不应抢走焦点。
  const wasTopmost = openDialogStack[openDialogStack.length - 1] === dialogInstance
  if (scrollLocked) {
    unlockBodyScroll()
    scrollLocked = false
  }
  const stackIndex = openDialogStack.indexOf(dialogInstance)
  if (stackIndex >= 0) openDialogStack.splice(stackIndex, 1)
  stackRegistered = false

  const restoreTarget = previousActiveElement
  previousActiveElement = null
  // 触发元素可能已经不在文档里（列表刷新、步骤切换）。对脱离文档的节点
  // 调 focus() 只会把焦点丢到 body，因此先检查 isConnected。
  if (wasTopmost && restoreTarget && restoreTarget !== document.body && restoreTarget.isConnected) {
    restoreTarget.focus()
  }
}

// 打开时锁定滚动/登记栈并聚焦，关闭时反向恢复。
watch(
  () => props.show,
  (isOpen) => {
    if (isOpen) enterDialog()
    else leaveDialog()
  },
  { immediate: true }
)

onMounted(() => {
  document.addEventListener('keydown', handleEscape)
  document.addEventListener('keydown', handleTab)
})

onUnmounted(() => {
  document.removeEventListener('keydown', handleEscape)
  document.removeEventListener('keydown', handleTab)
  if (scrollLocked) {
    unlockBodyScroll()
    scrollLocked = false
  }
  const stackIndex = openDialogStack.indexOf(dialogInstance)
  if (stackIndex >= 0) openDialogStack.splice(stackIndex, 1)
  stackRegistered = false
})
</script>
