/**
 * Centralized platform color definitions.
 *
 * All components that need platform-specific styling should import from here
 * instead of defining their own color mappings. Platforms without a dedicated
 * palette use neutral colors rather than the primary brand color.
 */

import { platformLabel as catalogPlatformLabel } from '@/constants/platformCatalog'

export type Platform = 'anthropic' | 'openai' | 'antigravity' | 'gemini' | 'grok' | 'seedace' | 'ollama' | 'kimi' | 'zhipu' | 'deepseek' | 'minimax' | 'command_code' | 'cline' | 'typesafe' | 'opencode_go' | 'composite'

// ── Badge (bg + text + border, for inline badges with border) ───────
const BADGE: Record<Platform, string> = {
  anthropic: 'bg-orange-500/10 text-orange-600 border-orange-500/30 dark:text-orange-400',
  openai: 'bg-green-500/10 text-green-600 border-green-500/30 dark:text-green-400',
  antigravity: 'bg-purple-500/10 text-purple-600 border-purple-500/30 dark:text-purple-400',
  gemini: 'bg-blue-500/10 text-blue-600 border-blue-500/30 dark:text-blue-400',
  seedace: 'bg-sky-500/10 text-sky-600 border-sky-500/30 dark:text-sky-400',
  grok: 'bg-zinc-500/10 text-zinc-600 border-zinc-500/30 dark:text-zinc-400',
  ollama: 'bg-neutral-500/10 text-neutral-600 border-neutral-500/30 dark:text-neutral-400',
  kimi: 'bg-violet-500/10 text-violet-600 border-violet-500/30 dark:text-violet-400',
  zhipu: 'bg-indigo-500/10 text-indigo-600 border-indigo-500/30 dark:text-indigo-400',
  deepseek: 'bg-teal-500/10 text-teal-600 border-teal-500/30 dark:text-teal-400',
  minimax: 'bg-rose-500/10 text-rose-600 border-rose-500/30 dark:text-rose-400',
  command_code: 'bg-amber-500/10 text-amber-700 border-amber-500/30 dark:text-amber-400',
  cline: 'bg-lime-500/10 text-lime-700 border-lime-500/30 dark:text-lime-400',
  typesafe: 'bg-fuchsia-500/10 text-fuchsia-600 border-fuchsia-500/30 dark:text-fuchsia-400',
  opencode_go: 'bg-pink-500/10 text-pink-600 border-pink-500/30 dark:text-pink-400',
  composite: 'bg-cyan-500/10 text-cyan-600 border-cyan-500/30 dark:text-cyan-400',
}
const BADGE_DEFAULT = 'bg-neutral-500/10 text-neutral-600 border-neutral-500/30 dark:text-neutral-400'

// ── Light badge (softer bg, no border) ──────────────────────────────
const BADGE_LIGHT: Record<Platform, string> = {
  anthropic: 'bg-orange-500/10 text-orange-600 dark:bg-orange-500/10 dark:text-orange-300',
  openai: 'bg-green-500/10 text-green-600 dark:bg-green-500/10 dark:text-green-300',
  antigravity: 'bg-purple-500/10 text-purple-600 dark:bg-purple-500/10 dark:text-purple-300',
  gemini: 'bg-blue-500/10 text-blue-600 dark:bg-blue-500/10 dark:text-blue-300',
  seedace: 'bg-sky-500/10 text-sky-600 dark:bg-sky-500/10 dark:text-sky-300',
  grok: 'bg-zinc-500/10 text-zinc-600 dark:bg-zinc-500/10 dark:text-zinc-300',
  ollama: 'bg-neutral-500/10 text-neutral-600 dark:bg-neutral-500/10 dark:text-neutral-300',
  kimi: 'bg-violet-500/10 text-violet-600 dark:bg-violet-500/10 dark:text-violet-300',
  zhipu: 'bg-indigo-500/10 text-indigo-600 dark:bg-indigo-500/10 dark:text-indigo-300',
  deepseek: 'bg-teal-500/10 text-teal-600 dark:bg-teal-500/10 dark:text-teal-300',
  minimax: 'bg-rose-500/10 text-rose-600 dark:bg-rose-500/10 dark:text-rose-300',
  command_code: 'bg-amber-500/10 text-amber-700 dark:bg-amber-500/10 dark:text-amber-300',
  cline: 'bg-lime-500/10 text-lime-700 dark:bg-lime-500/10 dark:text-lime-300',
  typesafe: 'bg-fuchsia-500/10 text-fuchsia-600 dark:bg-fuchsia-500/10 dark:text-fuchsia-300',
  opencode_go: 'bg-pink-500/10 text-pink-600 dark:bg-pink-500/10 dark:text-pink-300',
  composite: 'bg-cyan-100 text-cyan-700 dark:bg-cyan-900/30 dark:text-cyan-400',
}

// ── Border ──────────────────────────────────────────────────────────
const BORDER: Record<Platform, string> = {
  anthropic: 'border-orange-500/20 dark:border-orange-500/20',
  openai: 'border-green-500/20 dark:border-green-500/20',
  antigravity: 'border-purple-500/20 dark:border-purple-500/20',
  gemini: 'border-blue-500/20 dark:border-blue-500/20',
  seedace: 'border-sky-500/20 dark:border-sky-500/20',
  grok: 'border-zinc-500/20 dark:border-zinc-500/20',
  ollama: 'border-neutral-500/20 dark:border-neutral-500/20',
  kimi: 'border-violet-500/20 dark:border-violet-500/20',
  zhipu: 'border-indigo-500/20 dark:border-indigo-500/20',
  deepseek: 'border-teal-500/20 dark:border-teal-500/20',
  minimax: 'border-rose-500/20 dark:border-rose-500/20',
  command_code: 'border-amber-500/20 dark:border-amber-500/20',
  cline: 'border-lime-500/20 dark:border-lime-500/20',
  typesafe: 'border-fuchsia-500/20 dark:border-fuchsia-500/20',
  opencode_go: 'border-pink-500/20 dark:border-pink-500/20',
  composite: 'border-cyan-500/20 dark:border-cyan-500/20',
}
const BORDER_DEFAULT = 'border-neutral-500/20 dark:border-neutral-500/20'

// ── Accent bar (gradient) ───────────────────────────────────────────
const ACCENT_BAR: Record<Platform, string> = {
  anthropic: 'bg-gradient-to-r from-orange-400 to-orange-500',
  openai: 'bg-gradient-to-r from-emerald-400 to-emerald-500',
  antigravity: 'bg-gradient-to-r from-purple-400 to-purple-500',
  gemini: 'bg-gradient-to-r from-blue-400 to-blue-500',
  seedace: 'bg-gradient-to-r from-sky-400 to-sky-500',
  grok: 'bg-gradient-to-r from-zinc-400 to-zinc-500',
  ollama: 'bg-gradient-to-r from-neutral-400 to-neutral-500',
  kimi: 'bg-gradient-to-r from-violet-400 to-violet-500',
  zhipu: 'bg-gradient-to-r from-indigo-400 to-indigo-500',
  deepseek: 'bg-gradient-to-r from-teal-400 to-teal-500',
  minimax: 'bg-gradient-to-r from-rose-400 to-rose-500',
  command_code: 'bg-gradient-to-r from-amber-400 to-amber-500',
  cline: 'bg-gradient-to-r from-lime-400 to-lime-500',
  typesafe: 'bg-gradient-to-r from-fuchsia-400 to-fuchsia-500',
  opencode_go: 'bg-gradient-to-r from-pink-400 to-pink-500',
  composite: 'bg-gradient-to-r from-cyan-400 to-cyan-500',
}
const ACCENT_BAR_DEFAULT = 'bg-gradient-to-r from-neutral-400 to-neutral-500'

// ── Text (price, icon) ─────────────────────────────────────────────
const TEXT: Record<Platform, string> = {
  anthropic: 'text-orange-600 dark:text-orange-400',
  openai: 'text-emerald-600 dark:text-emerald-400',
  antigravity: 'text-purple-600 dark:text-purple-400',
  gemini: 'text-blue-600 dark:text-blue-400',
  seedace: 'text-sky-600 dark:text-sky-400',
  grok: 'text-zinc-600 dark:text-zinc-400',
  ollama: 'text-neutral-600 dark:text-neutral-400',
  kimi: 'text-violet-600 dark:text-violet-400',
  zhipu: 'text-indigo-600 dark:text-indigo-400',
  deepseek: 'text-teal-600 dark:text-teal-400',
  minimax: 'text-rose-600 dark:text-rose-400',
  command_code: 'text-amber-700 dark:text-amber-400',
  cline: 'text-lime-700 dark:text-lime-400',
  typesafe: 'text-fuchsia-600 dark:text-fuchsia-400',
  opencode_go: 'text-pink-600 dark:text-pink-400',
  composite: 'text-cyan-600 dark:text-cyan-400',
}
const TEXT_DEFAULT = 'text-neutral-600 dark:text-neutral-400'

// ── Icon (check mark etc.) ──────────────────────────────────────────
const ICON: Record<Platform, string> = {
  anthropic: 'text-orange-500 dark:text-orange-400',
  openai: 'text-emerald-500 dark:text-emerald-400',
  antigravity: 'text-purple-500 dark:text-purple-400',
  gemini: 'text-blue-500 dark:text-blue-400',
  seedace: 'text-sky-500 dark:text-sky-400',
  grok: 'text-zinc-500 dark:text-zinc-400',
  ollama: 'text-neutral-500 dark:text-neutral-400',
  kimi: 'text-violet-500 dark:text-violet-400',
  zhipu: 'text-indigo-500 dark:text-indigo-400',
  deepseek: 'text-teal-500 dark:text-teal-400',
  minimax: 'text-rose-500 dark:text-rose-400',
  command_code: 'text-amber-600 dark:text-amber-400',
  cline: 'text-lime-600 dark:text-lime-400',
  typesafe: 'text-fuchsia-500 dark:text-fuchsia-400',
  opencode_go: 'text-pink-500 dark:text-pink-400',
  composite: 'text-cyan-500 dark:text-cyan-400',
}
const ICON_DEFAULT = 'text-neutral-500 dark:text-neutral-400'

// ── Button (solid bg) ───────────────────────────────────────────────
const BUTTON: Record<Platform, string> = {
  anthropic: 'bg-orange-500 text-white hover:bg-orange-600 active:bg-orange-700 dark:bg-orange-500/80 dark:hover:bg-orange-500',
  openai: 'bg-green-600 text-white hover:bg-green-700 active:bg-green-800 dark:bg-green-600/80 dark:hover:bg-green-600',
  antigravity: 'bg-purple-500 text-white hover:bg-purple-600 active:bg-purple-700 dark:bg-purple-500/80 dark:hover:bg-purple-500',
  gemini: 'bg-blue-500 text-white hover:bg-blue-600 active:bg-blue-700 dark:bg-blue-500/80 dark:hover:bg-blue-500',
  seedace: 'bg-sky-500 text-white hover:bg-sky-600 active:bg-sky-700 dark:bg-sky-500/80 dark:hover:bg-sky-500',
  grok: 'bg-zinc-600 text-white hover:bg-zinc-700 active:bg-zinc-800 dark:bg-zinc-600/80 dark:hover:bg-zinc-600',
  ollama: 'bg-neutral-600 text-white hover:bg-neutral-700 active:bg-neutral-800 dark:bg-neutral-600/80 dark:hover:bg-neutral-600',
  kimi: 'bg-violet-500 text-white hover:bg-violet-600 active:bg-violet-700 dark:bg-violet-500/80 dark:hover:bg-violet-500',
  zhipu: 'bg-indigo-500 text-white hover:bg-indigo-600 active:bg-indigo-700 dark:bg-indigo-500/80 dark:hover:bg-indigo-500',
  deepseek: 'bg-teal-500 text-white hover:bg-teal-600 active:bg-teal-700 dark:bg-teal-500/80 dark:hover:bg-teal-500',
  minimax: 'bg-rose-500 text-white hover:bg-rose-600 active:bg-rose-700 dark:bg-rose-500/80 dark:hover:bg-rose-500',
  command_code: 'bg-amber-600 text-white hover:bg-amber-700 active:bg-amber-800 dark:bg-amber-600/80 dark:hover:bg-amber-600',
  cline: 'bg-lime-600 text-white hover:bg-lime-700 active:bg-lime-800 dark:bg-lime-600/80 dark:hover:bg-lime-600',
  typesafe: 'bg-fuchsia-600 text-white hover:bg-fuchsia-700 active:bg-fuchsia-800 dark:bg-fuchsia-600/80 dark:hover:bg-fuchsia-600',
  opencode_go: 'bg-pink-600 text-white hover:bg-pink-700 active:bg-pink-800 dark:bg-pink-600/80 dark:hover:bg-pink-600',
  composite: 'bg-cyan-600 text-white hover:bg-cyan-700 active:bg-cyan-800 dark:bg-cyan-600/80 dark:hover:bg-cyan-600',
}
const BUTTON_DEFAULT = 'bg-neutral-500 text-white hover:bg-neutral-600 dark:bg-neutral-600 dark:hover:bg-neutral-500'

// ── Discount badge ──────────────────────────────────────────────────
const DISCOUNT: Record<Platform, string> = {
  anthropic: 'bg-orange-100 text-orange-700 dark:bg-orange-900/40 dark:text-orange-300',
  openai: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-300',
  antigravity: 'bg-purple-100 text-purple-700 dark:bg-purple-900/40 dark:text-purple-300',
  gemini: 'bg-blue-100 text-blue-700 dark:bg-blue-900/40 dark:text-blue-300',
  seedace: 'bg-sky-100 text-sky-700 dark:bg-sky-900/40 dark:text-sky-300',
  grok: 'bg-zinc-100 text-zinc-700 dark:bg-zinc-900/40 dark:text-zinc-300',
  ollama: 'bg-neutral-100 text-neutral-700 dark:bg-neutral-900/40 dark:text-neutral-300',
  kimi: 'bg-violet-100 text-violet-700 dark:bg-violet-900/40 dark:text-violet-300',
  zhipu: 'bg-indigo-100 text-indigo-700 dark:bg-indigo-900/40 dark:text-indigo-300',
  deepseek: 'bg-teal-100 text-teal-700 dark:bg-teal-900/40 dark:text-teal-300',
  minimax: 'bg-rose-100 text-rose-700 dark:bg-rose-900/40 dark:text-rose-300',
  command_code: 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-300',
  cline: 'bg-lime-100 text-lime-800 dark:bg-lime-900/40 dark:text-lime-300',
  typesafe: 'bg-fuchsia-100 text-fuchsia-700 dark:bg-fuchsia-900/40 dark:text-fuchsia-300',
  opencode_go: 'bg-pink-100 text-pink-700 dark:bg-pink-900/40 dark:text-pink-300',
  composite: 'bg-cyan-100 text-cyan-700 dark:bg-cyan-900/40 dark:text-cyan-300',
}
const DISCOUNT_DEFAULT = 'bg-red-100 text-red-700 dark:bg-red-900/40 dark:text-red-300'

// ── Header gradient (subscription confirm) ─────────────────────────
const GRADIENT: Record<Platform, string> = {
  anthropic: 'from-orange-500 to-orange-600',
  openai: 'from-emerald-500 to-emerald-600',
  antigravity: 'from-purple-500 to-purple-600',
  gemini: 'from-blue-500 to-blue-600',
  seedace: 'from-sky-500 to-sky-600',
  grok: 'from-zinc-500 to-zinc-600',
  ollama: 'from-neutral-500 to-neutral-600',
  kimi: 'from-violet-500 to-violet-600',
  zhipu: 'from-indigo-500 to-indigo-600',
  deepseek: 'from-teal-500 to-teal-600',
  minimax: 'from-rose-500 to-rose-600',
  command_code: 'from-amber-500 to-amber-600',
  cline: 'from-lime-500 to-lime-600',
  typesafe: 'from-fuchsia-500 to-fuchsia-600',
  opencode_go: 'from-pink-500 to-pink-600',
  composite: 'from-cyan-500 to-cyan-600',
}
const GRADIENT_DEFAULT = 'from-neutral-500 to-neutral-600'

// ── Header text (light text on gradient bg) ────────────────────────
const GRADIENT_TEXT: Record<Platform, string> = {
  anthropic: 'text-orange-100',
  openai: 'text-emerald-100',
  antigravity: 'text-purple-100',
  gemini: 'text-blue-100',
  seedace: 'text-sky-100',
  grok: 'text-zinc-100',
  ollama: 'text-neutral-100',
  kimi: 'text-violet-100',
  zhipu: 'text-indigo-100',
  deepseek: 'text-teal-100',
  minimax: 'text-rose-100',
  command_code: 'text-amber-100',
  cline: 'text-lime-100',
  typesafe: 'text-fuchsia-100',
  opencode_go: 'text-pink-100',
  composite: 'text-cyan-100',
}
const GRADIENT_TEXT_DEFAULT = 'text-neutral-100'

const GRADIENT_SUBTEXT: Record<Platform, string> = {
  anthropic: 'text-orange-200',
  openai: 'text-emerald-200',
  antigravity: 'text-purple-200',
  gemini: 'text-blue-200',
  seedace: 'text-sky-200',
  grok: 'text-zinc-200',
  ollama: 'text-neutral-200',
  kimi: 'text-violet-200',
  zhipu: 'text-indigo-200',
  deepseek: 'text-teal-200',
  minimax: 'text-rose-200',
  command_code: 'text-amber-200',
  cline: 'text-lime-200',
  typesafe: 'text-fuchsia-200',
  opencode_go: 'text-pink-200',
  composite: 'text-cyan-200',
}
const GRADIENT_SUBTEXT_DEFAULT = 'text-neutral-200'

// ── Public API ──────────────────────────────────────────────────────

function isPlatform(p: string): p is Platform {
  return p === 'anthropic' || p === 'openai' || p === 'antigravity' || p === 'gemini' || p === 'grok' || p === 'seedace' || p === 'ollama' || p === 'kimi' || p === 'zhipu' || p === 'deepseek' || p === 'minimax' || p === 'command_code' || p === 'cline' || p === 'typesafe' || p === 'opencode_go' || p === 'composite'
}

export function platformBadgeClass(p: string): string {
  return isPlatform(p) ? BADGE[p] : BADGE_DEFAULT
}

export function platformBadgeLightClass(p: string): string {
  return isPlatform(p) ? BADGE_LIGHT[p] : BADGE_DEFAULT
}

export function platformBorderClass(p: string): string {
  return isPlatform(p) ? BORDER[p] : BORDER_DEFAULT
}

export function platformAccentBarClass(p: string): string {
  return isPlatform(p) ? ACCENT_BAR[p] : ACCENT_BAR_DEFAULT
}

export function platformTextClass(p: string): string {
  return isPlatform(p) ? TEXT[p] : TEXT_DEFAULT
}

// Keep the established admin group heading shades; other platforms use the shared palette.
export function platformGroupHeadingClass(p: string): string {
  switch (p) {
    case 'anthropic': return 'text-orange-700 dark:text-orange-400'
    case 'openai': return 'text-emerald-700 dark:text-emerald-400'
    case 'antigravity': return 'text-purple-700 dark:text-purple-400'
    case 'gemini': return 'text-blue-700 dark:text-blue-400'
    default: return platformTextClass(p)
  }
}

export function platformIconClass(p: string): string {
  return isPlatform(p) ? ICON[p] : ICON_DEFAULT
}

export function platformButtonClass(p: string): string {
  return isPlatform(p) ? BUTTON[p] : BUTTON_DEFAULT
}

export function platformDiscountClass(p: string): string {
  return isPlatform(p) ? DISCOUNT[p] : DISCOUNT_DEFAULT
}

export function platformGradientClass(p: string): string {
  return isPlatform(p) ? GRADIENT[p] : GRADIENT_DEFAULT
}

export function platformGradientTextClass(p: string): string {
  return isPlatform(p) ? GRADIENT_TEXT[p] : GRADIENT_TEXT_DEFAULT
}

export function platformGradientSubtextClass(p: string): string {
  return isPlatform(p) ? GRADIENT_SUBTEXT[p] : GRADIENT_SUBTEXT_DEFAULT
}

export function platformLabel(p: string): string {
  return catalogPlatformLabel(p)
}
