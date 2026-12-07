// ---------------------------------------------------------------------------
// 外观 Provider（125 号 §5.4，REQ-644 R1/P0）：持有 { pack, mode }，
// 写 <html> 属性与 --oa-* CSS 变量，向下发 ConfigProvider（buildAntdTheme 单源）。
// 「跟随系统」监听 prefers-color-scheme 实时切换；旧 theme.ts 事件路径经
// APPEARANCE_EVENT 回流到本组件（迁移期双通道，REQ-647 收口）。
// ---------------------------------------------------------------------------

import React, { createContext, useContext, useEffect, useMemo, useState } from 'react'
import { ConfigProvider, App as AntdApp } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import { buildAntdTheme, antdBridgeCss } from './antd'
import { APPEARANCE_EVENT, applyDocumentAttrs, injectCssVars, readAppearance, resolveMode, writeAppearance, type Appearance } from './appearance'
import { getPack } from './registry'
import type { EffectiveMode, ModeSetting, SemanticTokens, StylePack } from './types'

interface AppearanceContextValue {
  appearance: Appearance
  pack: StylePack
  /** 实际生效的明暗（system 已解析）。 */
  mode: EffectiveMode
  tokens: SemanticTokens
  setAppearance: (patch: Partial<Pick<Appearance, 'pack' | 'mode'>>) => void
}

function resolveTokens(pack: StylePack, mode: EffectiveMode): SemanticTokens {
  return mode === 'dark' ? pack.dark : pack.light
}

const Ctx = createContext<AppearanceContextValue | null>(null)

export function useAppearance(): AppearanceContextValue {
  const v = useContext(Ctx)
  if (!v) throw new Error('useAppearance 必须在 AppearanceProvider 内使用')
  return v
}

export function AppearanceProvider({ children }: { children: React.ReactNode }) {
  const [appearance, setAppearanceState] = useState<Appearance>(readAppearance)

  // 外观变化（含旧 theme.ts 事件路径）→ 重读；「跟随系统」监听系统深浅切换
  useEffect(() => {
    const sync = () => setAppearanceState(readAppearance())
    window.addEventListener(APPEARANCE_EVENT, sync)
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    const onSys = () => {
      if (readAppearance().mode === 'system') sync()
    }
    mq.addEventListener('change', onSys)
    return () => {
      window.removeEventListener(APPEARANCE_EVENT, sync)
      mq.removeEventListener('change', onSys)
    }
  }, [])

  const pack = getPack(appearance.pack)
  const mode = resolveMode(appearance.mode)
  const tokens = useMemo(() => resolveTokens(pack, mode), [pack, mode])

  useEffect(() => {
    applyDocumentAttrs(appearance)
    injectCssVars(tokens, pack.shape)
  }, [appearance, tokens, pack])

  // oa-antd-bridge（125 号 §5.5 实施注）：antd darkAlgorithm 会重算主色种子——
  // 语义色基础变量在消费侧覆写（覆盖所有 css-var-rN 宿主与 portal）。
  useEffect(() => {
    const id = 'oa-antd-bridge'
    let el = document.getElementById(id) as HTMLStyleElement | null
    if (!el) {
      el = document.createElement('style')
      el.id = id
      document.head.appendChild(el)
    }
    el.textContent = antdBridgeCss(tokens)
  }, [tokens])

  const value = useMemo<AppearanceContextValue>(
    () => ({
      appearance,
      pack,
      mode,
      tokens,
      setAppearance: (patch) => setAppearanceState(writeAppearance(patch)),
    }),
    [appearance, pack, mode, tokens],
  )

  const themeConfig = useMemo(() => buildAntdTheme(pack, mode), [pack, mode])

  return (
    <Ctx.Provider value={value}>
      <ConfigProvider locale={zhCN} theme={themeConfig}>
        <AntdApp>{children}</AntdApp>
      </ConfigProvider>
    </Ctx.Provider>
  )
}

/** 明暗设置工具（设置页「外观」分区 / 快捷钮共用；界面用词「明暗」）。 */
export function useModeSetting(): [ModeSetting, (m: ModeSetting) => void] {
  const { appearance, setAppearance } = useAppearance()
  return [appearance.mode, (m) => setAppearance({ mode: m })]
}
