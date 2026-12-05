// ---------------------------------------------------------------------------
// 差异视图适配器（125 号 §5.6，REQ-647 R4/P3）：
// react-diff-viewer-continued 的增删行底色取语义令牌（ok-soft / danger-soft），
// 明暗随外观——用法：
//   const { tokens, mode } = useAppearance()
//   const diffStyles = useMemo(() => diffViewerStyles(tokens, mode, { contentText: {...} }), [tokens, mode])
//   <ReactDiffViewer styles={diffStyles} useDarkTheme={mode === 'dark'} ... />
// ---------------------------------------------------------------------------

import type { EffectiveMode, SemanticTokens } from './types'

export function diffViewerStyles(
  t: SemanticTokens,
  mode: EffectiveMode,
  extra?: { contentText?: Record<string, string | number>; gutter?: Record<string, string | number>; diffContainer?: Record<string, string | number> },
) {
  return {
    useDarkTheme: undefined, // 由调用方 props.useDarkTheme 控制；此处仅承载变量
    lineBackground: mode === 'dark' ? t.bgSurface : '#ffffff',
    gutterBackground: t.bgSubtle,
    gutterColor: t.fg3,
    addedBackground: t.okSoft,
    removedBackground: t.dangerSoft,
    wordAddedBackground: t.okSoft,
    wordRemovedBackground: t.dangerSoft,
    addedColor: t.ok,
    removedColor: t.danger,
    gutterGutterBackground: t.bgSubtle,
    highlightInlineBackground: t.bgSelected,
    contentText: { fontSize: 'var(--oa-fs-caption)', lineHeight: '18px', ...(extra?.contentText ?? {}) },
    gutter: { minWidth: 36, ...(extra?.gutter ?? {}) },
    diffContainer: extra?.diffContainer ?? {},
  }
}
