import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Button, Checkbox, Select, Tag, Typography } from 'antd'
import { DownloadOutlined, PlayCircleOutlined, ReloadOutlined } from '@ant-design/icons'
import { api } from '../api/client'
import type { Agent, ProcessNode, Project, RunEventDTO, TaskProcess } from '../api/types'
import { describeEvent } from '../lib/eventRegistry'
import { PROCESS_KEY_TYPES } from '../lib/replayFile' // REQ-669 迭代：离线模式的关键类型集与后端同口径
import { useUI } from '../store/ui'
import EventReplayDrawer from './EventReplayDrawer'
import RunMetricsPanel from './RunMetricsPanel'
import { NODE_STATE_LABEL } from './PlanNodes'

/**
 * 父任务级过程视图（REQ-657-2230/M465-2230，场景方案 §5.4）：把父任务全家的运行合并成一条过程线——
 * 聚合指标（与轨迹抽屉的「过程账本」同一组件）、只读的节点状态图（按阶段分列＋依赖连线，不做画布）、
 * 合并事件（默认只取关键类型，可按节点过滤、勾全量、分页加载）、合并回放（喂给既有的离线回放抽屉）与
 * 回放文件导出（沿 ontoagents-replay 信封，可被「导入回放」打开）。跨会话的审批与恢复动作不提供。
 * 自 EngineeringPage 抽出成独立文件。
 * REQ-669 迭代：新增离线模式（offline prop）——task_process 回放文件在导入侧重建同一视图
 * （节点图＋过程线＋指标同构；无 API 请求，节点过滤与关键/全量切换在客户端过滤，「查看子任务」
 * 与导出/刷新不可用——数据面来自文件）。
 */

/** 离线回放数据面（lib/replayFile 解析 task_process 信封后构造） */
export interface OfflineReplay {
  proc: TaskProcess
  events: RunEventDTO[]
  generatedAt?: string
  honestNote?: string
}

/** 编排器（父任务自身的会话）在过程视图里的节点标识（与后端 store.ProcessOrchestratorNode 一致） */
const ORCHESTRATOR = '__parent'
/** 合并事件每页条数（后端单页上限之上再分页加载） */
const PAGE = 200

/** 节点状态→配色族（卡片左边线与状态标签） */
const STATE_TONE: Record<string, string> = {
  done: 'ok',
  in_progress: 'run',
  waiting: 'wait',
  blocked: 'block',
  cancelled: 'off',
  skipped: 'off',
  todo: 'idle',
  pending: 'idle',
}

function fmtDur(ms?: number) {
  if (!ms || ms <= 0) return '—'
  if (ms < 1000) return `${ms}ms`
  if (ms < 60000) return `${(ms / 1000).toFixed(1)}s`
  return `${Math.floor(ms / 60000)} 分 ${Math.round((ms % 60000) / 1000)} 秒`
}
const fmtClock = (s?: string) => (s ? s.slice(11, 19) : '')

interface DepLine {
  d: string
  done: boolean
}

export default function TaskProcessView({
  taskId,
  title,
  agents = [],
  projects = [],
  dataVersion = 0,
  onOpenTask,
  offline,
}: {
  taskId?: string
  title: string
  agents?: Agent[]
  projects?: Project[]
  /** 页面数据版本——运行终态后随之刷新（离线模式不适用） */
  dataVersion?: number
  /** 从节点卡进入子任务详情（离线模式没有本地任务，不可用） */
  onOpenTask?: (taskId: string) => void
  /** 离线回放数据面——给定即不从 API 取数，节点过滤与关键/全量在客户端过滤 */
  offline?: OfflineReplay
}) {
  const { showToast } = useUI()
  const [proc, setProc] = useState<TaskProcess | null>(offline?.proc ?? null)
  const [procErr, setProcErr] = useState<string | null>(null)
  const [node, setNode] = useState('')
  const [all, setAll] = useState(false)
  const [events, setEvents] = useState<RunEventDTO[]>([])
  const [total, setTotal] = useState(0)
  const [loadingEvents, setLoadingEvents] = useState(false)
  const [replayOpen, setReplayOpen] = useState(false)
  const [lines, setLines] = useState<DepLine[]>([])
  const [graphSize, setGraphSize] = useState({ w: 0, h: 0 })
  const graphRef = useRef<HTMLDivElement>(null)

  const loadProc = useCallback(() => {
    if (!taskId || offline) return
    api.taskProcess(taskId).then(setProc).catch((e) => setProcErr(e.message ?? '过程视图加载失败'))
  }, [taskId, offline])
  useEffect(loadProc, [loadProc, dataVersion])
  // 离线模式：连续导入多个文件时跟随 offline 数据面刷新（同一抽屉实例复用，不能只在首挂载取值）
  useEffect(() => {
    if (offline) setProc(offline.proc)
  }, [offline?.proc])
  useEffect(() => {
    setNode('')
    setAll(false)
  }, [taskId])

  // 合并事件：筛选变化回到第一页；「加载更多」按偏移续取。离线模式不请求——客户端过滤文件自带全量
  const query = { node: node || undefined, all }
  const loadEvents = useCallback(
    (offset: number) => {
      if (offline || !taskId) return
      setLoadingEvents(true)
      api.taskProcessEvents(taskId, { ...query, offset, limit: PAGE })
        .then((r) => {
          setEvents((prev) => (offset === 0 ? r.items : [...prev, ...r.items]))
          setTotal(r.total)
        })
        .catch((e) => showToast(e.message ?? '合并事件加载失败', 'err'))
        .finally(() => setLoadingEvents(false))
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [taskId, node, all, offline],
  )
  useEffect(() => {
    if (offline) return
    loadEvents(0)
  }, [loadEvents, dataVersion])

  // 离线模式：文件自带全家全量，按节点与关键/全量在客户端过滤（与后端 ProcessKeyTypes 同口径）
  const KEY_TYPES = useMemo(() => new Set(PROCESS_KEY_TYPES), [])
  const shownEvents = useMemo(() => {
    if (!offline) return events
    const byNode = node ? offline.events.filter((e) => e.node_id === node) : offline.events
    return all ? byNode : byNode.filter((e) => KEY_TYPES.has(e.type))
  }, [offline, node, all, events, KEY_TYPES])

  // 依赖连线：按卡片实际位置画贝塞尔曲线（上游卡片右缘→本卡片左缘）；尺寸变化时重算
  const measure = useCallback(() => {
    const root = graphRef.current
    if (!root || !proc) return
    const base = root.getBoundingClientRect()
    const rectOf = new Map<string, DOMRect>()
    root.querySelectorAll<HTMLElement>('[data-node-id]').forEach((el) => {
      rectOf.set(el.dataset.nodeId ?? '', el.getBoundingClientRect())
    })
    const stateOf = new Map(proc.nodes.map((n) => [n.id, n.state]))
    const out: DepLine[] = []
    for (const n of proc.nodes) {
      for (const dep of n.depends_on ?? []) {
        const a = rectOf.get(dep)
        const b = rectOf.get(n.id)
        if (!a || !b) continue
        const x1 = a.right - base.left + root.scrollLeft
        const y1 = a.top + a.height / 2 - base.top + root.scrollTop
        const x2 = b.left - base.left + root.scrollLeft
        const y2 = b.top + b.height / 2 - base.top + root.scrollTop
        const dx = Math.max(28, (x2 - x1) / 2)
        out.push({ d: `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`, done: stateOf.get(dep) === 'done' })
      }
    }
    setLines(out)
    setGraphSize({ w: root.scrollWidth, h: root.scrollHeight })
  }, [proc])
  useLayoutEffect(measure, [measure])
  useEffect(() => {
    const el = graphRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => measure())
    ro.observe(el)
    // 字体等异步资源就位后布局可能再变——延后复测一次
    const t = window.setTimeout(measure, 120)
    return () => {
      ro.disconnect()
      window.clearTimeout(t)
    }
  }, [measure])

  const agentName = (id?: string) => agents.find((a) => a.id === id)?.name ?? id ?? ''
  const projectName = (id?: string) => projects.find((p) => p.id === id)?.name ?? id ?? ''
  // REQ-671 二迭代：节点卡负责人优先显示接口/导出文件自带的现名（离线视图无智能体清单，靠 assignee_name 才可读）
  const assigneeLabel = (n: ProcessNode) => {
    const name = n.assignee_name ?? (n.assignee_type === 'project' ? projectName(n.assignee_id) : agentName(n.assignee_id))
    return n.assignee_type === 'project' ? `团队《${name}》` : name
  }
  const byStage = useMemo(() => {
    const m = new Map<number, ProcessNode[]>()
    for (const n of proc?.nodes ?? []) {
      m.set(n.stage_no, [...(m.get(n.stage_no) ?? []), n])
    }
    return m
  }, [proc])

  const doExport = () => {
    if (!proc || !taskId) return
    if (!proc.exportable) {
      showToast(proc.export_blocked_reason ?? '任务尚未了结，暂不能导出', 'err')
      return
    }
    window.open(api.taskProcessExportUrl(taskId), '_blank')
  }

  const m = proc?.metrics
  const summary = m
    ? `${m.run_count} 个运行 · ${proc?.event_count ?? 0} 条事件（关键 ${proc?.key_event_count ?? 0}）· 跨度 ${fmtDur(m.span_ms)}`
    : undefined
  const stageName = (no: number) => proc?.stages.find((s) => s.stage_no === no)

  const renderCard = (n: ProcessNode, orchestrator = false) => {
    const tone = STATE_TONE[n.state] ?? 'idle'
    const selected = node === n.id
    return (
      <div
        key={n.id}
        className={`tp-card tp-${tone}${selected ? ' tp-selected' : ''}`}
        data-node-id={n.id}
        data-testid={`task-process-node-${n.id}`}
        onClick={() => setNode(selected ? '' : n.id)}
        role="button"
        tabIndex={0}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault()
            setNode(selected ? '' : n.id)
          }
        }}
      >
        <div className="tp-card-row">
          <Tag className="tp-tag" color={tone === 'ok' ? 'success' : tone === 'run' ? 'processing' : tone === 'wait' || tone === 'block' ? 'warning' : 'default'}>
            {orchestrator ? '编排' : (NODE_STATE_LABEL[n.state] ?? n.state)}
          </Tag>
          <span className="tp-card-title">{n.title}</span>
        </div>
        {!orchestrator && n.assignee_type && <div className="tp-card-note">{assigneeLabel(n)}</div>}
        {n.started_at && (
          <div className="tp-card-note">
            {fmtClock(n.started_at)}{n.ended_at ? ` → ${fmtClock(n.ended_at)}` : ' 起'} · 进行 {fmtDur(n.active_ms)}
          </div>
        )}
        {(n.run_count ?? 0) > 0 && (
          <div className="tp-card-note">
            {n.run_count} 次运行{n.total_tokens ? ` · ${n.total_tokens} tokens` : ''} · {n.event_count} 条事件
          </div>
        )}
        {n.state === 'blocked' && n.blocked_reason && <div className="tp-card-note tp-warn">受阻：{n.blocked_reason}</div>}
        {n.state === 'pending' && n.waiting_reason && <div className="tp-card-note">{n.waiting_reason}</div>}
        {n.task_id && !orchestrator && !offline && onOpenTask && (
          <a className="tp-card-link" onClick={(e) => { e.stopPropagation(); onOpenTask(n.task_id!) }}>
            查看子任务
          </a>
        )}
      </div>
    )
  }

  return (
    <div className="tp" data-testid="task-process-view">
      <div className="tp-head">
        <Typography.Text strong className="tp-title">过程{offline ? '（离线回放）' : ''}</Typography.Text>
        {summary && (
          <Typography.Text type="secondary" className="tp-summary">{summary}</Typography.Text>
        )}
        <span className="tp-spacer" />
        <Button size="small" icon={<PlayCircleOutlined />} disabled={shownEvents.length === 0} onClick={() => setReplayOpen(true)} data-testid="task-process-replay">
          合并回放
        </Button>
        {!offline && <Button size="small" icon={<DownloadOutlined />} onClick={doExport} data-testid="task-process-export">导出回放文件</Button>}
        {!offline && <Button size="small" icon={<ReloadOutlined />} onClick={() => { loadProc(); loadEvents(0) }} data-testid="task-process-refresh" />}
      </div>
      {offline && (
        <Typography.Text type="secondary" className="tp-note" data-testid="task-process-offline-note">
          离线回放——数据来自回放文件{offline.generatedAt ? `（生成于 ${offline.generatedAt.slice(0, 19).replace('T', ' ')}）` : ''}{offline.honestNote}；跨会话审批与恢复动作不提供，「查看子任务」需在来源环境打开。
        </Typography.Text>
      )}
      {procErr && <Typography.Text type="danger" className="tp-note">{procErr}</Typography.Text>}
      {proc && !offline && !proc.exportable && proc.export_blocked_reason && (
        <div className="tp-note" data-testid="task-process-export-hint">{proc.export_blocked_reason}</div>
      )}

      <RunMetricsPanel metrics={proc?.metrics ?? null} error={null} loading={!proc && !procErr} testid="task-process-metrics" />

      {/* 节点状态图：编排器一列＋按阶段分列的节点卡，依赖连线只读（不做画布）；点卡片＝按该节点过滤过程线 */}
      <div className="tp-graph-wrap">
        <div className="tp-graph" ref={graphRef} data-testid="task-process-graph">
          <svg className="tp-lines" width={graphSize.w} height={graphSize.h} aria-hidden>
            {lines.map((l, i) => (
              <path key={i} d={l.d} className={l.done ? 'tp-line done' : 'tp-line'} />
            ))}
          </svg>
          {proc?.orchestrator && (
            <div className="tp-col">
              <div className="tp-col-head">编排</div>
              {renderCard(proc.orchestrator, true)}
            </div>
          )}
          {[...(byStage.keys())].sort((a, b) => a - b).map((no) => (
            <div className="tp-col" key={no}>
              <div className="tp-col-head">
                {no} {stageName(no)?.name ?? ''}{stageName(no)?.gate === 'auto' ? ' · 免确认' : ''}
              </div>
              {(byStage.get(no) ?? []).map((n) => renderCard(n))}
            </div>
          ))}
          {proc && byStage.size === 0 && !proc.orchestrator && (
            <Typography.Text type="secondary" className="tp-note">尚无节点——启动后由编排者出路线图。</Typography.Text>
          )}
        </div>
      </div>

      {/* 过程线：全家事件按时间排序，每条标所属节点 */}
      <div className="tp-filters">
        <Typography.Text type="secondary" className="tp-filter-label">过程线</Typography.Text>
        <Select<string>
          size="small"
          className="tp-node-select"
          value={node}
          onChange={setNode}
          options={[
            { value: '', label: '全部节点' },
            ...(proc?.orchestrator ? [{ value: ORCHESTRATOR, label: proc.orchestrator.title }] : []),
            ...(proc?.nodes ?? []).map((n) => ({ value: n.id, label: `${n.title}（${NODE_STATE_LABEL[n.state] ?? n.state}）` })),
          ]}
          data-testid="task-process-node-filter"
        />
        <Checkbox checked={all} onChange={(e) => setAll(e.target.checked)} data-testid="task-process-all">全量事件</Checkbox>
        <Typography.Text type="secondary" className="tp-filter-label">
          {loadingEvents ? '加载中…' : offline ? `共 ${shownEvents.length} 条（离线）` : `共 ${total} 条`}
          {!all ? '（默认只列关键事件——流式增量与调试细节需勾「全量」）' : ''}
        </Typography.Text>
      </div>
      {shownEvents.length === 0 && !loadingEvents ? (
        <Typography.Text type="secondary" className="tp-note">暂无过程事件——启动后这里会按时间列出全家的运行。</Typography.Text>
      ) : (
        <ul className="tp-events" data-testid="task-process-events">
          {shownEvents.map((e) => {
            let data: any = null
            try {
              data = JSON.parse(e.data ?? '')
            } catch { /* 非 JSON 事件 */ }
            const d = describeEvent(e.type, data)
            return (
              <li key={e.id} className="tp-event" data-testid="task-process-event">
                <span className="tp-event-time">{fmtClock(e.created_at)}</span>
                <Tag className="tp-tag" color={d.err ? 'red' : d.warn ? 'orange' : 'default'}>{e.type}</Tag>
                {e.node_title && <Tag className="tp-tag tp-node-tag">{e.node_title}</Tag>}
                <span className={d.err ? 'tp-event-text tp-err' : 'tp-event-text'}>{d.text}</span>
              </li>
            )
          })}
        </ul>
      )}
      {!offline && events.length < total && (
        <Button size="small" className="tp-more" loading={loadingEvents} onClick={() => loadEvents(events.length)} data-testid="task-process-more">
          加载更多（已显示 {events.length}/{total}）
        </Button>
      )}

      <EventReplayDrawer
        conversationId=""
        title={`过程回放 · ${title}${offline ? '（离线）' : ''}`}
        open={replayOpen}
        onClose={() => setReplayOpen(false)}
        offlineEvents={shownEvents}
        merged
      />
    </div>
  )
}
