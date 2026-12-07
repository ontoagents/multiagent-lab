// ---------------------------------------------------------------------------
// 125 号《界面设计系统与多风格架构方案》· 三层令牌的类型面（REQ-644 R1/P0）
//   第 0 层 primitives：具体色值，只存在于 packs/ 数据文件内；
//   第 1 层 semantic：本文件的 SemanticTokens/ShapeTokens —— 风格 × 明暗 决定；
//   第 2 层 component：antd theme（theme/antd.ts 派生）。
// 组件只消费第 1、2 层；换风格 = 换第 1 层的值（registry 追加一个数据文件）。
// ---------------------------------------------------------------------------

/** 语义色令牌（浅色 / 深色各一份，风格包必须成对提供——125 号 §5.1）。 */
export interface SemanticTokens {
  /** 画布：全局导航、对象列表、瓦片页底 */
  bgApp: string
  /** 表面：内容区、卡片、输入控件 */
  bgSurface: string
  /** 表面内次级区：表头、代码块 */
  bgSubtle: string
  /** 悬停 */
  bgHover: string
  /** 选中：当前导航项、选中行、用户气泡 */
  bgSelected: string
  /** 浮层：下拉、弹窗、气泡、抽屉 */
  bgOverlay: string
  /** 正文、标题、选中项 */
  fg: string
  /** 说明、标签、非当前导航项 */
  fg2: string
  /** 时间戳、计数、占位、帮助 */
  fg3: string
  /** 失效控件 */
  fgDisabled: string
  /** 强调色实底上的文字 */
  fgOnAccent: string
  /** 发丝线、分隔线、行线 */
  line: string
  /** 控件边框 */
  lineStrong: string
  /** 控件边框悬停 */
  lineHover: string
  /** 强调色及交互态 */
  accent: string
  accentHover: string
  accentActive: string
  /** 引用角标、行内高亮的柔和底 */
  accentSoft: string
  onAccent: string
  /** 语义状态（fg 用在文字/色点，soft 用在警示框底） */
  ok: string
  okSoft: string
  warn: string
  warnSoft: string
  danger: string
  dangerSoft: string
  /** 数据着色（图谱节点、图表、时间线角色）——不用于界面装饰 */
  viz1: string
  viz2: string
  viz3: string
  viz4: string
  viz5: string
  viz6: string
}

/** 形态令牌：属于风格、与明暗无关（125 号 §5.1）。 */
export interface ShapeTokens {
  radiusXs: string
  radiusSm: string
  radiusMd: string
  radiusLg: string
  /** 长文阅读字体（对话正文、文档阅读；空串 = 跟随界面字体栈） */
  fontReading: string
}

/** 风格包 = 一套完整的设计语言：配色（浅+深两份）+ 形态。 */
export interface StylePack {
  id: string
  name: string
  description: string
  light: SemanticTokens
  dark: SemanticTokens
  shape: ShapeTokens
}

/** 明暗设置：跟随系统 / 浅色 / 深色（界面用词「明暗」，不用「模式」——125 号 §5.1）。 */
export type ModeSetting = 'system' | 'light' | 'dark'

/** 实际生效的明暗（system 解析后的结果）。 */
export type EffectiveMode = 'light' | 'dark'

/** 4px 栅格间距常量（与风格无关，注入 --oa-sp-1 … --oa-sp-10）。 */
export const SPACING: readonly string[] = ['4px', '8px', '12px', '16px', '20px', '24px', '32px', '40px']
