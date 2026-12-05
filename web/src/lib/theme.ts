/** 明暗主题门面（REQ-240⑥ 原键迁移期保留）。
 *  125 号 REQ-644：实现迁到 theme/appearance（eino.appearance = {pack, mode}），
 *  本文件只保留既有导出签名（GlobalNav 快捷钮等既有监听方零改动）；R2 起新代码走
 *  useAppearance()/appearance.ts，REQ-647 收口时评估摘除本门面。 */

import { readAppearance, resolveMode, writeAppearance } from '../theme/appearance'

export type ThemeName = 'light' | 'dark'
const EVT = 'eino-theme-change'

export function readTheme(): ThemeName {
  return resolveMode(readAppearance().mode)
}

export function applyTheme(t: ThemeName) {
  writeAppearance({ mode: t })
  window.dispatchEvent(new CustomEvent(EVT))
}

export function toggleTheme() {
  applyTheme(readTheme() === 'dark' ? 'light' : 'dark')
}

/** 初始化（main 挂载前调用）：迁移旧键 + 落 <html> 属性（防闪脚本已在 index.html 先行，语义一致）。 */
export function initTheme(): ThemeName {
  const t = readTheme()
  document.documentElement.dataset.theme = t
  return t
}

export const THEME_EVENT = EVT
