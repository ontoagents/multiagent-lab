import { useEffect, useMemo, useState } from 'react'
import {
  Upload,
  Alert,
  Badge,
  Button,
  Card,
  Descriptions,
  Drawer,
  Empty,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Progress,
  Select,
  Space,
  Spin,
  Steps,
  Switch,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Typography,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import {
  ApiOutlined,
  DeleteOutlined,
  EditOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  PlusOutlined,
  ReloadOutlined,
  RightOutlined,
  ThunderboltOutlined,
  UploadOutlined,
} from '@ant-design/icons'
import { api } from '../../api/client'
import type { EngineStatus } from '../../api/client'
import type { Conversation, Ontology, RuntimeProfile } from '../../api/types'
import { useUI } from '../../store/ui'
import { StatusBadge } from './shared'
import { parseOntoHash, writeOntoHash } from './shared/ontoRoute'
import ConsumptionActions from './components/ConsumptionActions'
import { DRAWER_SIZES, drawerSizeProps } from '../../lib/layout'
import SparqlWorkbench from './components/SparqlWorkbench'
import InferenceComparePane from './components/InferenceComparePane'
import LifecyclePane from './components/LifecyclePane'
import TraceTable from './components/TraceTable'
import { useOntologies } from './shared/useOntoList'

// ---------------------------------------------------------------------------
// 本体运行（RuntimePage，REQ-104 ④）：按运行方式（引擎）分二级模块
//   Oxigraph（可用）| Fuseki（O6 后点亮）| Open Ontologies（引导页）| Cayley（P2 置灰）
//   方案卡片 + 三步向导（REQ-85）+ 详情 Drawer（日志/facade/SPARQL/透视/挂载）
//   正交红线：不调用任何写仓库接口（编辑本体去「本体资产」栏）
// ---------------------------------------------------------------------------

type EngineKey = 'oxigraph' | 'fuseki' | 'cayley'

/** 运行栏引擎选中项（模块内持久化） */
const ONTO_ENGINE_KEY = 'eino.onto.engineKey'

const ENGINES: { key: EngineKey; label: string; state: 'ok' | 'soon' | 'guide' | 'disabled'; desc: string }[] = [
  { key: 'oxigraph', label: 'Oxigraph', state: 'ok', desc: 'SPARQL 型 · 轻量快速（无推理）' },
  { key: 'fuseki', label: 'Fuseki', state: 'ok', desc: 'SPARQL 型 · RDFS/OWL 推理可配（O6）' },
  { key: 'cayley', label: 'Cayley', state: 'disabled', desc: '轻量内存图 · P2 可选（D-O5 v0.4）' },
]

const STATE_TAG: Record<EngineKey, { color: string; text: string }[]> = {
  oxigraph: [{ color: 'green', text: '可用' }],
  fuseki: [{ color: 'green', text: '可用' }, { color: 'blue', text: '推理' }],
  cayley: [{ color: 'default', text: 'P2' }],
}

// REQ-471：未安装引擎卡「下载」按钮的跳转页（官方 release / 镜像发行包目录）
const ENGINE_DOWNLOAD_URL: Partial<Record<EngineKey, string>> = {
  oxigraph: 'https://github.com/oxigraph/oxigraph/releases',
  fuseki: 'https://mirrors.pku.edu.cn/apache/jena/binaries/',
}

/** REQ-471：未安装 Tag 悬停提示（上次安装失败 / 后端 hint / 环境依赖与手动安装指引） */
function engineMissingTip(key: EngineKey, st: EngineStatus | null): { lines: string[] } {
  const lines: string[] = []
  if (st?.last_install_error) lines.push(`上次安装失败：${st.last_install_error}`)
  if (st?.hint) lines.push(st.hint)
  if (key === 'fuseki') {
    lines.push(
      '一键安装：官方发行包（pin 6.2.0，六源候选）自动下载解包到 data/bin，即时生效无需重启；运行需 JDK 17+。',
      '网络受限可点「下载」到镜像页手动下载发行包（浏览器下载自带断点续传），再用「上传」安装（tar.gz / zip）。'
    )
  } else {
    lines.push(
      '一键安装：官方 release（pin v0.5.11）按当前平台自动选择，写入 data/bin 即时生效，无需重启服务。',
      '也可点「下载」到 GitHub Releases 手动下载后放入 data/bin。'
    )
  }
  return { lines }
}

function readEngineKey(): EngineKey {
  const v = localStorage.getItem(ONTO_ENGINE_KEY)
  return v === 'fuseki' || v === 'cayley' ? (v as EngineKey) : 'oxigraph'
}

/** last_error 关键词 → 友好预检文案（D-O9：engines 预检段未提供前的兜底） */
function friendlyEngineError(err?: string): string | null {
  if (!err) return null
  if (err.includes('未找到 fuseki-server') || err.includes('FUSEKI_BIN'))
    return 'Fuseki 未就绪：请下载 apache-jena-fuseki 并解压，设置 FUSEKI_BIN 指向 fuseki-server 启动脚本（需 JDK 17+），重启 runtimed。'
  if (err.includes('未找到 java'))
    return 'Java 未就绪：Fuseki 为 Java 进程（需 JDK 17+），请安装 JDK 并加入 PATH 或设置 FUSEKI_JAVA。'
  if (err.includes('未找到引擎可执行文件') || err.includes('OXIGRAPH_BIN'))
    return '引擎可执行文件缺失：请安装 oxigraph_server 并加入 PATH（或设置 OXIGRAPH_BIN），详见部署文档。'
  if (err.includes('未注册'))
    return '引擎未注册：runtimed 启动时未探测到对应引擎二进制，请检查 FUSEKI_BIN / OXIGRAPH_BIN 配置后重启。'
  if (err.includes('address already in use') || err.includes('bind'))
    return '端口被占用：请更换方案端口后重试。'
  if (err.includes('load') && err.includes('失败'))
    return '本体数据装载失败：请检查所选本体是否可导出 TTL（自建本体先在「本体资产 → TTL 导出」确认）。'
  // REQ-310/M114：映射补全——拉取 404（本体已删/负例夹具残留）与 sidecar 导出链路
  if (/拉取本体 .+ 失败: 404/.test(err))
    return '所选本体已不存在（已被删除）：请删除该运行方案，或编辑方案更换本体后重试。'
  if (err.includes('sidecar') || err.includes('导出失败'))
    return 'TTL 导出链路异常：请检查构建平面 sidecar 环境（python3 + rdflib，SIDECAR_PYTHON / SIDECAR_SCRIPT），详见部署文档 16 号。'
  // REQ-310：兜底显示原始错误摘要（不再落到含糊通用文案）
  const raw = err.replace(/\s+/g, ' ').trim()
  return `未映射错误——原始信息：${raw.length > 160 ? raw.slice(0, 160) + '…' : raw}`
}

/** REQ-310：相对时间（错误发生多久之前） */
function relTime(iso?: string): string | null {
  if (!iso) return null
  const t = new Date(iso.includes('T') ? iso : iso.replace(' ', 'T') + 'Z').getTime()
  if (Number.isNaN(t)) return iso
  const mins = Math.max(0, Math.round((Date.now() - t) / 60000))
  if (mins < 1) return '刚刚'
  if (mins < 60) return `${mins} 分钟前`
  const h = Math.round(mins / 60)
  if (h < 24) return `${h} 小时前`
  return `${Math.round(h / 24)} 天前`
}

export default function RuntimePage() {
  const { showToast } = useUI()
  // REQ-470：hash 优先恢复引擎（#/onto/runtime/{engine}），无 hash 回落 localStorage 记忆
  const [engineKey, setEngineKey] = useState<EngineKey>(() => {
    const r = parseOntoHash()
    if (r?.col === 'runtime' && r.engine) return r.engine as EngineKey
    return readEngineKey()
  })
  const [lifecycleOpen, setLifecycleOpen] = useState(false) // REQ-155 阶段二：生命周期面板
  // REQ-146 引擎自检：oxigraph/fuseki 缺失时导航 Tag 显异常，引擎卡片给一键安装入口
  const [engineStatuses, setEngineStatuses] = useState<EngineStatus[]>([])
  // REQ-471：安装任务乐观态（点击卡片「安装」即置位，轮询翻 installed/失败留痕后解除）
  const [installingEngine, setInstallingEngine] = useState<EngineKey | null>(null)
  const [uploadingEngine, setUploadingEngine] = useState<EngineKey | null>(null)

  useEffect(() => {
    const sync = () => setEngineKey(readEngineKey())
    window.addEventListener('onto-sidebar-change', sync)
    return () => window.removeEventListener('onto-sidebar-change', sync)
  }, [])

  // REQ-470：后退/前进按 hash 恢复引擎
  useEffect(() => {
    const onPop = () => {
      const r = parseOntoHash()
      if (r?.col === 'runtime' && r.engine) {
        localStorage.setItem(ONTO_ENGINE_KEY, r.engine)
        setEngineKey(r.engine as EngineKey)
      }
    }
    window.addEventListener('popstate', onPop)
    window.addEventListener('hashchange', onPop) // REQ-470：同文档 hash 导航同应用
    return () => {
      window.removeEventListener('popstate', onPop)
      window.removeEventListener('hashchange', onPop)
    }
  }, [])

  const loadEngines = () => {
    api
      .listEngines()
      .then((r) => setEngineStatuses(r.engines ?? []))
      .catch(() => setEngineStatuses([]))
  }
  useEffect(loadEngines, [])
  // REQ-467/M267：引擎轮询挂可见性感知——后台标签页暂停（恢复可见即拉一次补齐）
  useEffect(() => {
    let t: ReturnType<typeof setInterval> | undefined
    const start = () => {
      if (t === undefined && document.visibilityState === 'visible') {
        loadEngines()
        t = setInterval(loadEngines, 5000)
      }
    }
    const stop = () => {
      if (t !== undefined) {
        clearInterval(t)
        t = undefined
      }
    }
    const onVis = () => (document.visibilityState === 'visible' ? start() : stop())
    document.addEventListener('visibilitychange', onVis)
    start()
    return () => {
      document.removeEventListener('visibilitychange', onVis)
      stop()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- loadEngines 稳定引用（组件内闭包 setState）
  }, [])

  const engineStatus = (key: EngineKey): EngineStatus | null => engineStatuses.find((e) => e.engine === key) ?? null

  // 安装任务终态复位：目标引擎已命中 / 上次安装报错时解除 loading（轮询由 5s loadEngines 驱动）
  useEffect(() => {
    if (!installingEngine) return
    const st = engineStatuses.find((x) => x.engine === installingEngine)
    if (st?.installed || st?.last_install_error) setInstallingEngine(null)
    // eslint-disable-next-line react-hooks/exhaustive-deps -- engineStatuses 即依赖源
  }, [installingEngine, engineStatuses])

  // REQ-471：引擎卡片「安装」一键安装（原分组页 Alert 内入口上移；按卡片引擎而非当前选中引擎）
  const startInstall = (key: EngineKey) => {
    setInstallingEngine(key)
    api
      .installEngine(key)
      .then(() =>
        showToast(key === 'fuseki' ? '已开始后台下载安装（发行包约 220MB，支持断点续传），完成后状态自动刷新' : '已开始后台下载安装（约 20MB），完成后状态自动刷新')
      )
      .catch((e: any) => {
        showToast(e.message, 'err')
        setInstallingEngine(null)
      })
  }

  // REQ-307 手动路径（REQ-471 收进引擎卡片）：使用方自行下载发行包 → 上传 → 服务端解包落位（同步秒级）
  const uploadInstall = (key: EngineKey, f: File) => {
    setUploadingEngine(key)
    api
      .installEngineFile(key, f)
      .then((r) => showToast(`安装完成：${(r.files ?? []).map((x) => x.split('/').pop()).join('、')} 已写入 data/bin（即时生效）`))
      .catch((e: any) => showToast(e.message, 'err'))
      .finally(() => {
        setUploadingEngine(null)
        loadEngines()
      })
  }

  const select = (key: EngineKey) => {
    localStorage.setItem(ONTO_ENGINE_KEY, key)
    setEngineKey(key)
    // REQ-470：引擎切换进历史栈
    writeOntoHash({ col: 'runtime', engine: key, ontologyId: parseOntoHash()?.ontologyId })
  }

  return (
    <div className="work-main">
      <div className="work-head">
        <div className="work-head-text">
          <div className="work-head-title">
            <Typography.Title level={4} style={{ margin: 0 }}>
              本体运行
            </Typography.Title>
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>按运行方式分组</Typography.Text>
          </div>
          <p className="work-head-desc">
            运行方案是仓库内容的「部署视图」：同一本体可被多套方案加载；方案停止/删除不影响仓库资产；本体更新后需在方案上显式重载。
          </p>
          {/* REQ-490：生命周期钮入工具行形态（primary ghost 大钮退役） */}
          <Button
            size="small"
            icon={<ThunderboltOutlined />}
            onClick={() => setLifecycleOpen(true)}
            style={{ marginTop: 8 }}
          >
            生命周期（plan / apply）
          </Button>
        </div>
      </div>
      <LifecyclePane open={lifecycleOpen} onClose={() => setLifecycleOpen(false)} />

      <div className="onto-engine-nav">
        {ENGINES.map((e) => {
          // REQ-146：managed 引擎（oxigraph/fuseki）本地无启动程序时 Tag 显异常（安装中转橙）
          // REQ-471：安装/下载/上传入口收进卡片右侧，未安装 Tag 提示 Tooltip 化，安装进度卡片下内联
          const st = engineStatus(e.key)
          const isManaged = e.key === 'oxigraph' || e.key === 'fuseki'
          const missing = isManaged && !!st && !st.installed
          const installingNow = isManaged && (installingEngine === e.key || !!st?.installing)
          const canAct = isManaged && missing && !installingNow && !!st?.installable
          const pct = st?.install_progress
          const tip = engineMissingTip(e.key, st)
          return (
            <div
              key={e.key}
              role="button"
              tabIndex={e.state === 'disabled' ? -1 : 0}
              aria-disabled={e.state === 'disabled'}
              className={`onto-engine-item${engineKey === e.key ? ' active' : ''}${e.state === 'disabled' ? ' disabled' : ''}`}
              onClick={() => e.state !== 'disabled' && select(e.key)}
              onKeyDown={(ev) => {
                if (e.state !== 'disabled' && ev.target === ev.currentTarget && (ev.key === 'Enter' || ev.key === ' ')) {
                  ev.preventDefault()
                  select(e.key)
                }
              }}
            >
              <span className="onto-engine-top">
                <span className="onto-engine-label">{e.label}</span>
                {/* REQ-490：引擎状态标注灰字化——未安装/安装中属异常态留色 Tag，可用/推理为正常态灰字 */}
                {missing ? (
                  <Tooltip title={<div>{tip.lines.map((l, i) => <div key={i}>{l}</div>)}</div>}>
                    <Tag
                      color={installingNow ? 'orange' : 'red'}
                      style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px', padding: '0 4px', cursor: 'help' }}
                      data-testid={`engine-state-${e.key}`}
                    >
                      {installingNow ? '安装中' : '未安装'}
                    </Tag>
                  </Tooltip>
                ) : (
                  STATE_TAG[e.key].map((t) => (
                    <Typography.Text key={t.text} type="secondary" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px' }}>
                      {t.text}
                    </Typography.Text>
                  ))
                )}
              </span>
              {canAct && (
                <span className="onto-engine-actions" onClick={(ev) => ev.stopPropagation()} onKeyDown={(ev) => ev.stopPropagation()}>
                  <Button size="small" type="primary" data-testid={`engine-install-${e.key}`} onClick={() => startInstall(e.key)}>
                    安装
                  </Button>
                  <Button size="small" data-testid={`engine-download-${e.key}`} onClick={() => window.open(ENGINE_DOWNLOAD_URL[e.key], '_blank', 'noopener')}>
                    下载
                  </Button>
                  {e.key === 'fuseki' && (
                    <Tooltip title="已自行下载发行包（tar.gz / zip）？点此上传安装（REQ-307 手动路径）">
                      <Upload
                        accept=".tar.gz,.tgz,.zip"
                        showUploadList={false}
                        disabled={uploadingEngine === e.key}
                        beforeUpload={(f) => {
                          uploadInstall(e.key, f)
                          return false
                        }}
                      >
                        <Button size="small" icon={<UploadOutlined />} loading={uploadingEngine === e.key} data-testid="fuseki-upload-install" aria-label="上传发行包安装" />
                      </Upload>
                    </Tooltip>
                  )}
                </span>
              )}
              {installingNow && (
                <span className="onto-engine-progress" data-testid={`engine-progress-${e.key}`}>
                  {typeof pct === 'number' ? (
                    <Progress percent={Math.min(100, Math.round(pct))} size="small" status="active" />
                  ) : (
                    <span className="onto-engine-progress-text">
                      <Spin size="small" /> 后台下载安装中…
                    </span>
                  )}
                </span>
              )}
              <span className="onto-engine-desc">{e.desc}</span>
            </div>
          )
        })}
      </div>

      <EngineProfilesPage engine={engineKey} engineStatus={engineStatus(engineKey)} />
    </div>
  )
}

// ---------------------------------------------------------------------------
// 引擎分组页（Oxigraph；Fuseki 交付后共用模板）
// ---------------------------------------------------------------------------


// REQ-234①/M61：装载质量快照低分警示（只警示不阻断——快照由启动异步快评写入，
// overall<80 或存在 error 级命中即橙标；无快照/解析失败静默不显示）。
function qualityWarn(p: RuntimeProfile): { label: string; tip: string } | null {
  if (!p.loaded_quality) return null
  try {
    const q = JSON.parse(p.loaded_quality) as Record<string, { overall?: number; error_count?: number; warning_count?: number }>
    const entries = Object.entries(q)
    if (entries.length === 0) return null
    const worst = entries.sort((a, b) => (a[1].overall ?? 100) - (b[1].overall ?? 100))[0]
    const [oid, v] = worst
    const errs = v.error_count ?? 0
    if ((v.overall ?? 100) < 80 || errs > 0) {
      return {
        label: `质量 ${Math.round(v.overall ?? 0)}`,
        tip: `本体 ${oid} 装载质量分 ${Math.round(v.overall ?? 0)}（error ${errs} / warning ${v.warning_count ?? 0}）——仅警示不阻断；详情见本体资产「质量卡」页签`,
      }
    }
    return null
  } catch {
    return null
  }
}

// REQ-239/M65：draft 装载警示（只警示不阻断——loaded_status 由启动时元数据快照写入；
// 有 draft 本体即提示，published 不显示。无快照（旧运行平面/未重启）静默不显示）。
function draftWarn(p: RuntimeProfile): { label: string; tip: string } | null {
  if (!p.loaded_status) return null
  try {
    const q = JSON.parse(p.loaded_status) as Record<string, { status?: string; version_name?: string }>
    const drafts = Object.entries(q).filter(([, v]) => v.status === 'draft')
    if (drafts.length === 0) return null
    const names = drafts.map(([oid, v]) => `${oid}${v.version_name ? `（曾发布 ${v.version_name}）` : ''}`).join('、')
    return {
      label: `draft 装载 ×${drafts.length}`,
      tip: `装载了未发布本体：${names}——建议到本体资产发布后再装载（仅警示不阻断）`,
    }
  } catch {
    return null
  }
}

function EngineProfilesPage({
  engine,
  engineStatus,
}: {
  engine: EngineKey
  engineStatus: EngineStatus | null
}) {
  const { showToast } = useUI()
  const [profiles, setProfiles] = useState<RuntimeProfile[]>([])
  const { ontos, loading: ontosLoading, err: ontosErr, reload: reloadOntoList } = useOntologies() // REQ-467：本体清单单源
  const [targetId, setTargetId] = useState(() => parseOntoHash()?.ontologyId ?? null)
  useEffect(() => {
    const sync = () => {
      const r = parseOntoHash()
      if (r?.col === 'runtime') setTargetId(r.ontologyId ?? null)
    }
    window.addEventListener('popstate', sync)
    window.addEventListener('hashchange', sync)
    return () => {
      window.removeEventListener('popstate', sync)
      window.removeEventListener('hashchange', sync)
    }
  }, [])
  const target = ontos.find((o) => o.id === targetId)
  const [profilesErr, setProfilesErr] = useState(false)
  const [busyId, setBusyId] = useState<string | null>(null)
  const [wizardOpen, setWizardOpen] = useState(false)
  const [detailId, setDetailId] = useState<string | null>(null)
  // REQ-461/M261：被引用面板深链（eino.onto.runtime.focus）——profiles 载入后自动打开方案详情
  useEffect(() => {
    const focus = localStorage.getItem('eino.onto.runtime.focus')
    if (focus && profiles.some((p) => p.id === focus)) {
      localStorage.removeItem('eino.onto.runtime.focus')
      setDetailId(focus)
    }
  }, [profiles])
  const [editId, setEditId] = useState<string | null>(null)

  const reload = () => {
    api
      .listRuntimeProfiles()
      .then((ps) => {
        setProfiles(ps)
        setProfilesErr(false)
      })
      .catch(() => {
        setProfiles([])
        setProfilesErr(true)
      })
  }

  // REQ-384/M180：路由歧义观测（同本体多运行方案命中——确定序已保证可复现，此处仅提示收敛）
  const [routeAmbigs, setRouteAmbigs] = useState<{ ontology_id: string; profiles: { id: string; name: string }[]; resolved_profile_id: string }[]>([])
  const loadAmbigs = () => api.routeAmbiguities().then((r) => setRouteAmbigs(r.ambiguities ?? [])).catch(() => setRouteAmbigs([]))

  useEffect(() => {
    reload()
    loadAmbigs()
    reloadOntoList() // REQ-467：本体清单单源（缓存优先）
  }, [])

  // 运行分组页 5s 轮询（14 v0.3 §6 刷新策略）；REQ-467：挂可见性感知（后台暂停，恢复即拉）
  useEffect(() => {
    let t: ReturnType<typeof setInterval> | undefined
    const tick = () => {
      reload()
      loadAmbigs()
    }
    const start = () => {
      if (t === undefined && document.visibilityState === 'visible') {
        tick()
        t = setInterval(tick, 5000)
      }
    }
    const stop = () => {
      if (t !== undefined) {
        clearInterval(t)
        t = undefined
      }
    }
    const onVis = () => (document.visibilityState === 'visible' ? start() : stop())
    document.addEventListener('visibilitychange', onVis)
    start()
    return () => {
      document.removeEventListener('visibilitychange', onVis)
      stop()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- reload/loadAmbigs 稳定引用
  }, [])

  const mine = useMemo(() => profiles.filter((p) => (p.engine ?? 'oxigraph') === engine && (!targetId || p.ontology_ids?.includes(targetId))), [profiles, engine, targetId])
  const detail = mine.find((p) => p.id === detailId) ?? null
  const editing = mine.find((p) => p.id === editId) ?? null
  const anyError = mine.some((p) => p.status === 'error' && p.last_error)
  // REQ-146：本地无引擎启动程序 → 引擎不可用（导航引擎卡已显异常与安装入口，此处仅在方案卡上标记）
  const engineMissing = !!engineStatus && !engineStatus.installed

  const act = async (id: string, fn: () => Promise<unknown>, ok: string) => {
    setBusyId(id)
    try {
      await fn()
      showToast(ok)
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setBusyId(null)
      reload()
    }
  }

  const remove = async (id: string) => {
    try {
      await api.deleteRuntimeProfile(id)
      showToast('运行方案已删除')
      reload()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  const ontoName = (id: string) => ontos.find((o) => o.id === id)?.name ?? id

  return (
    <>
      {targetId && (
        <Alert
          style={{ marginBottom: 12 }}
          type={ontosErr || !ontosLoading && !target ? 'warning' : 'info'}
          showIcon
          title={target ? `当前本体：${target.name}（v${target.version ?? '—'}）` : ontosErr ? '本体清单加载失败' : ontosLoading ? '正在读取本体…' : '当前清单中未找到目标本体'}
          description="下方显示此本体在当前引擎的相关方案；创建后需显式启动才能用于对话查询。"
          action={<Space wrap>
            <Button size="small" disabled={!target || !!ontosErr || profilesErr} onClick={() => setWizardOpen(true)}>为此本体创建方案</Button>
            {ontosErr && <Button size="small" onClick={reloadOntoList}>重试本体清单</Button>}
            <Button size="small" onClick={() => { setTargetId(null); writeOntoHash({ col: 'runtime', engine }) }}>查看全部方案</Button>
          </Space>}
        />
      )}
      {profilesErr && (
        <Alert
          type="warning"
          showIcon
          data-testid="runtime-plane-unreachable"
          title="运行平面暂不可达，无法读取运行方案"
          description={
            // REQ-468：错误文案三要素（发生了什么/可能原因/下一步，17 号 §9 口径）——
            // 技术变量名撤出主文案，收进「运维排查」悬停
            <div style={{ fontSize: 'var(--oa-fs-caption)' }}>
              <div>发生了什么：运行平面服务未响应，方案列表与状态读取失败（下方「暂无方案」类提示在此状态下不可信）。</div>
              <div>可能原因：runtime-manager 未启动、正在启动中，或网络/端口未就绪。</div>
              <div>
                下一步：确认运行平面已启动后点击「重试」；恢复前请勿依据空列表做删除类操作。
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', marginLeft: 6 }}>
                  <Tooltip title="RUNTIME_MGR_URL（默认 :8090，runtime-manager 服务地址）——本机开发栈随 run-dev.sh 启动">
                    运维排查 ⓘ
                  </Tooltip>
                </Typography.Text>
              </div>
            </div>
          }
          action={
            <Button size="small" icon={<ReloadOutlined />} onClick={reload} aria-label="重试加载方案">
              重试
            </Button>
          }
        />
      )}
      {routeAmbigs.length > 0 && (
        <Alert
          type="warning"
          showIcon
          data-testid="route-ambiguity-alert"
          title={`路由歧义：${routeAmbigs.length} 个本体被多个运行方案同时加载（REQ-384）`}
          description={`工具调用路由按「创建最早」确定序执行（可复现），建议停用多余方案收敛：${routeAmbigs
            .map((a) => `${a.ontology_id.slice(0, 8)} → ${a.resolved_profile_id.slice(0, 8)}（共 ${a.profiles.length} 方案）`)
            .join('；')}。facade 归属缓存换绑最迟 60s 收敛。`}
        />
      )}
      {anyError && (() => {
        // REQ-310/M114：错误汇总语义（去「预检」）——受影响方案数+最近失败时间+首个方案友好文案
        const errs = mine.filter((p) => p.status === 'error' && p.last_error)
        const latest = errs.map((p) => p.last_error_at ?? '').sort().reverse()[0]
        const first = errs[0]
        const friendly = friendlyEngineError(first?.last_error)
        return (
          <Alert
            type="error"
            showIcon
            title={`运行方案错误汇总（${errs.length} 个方案处于错误态${relTime(latest) ? ` · 最近失败于 ${relTime(latest)}` : ''}）`}
            description={
              friendly
                ? `「${first?.name ?? ''}」：${friendly}`
                : '存在错误状态的方案，悬停状态徽标查看详情。'
            }
          />
        )
      })()}

      <div className="onto-sec" style={{ marginTop: 0 }}>
        <span className="onto-sec-title">{ENGINES.find((e) => e.key === engine)?.label} 运行方案（{mine.length}）</span>
        <span className="hit-spacer" />
        <Button size="small" icon={<ReloadOutlined />} onClick={reload}>
          刷新
        </Button>
        <Button type="primary" size="small" icon={<PlusOutlined />} onClick={() => setWizardOpen(true)}>
          新建方案
        </Button>
      </div>

      {mine.length === 0 ? (
        // REQ-468：错误×空态互斥——平面不可达时不再呈现「暂无运行方案」（分不清真无/加载失败）
        profilesErr ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="运行方案列表暂不可用（见上方告警）——恢复后点击「重试」读取" data-testid="runtime-empty-unreachable" />
        ) : (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="该引擎暂无运行方案；点击「新建方案」创建（勾选本体集合 → 配置细节 → 启动）" />
        )
      ) : (
        <div className="onto-profile-grid">
          {mine.map((p) => (
            <div className="onto-profile-card" key={p.id}>
              <div className="onto-profile-head">
                <span className="onto-profile-name" title={p.name}>
                  {p.name}
                </span>
                <StatusBadge p={p} />
                {p.status === 'starting' && <Spin size="small" />}
              </div>
              <div className="onto-profile-meta">
                <span>引擎 {p.engine ?? '—'}</span>
                {engineMissing && (
                  <Tooltip title="引擎未安装，启动将失败——请在上方引擎卡片点「安装」一键安装（REQ-471）">
                    <Tag color="red" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px', padding: '0 4px', cursor: 'help' }}>
                      引擎缺失
                    </Tag>
                  </Tooltip>
                )}
                {qualityWarn(p) && (
                  <Tooltip title={qualityWarn(p)!.tip}>
                    <Tag color="orange" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px', padding: '0 4px' }}>
                      {qualityWarn(p)!.label}
                    </Tag>
                  </Tooltip>
                )}
                {/* REQ-239/M65：draft 装载警示（发布态语义——方案装载了未发布本体；仅警示不阻断） */}
                {draftWarn(p) && (
                  <Tooltip title={draftWarn(p)!.tip}>
                    <Tag color="gold" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)', lineHeight: '16px', padding: '0 4px' }}>
                      {draftWarn(p)!.label}
                    </Tag>
                  </Tooltip>
                )}
                <span className="dot">·</span>
                <span>端口 {p.port ?? '—'}</span>
                {typeof p.pid === 'number' && (
                  <>
                    <span className="dot">·</span>
                    <span>PID {p.pid}</span>
                  </>
                )}
              </div>
              <div className="onto-profile-ontos">
                {/* REQ-490：已载本体 Tag 顿号灰字 */}
                {(p.ontology_ids ?? []).length === 0 ? (
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>未加载本体</Typography.Text>
                ) : (
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                    {(p.ontology_ids ?? []).map((oid) => ontoName(oid)).join('、')}
                  </Typography.Text>
                )}
              </div>
              <div className="onto-profile-ops">
                {/* REQ-490：方案卡 6 link 钮灰图标化（hover 提示承载语义） */}
                {(p.status === 'created' || p.status === 'stopped' || p.status === 'error') && (
                  <Tooltip title="启动">
                    <Button
                      type="text"
                      size="small"
                      aria-label="启动"
                      icon={<PlayCircleOutlined />}
                      loading={busyId === p.id}
                      onClick={() => act(p.id, () => api.startRuntimeProfile(p.id), '已请求启动')}
                    />
                  </Tooltip>
                )}
                {(p.status === 'running' || p.status === 'starting') && (
                  <Tooltip title="停止">
                    <Button
                      type="text"
                      size="small"
                      aria-label="停止"
                      icon={<PauseCircleOutlined />}
                      loading={busyId === p.id}
                      onClick={() => act(p.id, () => api.stopRuntimeProfile(p.id), '已停止')}
                    />
                  </Tooltip>
                )}
                <Tooltip title="重载——仓库本体更新后显式生效">
                  <Button
                    type="text"
                    size="small"
                    aria-label="重载"
                    icon={<ReloadOutlined />}
                    loading={busyId === p.id}
                    onClick={() => act(p.id, () => api.reloadRuntimeProfile(p.id), '已请求重载')}
                  />
                </Tooltip>
                {/* REQ-147：停止态编辑（更换加载本体）；running/starting 置灰（后端语义为更新即先停，UI 不主动停） */}
                {p.status === 'running' || p.status === 'starting' ? (
                  <Tooltip title="运行中：先停止再编辑">
                    <Button type="text" size="small" aria-label="编辑（先停止）" icon={<EditOutlined />} disabled />
                  </Tooltip>
                ) : (
                  <Tooltip title="编辑">
                    <Button type="text" size="small" aria-label="编辑" icon={<EditOutlined />} onClick={() => setEditId(p.id)} />
                  </Tooltip>
                )}
                <Tooltip title="详情">
                  <Button type="text" size="small" aria-label="详情" icon={<RightOutlined />} onClick={() => setDetailId(p.id)} />
                </Tooltip>
                <Popconfirm
                  title={`删除运行方案「${p.name}」？`}
                  description="运行中将先停止再删除；不影响本体仓库资产。"
                  okText="删除"
                  okButtonProps={{ danger: true }}
                  cancelText="取消"
                  onConfirm={() => remove(p.id)}
                >
                  <Tooltip title="删除">
                    <Button type="text" size="small" danger aria-label="删除" icon={<DeleteOutlined />} />
                  </Tooltip>
                </Popconfirm>
              </div>
            </div>
          ))}
        </div>
      )}

      <ProfileWizard
        open={wizardOpen}
        engine={engine}
        ontos={ontos}
        initialOntologyId={target?.id}
        onClose={() => setWizardOpen(false)}
        onCreated={(profile) => {
          setWizardOpen(false)
          setProfiles((ps) => [...ps.filter((p) => p.id !== profile.id), profile])
          if (targetId && !profile.ontology_ids?.includes(targetId)) {
            setTargetId(null)
            writeOntoHash({ col: 'runtime', engine })
          }
          setDetailId(profile.id)
          reload()
        }}
      />

      <ProfileEdit
        open={!!editing}
        profile={editing}
        ontos={ontos}
        onClose={() => setEditId(null)}
        onSaved={() => {
          setEditId(null)
          reload()
        }}
      />

      <ProfileDetail
        profile={detail}
        profiles={profiles}
        profilesErr={profilesErr}
        onClose={() => setDetailId(null)}
        onChanged={reload}
      />
    </>
  )
}

// ---------------------------------------------------------------------------
// 编辑运行方案（REQ-147）：stopped/created/error 态改名称与本体集合；引擎/端口只读
// ---------------------------------------------------------------------------

function ProfileEdit({
  open,
  profile,
  ontos,
  onClose,
  onSaved,
}: {
  open: boolean
  profile: RuntimeProfile | null
  ontos: Ontology[]
  onClose: () => void
  onSaved: () => void
}) {
  const { showToast } = useUI()
  const [name, setName] = useState('')
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (open && profile) {
      setName(profile.name)
      setSelectedIds([...(profile.ontology_ids ?? [])])
    }
  }, [open, profile])

  const save = async () => {
    if (!profile) return
    if (!name.trim()) {
      showToast('请输入方案名称', 'err')
      return
    }
    if (selectedIds.length === 0) {
      showToast('请至少勾选一个本体', 'err')
      return
    }
    setBusy(true)
    try {
      // 端口原样回传保持不变；config 不传（后端 orDefault 保留原值）
      await api.updateRuntimeProfile(profile.id, {
        name: name.trim(),
        ontology_ids: selectedIds,
        port: profile.port ?? 0,
      })
      showToast('方案已更新；下次启动按新本体集合装载（REQ-87 显式重载语义不变）')
      onSaved()
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      centered
      title={`编辑运行方案 · ${profile?.name ?? ''}`}
      width={560}
      onCancel={onClose}
      footer={
        <Space>
          <Button onClick={onClose}>取消</Button>
          <Button type="primary" loading={busy} onClick={save}>
            保存
          </Button>
        </Space>
      }
    >
      {profile && (
        <Space direction="vertical" style={{ width: '100%' }} size={10}>
          {/* REQ-490：info Alert 降灰字一行 */}
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginBottom: 8, lineHeight: 1.7 }}>
            {`引擎 ${profile.engine ?? '—'} 与端口 ${profile.port ? profile.port : '自动分配'} 不可修改（引擎换型=删建方案；端口影响挂载稳定性）。保存后下次启动按新本体集合装载。`}
          </Typography.Text>
          <div className="onto-csv-field">
            <span className="cfg-label">方案名称</span>
            <Input value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="onto-csv-field">
            <span className="cfg-label">加载的本体集合（多选，来自构建平面仓库）</span>
            <Select
              mode="multiple"
              showSearch
              optionFilterProp="label"
              style={{ width: '100%' }}
              placeholder="选择本体（可多选）"
              value={selectedIds}
              onChange={setSelectedIds}
              options={ontos.map((o) => ({ value: o.id, label: `${o.name}（v${o.version ?? '—'} · 概念 ${o.n_concepts ?? 0}）` }))}
            />
          </div>
        </Space>
      )}
    </Modal>
  )
}

// ---------------------------------------------------------------------------
// 新建/编辑向导（Steps 三步，REQ-85）：①运行时类型 ②本体集合 ③细节参数
// ---------------------------------------------------------------------------

function ProfileWizard({
  open,
  engine,
  ontos,
  initialOntologyId,
  onClose,
  onCreated,
}: {
  open: boolean
  engine: EngineKey
  ontos: Ontology[]
  initialOntologyId?: string
  onClose: () => void
  onCreated: (profile: RuntimeProfile) => void
}) {
  const { showToast } = useUI()
  const [step, setStep] = useState(0)
  const [name, setName] = useState('')
  const [port, setPort] = useState<number | null>(null)
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [reasoning, setReasoning] = useState(false)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (open) {
      setStep(0)
      setName(initialOntologyId ? `${ontos.find((o) => o.id === initialOntologyId)?.name ?? '本体'} · ${engine}` : '')
      setPort(null)
      setSelectedIds(initialOntologyId ? [initialOntologyId] : [])
      setReasoning(false)
    }
  }, [open])

  const create = async () => {
    if (!name.trim()) {
      showToast('请输入方案名称', 'err')
      setStep(2)
      return
    }
    if (selectedIds.length === 0) {
      showToast('请至少勾选一个本体', 'err')
      setStep(1)
      return
    }
    setBusy(true)
    try {
      // O6：fuseki 推理开关落 config.reasoning（启动时 Manager 读取并传引擎）
      const cfg = engine === 'fuseki' ? JSON.stringify({ reasoning }) : undefined
      const profile = await api.createRuntimeProfile({
        name: name.trim(),
        engine,
        ontology_ids: selectedIds,
        ...(port ? { port } : {}),
        ...(cfg ? { config: cfg } : {}),
      })
      showToast('运行方案已创建（启动后生效）')
      onCreated(profile)
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      centered
      title={`新建运行方案 · ${ENGINES.find((e) => e.key === engine)?.label}`}
      width={640}
      onCancel={onClose}
      footer={
        <Space>
          <Button onClick={onClose}>取消</Button>
          {step > 0 && <Button onClick={() => setStep(step - 1)}>上一步</Button>}
          {step < 2 && (
            <Button type="primary" onClick={() => setStep(step + 1)}>
              下一步
            </Button>
          )}
          {step === 2 && (
            <Button type="primary" loading={busy} onClick={create}>
              创建方案
            </Button>
          )}
        </Space>
      }
    >
      <Steps
        size="small"
        current={step}
        onChange={setStep}
        items={[{ title: '运行时类型' }, { title: '本体集合' }, { title: '细节参数' }]}
        style={{ marginBottom: 16 }}
      />
      {step === 0 && (
        <Space direction="vertical" style={{ width: '100%' }} size={8}>
          {/* REQ-490：info Alert 降灰字一行 */}
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginBottom: 8 }}>{`本分组内固定为 ${engine}（Oxigraph 轻量无推理；Fuseki 支持 RDFS/OWL 推理开关）。`}</Typography.Text>
          <div className="onto-wizard-engine">
            <Tag color="green" style={{ margin: 0 }}>{engine}</Tag>
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
              {ENGINES.find((e) => e.key === engine)?.desc}
            </Typography.Text>
          </div>
        </Space>
      )}
      {step === 1 && (
        <>
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginBottom: 8 }}>
            勾选要加载的本体集合（来自构建平面仓库；自建本体需先在「本体资产 → TTL 导出」确认可导出）。
          </Typography.Text>
          <Select
            mode="multiple"
            optionFilterProp="label"
            style={{ width: '100%' }}
            placeholder="选择本体（可多选）"
            value={selectedIds}
            onChange={setSelectedIds}
            options={ontos.map((o) => ({ value: o.id, label: `${o.name}（v${o.version ?? '—'} · 概念 ${o.n_concepts ?? 0}）` }))}
          />
          {ontos.length === 0 && <Alert type="warning" showIcon style={{ marginTop: 8 }} title="构建平面暂无本体，请先到「本体构建」创建。" />}
        </>
      )}
      {step === 2 && (
        <Space direction="vertical" style={{ width: '100%' }} size={10}>
          <div className="onto-csv-field">
            <span className="cfg-label">方案名称（必填）</span>
            <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="如 k8s-ops-oxigraph" />
          </div>
          <div className="onto-csv-field">
            <span className="cfg-label">监听端口（可选，留空由 Manager 分配）</span>
            <InputNumber min={1} max={65535} value={port} onChange={(v) => setPort(typeof v === 'number' ? v : null)} style={{ width: 200 }} />
          </div>
          {engine === 'fuseki' && (
            <div className="onto-csv-field">
              <span className="cfg-label">RDFS/OWL 推理（O6：开启后 subClassOf/subPropertyOf 等被推断三元组可查；对照实验建议同本体建两套方案一开一关）</span>
              <Switch checked={reasoning} onChange={setReasoning} checkedChildren="开" unCheckedChildren="关" />
            </div>
          )}
          {/* REQ-490：info Alert 降灰字一行 */}
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block' }}>配置变更后需重启方案生效；SPARQL 端点经平台反代访问（浏览器不直连引擎端口）。</Typography.Text>
        </Space>
      )}
    </Modal>
  )
}

// ---------------------------------------------------------------------------
// 方案详情 Drawer：概览 | 日志 | facade 与工具 | 查询与挂载 | 透视
// ---------------------------------------------------------------------------

const ONTO_TOOLS = [
  { name: 'onto_get_concept', desc: '按名称取概念（label / definition / 父子）', args: 'ontology_id, concept' },
  { name: 'onto_get_instance', desc: '按名称取实例（concept / attributes / relations）', args: 'ontology_id, instance' },
  { name: 'onto_list_instances', desc: '按概念列实例', args: 'ontology_id, concept（可选）' },
  { name: 'onto_neighbors', desc: '取概念 / 实例的邻接关系', args: 'ontology_id, node' },
  { name: 'onto_sparql_query', desc: '自定义只读 SPARQL SELECT（开放问题查询面；禁变更操作，行数上限 200）', args: 'ontology_id, query, limit?（可选）' },
]
const TOOL_COLUMNS: ColumnsType<(typeof ONTO_TOOLS)[number]> = [
  { title: '工具', dataIndex: 'name', width: 220, render: (v: string) => <Typography.Text code style={{ fontSize: 'var(--oa-fs-caption)' }}>{v}</Typography.Text> },
  { title: '说明', dataIndex: 'desc' },
  { title: '必填入参', dataIndex: 'args', width: 240, render: (v: string) => <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{v}</Typography.Text> },
]

function ProfileDetail({
  profile,
  profiles,
  profilesErr,
  onClose,
  onChanged,
}: {
  profile: RuntimeProfile | null
  profiles: RuntimeProfile[]
  profilesErr: boolean
  onClose: () => void
  onChanged?: () => void
}) {
  return (
    <Drawer
      open={!!profile}
      onClose={onClose}
      {...drawerSizeProps('planDetail', DRAWER_SIZES.large)}
      title={
        profile ? (
          <Space size={8} wrap>
            <span>{profile.name}</span>
            <StatusBadge p={profile} />
            <Tag style={{ margin: 0 }}>{profile.engine ?? '—'}</Tag>
          </Space>
        ) : (
          ''
        )
      }
      destroyOnHidden
    >
      {profile && (
        <Tabs
          destroyOnHidden
          items={[
            {
              key: 'overview',
              label: '概览',
              children: <OverviewPane profile={profile} />,
            },
            {
              key: 'logs',
              label: '日志',
              children: <LogsPane profileId={profile.id} />,
            },
            {
              key: 'facade',
              label: 'facade 与工具',
              children: <FacadePane profile={profile} />,
            },
            {
              key: 'query',
              label: '查询与挂载',
              children: <QueryMountPane profile={profile} profilesErr={profilesErr} />,
            },
            {
              key: 'compare',
              label: '推理对照',
              children:
                profile.status === 'running' ? (
                  <InferenceComparePane profile={profile} profiles={profiles} onChanged={onChanged} />
                ) : (
                  // REQ-490：info Alert 降灰字一行
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', lineHeight: 1.7 }}>
                    启动方案后可执行推理对照——对两个运行中方案并行执行同一查询并 diff 结果；需第二个对照方案（建议同本体集合、推理一开一关）。
                  </Typography.Text>
                ),
            },
            {
              key: 'trace',
              label: '翻译透视',
              children: <TraceTable profiles={[profile]} />,
            },
          ]}
        />
      )}
    </Drawer>
  )
}

function OverviewPane({ profile }: { profile: RuntimeProfile }) {
  return (
    <>
      <Descriptions size="small" column={2} bordered>
        <Descriptions.Item label="方案 ID"><Typography.Text copyable style={{ fontSize: 'var(--oa-fs-caption)' }}>{profile.id}</Typography.Text></Descriptions.Item>
        <Descriptions.Item label="状态"><StatusBadge p={profile} /></Descriptions.Item>
        <Descriptions.Item label="引擎">{profile.engine ?? '—'}</Descriptions.Item>
        <Descriptions.Item label="端口">{profile.port ?? '—'}</Descriptions.Item>
        <Descriptions.Item label="已加载本体" span={2}>
          {(profile.ontology_ids ?? []).map((oid) => (
            <Tag key={oid} style={{ margin: 2 }}>{oid}</Tag>
          ))}
        </Descriptions.Item>
        <Descriptions.Item label="创建时间">{profile.created_at ?? '—'}</Descriptions.Item>
        <Descriptions.Item label="更新时间">{profile.updated_at ?? '—'}</Descriptions.Item>
        {profile.last_error && (
          <Descriptions.Item label="最近错误" span={2}>
            <Typography.Text type="danger" style={{ fontSize: 'var(--oa-fs-caption)' }}>
              {profile.last_error}
              {profile.last_error_at && (
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', marginLeft: 6 }}>
                  （{relTime(profile.last_error_at)}）
                </Typography.Text>
              )}
            </Typography.Text>
          </Descriptions.Item>
        )}
      </Descriptions>
      {/* REQ-490：info Alert 降灰字一行 */}
      <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 12, lineHeight: 1.7 }}>
        显式重载语义：本体在仓库更新版本后，需在此方案执行「重载」才按新版本返回查询结果；页面不静默生效。
      </Typography.Text>
    </>
  )
}

function LogsPane({ profileId }: { profileId: string }) {
  const [tail, setTail] = useState<number | null>(200)
  const [lines, setLines] = useState<string[] | null>(null)
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState<string | null>(null)

  const load = () => {
    setLoading(true)
    setErr(null)
    api
      .runtimeProfileLogs(profileId, tail ?? 200)
      .then((r) => setLines(r.lines ?? []))
      .catch((e: any) => {
        setLines(null)
        setErr(e.message)
      })
      .finally(() => setLoading(false))
  }

  useEffect(() => {
    load()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [profileId])

  return (
    <>
      <div className="onto-sec" style={{ marginTop: 0 }}>
        <InputNumber
          size="small"
          min={20}
          max={2000}
          value={tail}
          onChange={(v) => setTail(typeof v === 'number' ? v : null)}
          prefix={<Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>tail</Typography.Text>}
          style={{ width: 130 }}
        />
        <Button size="small" icon={<ReloadOutlined />} loading={loading} onClick={load}>
          刷新
        </Button>
        <span className="hit-spacer" />
        {err && <Typography.Text type="danger" style={{ fontSize: 'var(--oa-fs-caption)' }}>{err}</Typography.Text>}
      </div>
      <pre className="onto-log-pre">{lines && lines.length ? lines.join('\n') : loading ? '加载中…' : err ? '（日志不可用）' : '（暂无日志）'}</pre>
    </>
  )
}

function FacadePane({ profile }: { profile: RuntimeProfile }) {
  const running = profile.status === 'running'
  return (
    <>
      <Alert
        type={running ? 'success' : 'info'}
        showIcon
        style={{ marginBottom: 12 }}
        title={
          running
            ? `统一 MCP facade 已随本方案暴露（端口 ${profile.port ?? '—'}）`
            : '方案未运行：启动后由 Runtime Manager 暴露 facade'
        }
      />
      <Card size="small" className="work-card" title={<Space size={6}><ApiOutlined />MCP facade 端点</Space>}>
        <p className="onto-detail-empty">
          运行平面 Runtime Manager 统一暴露 <Typography.Text code>POST /mcp</Typography.Text>
          （默认 <Typography.Text code>http://127.0.0.1:8090/mcp</Typography.Text>），按 <Typography.Text code>ontology_id</Typography.Text> 路由到对应本体。
        </p>
        <div className="onto-expose-meta">
          <span>本方案端口</span>
          <Tag color={running ? 'green' : 'default'} style={{ margin: 0 }}>{profile.port ?? '—'}</Tag>
          <span>状态</span>
          {running ? <Badge status="success" text="运行中" /> : <Badge status="default" text="未运行" />}
        </div>
      </Card>
      <div className="onto-sec">
        <span className="onto-sec-title">固定签名工具（onto_*，共 5 个）</span>
      </div>
      <Table rowKey="name" columns={TOOL_COLUMNS} dataSource={ONTO_TOOLS} pagination={false} size="small" />
    </>
  )
}

function QueryMountPane({ profile, profilesErr }: { profile: RuntimeProfile; profilesErr: boolean }) {
  const [convs, setConvs] = useState<Conversation[] | null>(null)
  const [err, setErr] = useState<string | null>(null)

  useEffect(() => {
    let alive = true
    api
      .listConversations({ include_task_bound: true }) // REQ-638-cf06/D11：运行诊断需全量会话
      .then((cs) => {
        if (alive) setConvs(cs.filter((c) => c.runtime_profile_id === profile.id))
      })
      .catch((e: any) => {
        if (alive) {
          setConvs(null)
          setErr(e.message)
        }
      })
    return () => {
      alive = false
    }
  }, [profile.id])

  return (
    <>
      {/* REQ-490：info Alert 降灰字一行 */}
      <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginBottom: 12, lineHeight: 1.7 }}>
        {`对话经「运行方案」挂载本体：在对话输入框的「本体增强」chip 中选择运行中方案「${profile.name}」；装配期注入 guide，单次失败即降级（事件卡提示），配置保留，下一条消息自动恢复。`}
      </Typography.Text>
      <ConsumptionActions profile={profile} />
      {profile.status === 'running' ? (
        <>
          <div className="onto-sec" style={{ marginTop: 4 }}>
            <span className="onto-sec-title">SPARQL 工作台（REQ-92）</span>
            <span className="hit-spacer" />
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
              端点 <Typography.Text code style={{ fontSize: 'var(--oa-fs-caption)' }}>{api.sparqlEndpointUrl(profile.id)}</Typography.Text>
            </Typography.Text>
          </div>
          <SparqlWorkbench profileId={profile.id} persistenceId={`onto-detail-${profile.id}`} ontologyId={profile.ontology_ids?.[0]} />
        </>
      ) : (
        <Alert
          type={profilesErr ? 'warning' : 'info'}
          showIcon
          title="启动方案后可执行 SPARQL 查询"
          description="SPARQL 工作台按运行方案绑定端点；非 running 状态查询将被运行平面拒绝（409）。"
        />
      )}

      <div className="onto-sec">
        <span className="onto-sec-title">已挂载对话</span>
      </div>
      {err && <Alert type="warning" showIcon title="对话列表获取失败" description={err} />}
      {convs && convs.length === 0 && (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} style={{ margin: '14px 0' }} description="暂无对话挂载该运行方案" />
      )}
      {convs && convs.length > 0 && (
        <div className="onto-conv-list">
          {convs.map((c) => (
            <div className="onto-conv-item" key={c.id}>
              <span className="onto-conv-title" title={c.title}>
                {c.title || '未命名对话'}
              </span>
              <Tag style={{ margin: 0 }}>{c.scope === 'project' ? '项目' : '智能体'}</Tag>
            </div>
          ))}
        </div>
      )}
    </>
  )
}

// ---------------------------------------------------------------------------
// Open Ontologies 引导页（非 managed 引擎，无启停管理）
// ---------------------------------------------------------------------------


