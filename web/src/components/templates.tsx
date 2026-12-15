// ---------------------------------------------------------------------------
// 页面模板与组件语言（125 号 §4.3/§4.4，REQ-646 R3/P2）：
//   六个共享组件——每类页面要素只有一种形态（一种意图，一种样式）。
//   样式全部走令牌（.tpl-* 类，styles.css）；新页面优先采用，存量页随清扫收敛。
// ---------------------------------------------------------------------------

import React from 'react'
import { Typography } from 'antd'

/** 页头（全站唯一写法，§4.3）：标题 20/600＋可选类型/状态区＋一句话描述（≤两行）＋右侧动作（主按钮 ≤1 由调用方保证）。 */
export function PageHeader({
  title,
  desc,
  badge,
  actions,
}: {
  title: React.ReactNode
  desc?: React.ReactNode
  badge?: React.ReactNode
  actions?: React.ReactNode
}) {
  return (
    <header className="tpl-page-head">
      <div className="tpl-page-head-text">
        <Typography.Title level={4} className="tpl-page-title">
          {title}
          {badge}
        </Typography.Title>
        {desc && (
          <Typography.Text type="secondary" className="tpl-page-desc">
            {desc}
          </Typography.Text>
        )}
      </div>
      {actions && <div className="tpl-page-ops">{actions}</div>}
    </header>
  )
}

/** 分区头（§4.3）：标题 15/600＋可选计数＋右侧局部操作；分区之间由容器发丝线分隔。
 *  small＝侧栏卡片内的紧凑档（13/600）——同一形态的小一号，不另立组件。 */
export function SectionHeader({
  title,
  count,
  hint,
  actions,
  size = 'default',
}: {
  title: React.ReactNode
  count?: React.ReactNode
  hint?: React.ReactNode
  actions?: React.ReactNode
  size?: 'default' | 'small'
}) {
  return (
    <div className={`tpl-sec-head${size === 'small' ? ' is-sm' : ''}`}>
      <span className="tpl-sec-title">{title}</span>
      {count != null && <span className="tpl-sec-count">{count}</span>}
      {hint && <span className="tpl-sec-hint">{hint}</span>}
      <span className="tpl-sec-sp" />
      {actions}
    </div>
  )
}

/** 状态标签（§4.4 标签①）：色点＋文字——正常态色点着色/文字次要色，仅异常态文字带色。 */
export type StatusTone = 'ok' | 'warn' | 'danger' | 'run' | 'idle'

const STATUS_TONE_CLASS: Record<StatusTone, string> = {
  ok: 'tpl-status tpl-status-ok',
  warn: 'tpl-status tpl-status-warn',
  danger: 'tpl-status tpl-status-danger',
  run: 'tpl-status tpl-status-run',
  idle: 'tpl-status',
}

export function StatusTag({ tone, children }: { tone: StatusTone; children: React.ReactNode }) {
  return <span className={STATUS_TONE_CLASS[tone]}>{<i aria-hidden />}{children}</span>
}

/** 类型标签（§4.4 标签②）：灰描边小标签（RAG、handbook、openai…），可等宽。 */
export function TypeTag({ children, mono }: { children: React.ReactNode; mono?: boolean }) {
  return <span className={mono ? 'tpl-type tpl-type-mono' : 'tpl-type'}>{children}</span>
}

/** 空态（§4.4）：40px 线性图标块＋标题＋一句说明＋至多一个动作；首次使用可附 ≤3 步编号引导。 */
export function EmptyState({
  icon,
  title,
  desc,
  action,
  steps,
}: {
  icon?: React.ReactNode
  title: React.ReactNode
  desc?: React.ReactNode
  action?: React.ReactNode
  steps?: string[]
}) {
  return (
    <div className="tpl-empty">
      {icon && <div className="tpl-empty-ic">{icon}</div>}
      <div className="tpl-empty-t">{title}</div>
      {desc && <div className="tpl-empty-d">{desc}</div>}
      {steps && steps.length > 0 && (
        <ol className="tpl-empty-steps">
          {steps.map((s) => (
            <li key={s}>{s}</li>
          ))}
        </ol>
      )}
      {action && <div className="tpl-empty-act">{action}</div>}
    </div>
  )
}

/** 过程轨（§4.4）：左侧竖轨＋节点圆点＋标题＋右侧耗时元信息；完成=ok 色、进行中=强调色脉动。 */
export function ProcessTrack({
  items,
}: {
  items: { key: React.Key; title: React.ReactNode; meta?: React.ReactNode; tone?: StatusTone; children?: React.ReactNode }[]
}) {
  return (
    <ol className="tpl-track">
      {items.map((it) => (
        <li key={it.key} className={`tpl-track-item${it.tone ? ` is-${it.tone}` : ''}`}>
          <i className="tpl-track-dot" aria-hidden />
          <div className="tpl-track-main">
            <div className="tpl-track-head">
              <span className="tpl-track-title">{it.title}</span>
              {it.meta && <span className="tpl-track-meta">{it.meta}</span>}
            </div>
            {it.children}
          </div>
        </li>
      ))}
    </ol>
  )
}
