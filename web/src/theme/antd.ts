// ---------------------------------------------------------------------------
// 语义令牌 → antd theme 的唯一映射处（125 号 §5.5）。
// REQ-644（R1/P0）：基座期「先用现值」——输出与 main.tsx 既有配置逐字节等价
// （colorPrimary/colorInfo/borderRadius/fontFamily + algorithm），保证零视觉变化；
// REQ-645（R2/P1）起切换为读取风格包令牌的全量映射（§5.5 表：文字四档/表面三档/
// 线两档/种子 colorBgBase·colorTextBase/组件级覆盖）。
// ---------------------------------------------------------------------------

import { theme, type ThemeConfig } from 'antd'
import type { EffectiveMode, StylePack } from './types'

export function buildAntdTheme(_pack: StylePack, mode: EffectiveMode): ThemeConfig {
  const dark = mode === 'dark'
  return {
    token: {
      // 现值快照：亮 #4f46e5 / 暗 #818cf8（main.tsx 原配置原样搬入）
      colorPrimary: dark ? '#818cf8' : '#4f46e5',
      colorInfo: dark ? '#818cf8' : '#4f46e5',
      borderRadius: 8,
      fontFamily:
        "-apple-system, BlinkMacSystemFont, 'Segoe UI', 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', sans-serif",
    },
    algorithm: dark ? theme.darkAlgorithm : theme.defaultAlgorithm,
  }
}
