// ---------------------------------------------------------------------------
// CodeMirror 6 适配器（125 号 §5.6，REQ-647 R4/P3）：
// 由风格包真实色值构造编辑器主题与语法高亮——每套风格自动得到一致的代码配色。
// 用法：const { tokens, mode } = useAppearance()
//      const theme = useMemo(() => codeMirrorTheme(tokens, mode), [tokens, mode])
//      <CodeMirror theme={theme} ... />
// ---------------------------------------------------------------------------

import { EditorView } from '@codemirror/view'
import { HighlightStyle, syntaxHighlighting } from '@codemirror/language'
import { tags as t } from '@lezer/highlight'
import type { EffectiveMode, SemanticTokens } from './types'

export function codeMirrorTheme(tokens: SemanticTokens, mode: EffectiveMode) {
  const dark = mode === 'dark'
  const editor = EditorView.theme({
    '&': { color: tokens.fg, backgroundColor: tokens.bgSurface, fontSize: '13px' },
    '.cm-content': { caretColor: tokens.accent, fontFamily: 'var(--mono)' },
    '.cm-cursor, .cm-dropCursor': { borderLeftColor: tokens.accent },
    '&.cm-focused .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection': {
      backgroundColor: tokens.bgSelected,
    },
    '.cm-activeLine': { backgroundColor: tokens.bgSubtle },
    '.cm-gutters': { backgroundColor: tokens.bgSurface, color: tokens.fg3, border: 'none', borderRight: `1px solid ${tokens.line}` },
    '.cm-activeLineGutters': { backgroundColor: tokens.bgSubtle },
    '.cm-lineNumbers .cm-gutterElement': { color: tokens.fg3 },
    '.cm-selectionMatch': { backgroundColor: tokens.bgHover },
    '.cm-tooltip': {
      backgroundColor: tokens.bgOverlay,
      border: `1px solid ${tokens.lineStrong}`,
      borderRadius: '8px',
      color: tokens.fg,
    },
    '.cm-searchMatch': { backgroundColor: tokens.warnSoft, outline: `1px solid ${tokens.warn}` },
    '.cm-searchMatch-selected': { backgroundColor: tokens.accentSoft, outline: `1px solid ${tokens.accent}` },
    '.cm-scroller': { fontFamily: 'var(--mono)', lineHeight: '1.55' },
  }, { dark })

  // 语法高亮（§5.6：注释=辅助色、关键字=强调色、字符串=ok、数值=warn）
  const highlight = HighlightStyle.define([
    { tag: t.comment, color: tokens.fg3, fontStyle: 'italic' },
    { tag: [t.keyword, t.moduleKeyword], color: tokens.accent },
    { tag: [t.string, t.special(t.string)], color: tokens.ok },
    { tag: [t.number, t.bool, t.null], color: tokens.warn },
    { tag: [t.variableName, t.propertyName], color: tokens.fg },
    { tag: [t.typeName, t.className, t.namespace], color: tokens.accentHover },
    { tag: [t.function(t.variableName), t.function(t.propertyName)], color: tokens.fg2 },
    { tag: [t.operator, t.punctuation, t.separator], color: tokens.fg2 },
    { tag: t.invalid, color: tokens.danger },
  ])

  return [editor, syntaxHighlighting(highlight)]
}
