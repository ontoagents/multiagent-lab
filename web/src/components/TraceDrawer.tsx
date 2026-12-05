import { useEffect, useMemo, useState } from 'react'
import { Button, Drawer, Input, Pagination, Select, Space, Switch, Tag, Tooltip, Typography, Upload} from 'antd'
import { AuditOutlined, ReloadOutlined, RollbackOutlined, DownloadOutlined} from '@ant-design/icons'
import { api } from '../api/client'
import { useUI } from '../store/ui'
import type { RunEvaluationDTO, RunEventDTO } from '../api/types'
import { describeEvent, levelGated, TRACE_GROUPS } from '../lib/eventRegistry'
import DelegatesPanel from './DelegatesPanel'
import EventReplayDrawer from './EventReplayDrawer'
import { DRAWER_SIZES, drawerSizeProps } from '../lib/layout'

/**
 * 调用轨迹面板（REQ-217①②④/M48；REQ-284/M89 时序优化）：
 * - 行类型：工具调用/模型步骤（仅 debug_persist 落库时可见，缺失诚实标注）/run.warning/
 *   审批挂起（run.interrupted）/subagent（缩进）/retrieval/artifact.saved/debug.cli/运行始末/
 *   Harness 审计（REQ-224）/伴生沉淀（REQ-281）；
 * - REQ-284① 流式输出归并：reasoning.delta/message.delta 逐 chunk 落库（M52⑤），逐条渲染
 *   即「一个 token 一行」——连续 chunk 归并为「思考段/正文段」单行（字数+时间跨度，思考段
 *   可展开全文），段边界=被其他事件打断处（天然保留时序结构）；
 * - REQ-284② 时序条：每运行顶部四泳道 waterfall（思考/正文/工具/事件标记），段按时长比例
 *   定位——一次 run 的「思考→工具→再思考→正文」时序一眼可读；
 * - 过滤：类型多选 / 运行选择 / 关键字 / 全部展开收起；显示设置与运行治理收编（④定案）；
 * - 「重放此运行」（②定案）：EventReplayDrawer 并入为面板内动作。
 */

// REQ-401：过滤组清单收敛事件注册表单源（原本地清单退役——新增事件只登记 eventRegistry）
const TYPE_GROUPS = TRACE_GROUPS
const typesOfGroups = (gs: string[]) => {
  const set = new Set<string>()
  for (const g of gs) for (const t of TYPE_GROUPS.find((x) => x.value === g)?.types ?? []) set.add(t)
  return set
}

// REQ-488：事件类型 20 色 Tag 墙灰字化（REQ-483 视觉语言——仅告警/错误/拒绝留色，其余灰字）
const ALERT_COLOR: Record<string, string> = {
  'run.warning': 'orange',
  'run.error': 'red',
  'companion.reject': 'red',
}
const isAlertType = (t: string) => t in ALERT_COLOR

export default function TraceDrawer({
  conversationId,
  title,
  open,
  onClose,
  debugLevel,
  showRaw: showRawProp, // REQ-403/M199：单源——复用头部过程面板 state（本地双份退役）
  onShowRawChange,
  focusGroup,
  onFocusGroupConsumed,
}: {
  conversationId: string
  title: string
  open: boolean
  onClose: () => void
  debugLevel: number
  showRaw?: boolean // REQ-403/M199：单源（头部过程面板 state）
  onShowRawChange?: (v: boolean) => void
  focusGroup?: string // REQ-406②/M202：打开时预选过滤组（如 companion——回放摘要行直达）
  onFocusGroupConsumed?: () => void
}) {
  const { showToast } = useUI()
  const [events, setEvents] = useState<RunEventDTO[]>([])
  // REQ-406②/M202：外部直达（伴生摘要行点击）——打开时预选过滤组，一次性消费
  useEffect(() => {
    if (open && focusGroup) {
      setTypeGroups([focusGroup])
      onFocusGroupConsumed?.()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, focusGroup])
  const [loading, setLoading] = useState(false)
  const [typeGroups, setTypeGroups] = useState<string[]>([])
  const [runFilter, setRunFilter] = useState<string>('')
  const [keyword, setKeyword] = useState('')
  const [expandAll, setExpandAll] = useState(false)
  const [replayRun, setReplayRun] = useState<string | null>(null)
  // REQ-555/M362：离线回放数据源（导入回放文件——纯本地渲染零 API 请求；不写本地库）
  const [offlineEvents, setOfflineEvents] = useState<RunEventDTO[] | null>(null)
  const [offlineTitle, setOfflineTitle] = useState<string>('')
  // REQ-557/M364 过程账本：单 run 指标（参与度/介入/阶段——后端派生聚合，前端不复算）
  const [metricsOpen, setMetricsOpen] = useState(false)
  const [metrics, setMetrics] = useState<any>(null)
  const [metricsErr, setMetricsErr] = useState<string | null>(null)
  // REQ-284②：时序条开关（默认开）
  const [showTimeline, setShowTimeline] = useState(true)
  // 界面优化批：运行块分页（最近置顶）——每页默认 5 条，可切 10/20
  const [runPage, setRunPage] = useState(1)
  const [runPageSize, setRunPageSize] = useState(5)
  // REQ-336：原始事件 payload 开关改轨迹局部（外置会话流口径归头部「过程」面板）
  const showRaw = showRawProp ?? false
  const setShowRaw = (v: boolean) => onShowRawChange?.(v)

  const load = () => {
    if (!conversationId) return
    setLoading(true)
    api
      .listEvents(conversationId)
      .then((r) => setEvents(r ?? []))
      .catch(() => setEvents([]))
      .finally(() => setLoading(false))
  }
  useEffect(() => {
    if (open) load()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, conversationId])

  // REQ-555：导出此运行（终态 run 回放文件——浏览器附件下载；进行中 409 人话由后端返回）
  const exportRun = (runId: string) => {
    window.open(`/api/conversations/${conversationId}/events/export?run_id=${encodeURIComponent(runId)}`, '_blank')
  }

  // REQ-555：导入回放文件（beforeUpload 校验 envelope——format/format_version/events 齐备；
  // 超前大版本拒绝并提示而非崩溃；纯本地喂 Drawer 零 API 请求）
  const importReplay = async (file: File): Promise<boolean> => {
    try {
      const text = await file.text()
      const env = JSON.parse(text)
      if (env?.format !== 'ontoagents-replay' || typeof env?.format_version !== 'number') {
        throw new Error('不是 ontoagents 回放文件（缺 format 标识）')
      }
      if (env.format_version > 1) {
        throw new Error(`回放文件版本超前（v${env.format_version} > 本端 v1）——请升级平台后导入`)
      }
      if (!Array.isArray(env.events) || env.events.length === 0) {
        throw new Error('回放文件无事件（events 为空）')
      }
      const fid = env.fidelity ?? {}
      const t = `离线回放 · ${env.source?.title ?? '（无标题）'} · ${env.events.length} 事件`
      setOfflineTitle(t)
      setOfflineEvents(env.events as RunEventDTO[])
      setReplayRun('__none__')
      showToast(`${t}${fid.message_delta === false ? '（未记录调试细节）' : ''}`)
    } catch (e: any) {
      showToast(e?.message ?? '回放文件解析失败', 'err')
    }
    return false // 阻断 antd Upload 自动上传
  }

  // REQ-557：拉取单 run 指标（选中 run 优先；缺省取最近含 run.finished 的运行）
  const loadMetrics = () => {
    const target =
      replayRun && replayRun !== '__none__'
        ? replayRun
        : runs.find((r) => r.events.some((e) => e.type === 'run.finished'))?.runId
    if (!target) {
      setMetricsErr('暂无已落库的运行')
      setMetrics(null)
      return
    }
    fetch(`/api/stats/run/${encodeURIComponent(target)}/metrics`)
      .then(async (r) => {
        const j = await r.json().catch(() => null)
        if (!r.ok) throw new Error(j?.error ?? `HTTP ${r.status}`)
        setMetrics(j)
        setMetricsErr(null)
      })
      .catch((e: any) => {
        setMetricsErr(e?.message ?? '指标加载失败')
        setMetrics(null)
      })
  }

  // 按运行分组（created_at 升序；run_id 空的散事件归「未分组」段）
  const runs = useMemo(() => {
    const map = new Map<string, RunEventDTO[]>()
    for (const e of events) {
      const k = e.run_id || '__none__'
      if (!map.has(k)) map.set(k, [])
      map.get(k)!.push(e)
    }
    return [...map.entries()].map(([runId, evs]) => ({
      runId,
      events: evs,
      allEvents: evs,
      startedAt: evs[0]?.created_at ?? '',
      finished: evs.find((e) => e.type === 'run.finished' || e.type === 'run.error'),
    }))
  }, [events])

  // 过滤链：运行 → 类型组 → 关键字 → 展示级别门控（与回放同口径）。
  // 注意：类型过滤会滤掉 delta（组外），列表随之收窄；时序条始终基于全量事件（概览不随过滤缩放）。
  const filteredRuns = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    const allow = typeGroups.length > 0 ? typesOfGroups(typeGroups) : null
    return runs
      .filter((r) => !runFilter || r.runId === runFilter)
      .map((r) => ({
        ...r,
        allEvents: r.events,
        events: r.events.filter((e) => {
          if (allow && !allow.has(e.type)) return false
          if (levelGated(e.type, debugLevel)) return false
          if (!kw) return true
          const desc = describeEvent(e.type, safeParse(e.data))
          return desc.text.toLowerCase().includes(kw) || (e.data ?? '').toLowerCase().includes(kw)
        }),
      }))
  }, [runs, runFilter, typeGroups, keyword, debugLevel])
  // 界面优化批：时序编号总数（运行 1=最早，最新=最大号）+ 过滤变化回第一页
  const totalRendered = filteredRuns.filter((r) => r.runId !== '__none__').length + (filteredRuns.some((r) => r.runId === '__none__') ? 1 : 0)
  useEffect(() => { setRunPage(1) }, [runFilter, typeGroups, keyword])

  return (
    <Drawer
      title={`调用轨迹 · ${title}`}
      placement="right"
      {...drawerSizeProps('trace', DRAWER_SIZES.medium)}
      open={open}
      onClose={onClose}
      destroyOnHidden
      extra={
        // REQ-336：轨迹页只留轨迹——显示/治理设置归位（显示档+采集档=头部「过程」面板、
        // 审批覆盖=头部⋮会话设置）；原始 JSON 与时序条为轨迹局部视图开关，收进工具栏。
        <Space size={10}>
          <span style={{ fontSize: 'var(--oa-fs-caption)', display: 'inline-flex', alignItems: 'center', gap: 4 }}>
            原始 JSON <Switch size="small" checked={showRaw} onChange={setShowRaw} />
          </span>
          <span style={{ fontSize: 'var(--oa-fs-caption)', display: 'inline-flex', alignItems: 'center', gap: 4 }}>
            时序条 <Switch size="small" checked={showTimeline} onChange={setShowTimeline} />
          </span>
          <Button size="small" icon={<ReloadOutlined />} loading={loading} onClick={load}>刷新</Button>
          {/* REQ-555/M362：导入回放文件（离线回放——纯本地渲染零 API 请求，不写本地库） */}
          <Upload accept=".json,application/json" showUploadList={false} beforeUpload={importReplay}>
            <Button size="small">导入回放</Button>
          </Upload>
          {/* REQ-557/M364：过程账本指标（参与度/介入/阶段——后端派生，前端不复算） */}
          <Button size="small" onClick={() => { const next = !metricsOpen; setMetricsOpen(next); if (next) loadMetrics() }}>
            指标
          </Button>
        </Space>
      }
    >
      {/* REQ-336：原「显示设置/运行治理」两区退役（与头部过程面板/会话设置重合），轨迹页只呈现轨迹 */}
      {metricsOpen && (
        <div style={{ border: '1px solid var(--oa-line)', borderRadius: 6, padding: 10, marginBottom: 10, fontSize: 'var(--oa-fs-caption)' }}>
          {metricsErr ? (
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{metricsErr}</Typography.Text>
          ) : !metrics ? (
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>指标加载中…</Typography.Text>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
              <div>
                <span style={{ fontWeight: 600 }}>过程指标</span>
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', marginLeft: 8 }}>
                  run {String(metrics.run_id ?? '').slice(0, 12)}… · {metrics.event_count} 事件 · 总耗时 {metrics.phases?.elapsed_ms ?? 0}ms
                </Typography.Text>
              </div>
              {(metrics.participation ?? []).length > 0 && (
                <div>
                  <div style={{ color: 'var(--oa-fg-2)' }}>参与度（token 归因 · 工具调用 · 在位时长）</div>
                  {(metrics.participation ?? []).map((p: any) => (
                    <div key={p.agent} style={{ color: 'var(--oa-fg-2)' }}>
                      {p.agent}：{p.total_tokens} tok · {p.tool_calls} 次工具 · {p.duration_ms}ms
                    </div>
                  ))}
                </div>
              )}
              <div>
                <div style={{ color: 'var(--oa-fg-2)' }}>介入频次</div>
                <div style={{ color: 'var(--oa-fg-2)' }}>
                  审批 {metrics.interventions?.approval_requests ?? 0}（批准 {metrics.interventions?.approval_granted ?? 0}/拒绝 {metrics.interventions?.approval_denied ?? 0}）· 插话 {metrics.interventions?.steer_pushed ?? 0} · 守卫拦截 {metrics.interventions?.hook_denied ?? 0} · 抢占 {metrics.interventions?.run_preempted ?? 0}
                  {metrics.interventions?.interrupted_by_kind && Object.keys(metrics.interventions.interrupted_by_kind).length > 0 && (
                    <> · 挂起 {Object.entries(metrics.interventions.interrupted_by_kind).map(([k, v]) => `${k}×${v}`).join('、')}</>
                  )}
                </div>
              </div>
              {(metrics.phases?.workflow_nodes ?? []).length > 0 && (
                <div>
                  <div style={{ color: 'var(--oa-fg-2)' }}>工作流节点耗时</div>
                  {(metrics.phases?.workflow_nodes ?? []).map((n: any, i: number) => (
                    <div key={i} style={{ color: 'var(--oa-fg-2)' }}>{n.name}：{n.duration_ms}ms{n.open ? '（未闭合）' : ''}</div>
                  ))}
                </div>
              )}
            </div>
          )}
        </div>
      )}

      {/* REQ-208/M42 余项：后台委派面板（可继续子 Agent——插话/打断/冷恢复人工动作面） */}
      <DelegatesPanel conversationId={conversationId} />

      {/* 过滤 */}
      <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>过滤</Typography.Text>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 6, margin: '6px 0 10px' }}>
        <Select
          size="small"
          mode="multiple"
          allowClear
          placeholder="类型多选（空=全部）"
          value={typeGroups}
          onChange={setTypeGroups}
          options={TYPE_GROUPS.map((g) => ({ value: g.value, label: g.label }))}
        />
        {/* REQ-224/M52（51 号 W1）：harness 视角预置过滤器——治理面一键聚焦 */}
        <Space size={4} wrap style={{ marginBottom: 4 }}>
          <a
            style={{ fontSize: "var(--oa-fs-caption)" }}
            onClick={() => setTypeGroups(['harness', 'approval', 'warning'])}
          >
            harness 视角
          </a>
          <a style={{ fontSize: "var(--oa-fs-caption)" }} onClick={() => setTypeGroups([])}>全部</a>
        </Space>
        <Space size={6} wrap>
          <Select
            size="small"
            showSearch
            allowClear
            placeholder="运行选择（全部）"
            style={{ width: 220 }}
            value={runFilter || undefined}
            onChange={(v) => { setRunFilter(v || ''); setRunPage(1) }}
            options={(() => {
              const named = runs.filter((r) => r.runId !== '__none__')
              return [...named].reverse().map((r, i) => ({
                value: r.runId,
                label: `运行 ${named.length - i} · ${fmtTime(r.startedAt)}（${r.events.length} 事件）`,
              }))
            })()}
          />
          <Input size="small" placeholder="关键字过滤" style={{ width: 150 }} value={keyword} onChange={(e) => setKeyword(e.target.value)} allowClear />
          <Button size="small" onClick={() => setExpandAll(true)}>全部展开</Button>
          <Button size="small" onClick={() => setExpandAll(false)}>收起</Button>
        </Space>
      </div>

      {/* 时间线：按运行分组——界面优化批：最近的运行置顶（新→旧），条目分页浏览 */}
      {filteredRuns.length === 0 && <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>暂无事件（运行一轮后刷新，或调整过滤条件）</Typography.Text>}
      {(() => {
        const named = filteredRuns.filter((r) => r.runId !== '__none__')
        const orphans = filteredRuns.filter((r) => r.runId === '__none__')
        const ordered = [...named].sort((a, b) => (b.startedAt ?? '').localeCompare(a.startedAt ?? '')).concat(orphans)
        const start = (runPage - 1) * runPageSize
        const page = ordered.slice(start, start + runPageSize)
        return (
          <>
            {page.map((r, i) => (
              <RunBlock key={r.runId} run={r} index={totalRendered - 1 - (start + i)} showRaw={showRaw} expandAll={expandAll} showTimeline={showTimeline}
                onReplay={() => { setOfflineEvents(null); setReplayRun(r.runId) }}
                onExport={() => exportRun(r.runId)}
                onEvaluate={!offlineEvents && conversationId ? (runId) => api.evaluateRun(conversationId, runId) : undefined} />
            ))}
            {ordered.length > 0 && (
              <div style={{ display: 'flex', justifyContent: 'flex-end', marginTop: 8 }}>
                <Pagination
                  size="small"
                  current={runPage}
                  pageSize={runPageSize}
                  total={ordered.length}
                  showSizeChanger
                  pageSizeOptions={[5, 10, 20]}
                  onChange={(p, ps) => { setRunPage(p); setRunPageSize(ps) }}
                  showTotal={(n) => `共 ${n} 次运行`}
                />
              </div>
            )}
          </>
        )
      })()}

      {replayRun !== null && (
        <EventReplayDrawer
          conversationId={conversationId}
          title={offlineEvents ? offlineTitle || `${title}（离线回放）` : title}
          level={debugLevel}
          runId={offlineEvents ? undefined : replayRun === '__none__' ? undefined : replayRun}
          offlineEvents={offlineEvents ?? undefined}
          open
          onClose={() => { setReplayRun(null); setOfflineEvents(null) }}
        />
      )}
    </Drawer>
  )
}

function fmtTime(ts: string) {
  if (!ts) return '—'
  const d = new Date(ts)
  return isNaN(+d) ? ts : d.toLocaleString()
}

function safeParse(s?: string): any {
  if (!s) return undefined
  try { return JSON.parse(s) } catch { return undefined }
}

// ---------------------------------------------------------------------------
// REQ-284①②：流式输出归并 + 时序条
// ---------------------------------------------------------------------------

/** 展示段：event=普通事件原样；reasoning/message=连续 delta 归并段（段边界=被其他事件打断处） */
type Seg =
  | { kind: 'event'; e: RunEventDTO }
  | { kind: 'reasoning'; items: RunEventDTO[]; text: string; chars: number; start: RunEventDTO; end: RunEventDTO }
  | { kind: 'message'; items: RunEventDTO[]; chars: number; start: RunEventDTO; end: RunEventDTO }

/** 连续 delta 归并（治「一个 token 一行」）：相邻同类 delta 合为一段，其余事件切分段边界 */
function buildSegments(events: RunEventDTO[]): Seg[] {
  const segs: Seg[] = []
  let rBuf: RunEventDTO[] = []
  let mBuf: RunEventDTO[] = []
  const flush = () => {
    if (rBuf.length) {
      const text = rBuf.map((e) => String(safeParse(e.data)?.delta ?? '')).join('')
      segs.push({ kind: 'reasoning', items: rBuf, text, chars: text.length, start: rBuf[0], end: rBuf[rBuf.length - 1] })
      rBuf = []
    }
    if (mBuf.length) {
      const chars = mBuf.reduce((n, e) => n + String(safeParse(e.data)?.delta ?? '').length, 0)
      segs.push({ kind: 'message', items: mBuf, chars, start: mBuf[0], end: mBuf[mBuf.length - 1] })
      mBuf = []
    }
  }
  for (const e of events) {
    if (e.type === 'reasoning.delta') { rBuf.push(e); continue }
    if (e.type === 'message.delta') { mBuf.push(e); continue }
    flush()
    segs.push({ kind: 'event', e })
  }
  flush()
  return segs
}

const tsOf = (e?: RunEventDTO) => (e ? +new Date(e.created_at) : NaN)

/** 时序段（waterfall 用）：泳道 0=思考 1=正文 2=工具 3=事件标记 4=智能体（REQ-311 A5） */
type TSegment = { lane: 0 | 1 | 2 | 3 | 4; s: number; e: number; color: string; tip: string }
type TMark = { lane: 3; at: number; color: string; tip: string }

/** REQ-311 A5：智能体泳道配色（按名字哈希取色，成员与主智能体稳定区分） */
const AGENT_LANE_COLORS = ['#722ed1', '#08979c', 'var(--oa-warn)', '#2f54eb', '#eb2f96', 'var(--oa-ok)']
function agentColorOf(name: string): string {
  let h = 0
  for (const c of name) h = (h * 31 + c.charCodeAt(0)) | 0
  return AGENT_LANE_COLORS[Math.abs(h) % AGENT_LANE_COLORS.length]
}

/**
 * 从事件序列提取时序段：思考/正文块、工具调用对（tool_call_id 配对）、挂起段、关键事件标记，
 * 以及 REQ-311 A5 智能体泳道——根智能体自 run.started 起段，subagent.enter/exit 切换栈：
 * 进入成员时父段在切换点收段、成员开新段；成员退出后父段自该点重开（嵌套委派同样成立）。
 */
function buildTimeline(events: RunEventDTO[]): { segs: TSegment[]; marks: TMark[]; t0: number; t1: number } {
  const t0 = tsOf(events[0])
  let t1 = tsOf(events[events.length - 1])
  if (!isFinite(t0) || !isFinite(t1)) return { segs: [], marks: [], t0: NaN, t1: NaN }
  if (t1 < t0) t1 = t0

  const segs: TSegment[] = []
  const marks: TMark[] = []
  let suspendStart: number | null = null
  // delta 块
  for (const seg of buildSegments(events)) {
    if (seg.kind === 'event') continue
    const s = tsOf(seg.start), e = tsOf(seg.end)
    if (!isFinite(s) || !isFinite(e)) continue
    segs.push(seg.kind === 'reasoning'
      ? { lane: 0, s, e, color: '#9254de', tip: `思考 · ${seg.chars} 字（${fmtDur(e - s)}，${seg.items.length} 段流式）` }
      : { lane: 1, s, e, color: 'var(--oa-accent)', tip: `正文输出 · ${seg.chars} 字（${fmtDur(e - s)}）` })
  }
  // 工具对：tool_call_id 配对（call→result；result 无配对则零长点）
  const callAt = new Map<string, { t: number; name: string }>()
  let pending: { t: number; name: string } | null = null
  // 智能体泳道（REQ-311 A5）：栈式开段——enter 收父段开子段；exit 收子段重开父段
  const agentStack: { name: string; s: number }[] = []
  const openAgentSeg = (name: string, s: number, e: number) => {
    if (e <= s) return
    segs.push({ lane: 4, s, e, color: agentColorOf(name), tip: `${name} · ${fmtDur(e - s)}` })
  }
  const rootStarted = events.find((e) => e.type === 'run.started')
  const rootName = safeParse(rootStarted?.data)?.agent_name
  if (rootName) agentStack.push({ name: String(rootName), s: t0 })
  for (const e of events) {
    const d = safeParse(e.data)
    const t = tsOf(e)
    if (!isFinite(t)) continue
    if (e.type === 'tool.call') {
      const item = { t, name: String(d?.tool_name ?? '?') }
      if (d?.tool_call_id) callAt.set(String(d.tool_call_id), item)
      else pending = item
    } else if (e.type === 'tool.result') {
      const origin = (d?.tool_call_id && callAt.get(String(d.tool_call_id))) || pending
      const s = origin?.t ?? t
      const name = origin?.name ?? String(d?.tool_name ?? '?')
      if (d?.tool_call_id) callAt.delete(String(d.tool_call_id))
      pending = null
      segs.push({ lane: 2, s, e: t, color: '#13c2c2', tip: `工具 ${name} · ${fmtDur(t - s)}` })
      marks.push({ lane: 3, at: t, color: '#13c2c2', tip: `工具完成 ${name}` })
    } else if (e.type === 'run.interrupted') {
      // 挂起段：到下一个 run.started（恢复）或收尾；先记起点，画到暂定 t1，后续 resumed 覆盖
      marks.push({ lane: 3, at: t, color: 'var(--oa-warn)', tip: `审批/追问挂起${d?.kind ? `（${d.kind}）` : ''}` })
      suspendStart = t
    } else if (e.type === 'run.started' && d?.resumed && suspendStart != null) {
      segs.push({ lane: 3, s: suspendStart, e: t, color: 'var(--oa-warn)', tip: `人工处理间隔 · ${fmtDur(t - suspendStart)}` })
      suspendStart = null
    } else if (e.type === 'subagent.enter') {
      const nm = subagentLaneName(d)
      if (nm) {
        const top = agentStack[agentStack.length - 1]
        if (top) openAgentSeg(top.name, top.s, t)
        agentStack.push({ name: nm, s: t })
      }
    } else if (e.type === 'subagent.exit') {
      const nm = subagentLaneName(d)
      const idx = nm ? agentStack.map((x) => x.name).lastIndexOf(nm) : agentStack.length - 1
      if (idx > 0) {
        const done = agentStack[idx]
        openAgentSeg(done.name, done.s, t)
        agentStack.splice(idx, 1)
        // 父智能体自子智能体退出点重开（同色接续，视觉上仍是父段）
        const parent = agentStack[agentStack.length - 1]
        if (parent) parent.s = t
      }
    } else if (e.type === 'subagent.delegate') {
      // REQ-416/M212 + REQ-426：泳道标记——A2A 外部委派（紫，附端点）/CLI 外部委派（volcano，附后端）/
      // 内部同步委派（青）；后台委派 phase 事件不重复打点（子会话有自己的 run 轨迹）
      if (d?.channel === 'a2a') {
        marks.push({ lane: 3, at: t, color: '#531dab', tip: `A2A 外部委派 ${d?.member ?? ''} · ${String(d?.task ?? '').slice(0, 60)}${d?.endpoint ? ` · ${String(d.endpoint)}` : ''}` })
      } else if (d?.channel === 'cli') {
        marks.push({ lane: 3, at: t, color: 'var(--oa-warn)', tip: `CLI 外部委派 ${d?.member ?? ''} · ${String(d?.task ?? '').slice(0, 60)}${d?.backend ? ` · ${String(d.backend)}` : ''}` })
      } else if (!d?.phase) {
        marks.push({ lane: 3, at: t, color: '#13c2c2', tip: `委派成员 ${d?.member ?? ''} · ${String(d?.task ?? '').slice(0, 60)}` })
      }
    } else if (['approval.granted', 'approval.denied'].includes(e.type)) {
      marks.push({ lane: 3, at: t, color: e.type === 'approval.granted' ? 'var(--oa-ok)' : 'var(--oa-danger)', tip: `${e.type === 'approval.granted' ? '批准' : '拒绝'}（${d?.decision_source ?? 'manual'}）` })
    } else if (e.type === 'run.warning') {
      marks.push({ lane: 3, at: t, color: 'var(--oa-warn)', tip: `警告：${String(d?.message ?? '').slice(0, 60)}` })
    } else if (e.type === 'verify.failed' || e.type === 'verify.completed') {
      marks.push({ lane: 3, at: t, color: e.type === 'verify.failed' ? 'var(--oa-danger)' : 'var(--oa-ok)', tip: `验证背压 ${e.type === 'verify.failed' ? '失败' : '通过'}` })
    } else if (e.type === 'external.audit') {
      // REQ-428/M224：外部成员过程级泳道标记（channel 分色沿委派单口径：CLI volcano/A2A 紫/其他灰）
      const chColor = d?.channel === 'cli' ? 'var(--oa-warn)' : d?.channel === 'a2a' ? '#531dab' : 'var(--oa-fg-3)'
      const chLabel = d?.channel === 'cli' ? 'CLI' : d?.channel === 'a2a' ? 'A2A' : String(d?.source ?? '外部')
      marks.push({ lane: 3, at: t, color: chColor, tip: `${chLabel} 成员过程 ${d?.member ?? ''} · ${String(d?.proto_event ?? '')} · ${String(d?.summary ?? '').slice(0, 60)}` })
    } else if (e.type === 'connector.degraded' || e.type === 'hook.denied') {
      marks.push({ lane: 3, at: t, color: 'var(--oa-danger)', tip: describeEvent(e.type, d).text })
    } else if (e.type === 'conflict.detected') {
      // REQ-553：冲突检测/裁决两点标记（检测=红，裁决=绿/第三案=青）
      marks.push({ lane: 3, at: t, color: 'var(--oa-danger)', tip: `分歧检测 · 规则 ${d?.rule_id ?? ''} · ${String(d?.summary ?? '').slice(0, 60)}` })
    } else if (e.type === 'conflict.resolved') {
      marks.push({ lane: 3, at: t, color: d?.adopt === 'third' ? '#13c2c2' : 'var(--oa-ok)', tip: `分歧裁决 ${d?.adopt === 'third' ? '第三案' : `采纳 ${String(d?.adopt ?? '').toUpperCase()} 案`}（${d?.decision_source ?? 'manual'}）` })
    }
  }
  if (suspendStart != null) segs.push({ lane: 3, s: suspendStart, e: t1, color: 'var(--oa-warn)', tip: '挂起中（尚未恢复）' })
  const top = agentStack[agentStack.length - 1]
  if (top) openAgentSeg(top.name, top.s, t1)
  return { segs, marks, t0, t1 }
}

/** REQ-311 A5：subagent 事件载荷里的成员名（兼容字段名；空名退化为「子智能体」） */
function subagentLaneName(d: any): string {
  return String(d?.name ?? d?.agent_name ?? d?.sub_agent ?? d?.agent ?? '').trim() || '子智能体'
}

/** 时长人话（毫秒） */
function fmtDur(ms: number) {
  if (!isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)}ms`
  if (ms < 60000) return `${(ms / 1000).toFixed(1)}s`
  return `${Math.floor(ms / 60000)}m${Math.round((ms % 60000) / 1000)}s`
}

const LANE_LABEL = ['思考', '正文', '工具', '事件', '智能体']

/** 五泳道时序条（REQ-284② 四泳道 + REQ-311 A5 智能体泳道）：段按时长比例定位，最小可见宽 0.5%；hover 显示时段与内容 */
function TimelineStrip({ events }: { events: RunEventDTO[] }) {
  const { segs, marks, t0, t1 } = useMemo(() => buildTimeline(events), [events])
  const T = t1 - t0
  if (!isFinite(t0) || T <= 0) return null
  const pct = (t: number) => Math.max(0, Math.min(100, ((t - t0) / T) * 100))
  return (
    <div style={{ margin: '4px 10px 8px', padding: '6px 8px 4px' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 2, marginLeft: 22 }}>
        <Typography.Text type="secondary" style={{ fontSize: "var(--oa-fs-caption)" }}>时序 · 总 {fmtDur(T)}（思考/正文/工具/事件/智能体）</Typography.Text>
        <span style={{ flex: 1 }} />
        <Typography.Text type="secondary" style={{ fontSize: "var(--oa-fs-caption)" }}>{fmtTime(events[0].created_at)} → {fmtTime(events[events.length - 1].created_at)}</Typography.Text>
      </div>
      <div style={{ position: 'relative', height: 69, marginLeft: 22 }}>
        {[0, 1, 2, 3, 4].map((lane) => (
          <div key={lane} style={{ position: 'absolute', left: 0, right: 0, top: lane * 13, height: 11 }}>
            <span style={{ position: 'absolute', left: -22, width: 20, top: -1, fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-3)' }}>{LANE_LABEL[lane]}</span>
            <div style={{ position: 'absolute', left: 0, right: 0, top: 3, height: 5, background: 'var(--oa-bg-subtle)', borderRadius: 3 }} />
          </div>
        ))}
        {segs.map((sg, i) => {
          const left = pct(sg.s)
          const w = Math.max(pct(sg.e) - left, 0.5)
          return (
            <Tooltip key={i} title={sg.tip}>
              <div style={{
                position: 'absolute', left: `${left}%`, width: `${w}%`,
                top: sg.lane * 13 + 3, height: 5, background: sg.color, borderRadius: 3, opacity: 0.85, cursor: 'default',
              }} />
            </Tooltip>
          )
        })}
        {marks.map((mk, i) => (
          <Tooltip key={i} title={mk.tip}>
            <div style={{
              position: 'absolute', left: `${pct(mk.at)}%`,
              top: 3 * 13, width: 2, height: 11 * 3 + 2, background: mk.color, cursor: 'default',
            }} />
          </Tooltip>
        ))}
      </div>
    </div>
  )
}

function RunBlock({
  run, index, showRaw, expandAll, showTimeline, onReplay, onExport, onEvaluate,
}: {
  run: { runId: string; events: RunEventDTO[]; allEvents: RunEventDTO[]; startedAt: string; finished?: RunEventDTO }
  index: number
  showRaw: boolean
  expandAll: boolean
  showTimeline: boolean
  onReplay: () => void
  onExport: (runId: string) => void
  /** REQ-388/M387 C4：终态 run 质量评估（Judge 契约复用）；缺省不显钮 */
  onEvaluate?: (runId: string) => Promise<RunEvaluationDTO | null>
}) {
  const [openId, setOpenId] = useState<Record<string, boolean>>({})
  const [openSeg, setOpenSeg] = useState<Record<string, boolean>>({})
  // REQ-388：C4 评估态（evaluating 加载/evalRes 结果/evalErr 人话——409 未终态等）
  const [evaluating, setEvaluating] = useState(false)
  const [evalRes, setEvalRes] = useState<RunEvaluationDTO | null>(null)
  const [evalErr, setEvalErr] = useState<string | null>(null)
  const doEvaluate = async () => {
    if (!onEvaluate || evaluating) return
    setEvaluating(true)
    setEvalErr(null)
    try {
      const res = await onEvaluate(run.runId)
      if (res) setEvalRes(res)
    } catch (e: any) {
      setEvalErr(e?.message ?? '评估失败')
    } finally {
      setEvaluating(false)
    }
  }
  useEffect(() => {
    if (expandAll) {
      const m: Record<string, boolean> = {}
      run.events.forEach((e) => (m[e.id] = true))
      setOpenId(m)
    } else setOpenId({})
  }, [expandAll, run.events])
  const fin = run.finished
  const finState = fin ? safeParse(fin.data) : undefined
  // REQ-231④：生效审批策略（run.started 透出 tool_approval {mode, source}——治 P-H2 生效不可见）
  const approvalChip = (() => {
    const started = run.events.find((e) => e.type === 'run.started')
    const ap = started ? safeParse(started.data)?.tool_approval : undefined
    if (!ap || !ap.mode) return null
    const label = ap.mode === 'danger' ? '危险工具审批' : ap.mode === 'all' ? '全部审批' : String(ap.mode)
    return (
      <Tooltip title={`生效来源：${ap.source === 'conversation' ? '会话级覆盖' : '智能体级策略'}`}>
        <Tag color={ap.mode === 'all' ? 'purple' : 'gold'} style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>
          审批·{label}{ap.source === 'conversation' ? '（会话覆盖）' : ''}
        </Tag>
      </Tooltip>
    )
  })()
  // REQ-291：运行配置审计——当轮模型与推理参数（run.started 恒落；缺省键=跟随后端协议默认，不臆造）
  // REQ-311 A4：生效迭代上限（max_iteration_effective）入 chip
  const modelCfgChip = (() => {
    const started = run.events.find((e) => e.type === 'run.started')
    const d = started ? safeParse(started.data) : undefined
    if (!d) return null
    const temp = d.temperature ?? null
    const toks = d.max_tokens ?? null
    const maxIt = typeof d.max_iteration_effective === 'number' ? d.max_iteration_effective : null
    if (!d.model && temp == null && toks == null && maxIt == null) return null
    return (
      <Tooltip title={`当轮模型 ${d.model ?? '—'}；temperature ${temp ?? '后端默认'} / max_tokens ${toks ?? '后端默认'}（未设置=跟随后端协议默认）；迭代上限 ${maxIt ?? '—'}（生效值）`}>
        <Tag style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>
          {d.model ? `${d.model}` : '模型 —'}{temp != null ? ` · t=${temp}` : ''}{toks != null ? ` · ${toks}tok` : ''}{maxIt != null ? ` · 迭代≤${maxIt}` : ''}
        </Tag>
      </Tooltip>
    )
  })()
  // REQ-205/M40：工作流节点进度条带（workflow.node 事件推导——started=高亮进行/完成=✓；
  // 只读示意不引入编辑器，Q-7 口径不变）
  const wfStrip = useMemo(() => {
    const nodes = run.allEvents.filter((e) => e.type === 'workflow.node')
    if (nodes.length === 0) return null
    const states = new Map<string, { phase: string; index: number; total: number; mode: string }>()
    for (const e of nodes) {
      const d = safeParse(e.data)
      if (!d?.node) continue
      states.set(d.node, { phase: d.phase, index: d.index ?? 0, total: d.total ?? 0, mode: d.mode ?? '' })
    }
    const mode = nodes.length > 0 ? safeParse(nodes[0].data)?.mode ?? '' : ''
    return { mode, items: [...states.entries()] }
  }, [run.allEvents])
  // REQ-284①：流式输出归并段（列表主视图——delta 不再逐条渲染）
  const segs = useMemo(() => buildSegments(run.events), [run.events])
  return (
    <div style={{ marginBottom: 14, borderBottom: index > 0 ? '1px solid var(--oa-line)' : undefined }}>
      {wfStrip && (
        <div style={{ padding: '6px 10px', display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }} data-testid="wf-progress">
          {/* REQ-488：运行头彩 Tag 墙灰字化——仅失败/校验告警留色（REQ-483 视觉语言） */}
          <Typography.Text type="secondary" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>工作流 · {wfStrip.mode}</Typography.Text>
          {wfStrip.items.map(([name, st]) => (
            <Typography.Text key={name} type="secondary" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }} data-testid={`wf-node-${name}`}>
              {st.phase === 'completed' ? '✓ ' : '▶ '}{name}{st.index > 0 ? ` ${st.index}/${st.total}` : ''}
            </Typography.Text>
          ))}
        </div>
      )}
      <div style={{ background: 'var(--oa-bg-subtle)', padding: '6px 10px', display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
        <Typography.Text strong style={{ fontSize: 'var(--oa-fs-caption)' }}>运行 {index + 1}</Typography.Text>
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{fmtTime(run.startedAt)}</Typography.Text>
        {modelCfgChip}
        {approvalChip}
        {fin && (
          fin.type === 'run.error' ? (
            <Tag color="red" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>出错</Tag>
          ) : finState?.reason === 'verify_failed' ? (
            <Tag color="orange" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>{String(finState.reason)}</Tag>
          ) : (
            <Typography.Text type="secondary" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>{finState?.reason ? String(finState.reason) : '完成'}</Typography.Text>
          )
        )}
        {/* REQ-582/M397：创建时继承来源审计信号（直挂/项目转发两路 startData.workspace_defaults） */}
        {(() => {
          const started = run.allEvents.find((e) => e.type === 'run.started')
          const d = typeof started?.data === 'string' ? JSON.parse(started.data || '{}') : (started?.data ?? {})
          const wsd = d.engineering_defaults // REQ-638-cf06 T3：事件键随 wire 键切换
          return wsd?.engineering_id ? (
            <Tooltip title="创建时继承来源的运行审计信号（库/方案默认值写时复制自该工程）">
              <Tag style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }} data-testid={`ws-inherit-${run.runId}`}>
                ▦ 继承自工程《{wsd.engineering_name ?? wsd.engineering_id}》
              </Tag>
            </Tooltip>
          ) : null
        })()}
        {finState?.duration_ms != null && <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{finState.duration_ms}ms</Typography.Text>}
        {finState?.usage?.total_tokens != null && (
          <Tooltip title={`输入 ${finState.usage.input_tokens ?? '—'} / 输出 ${finState.usage.output_tokens ?? '—'}`}>
            <Typography.Text type="secondary" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>{finState.usage.total_tokens} tok</Typography.Text>
          </Tooltip>
        )}
        <span style={{ flex: 1 }} />
        {/* REQ-488：重放操作灰图标化（hover 提示）；REQ-555 导出灰图标（终态 run 回放文件） */}
        <Tooltip title="重放此运行">
          <Button size="small" type="text" aria-label="重放此运行" icon={<RollbackOutlined />} onClick={onReplay} />
        </Tooltip>
        <Tooltip title="导出此运行（回放文件）">
          <Button size="small" type="text" aria-label="导出此运行" icon={<DownloadOutlined />} onClick={() => onExport(run.runId)} />
        </Tooltip>
        {onEvaluate && run.finished && (
          <Tooltip title="质量评估（C4——Judge 三维归因，落档可回溯）">
            <Button size="small" type="text" aria-label="质量评估" loading={evaluating} icon={<AuditOutlined />} onClick={doEvaluate} />
          </Tooltip>
        )}
      </div>
      {/* REQ-388：C4 评估结果行（灰字——沿 REQ-494 视觉语言） */}
      {evalRes && (
        <div style={{ padding: '2px 10px 4px', display: 'flex', gap: 6, alignItems: 'baseline' }} data-testid={`run-eval-${run.runId}`}>
          <Tag color={evalRes.verdict === 'pass' ? 'green' : evalRes.verdict === 'partial' ? 'gold' : 'red'} style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>
            {evalRes.verdict === 'pass' ? '通过' : evalRes.verdict === 'partial' ? '部分' : '未过'} · {evalRes.score}/2
          </Tag>
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', flex: 1 }}>{evalRes.reason}</Typography.Text>
        </div>
      )}
      {evalErr && (
        <div style={{ padding: '2px 10px 4px' }}>
          <Typography.Text type="secondary" style={{ fontSize: "var(--oa-fs-caption)" }}>{evalErr}</Typography.Text>
        </div>
      )}
      {showTimeline && <TimelineStrip events={run.allEvents} />}
      <div style={{ padding: '4px 0' }}>
        {segs.map((seg, si) => {
          if (seg.kind === 'reasoning') {
            const key = `seg-r-${si}`
            const span = fmtDur(tsOf(seg.end) - tsOf(seg.start))
            return (
              <div key={key} style={{ padding: '3px 10px 3px' }}>
                <div style={{ display: 'flex', alignItems: 'baseline', gap: 6, cursor: 'pointer' }}
                  onClick={() => setOpenSeg((m) => ({ ...m, [key]: !m[key] }))}>
                  <Tag color="purple" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>思考</Tag>
                  <span style={{ fontSize: 'var(--oa-fs-caption)', flex: 1 }}>
                    深度思考 {seg.chars} 字 · {span} · {seg.items.length} 段流式
                    {seg.text ? ` · ${seg.text.replace(/\s+/g, ' ').slice(0, 60)}…` : ''}
                  </span>
                </div>
                {(openSeg[key] || expandAll) && seg.text && (
                  <pre style={{ margin: '2px 0 2px 34px', maxHeight: 300, overflow: 'auto', whiteSpace: 'pre-wrap', fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-2)', background: 'var(--oa-bg-subtle)', padding: 6, borderRadius: 6 }}>{seg.text}</pre>
                )}
              </div>
            )
          }
          if (seg.kind === 'message') {
            const span = fmtDur(tsOf(seg.end) - tsOf(seg.start))
            return (
              <div key={`seg-m-${si}`} style={{ padding: '3px 10px 3px' }}>
                <div style={{ display: 'flex', alignItems: 'baseline', gap: 6 }}>
                  <Tag color="blue" style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>正文</Tag>
                  <span style={{ fontSize: 'var(--oa-fs-caption)', flex: 1, color: 'var(--oa-fg-2)' }}>
                    流式输出 {seg.chars} 字 · {span}（正文全文以消息表为准，此处为输出时段）
                  </span>
                </div>
              </div>
            )
          }
          const e = seg.e
          const d = safeParse(e.data)
          const desc = describeEvent(e.type, d)
          const depth = e.type === 'subagent.enter' || e.type === 'subagent.exit' ? 1 : 0
          const dur = e.type === 'tool.result' && d?.duration_ms != null ? `${d.duration_ms}ms` : ''
          return (
            <div key={e.id} style={{ padding: '3px 10px 3px' }}>
              <div style={{ display: 'flex', alignItems: 'baseline', gap: 6, paddingLeft: depth * 16, cursor: 'pointer' }}
                onClick={() => setOpenId((m) => ({ ...m, [e.id]: !m[e.id] }))}>
                {/* REQ-488：类型标注灰字（告警/错误/拒绝留色 Tag）；source 标注灰字 */}
                {isAlertType(e.type) ? (
                  <Tag color={ALERT_COLOR[e.type]} style={{ margin: 0, fontSize: "var(--oa-fs-caption)" }}>{e.type}</Tag>
                ) : (
                  <span style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-3)', fontFamily: 'monospace' }}>{e.type}</span>
                )}
                <span style={{ fontSize: 'var(--oa-fs-caption)', flex: 1 }} className={desc.warn ? 'warn-text' : ''}>{desc.text}</span>
                {d?.source && <span style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-3)' }}>{String(d.source)}</span>}
                {dur && <span style={{ fontSize: 'var(--oa-fs-caption)', color: 'var(--oa-fg-2)' }}>{dur}</span>}
              </div>
              {(showRaw || openId[e.id]) && e.data && (
                <pre className="raw-json" style={{ margin: '2px 0 2px 34px', maxHeight: 240, overflow: 'auto' }}>{JSON.stringify(d ?? e.data, null, 2)}</pre>
              )}
            </div>
          )
        })}
      </div>
    </div>
  )
}
