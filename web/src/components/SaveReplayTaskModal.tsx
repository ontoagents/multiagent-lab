import { useEffect, useMemo, useState } from 'react'
import { Alert, Button, Form, Input, Modal, Select, Tag, Typography } from 'antd'
import { api } from '../api/client'
import type { ReplayEnvelope } from '../lib/replayFile'
import type { Agent, Engineering, Project, ReplayTaskMeta, Skill, Task } from '../api/types'
import { useUI } from '../store/ui'

/**
 * 「存为本地任务（待运行）」映射弹窗（REQ-671-220a；REQ-671 迭代·负责人映射实用化）：把回放文件里
 * 的剧本实例化为本地任务——工作流技能同名重映射、描述/验收/工作目录预填可补填。提交走薄端点
 * createTaskFromReplay（服务端 ValidatePlan＋NormalizePlan＋清落实回写，建 todo 态副本）。
 * 负责人映射两阶段演进：初版按导出信封 task_meta.assignees 注册表逐行映射——旧格式文件（无
 * task_meta）没有注册表行，计划里的来源负责人无处映射、提交必被服务端 400 拒绝（实用性过窄）。
 * 迭代后映射行**权威清单取自计划本身**（plan_propose arguments 里实际要实例化的节点负责人），注册表
 * 只提供显示名；另设「默认负责人」兜底——未映射行与父任务回落到它，并可「应用到全部」一键指定
 * 当前环境负责人。诚实口径（须让用户看见）：重建的是剧本不是演出——重跑结果由本地模型/环境决定，
 * 不承诺与文件一致；历史执行过程不灌库（仍以回放文件离线查看）；新建的是待启动副本而非复活原任务。
 */

type AssigneeKey = string // `${type}:${id}`

/** 来源负责人行：key 即映射键；name=注册表显示名（旧文件没有则展示来源 id） */
interface SourceAssignee {
  key: AssigneeKey
  type: 'agent' | 'project'
  id: string
  name?: string
  parent: boolean
  /** 该负责人在源计划里负责的节点（「阶段·节点名」）——映射人选的判断依据 */
  nodes: string[]
}

interface AssigneeRef {
  type: string
  id: string
}

/** plan 深拷贝＋负责人改写：来源 id→本地映射（结构由服务端校验，这里只做映射与回写清理） */
function mapPlan(plan: Record<string, unknown>, mapping: Map<AssigneeKey, AssigneeRef>): Record<string, unknown> {
  const p = JSON.parse(JSON.stringify(plan)) as {
    stages?: Array<{ subtasks?: Array<{ assignee_type?: string; assignee_id?: string; task_id?: string; launched?: boolean; skipped?: boolean }> }>
  }
  for (const stg of p.stages ?? []) {
    for (const sub of stg.subtasks ?? []) {
      const key = `${sub.assignee_type || 'agent'}:${sub.assignee_id ?? ''}`
      const to = mapping.get(key)
      if (to && sub.assignee_id) {
        sub.assignee_type = to.type
        sub.assignee_id = to.id
      }
      // 来源环境的落实回写与生命线状态不随剧本迁移（服务端同样兜底清理）
      delete sub.task_id
      delete sub.launched
      delete sub.skipped
    }
  }
  return p as Record<string, unknown>
}

/** 从计划原文提取来源负责人清单（权威——正是要实例化的节点），父任务负责人取 task_meta。
 *  REQ-671 三迭代：每行附其在源计划里负责的节点清单（「阶段·节点名」）——映射时判断人选的依据。 */
function sourceAssigneesOf(env: ReplayEnvelope): SourceAssignee[] {
  if (!env.plan) return []
  const meta = env.taskMeta
  const registry = new Map<string, { name?: string; parent?: boolean }>()
  for (const a of meta?.assignees ?? []) registry.set(`${a.assignee_type}:${a.assignee_id}`, { name: a.name, parent: a.parent })
  const rows = new Map<AssigneeKey, SourceAssignee>()
  // 父任务负责人：task_meta.parent_assignee 优先，注册表 parent 行次之
  const pa = meta?.parent_assignee
  if (pa?.assignee_id) {
    const type = (pa.assignee_type || 'agent') as 'agent' | 'project'
    const key = `${type}:${pa.assignee_id}`
    rows.set(key, { key, type, id: pa.assignee_id, name: registry.get(key)?.name, parent: true, nodes: [] })
  } else {
    const prow = (meta?.assignees ?? []).find((a) => a.parent)
    if (prow) rows.set(`${prow.assignee_type}:${prow.assignee_id}`, { key: `${prow.assignee_type}:${prow.assignee_id}`, type: prow.assignee_type, id: prow.assignee_id, name: prow.name, parent: true, nodes: [] })
  }
  const planStages = env.plan as { stages?: Array<{ name?: string; subtasks?: Array<{ title?: string; assignee_type?: string; assignee_id?: string }> }> }
  for (const stg of planStages.stages ?? []) {
    for (const sub of stg.subtasks ?? []) {
      if (!sub.assignee_id) continue
      const type = (sub.assignee_type || 'agent') as 'agent' | 'project'
      const key = `${type}:${sub.assignee_id}`
      const nodeLabel = `${stg.name ? stg.name + '·' : ''}${sub.title ?? ''}`
      const row = rows.get(key)
      if (row) {
        if (nodeLabel) row.nodes.push(nodeLabel)
      } else {
        rows.set(key, { key, type, id: sub.assignee_id, name: registry.get(key)?.name, parent: false, nodes: nodeLabel ? [nodeLabel] : [] })
      }
    }
  }
  return [...rows.values()]
}

export default function SaveReplayTaskModal({
  env,
  open,
  onClose,
  defaultEngineeringId,
  onCreated,
}: {
  env: ReplayEnvelope
  open: boolean
  onClose: () => void
  /** 打开时已选中的工程（工程任务板入口预选当前工程；轨迹抽屉入口无预选） */
  defaultEngineeringId?: string
  /** 建成回调（工程任务板入口深链新任务详情；缺省仅 toast） */
  onCreated?: (t: Task) => void
}) {
  const { showToast } = useUI()
  const [engineerings, setEngineerings] = useState<Engineering[]>([])
  const [agents, setAgents] = useState<Agent[]>([])
  const [projects, setProjects] = useState<Project[]>([])
  const [skills, setSkills] = useState<Skill[]>([])
  const [engId, setEngId] = useState('')
  const [title, setTitle] = useState('')
  const [desc, setDesc] = useState('')
  const [accText, setAccText] = useState('')
  const [workDir, setWorkDir] = useState('')
  const [skillId, setSkillId] = useState<string | undefined>(undefined)
  /** 来源负责人→本地负责人映射（key=type:id；空=未选——提交时回落默认负责人） */
  const [mapping, setMapping] = useState<Record<AssigneeKey, AssigneeRef | undefined>>({})
  /** REQ-671 迭代：默认负责人——未映射行与父任务的兜底（「指定当前环境的负责人」路径） */
  const [fallback, setFallback] = useState<AssigneeRef | undefined>(undefined)
  const [saving, setSaving] = useState(false)

  const meta: ReplayTaskMeta | undefined = env.taskMeta
  const sourceRows = useMemo(() => sourceAssigneesOf(env), [env])

  useEffect(() => {
    if (!open) return
    api.listEngineerings().then(setEngineerings).catch(() => setEngineerings([]))
    api.listAgents().then(setAgents).catch(() => setAgents([]))
    api.listProjects().then(setProjects).catch(() => setProjects([]))
    api.listSkills().then(setSkills).catch(() => setSkills([]))
    // 预填：标题取来源任务名；描述/验收/目录取 task_meta（旧文件留空）。负责人/技能/工程三处
    // 同名或默认预填依赖异步清单就位，各自的 effect 承接（见下）。
    setTitle(env.sourceTitle === '（无标题）' ? '' : env.sourceTitle)
    setDesc(meta?.description ?? '')
    setAccText((meta?.acceptance ?? []).join('\n'))
    setWorkDir(meta?.work_dir ?? '')
    setEngId('')
    setSkillId(undefined)
    setMapping({})
    setFallback(undefined)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, env])

  // 工程预选：入口带默认（工程任务板=当前工程）优先，否则首个工程
  useEffect(() => {
    if (!open || engId) return
    if (defaultEngineeringId) setEngId(defaultEngineeringId)
    else if (engineerings.length > 0) setEngId(engineerings[0].id)
  }, [open, engId, defaultEngineeringId, engineerings])

  // 技能同名重映射：来源技能名在本地同名即预选（kind=collection 不作编排参照）
  useEffect(() => {
    if (!open) return
    const sameName = meta?.skill_name ? skills.find((s) => s.name === meta.skill_name && s.kind !== 'collection') : undefined
    if (sameName) setSkillId(sameName.id)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, skills])

  // 同名预映射：来源行带注册表名且本地同名即预选（旧文件无注册表名——保持未映射，走默认负责人）
  useEffect(() => {
    if (!open || sourceRows.length === 0) return
    setMapping((prev) => {
      const next = { ...prev }
      for (const a of sourceRows) {
        if (next[a.key]) continue
        // REQ-671 二迭代：预映射优先级=本地同 ID（同环境/已迁移场景直接命中）→ 同名 → 留空走默认负责人/人工
        const hit = a.type === 'project'
          ? (projects.find((p) => p.id === a.id) ?? projects.find((p) => p.name === a.name))
          : (agents.find((g) => g.id === a.id) ?? agents.find((g) => g.name === a.name))
        next[a.key] = hit ? { type: a.type, id: hit.id } : undefined
      }
      return next
    })
  }, [open, sourceRows, agents, projects])

  const resolve = (row: SourceAssignee): AssigneeRef | undefined => mapping[row.key]?.id ? mapping[row.key]! : fallback
  const parentRow = sourceRows.find((a) => a.parent)

  const submit = async () => {
    if (!engId) return showToast('先选择要建到哪个工程', 'err')
    if (!title.trim()) return showToast('标题必填', 'err')
    const unmapped = sourceRows.filter((a) => !resolve(a))
    if (unmapped.length > 0) {
      return showToast(`还有 ${unmapped.length} 个来源负责人未映射——逐行选择，或设「默认负责人」兜底`, 'err')
    }
    const parentTo = parentRow ? resolve(parentRow) : fallback
    setSaving(true)
    try {
      const created = await api.createTaskFromReplay({
        engineering_id: engId,
        title: title.trim(),
        description: desc,
        acceptance: accText.split('\n').map((s) => s.trim()).filter(Boolean),
        assignee_type: parentTo?.type ?? 'agent',
        assignee_id: parentTo?.id ?? '',
        work_dir: workDir,
        skill_id: skillId ?? '',
        plan: env.plan ? mapPlan(env.plan, new Map(sourceRows.map((a) => [a.key, resolve(a)!]))) : undefined,
      })
      const skillNote = meta?.skill_name
        ? skillId
          ? ''
          : `（本地无同名技能「${meta.skill_name}」——未挂载，编排器按描述自行匹配）`
        : ''
      showToast(`已创建任务《${created.title}》（待开始）${skillNote}——点「启动」按本地环境重新执行`)
      onCreated?.(created)
      onClose()
    } catch (e: any) {
      showToast(e?.message ?? '创建失败', 'err')
    } finally {
      setSaving(false)
    }
  }

  const assigneeOptions = [
    ...agents.map((a) => ({ value: `agent:${a.id}`, label: `智能体：${a.name}` })),
    ...projects.map((p) => ({ value: `project:${p.id}`, label: `团队：${p.name}` })),
  ]

  return (
    <Modal
      title="存为本地任务（待运行）"
      open={open}
      onCancel={onClose}
      onOk={submit}
      okText="创建任务"
      confirmLoading={saving}
      width={640}
      okButtonProps={{ disabled: !env.plan, 'data-testid': 'replay-save-confirm' } as never}
      data-testid="replay-save-modal"
    >
      <Alert
        type="warning"
        showIcon
        style={{ marginBottom: 12 }}
        message="重建的是剧本不是演出：新任务按本地模型/环境重新执行，结果不承诺与原文件一致；历史执行过程不灌入本地库（仍以回放文件离线查看）；创建的是新的待启动副本，不复活原任务。"
      />
      {!env.plan && (
        <Alert type="info" showIcon style={{ marginBottom: 12 }}
          message="文件中没有 plan_propose 计划事件——无法带路线图实例化（本弹窗不可用）。" />
      )}
      <Form layout="vertical" size="small">
        <Form.Item label="建到哪个工程" required>
          <Select
            showSearch
            optionFilterProp="label"
            value={engId || undefined}
            onChange={setEngId}
            options={engineerings.map((e) => ({ value: e.id, label: e.name }))}
            placeholder="选择工程"
            data-testid="replay-save-eng"
          />
        </Form.Item>
        <Form.Item label="任务标题" required>
          <Input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="预填自来源任务名，可改" data-testid="replay-save-title" />
        </Form.Item>
        {/* REQ-671 三迭代：来源任务信息前置展示——映射人选时能看见原任务在做什么、原负责人负责了哪些节点 */}
        <Form.Item label="来源任务信息">
          <div style={{ fontSize: 'var(--oa-fs-caption)', lineHeight: 1.6 }} data-testid="replay-save-srcinfo">
            <div>
              原任务：<Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>{env.sourceTitle}</Typography.Text>
              {meta?.description ? <Typography.Text type="secondary">——{meta.description}</Typography.Text> : <Typography.Text type="secondary">（旧版文件未带描述——可在下方补填）</Typography.Text>}
            </div>
            {(meta?.acceptance?.length ?? 0) > 0 && (
              <div>验收：{meta!.acceptance!.join('；')}</div>
            )}
          </div>
        </Form.Item>
        <Form.Item label="负责人映射（来源 → 本地；计划节点按此改写，未指派的子任务继承父任务负责人）">
          {sourceRows.length === 0 ? (
            <Typography.Text type="secondary">计划未指派负责人——全部节点将继承父任务负责人。</Typography.Text>
          ) : (
            <div data-testid="replay-save-mapping">
              <div style={{ display: 'flex', gap: 8, alignItems: 'center', marginBottom: 6 }}>
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>默认负责人（未映射行的兜底）</Typography.Text>
                <Select
                  style={{ width: 220 }}
                  showSearch
                  allowClear
                  optionFilterProp="label"
                  value={fallback ? `${fallback.type}:${fallback.id}` : undefined}
                  onChange={(v) => setFallback(v ? { type: v.split(':')[0], id: v.split(':')[1] } : undefined)}
                  options={assigneeOptions}
                  placeholder="可选——指定当前环境负责人"
                  data-testid="replay-save-default"
                />
                <Button
                  size="small"
                  disabled={!fallback}
                  onClick={() => {
                    if (!fallback) return
                    const all: Record<AssigneeKey, AssigneeRef> = {}
                    for (const a of sourceRows) all[a.key] = fallback
                    setMapping(all)
                  }}
                  data-testid="replay-save-apply-all"
                >
                  应用到全部
                </Button>
              </div>
              {sourceRows.map((a) => {
                const to = resolve(a)
                return (
                  <div key={a.key} style={{ marginBottom: 8 }}>
                    <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                      <Tag style={{ marginInlineEnd: 0 }} color={a.parent ? 'processing' : 'default'}>{a.parent ? '父任务' : '节点'}</Tag>
                      <Typography.Text style={{ flex: 1, fontSize: 'var(--oa-fs-caption)' }}>
                        {a.name ?? '来源负责人（文件未带名字）'}{' '}
                        <Typography.Text type="secondary">（{a.type === 'project' ? '团队' : '智能体'} · 来源 id {a.id.slice(0, 8)}）</Typography.Text>
                      </Typography.Text>
                      <Select
                        style={{ width: 220 }}
                        showSearch
                        optionFilterProp="label"
                        value={to ? `${to.type}:${to.id}` : undefined}
                        onChange={(v) => setMapping((m) => ({ ...m, [a.key]: { type: v.split(':')[0], id: v.split(':')[1] } }))}
                        options={assigneeOptions}
                        placeholder={fallback ? '留空=用默认负责人' : '映射到本地智能体/团队'}
                        data-testid={`replay-save-map-${a.id.slice(0, 8)}`}
                      />
                    </div>
                    {(a.nodes.length > 0 || a.parent) && (
                      <div style={{ fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-3)', marginInlineStart: 44 }} data-testid={`replay-save-nodes-${a.id.slice(0, 8)}`}>
                        {a.parent ? '原任务负责人（编排者会话）' : '负责'}{a.nodes.length > 0 ? `：${a.nodes.join('、')}` : ''}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </Form.Item>
        <Form.Item label={<>工作流技能{meta?.skill_name && (
          skillId
            ? <Typography.Text type="secondary">（同名映射：《{meta.skill_name}》→ 本地技能）</Typography.Text>
            : <Typography.Text type="secondary">（本地无同名技能「{meta.skill_name}」——可不挂，编排器按描述自行匹配）</Typography.Text>
        )}</>}>
          <Select
            showSearch
            allowClear
            optionFilterProp="label"
            value={skillId}
            onChange={setSkillId}
            options={skills.filter((s) => s.kind !== 'collection').map((s) => ({ value: s.id, label: s.name }))}
            placeholder="可选——编排参照的工作流技能"
            data-testid="replay-save-skill"
          />
        </Form.Item>
        <Form.Item label="目标（描述）">
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} value={desc} onChange={(e) => setDesc(e.target.value)} placeholder="预填自来源任务，可补填" data-testid="replay-save-desc" />
        </Form.Item>
        <Form.Item label="验收标准（每行一条）">
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} value={accText} onChange={(e) => setAccText(e.target.value)} placeholder="预填自来源任务，可补填" data-testid="replay-save-acc" />
        </Form.Item>
        <Form.Item label="工作目录">
          <Input value={workDir} onChange={(e) => setWorkDir(e.target.value)} placeholder="来源环境的目录可能本地不存在——按需修改；空=用负责人默认目录" data-testid="replay-save-workdir" />
        </Form.Item>
      </Form>
    </Modal>
  )
}
