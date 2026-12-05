// ---------------------------------------------------------------------------
// 风格包「专注」（默认）· 125 号 §3 / §5.9（REQ-644 R1/P0 基座期）
// 本文件当前为「现值快照」——把现状 CSS 的取值映射进令牌结构（零视觉变化的基线）；
// REQ-645（R2/P1）整包换入「专注」终值（125 号 §3.2~3.4 表格），届时本文件的
// diff 即设计变更本身。标记「无现状对应」的字段为占位值，R2 一并定值。
// ---------------------------------------------------------------------------

import type { SemanticTokens, ShapeTokens, StylePack } from '../types'

const light: SemanticTokens = {
  bgApp: '#f6f7fb', // 现值：--c-bg（REQ-644 修复自引用后恢复的基线值）
  bgSurface: '#ffffff', // 现值：--c-panel
  bgSubtle: '#f7f8fc', // 现值：--c-bg-soft
  bgHover: '#eef0f6', // 现值：--c-hover-soft
  bgSelected: '#e9ebf7', // 现值：--c-active-soft
  bgOverlay: '#ffffff',
  fg: '#1c2130', // 现值：--c-ink
  fg2: '#575e75', // 现值：--c-ink-2
  fg3: '#8b91a7', // 现值：--c-ink-3
  fgDisabled: '#b6bccd', // 无现状对应（R2 定值）
  fgOnAccent: '#ffffff',
  line: '#e6e8f0', // 现值：--c-line
  lineStrong: '#d5d9e6', // 无现状对应（R2 定值）
  lineHover: '#b9c0d4', // 无现状对应（R2 定值）
  accent: '#4f46e5', // 现值：--c-brand
  accentHover: '#4338ca', // 无现状对应（R2 定值）
  accentActive: '#3730a3', // 无现状对应（R2 定值）
  accentSoft: '#e6e8fb', // 现值：--c-icon-soft
  onAccent: '#ffffff',
  ok: '#389e0d', // 现值：成功态文字（cmp 状态点族）
  okSoft: '#f6ffed', // 无现状对应（R2 定值）
  warn: '#d48806', // 现值：告警态文字（cmp 状态点族）
  warnSoft: '#fffbe6', // 无现状对应（R2 定值）
  danger: '#c2373f', // 现值：--c-err
  dangerSoft: '#fdeef0', // 现值：--c-err-weak
  viz1: '#4f46e5', // 无现状对应（数据着色，R2 定值）
  viz2: '#0891b2',
  viz3: '#16a34a',
  viz4: '#d97706',
  viz5: '#e11d48',
  viz6: '#7c3aed',
}

const dark: SemanticTokens = {
  bgApp: '#12151f', // 现值：--c-bg dark
  bgSurface: '#171b28', // 现值：--c-panel dark
  bgSubtle: '#181c29', // 现值：--c-bg-soft dark
  bgHover: '#1f2436', // 现值：--c-hover-soft dark
  bgSelected: '#232946', // 现值：--c-active-soft dark
  bgOverlay: '#1f2436',
  fg: '#e6e8f2', // 现值：--c-ink dark
  fg2: '#aab0c5', // 现值：--c-ink-2 dark
  fg3: '#7d8399', // 现值：--c-ink-3 dark
  fgDisabled: '#5b6379', // 无现状对应（R2 定值）
  fgOnAccent: '#ffffff',
  line: '#2a2f42', // 现值：--c-line dark
  lineStrong: '#3b4266', // 现值：本体暗色边框（暂代，R2 定值）
  lineHover: '#4a5170', // 无现状对应（R2 定值）
  accent: '#818cf8', // 现值：--c-brand dark（antd 暗色 colorPrimary 同值——无分叉基线）
  accentHover: '#9ba2fa', // 无现状对应（R2 定值）
  accentActive: '#7b83f0', // 无现状对应（R2 定值）
  accentSoft: '#232946', // 现值：--c-icon-soft dark
  onAccent: '#ffffff',
  ok: '#2fbf5f', // 现值：hit.hi dark
  okSoft: '#1e3327', // 现值：git-add dark 底
  warn: '#d9a23b', // 现值：hit.lo dark
  warnSoft: '#33281a', // 无现状对应（R2 定值）
  danger: '#e5484d', // 现值：--c-err dark
  dangerSoft: '#3a1d24', // 现值：--c-err-weak dark
  viz1: '#818cf8',
  viz2: '#22d3ee',
  viz3: '#4ade80',
  viz4: '#fbbf24',
  viz5: '#fb7185',
  viz6: '#a78bfa',
}

const shape: ShapeTokens = {
  radiusXs: '4px', // 现值：小标签/行内代码
  radiusSm: '6px', // 现值：控件主流圆角（antd borderRadius 8 快照见 theme/antd.ts——R2 统一为 6）
  radiusMd: '8px', // 现值：antd borderRadius 快照
  radiusLg: '12px',
  fontReading: '', // 跟随界面字体栈（R2「专注」亦用系统栈）
}

/** 默认风格包（id 固定 quiet；存储键 eino.appearance.pack 默认值同）。 */
export const quiet: StylePack = {
  id: 'quiet',
  name: '专注',
  description: '冷调中性灰 · 靛蓝强调 · 安静的专业工具',
  light,
  dark,
  shape,
}
