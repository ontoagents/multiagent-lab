// ---------------------------------------------------------------------------
// 外观存储与迁移（125 号 §5.7，REQ-644 R1/P0）：
//   eino.appearance = { pack, mode }（mode 默认 "system"）；
//   首次读取把旧 eino.theme（'light'|'dark'）迁移为 mode，旧键不再写入。
// 界面用词：「风格」=pack，「明暗」=mode；界面侧不出现「模式」一词。
// ---------------------------------------------------------------------------

import { DEFAULT_PACK_ID, getPack } from './registry'
import type { EffectiveMode, ModeSetting, SemanticTokens, ShapeTokens } from './types'

const KEY = 'eino.appearance'
const LEGACY_KEY = 'eino.theme' // 旧明暗存储（lib/theme.ts 原键）——只读迁出不回写
export const APPEARANCE_EVENT = 'eino-appearance-change'

export interface Appearance {
  pack: string
  mode: ModeSetting
}

/** system → 按 prefers-color-scheme 解析出实际生效的明暗。 */
export function resolveMode(mode: ModeSetting): EffectiveMode {
  if (mode === 'system') {
    return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
  }
  return mode
}

/** 读取外观（含旧键一次性迁移：eino.theme='dark'→mode:'dark'，其余→默认）。 */
export function readAppearance(): Appearance {
  let stored: Partial<Appearance> = {}
  try {
    stored = JSON.parse(localStorage.getItem(KEY) || '{}') as Partial<Appearance>
  } catch {
    stored = {}
  }
  if (!stored.mode && !stored.pack) {
    // 迁移分支：旧键存在才落一次新键（此后旧键不再写入）
    const legacy = localStorage.getItem(LEGACY_KEY)
    const migrated: Appearance = { pack: DEFAULT_PACK_ID, mode: legacy === 'dark' ? 'dark' : legacy === 'light' ? 'light' : 'system' }
    persist(migrated)
    return migrated
  }
  return {
    pack: typeof stored.pack === 'string' ? stored.pack : DEFAULT_PACK_ID,
    mode: stored.mode === 'light' || stored.mode === 'dark' || stored.mode === 'system' ? stored.mode : 'system',
  }
}

function persist(a: Appearance) {
  try {
    localStorage.setItem(KEY, JSON.stringify(a))
  } catch {
    /* 隐私模式等写失败不致命 */
  }
}

/** 写入并广播（ Provider 与旧 theme.ts 两条写路径都经此处）。 */
export function writeAppearance(patch: Partial<Appearance>): Appearance {
  const next: Appearance = { ...readAppearance(), ...patch }
  persist(next)
  applyDocumentAttrs(next)
  window.dispatchEvent(new CustomEvent(APPEARANCE_EVENT))
  return next
}

/** 把外观落到 <html> 属性：data-style / data-mode（新）；data-theme 迁移期保留（REQ-647 摘除）。 */
export function applyDocumentAttrs(a: Appearance) {
  const d = document.documentElement
  const mode = resolveMode(a.mode)
  d.dataset.style = getPack(a.pack).id
  d.dataset.mode = mode
  d.dataset.theme = mode
}

/** 语义令牌 → `--oa-*` CSS 变量（camelCase → kebab-case），挂在 :root 供自研 CSS / 内联 / portal 消费。 */
const KEBAB: Record<string, string> = {
  bgApp: 'bg-app', bgSurface: 'bg-surface', bgSubtle: 'bg-subtle', bgHover: 'bg-hover',
  bgSelected: 'bg-selected', bgOverlay: 'bg-overlay',
  fg: 'fg', fg2: 'fg-2', fg3: 'fg-3', fgDisabled: 'fg-disabled', fgOnAccent: 'fg-on-accent',
  line: 'line', lineStrong: 'line-strong', lineHover: 'line-hover',
  accent: 'accent', accentHover: 'accent-hover', accentActive: 'accent-active', accentSoft: 'accent-soft', onAccent: 'on-accent',
  ok: 'ok', okSoft: 'ok-soft', warn: 'warn', warnSoft: 'warn-soft', danger: 'danger', dangerSoft: 'danger-soft',
  viz1: 'viz-1', viz2: 'viz-2', viz3: 'viz-3', viz4: 'viz-4', viz5: 'viz-5', viz6: 'viz-6',
}

export function injectCssVars(tokens: SemanticTokens, shape: ShapeTokens) {
  const d = document.documentElement
  for (const [k, v] of Object.entries(tokens)) {
    const kebab = KEBAB[k]
    if (kebab) d.style.setProperty(`--oa-${kebab}`, v)
  }
  d.style.setProperty('--oa-r-xs', shape.radiusXs)
  d.style.setProperty('--oa-r-sm', shape.radiusSm)
  d.style.setProperty('--oa-r-md', shape.radiusMd)
  d.style.setProperty('--oa-r-lg', shape.radiusLg)
  if (shape.fontReading) d.style.setProperty('--oa-font-reading', shape.fontReading)
}
