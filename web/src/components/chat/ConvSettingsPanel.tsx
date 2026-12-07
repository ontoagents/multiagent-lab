// REQ-401③/M197 收口：会话设置面板（头部 ⋮ Popover content 抽件——零行为变更 prop 化）。
// 重命名/审批覆盖/模型覆盖/生效配置总览/上下文预算/检索参数/伴生覆盖/侧板入口；
// 状态（renameVal）与 patchConv/toast 语义留 ChatWindow 主件，本件纯渲染+回调上抛。
import { Button, Input, InputNumber, Segmented, Select, Typography } from 'antd'
import type { Agent, Conversation, Engineering } from '../../api/types'

export default function ConvSettingsPanel({
  conversation,
  patchConv,
  renameVal,
  setRenameVal,
  modelConns,
  agentApprovalLabel,
  agent,
  companionOntos,
  isProjectScope,
  project,
  engineerings,
  subjectName,
  onToggleSidePanel,
  onClose,
  onCompanionChange,
}: {
  conversation: Conversation
  patchConv: (patch: Partial<Conversation>) => void
  renameVal: string
  setRenameVal: (v: string) => void
  modelConns: { id: string; name: string }[]
  agentApprovalLabel: string
  agent: Agent | null
  companionOntos: { id: string; name: string }[]
  isProjectScope: boolean
  project: { name: string; engineering_id?: string | null } | null
  /** REQ-577/M392：工程清单（直挂路径来源行解析工程名） */
  engineerings?: Engineering[]
  subjectName?: string
  onToggleSidePanel?: () => void
  onClose: () => void
  onCompanionChange: (id: string) => void
}) {
  return (
    <div className="conv-settings" data-testid="conv-settings">
      <div className="proc-pop-title">会话设置</div>
      <div className="cs-row">
        <Input
          size="small"
          value={renameVal}
          onChange={(e) => setRenameVal(e.target.value)}
          placeholder="会话名称"
          onPressEnter={() => { if (renameVal && renameVal !== conversation.title) patchConv({ title: renameVal }) }}
        />
        <Button size="small" data-testid="conv-rename-save" onClick={() => { if (renameVal && renameVal !== conversation.title) patchConv({ title: renameVal }) }}>保存</Button>
      </div>
      <div className="chip-picker-divider" />
      <div className="proc-pop-title">工具调用审批（会话级覆盖）</div>
      <Segmented
        size="small"
        value={conversation.tool_approval ?? ''}
        onChange={(v) => patchConv({ tool_approval: v as string })}
        options={[
          { value: '', label: '跟随' },
          { value: 'on', label: '开启' },
          { value: 'off', label: '关闭' },
        ]}
      />
      {/* REQ-403/M199：会话生效配置总览（合并序一屏可见）+ 会话级模型覆盖入口恢复（REQ-291 数据层在、REQ-336 退役 UI 入口） */}
      <div className="proc-pop-title">会话级模型覆盖（REQ-291）</div>
      <Select
        size="small"
        allowClear
        value={conversation.model_conn_id || undefined}
        placeholder="跟随智能体默认"
        onChange={(v) => patchConv({ model_conn_id: v ?? '' })}
        options={(modelConns ?? []).map((c) => ({ value: c.id, label: c.name }))}
        data-testid="conv-model-override"
        style={{ width: '100%' }}
      />
      <div className="proc-pop-title">生效配置总览（合并序：会话 &gt; 智能体 &gt; 全局）</div>
      {/* REQ-488：总览彩 Tag 灰字化（覆盖/默认为信息标注非状态色）；说明字 12px */}
      <div style={{ fontSize: 'var(--oa-fs-caption)', lineHeight: 1.9 }}>
        <div>
          模型：{conversation.model_conn_id && <span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>会话覆盖 · </span>}
          {(modelConns ?? []).find((c) => c.id === conversation.model_conn_id)?.name ?? subjectName ?? '跟随'}
          {!conversation.model_conn_id && <span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>（智能体默认）</span>}
        </div>
        <div>
          审批：{conversation.tool_approval === 'off' ? '会话关闭' : conversation.tool_approval === 'on' ? '会话开启' : '跟随智能体'}
          {conversation.tool_approval !== 'off' && conversation.tool_approval !== 'on' && (
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>（{agentApprovalLabel}）</Typography.Text>
          )}
        </div>
        <div>
          上下文预算：{conversation.context_mode && <span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>会话覆盖 · </span>}
          {conversation.context_mode || '跟随'}
          {!conversation.context_mode && <span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>（智能体档）</span>}
        </div>
        {/* REQ-550/M357：项目归属工程时透出默认值来源（写时复制——行内值已固化，与手动新建无异）。
            REQ-616-aa64/M424-aa64 C1（121 号 R3 呈现对等）：项目行补工程名——两行统一
            「创建时继承自工程《X》（写时复制）」口径 */}
        {isProjectScope && project?.engineering_id && (
          <div data-testid="proj-ws-source-row">
            知识库/本体默认值：<span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>
              创建时继承自工程《{engineerings?.find((w) => w.id === project.engineering_id)?.name ?? project.engineering_id}》（写时复制）
            </span>
          </div>
        )}
        {/* REQ-577/M392：直挂路径来源行扩展（inheritEngineeringDefaults 仅继承 KB/方案两字段——文案如实） */}
        {!isProjectScope && conversation.engineering_id && (
          <>
            <div data-testid="ws-source-row">
              知识库/本体默认值：<span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>
                创建时继承自工程《{engineerings?.find((w) => w.id === conversation.engineering_id)?.name ?? conversation.engineering_id}》（写时复制）
              </span>
            </div>
            {/* REQ-617-87d8/M425-87d8 R4（121 号 §5.4-⑤/E8 过度断言退役）：会话行无溯源列，原
                「默认智能体创建时选用」式无条件断言对显式改选/API 直调等来源一律冒认——改按
                可判定面如实标注：conversation.agent_id 与工程现值 default_agent_id 一致才标
                「与工程默认一致」；不一致（创建时显式改选/默认事后变更/API 显式传入）不冒认来源 */}
            {agent && (() => {
              const ws = engineerings?.find((w) => w.id === conversation.engineering_id)
              const matchesDefault = !!ws?.default_agent_id && conversation.agent_id === ws.default_agent_id
              return (
                <div data-testid="ws-agent-row">
                  智能体：<span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>
                    {matchesDefault ? '与工程默认智能体一致' : '会话指定智能体'}
                  </span>
                </div>
              )
            })()}
          </>
        )}
        {/* REQ-616-aa64/M424-aa64 C5（121 号 R3 记忆作用域呈现，runner.go recallMemory 运行时事实
            会话内可见——直挂 engineering_id 与项目 project.engineering_id 转发两路同注入） */}
        {(() => {
          const memWsId = isProjectScope ? project?.engineering_id : conversation.engineering_id
          if (!memWsId) return null
          const wsName = engineerings?.find((w) => w.id === memWsId)?.name ?? memWsId
          return (
            <div data-testid="ws-memory-row">
              跨会话记忆：<span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>注入工程《{wsName}》的记忆</span>
            </div>
          )
        })()}
      </div>
      <div className="proc-pop-title">上下文预算档（会话级覆盖，REQ-393）</div>
      <Segmented
        size="small"
        value={conversation.context_mode ?? ''}
        onChange={(v) => patchConv({ context_mode: v as string })}
        options={[
          { value: '', label: '跟随' },
          { value: 'compact', label: '紧凑' },
          { value: 'standard', label: '标准' },
          { value: 'full', label: '完整' },
        ]}
        data-testid="conv-context-mode"
      />
      <div className="proc-pop-title">会话检索参数（0=跟随知识库默认）</div>
      <div className="cs-row">
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>top_k</Typography.Text>
        <InputNumber
          size="small" min={0} max={50} precision={0} style={{ width: 72 }}
          value={conversation.top_k ?? 0}
          onChange={(v) => patchConv({ top_k: typeof v === 'number' ? v : 0 })}
          data-testid="conv-topk"
        />
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>min_score</Typography.Text>
        <InputNumber
          size="small" min={0} max={1} step={0.05} style={{ width: 84 }}
          value={conversation.min_score ?? 0}
          onChange={(v) => patchConv({ min_score: typeof v === 'number' ? v : 0 })}
          data-testid="conv-minscore"
        />
      </div>
      {!isProjectScope && agent?.companion_ontology_id && (
        <>
          <div className="chip-picker-divider" />
          <div className="proc-pop-title">会话伴生本体（覆盖仅本会话生效）</div>
          <Select
            size="small"
            style={{ width: '100%' }}
            value={conversation.companion_ontology_id || ''}
            onChange={(id) => onCompanionChange(id)}
            options={[
              { value: '', label: `跟随智能体默认${agent.companion_ontology_id ? `（${companionOntos.find((o) => o.id === agent.companion_ontology_id)?.name ?? '已绑定'}）` : ''}` },
              ...companionOntos
                .filter((o) => o.id !== agent.companion_ontology_id)
                .map((o) => ({ value: o.id, label: o.name })),
            ]}
          />
        </>
      )}
      {onToggleSidePanel && ((isProjectScope && project) || (!isProjectScope && agent)) && (
        <>
          <div className="chip-picker-divider" />
          <Button
            size="small"
            block
            data-testid="conv-open-panel"
            onClick={() => { onClose(); onToggleSidePanel() }}
          >
            智能体配置（打开侧边栏）
          </Button>
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 6 }}>
            模型 / 技能挂载 / 提示词等智能体级配置在侧边栏维护
          </Typography.Text>
        </>
      )}
    </div>
  )
}
