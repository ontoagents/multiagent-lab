// ---------------------------------------------------------------------------
// 设置 · 外观分区（125 号 §5.7，REQ-645 R2/P1）：
//   风格为主、明暗为附属——每套风格自带浅色、深色两版（卡片缩略左浅右深）；
//   「跟随系统」实时切换并标注当前显示。风格卡片在注册表只有一套时隐藏（§5.1）。
//   样式走 styles.css .ap-* 类（令牌消费；lint-tokens 闸口径：新代码零内联/零裸字号）。
// 界面用词：「风格」pack /「明暗」mode；不出现「模式」一词。
// ---------------------------------------------------------------------------

import type { CSSProperties } from 'react'
import { Radio, Typography } from 'antd'
import { CheckOutlined } from '@ant-design/icons'
import { PACKS } from '../../theme/registry'
import { useAppearance } from '../../theme/AppearanceProvider'
import type { ModeSetting, SemanticTokens, StylePack } from '../../theme/types'

/** 风格缩略半格：左浅右深各画一个迷你布局——包内色值经 CSS 变量路由（--t-*），子元素全走类。 */
function PackThumb({ pack }: { pack: StylePack }) {
  const vars = (t: SemanticTokens): CSSProperties => {
    const v: Record<string, string> = {
      '--t-app': t.bgApp,
      '--t-surface': t.bgSurface,
      '--t-line': t.line,
      '--t-accent': t.accent,
      '--t-fg': t.fg,
      '--t-fg3': t.fg3,
    }
    return v as CSSProperties
  }
  return (
    <span className="ap-thumb">
      <span className="ap-thumb-half" style={vars(pack.light)}>
        <span className="ap-t-nav" />
        <span className="ap-t-head" />
        <span className="ap-t-accent" />
        <span className="ap-t-line ap-t-l1" />
        <span className="ap-t-line ap-t-l2" />
        <span className="ap-t-line ap-t-l3" />
        <span className="ap-t-card" />
      </span>
      <span className="ap-thumb-half" style={vars(pack.dark)}>
        <span className="ap-t-nav" />
        <span className="ap-t-head" />
        <span className="ap-t-accent" />
        <span className="ap-t-line ap-t-l1" />
        <span className="ap-t-line ap-t-l2" />
        <span className="ap-t-line ap-t-l3" />
        <span className="ap-t-card" />
      </span>
    </span>
  )
}

export default function AppearancePanel() {
  const { appearance, pack, mode, setAppearance } = useAppearance()
  const showPacks = PACKS.length > 1
  const accent: string = mode === 'dark' ? pack.dark.accent : pack.light.accent
  const onAccent: string = mode === 'dark' ? pack.dark.onAccent : pack.light.onAccent
  return (
    <div data-testid="appearance-panel">
      <div className="settings-head">
        <Typography.Title level={5} style={{ marginTop: 0, marginBottom: 4 }}>
          外观
        </Typography.Title>
        <Typography.Text type="secondary">
          选一套风格；每套风格都自带浅色、深色两种明暗。改动即时生效，只记在本设备。
        </Typography.Text>
      </div>

      {showPacks && (
        <>
          <div role="radiogroup" aria-label="风格" className="ap-cards">
            {PACKS.map((p) => {
              const on = p.id === appearance.pack
              return (
                <button
                  key={p.id}
                  type="button"
                  role="radio"
                  aria-checked={on}
                  className={`ap-card${on ? ' on' : ''}`}
                  data-testid={`appearance-style-card-${p.id}`}
                  onClick={() => setAppearance({ pack: p.id })}
                >
                  {on && (
                    <span className="ap-card-ok" style={{ background: accent, color: onAccent }}>
                      <CheckOutlined />
                    </span>
                  )}
                  <PackThumb pack={p} />
                  <span className="ap-card-name">{p.name}</span>
                  <span className="ap-card-desc">{p.description}</span>
                </button>
              )
            })}
          </div>
          <p className="ap-hint">每个风格都自带浅色、深色两套；「明暗」决定显示哪一套。</p>
        </>
      )}

      <div className="ap-row">
        <span className="ap-lab">明暗</span>
        <Radio.Group
          data-testid="appearance-mode-seg"
          value={appearance.mode}
          onChange={(e) => setAppearance({ mode: e.target.value as ModeSetting })}
          optionType="button"
          buttonStyle="solid"
          options={[
            { label: '跟随系统', value: 'system' },
            { label: '浅色', value: 'light' },
            { label: '深色', value: 'dark' },
          ]}
        />
        {appearance.mode === 'system' && (
          <span className="ap-eff">当前显示{mode === 'dark' ? '深' : '浅'}色</span>
        )}
      </div>
      <p className="ap-hint">当前风格：{pack.name}（{pack.description}）。</p>
    </div>
  )
}
