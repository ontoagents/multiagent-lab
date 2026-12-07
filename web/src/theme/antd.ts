// ---------------------------------------------------------------------------
// 语义令牌 → antd theme 的唯一映射处（125 号 §5.5，REQ-645 R2 全量映射）。
// 种子（colorBgBase/colorTextBase）让 antd 自行派生的其余中性色落在本风格包的色族内
// ——解决「antd 中性灰与自研蓝调灰两族并存」（125 号 §1.5）。
// ---------------------------------------------------------------------------

import { theme, type ThemeConfig } from 'antd'
import type { EffectiveMode, SemanticTokens, ShapeTokens, StylePack } from './types'

/** antd 字体栈（D2：界面基准 13；栈沿用现值——不引入 Web 字体）。 */
export const ANT_FONT_FAMILY =
  "-apple-system, BlinkMacSystemFont, 'Segoe UI', 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', sans-serif"

/**
 * antd 暗色桥（125 号 §5.5 实施注）：antd darkAlgorithm 会把主色种子经暗色梯度重映射
 * （colorPrimary = generate(seed, dark)[5]，6.6.5 实测——种子 #8b93f8 → 输出 #7980d6），
 * 显式 token 只有派生键（hover/active 等）能幸存、种子键必被重算，数值反解不可靠
 * （ramp 保 hue 但明暗步进与种子非线性）。因此语义色的五个基础变量在消费侧覆写：
 * 本函数产出一段 CSS（选择器特异性 0,1,1 高于 antd 的 .css-var-rN 类定义），
 * 由 AppearanceProvider 注入 <style id="oa-antd-bridge">；portal 宿主同挂 css-var-rN 类，一并生效。
 */
export function antdBridgeCss(t: SemanticTokens): string {
  const vars: Record<string, string> = {
    '--ant-color-primary': t.accent,
    '--ant-color-primary-hover': t.accentHover,
    '--ant-color-primary-active': t.accentActive,
    '--ant-color-link': t.accent,
    '--ant-color-info': t.accent,
    '--ant-color-success': t.ok,
    '--ant-color-warning': t.warn,
    '--ant-color-error': t.danger,
    '--ant-color-text-light-solid': t.onAccent,
  }
  const body = Object.entries(vars)
    .map(([k, v]) => `  ${k}: ${v};`)
    .join('\n')
  return `/* oa-antd-bridge：风格包语义色 → antd 消费变量（125 号 §5.5；REQ-645） */\nhtml [class*='css-var-r'] {\n${body}\n}\n`
}

export function buildAntdTheme(pack: StylePack, mode: EffectiveMode): ThemeConfig {
  const t: SemanticTokens = mode === 'dark' ? pack.dark : pack.light
  const s: ShapeTokens = pack.shape
  const px = (v: string) => parseFloat(v)
  return {
    token: {
      // —— 种子：让 antd 派生色落在本风格包色族内（§5.5）；主色种子在暗色会被 ramp 重算，
      //    消费侧由 antdBridgeCss 覆写为包值（上方实施注）——
      colorBgBase: t.bgSurface,
      colorTextBase: t.fg,
      // —— 表面 / 文字 / 线（§5.5 映射表）——
      colorBgLayout: t.bgApp,
      colorBgContainer: t.bgSurface,
      colorBgElevated: t.bgOverlay,
      colorText: t.fg,
      colorTextSecondary: t.fg2,
      colorTextTertiary: t.fg3,
      colorTextQuaternary: t.fgDisabled,
      colorTextPlaceholder: t.fg3,
      colorBorder: t.lineStrong,
      colorBorderSecondary: t.line,
      colorPrimary: t.accent,
      colorInfo: t.accent,
      colorLink: t.accent,
      colorSuccess: t.ok,
      colorWarning: t.warn,
      colorError: t.danger,
      controlOutline: t.accentSoft,
      // —— 字阶 / 圆角 / 阴影（D2/D3）——
      fontSize: 13,
      borderRadius: px(s.radiusSm),
      borderRadiusSM: px(s.radiusXs),
      borderRadiusLG: px(s.radiusMd),
      boxShadow: '0 4px 16px rgba(0, 0, 0, .10), 0 1px 2px rgba(0, 0, 0, .06)',
      boxShadowSecondary: '0 16px 48px rgba(0, 0, 0, .18), 0 2px 8px rgba(0, 0, 0, .08)',
      fontFamily: ANT_FONT_FAMILY,
    },
    algorithm: mode === 'dark' ? theme.darkAlgorithm : theme.defaultAlgorithm,
    components: {
      // D3：主按钮去底部投影（平面）
      Button: { primaryShadow: 'none', defaultShadow: 'none', dangerShadow: 'none' },
      // 表格：表头底色 / 行悬停 / 密度（§4.4）
      Table: {
        headerBg: t.bgSubtle,
        headerColor: t.fg2,
        rowHoverBg: t.bgHover,
        cellPaddingBlock: 9,
        cellPaddingInline: 12,
        fontSize: 13,
      },
      // 标签：默认透明底 + 描边（彩色实底退出界面层，数据着色除外）
      Tag: { defaultBg: 'transparent' },
      // 分段控件轨道底色
      Segmented: { trackBg: t.bgSubtle, itemSelectedBg: t.bgSurface },
      // 弹层
      Modal: { titleFontSize: 15, contentBg: t.bgOverlay, headerBg: t.bgOverlay },
      Drawer: { colorBgElevated: t.bgOverlay },
      Tooltip: { colorBgSpotlight: mode === 'dark' ? '#e6e9f2' : '#1f2433' },
      // info 类提示降盒（静音语言延续；warning/danger 语义 soft 底由 algorithm 派生）
      Alert: { defaultPadding: '7px 12px' },
    },
  }
}
