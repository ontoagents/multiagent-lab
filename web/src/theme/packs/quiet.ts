// ---------------------------------------------------------------------------
// 风格包「专注」（默认）· 125 号 §3.2~3.4（REQ-645 R2/P1 全量生效）
// 安静的专业工具：冷调中性灰打底、单一靛蓝强调、状态只靠色点、平面无投影。
// 对比度全部经 smoke/uidesign/contrast.mjs 实算达标（正文 ≥12 / 次要 ≥6 / 辅助 ≥4.5
// 静置面；瞬态面 10/5/3.5；禁用 ≥2.5）——0 项未达标。
// ---------------------------------------------------------------------------

import type { SemanticTokens, ShapeTokens, StylePack } from '../types'

const light: SemanticTokens = {
  bgApp: '#f4f5f9',
  bgSurface: '#ffffff',
  bgSubtle: '#f7f8fb',
  bgHover: '#eceef5',
  bgSelected: '#e3e5f2',
  bgOverlay: '#ffffff',
  fg: '#1a1d29',
  fg2: '#495164',
  fg3: '#666e88',
  fgDisabled: '#9ba3b5',
  fgOnAccent: '#ffffff',
  line: '#e9ebf2',
  lineStrong: '#d3d7e2',
  lineHover: '#b9bfce',
  accent: '#4f46e5',
  accentHover: '#4338ca',
  accentActive: '#3730a3',
  accentSoft: '#ecebfd',
  onAccent: '#ffffff',
  ok: '#13753a',
  okSoft: '#eaf6ef',
  warn: '#985704',
  warnSoft: '#fcf1dc',
  danger: '#c42b35',
  dangerSoft: '#fdecec',
  viz1: '#4f46e5',
  viz2: '#0891b2',
  viz3: '#16a34a',
  viz4: '#d97706',
  viz5: '#e11d48',
  viz6: '#7c3aed',
}

const dark: SemanticTokens = {
  bgApp: '#0e1118',
  bgSurface: '#151926',
  bgSubtle: '#1a1f2e',
  bgHover: '#212738',
  bgSelected: '#272e47',
  bgOverlay: '#1e2435',
  fg: '#eaecf4',
  fg2: '#a9b1c6',
  fg3: '#8790a6',
  fgDisabled: '#5b6379',
  fgOnAccent: '#0e1118',
  line: '#252a3a',
  lineStrong: '#39415a',
  lineHover: '#4d5875',
  accent: '#8b93f8',
  accentHover: '#9ba2fa',
  accentActive: '#7b83f0',
  accentSoft: '#252a4b',
  onAccent: '#0e1118',
  ok: '#5ecf8a',
  okSoft: '#16301f',
  warn: '#e3b25c',
  warnSoft: '#33281a',
  danger: '#f0707a',
  dangerSoft: '#3a1d22',
  viz1: '#818cf8',
  viz2: '#22d3ee',
  viz3: '#4ade80',
  viz4: '#fbbf24',
  viz5: '#fb7185',
  viz6: '#a78bfa',
}

const shape: ShapeTokens = {
  radiusXs: '4px',
  radiusSm: '6px', // D3 拍板：圆角基准 6（现状 8）
  radiusMd: '8px',
  radiusLg: '12px',
  fontReading: '', // 「专注」阅读用系统字体栈（无衬线切换）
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
