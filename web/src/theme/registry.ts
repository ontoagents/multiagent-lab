// ---------------------------------------------------------------------------
// 风格包注册表（125 号 §5.4）：新增风格 = 追加一个 packs/ 数据文件 + 此处一行。
// 第一套「专注」落地前，风格选择 UI 不露出（125 号 §5.7——注册表只有一套时隐藏）。
// ---------------------------------------------------------------------------

import type { StylePack } from './types'
import { quiet } from './packs/quiet'

export const PACKS: readonly StylePack[] = [quiet]

export const DEFAULT_PACK_ID = quiet.id

export function getPack(id: string | undefined): StylePack {
  return PACKS.find((p) => p.id === id) ?? quiet
}
