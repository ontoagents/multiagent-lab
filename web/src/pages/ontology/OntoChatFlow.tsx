// OntoChatFlow 对话式多轮本体引导（REQ-103 模式 A）。
// 交互流：cq（领域描述+CQ）→ domain（逐轮补全，模型归纳+引导）→ 生成草稿（校验循环后端内聚）
// → 预览确认入库（REQ-82 门控）或回复修改意见进入 refine。会话留痕可切换/删除。
// REQ-337/M137：五阶段视图分离——story/cq/draft 阶段视图拆至 components/ontochat/
// （StoryPanel/CQConfirmCards/DraftConfirmPanel），本文件保留编排（会话列表/对话区/输入区/job 轮询）。
import { useCallback, useEffect, useRef, useState } from 'react'
import { ConvergeCard } from './build/PathShell'
import { StoryPanel, StoryTemplateChips } from './components/ontochat/StoryPanel'
import { ClusterConfirmCard, CqCandidateCard, type ClusterDraftGroup, type CqDraftRow, type CqMergeGroup, type CqPurifyStats } from './components/ontochat/CQConfirmCards'
import SessionTestCard from './components/ontochat/SessionTestCard'
import DraftConfirmPanel from './components/ontochat/DraftConfirmPanel'
import { Alert, Button, Card, Drawer, Dropdown, Input, InputNumber, List, Modal, Popconfirm, Skeleton, Space, Spin, Tag, Typography, Upload } from 'antd'
import type { StepsProps } from 'antd'
import { SafetyOutlined, ApartmentOutlined, DeleteOutlined, DownOutlined, FileTextOutlined, PaperClipOutlined, PlusOutlined, SendOutlined, SolutionOutlined, ThunderboltOutlined, RobotOutlined } from '@ant-design/icons'
import { api, ApiError } from '../../api/client'
import type { OntoChatCluster, OntoChatExtractedCQ, OntoChatJob, OntoChatPrompt, OntoChatSession, QualityReport, Spec } from '../../api/types'
import LoadErrorAlert from '../../components/LoadErrorAlert'
import PathIntro from './build/PathIntro'
import { takeBuildParams } from './shared/ontoRoute'
import EmptyGuide from '../../components/EmptyGuide'
import { DRAWER_SIZES, drawerSizeProps } from '../../lib/layout'
import { useUI } from '../../store/ui'
import AgentChannelModal from './components/ontochat/AgentChannelModal'

const STAGE_TAG: Record<string, { color: string; text: string }> = {
  story: { color: 'geekblue', text: '① 用户故事访谈' },
  cq: { color: 'default', text: '② 能力问题' },
  domain: { color: 'processing', text: '③ 领域补全' },
  draft: { color: 'blue', text: '④ 草稿就绪' },
  refine: { color: 'warning', text: '④ 草稿待修正' },
  done: { color: 'green', text: '⑤ 已入库' },
}

/** 首轮输入模板（cq 阶段占位提示） */
const CQ_TEMPLATE = '软件缺陷管理系统\n缺陷源于哪个需求？\n缺陷影响哪些模块？'

export default function OntoChatFlow({ onSaved }: { onSaved: (ontologyId: string) => void }) {
  const { showToast } = useUI()
  const [sessions, setSessions] = useState<OntoChatSession[]>([])
  const [sessionsErr, setSessionsErr] = useState<string | null>(null)
  const [active, setActive] = useState<OntoChatSession | null>(null)
  const [loading, setLoading] = useState(true)
  const [turning, setTurning] = useState(false)
  const [input, setInput] = useState('')
  const [draft, setDraft] = useState<Spec | null>(null)
  const [draftWarning, setDraftWarning] = useState('')
  const [draftQuality, setDraftQuality] = useState<QualityReport | null>(null)
  const [saveName, setSaveName] = useState('')
  const [restored, setRestored] = useState<{ round: number; draft: boolean } | null>(null)
  const [job, setJob] = useState<OntoChatJob | null>(null)
  const [promptsOpen, setPromptsOpen] = useState(false)
  const [prompts, setPrompts] = useState<OntoChatPrompt[] | null>(null)
  const [cqDraft, setCqDraft] = useState<CqDraftRow[] | null>(null)
  const [clusterDraft, setClusterDraft] = useState<ClusterDraftGroup[] | null>(null)
  const [mergedGroups, setMergedGroups] = useState<CqMergeGroup[] | null>(null) // REQ-342/OC-3：去重明细
  const [dedupSkipped, setDedupSkipped] = useState(false)
  const [cqPurify, setCqPurify] = useState<CqPurifyStats | null>(null) // REQ-342/OC-1：净化统计
  const [cqPurifyDegraded, setCqPurifyDegraded] = useState(false)
  const [analyzeOpen, setAnalyzeOpen] = useState(false)
  const [analyzeMax, setAnalyzeMax] = useState<number | null>(null)
  const [storyTpl, setStoryTpl] = useState<{ label: string; text: string }[] | null>(null)
  // REQ-360/M161 B：页面渠道弹窗（build=在智能体对话中构建 / handoff=转到智能体对话继续）
  const [channelOpen, setChannelOpen] = useState(false)
  const [channelMode, setChannelMode] = useState<'build' | 'handoff'>('build')
  const pollRef = useRef<ReturnType<typeof setInterval> | null>(null)
  const jobRef = useRef<string | null>(null)
  const listEndRef = useRef<HTMLDivElement>(null)

  const refreshList = useCallback(async () => {
    try {
      const list = await api.listOntoChatSessions()
      setSessions(list)
      setSessionsErr(null)
      return list
    } catch (e: any) {
      setSessionsErr(e?.message ?? '加载失败')
      return []
    }
  }, [])

  const stopJobPoll = useCallback(() => {
    if (pollRef.current) {
      clearInterval(pollRef.current)
      pollRef.current = null
    }
  }, [])

  // REQ-271：生成 job 轮询（1.5s）——终态拉会话最新态（消息含回复/错误留痕），done 附带草稿
  const startJobPoll = useCallback((jobId: string) => {
    stopJobPoll()
    jobRef.current = jobId
    setJob({ id: jobId, session_id: '', status: 'running', created_at: '', updated_at: '' })
    pollRef.current = setInterval(async () => {
      try {
        const j = await api.getOntoChatJob(jobId)
        setJob(j)
        if (j.status === 'done' || j.status === 'error' || j.status === 'cancelled') {
          stopJobPoll()
          jobRef.current = null
          setJob(null)
          setTurning(false)
          const s = await api.getOntoChatSession(j.session_id)
          setActive(s)
          await refreshList()
          if (j.status === 'done' && j.result?.clusters?.length) {
            // REQ-273：簇结果 → Collapse 勾选卡（人工确认步）；REQ-342/OC-3：去重明细随行
            setClusterDraft(
              (j.result.clusters as OntoChatCluster[]).map((cl) => ({
                label: cl.label,
                rows: (cl.cqs ?? []).map((q) => ({ text: q, checked: true })),
              })),
            )
            setMergedGroups((j.result.merged_groups as CqMergeGroup[]) ?? null)
            setDedupSkipped(!!j.result.dedup_skipped)
            setAnalyzeOpen(false)
          } else if (j.status === 'done' && j.result?.cqs?.length) {
            // REQ-272：CQ 候选 → 可编辑确认卡；REQ-342/OC-1：净化统计随行
            setCqDraft(j.result.cqs.map((c: OntoChatExtractedCQ) => ({ text: c.cq, origin: c.origin, checked: true })))
            setCqPurify((j.result.purification as CqPurifyStats) ?? null)
            setCqPurifyDegraded(!!j.result.purification_degraded)
          } else if (j.status === 'done' && j.result?.draft) {
            setDraft(j.result.draft)
            setSaveName(j.result.draft.name || '')
            setDraftWarning(j.result.warning || '')
            setDraftQuality(j.result.quality ?? null)
          } else if (j.status === 'error') {
            showToast(`生成失败：${j.error ?? '未知错误'}`, 'err')
          } else if (j.status === 'cancelled') {
            showToast('已取消生成')
          }
        }
      } catch {
        /* 单次轮询失败下次重试 */
      }
    }, 1500)
  }, [refreshList, showToast, stopJobPoll])

  const cancelJob = async () => {
    if (!job) return
    try {
      await api.cancelOntoChatJob(job.id)
      showToast('正在取消…')
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  // REQ-277：文件材料导入（纯本地轮零 LLM；story 访谈阶段禁用）
  const importFile = async (file: File) => {
    if (!active) return false
    if (active.stage === 'story') {
      showToast('访谈阶段请直接回答当前问题；文件材料可在完成访谈后导入', 'err')
      return false
    }
    if (file.size > 2 * 1024 * 1024) {
      showToast('文件超过 2MB 上限', 'err')
      return false
    }
    setTurning(true)
    try {
      const content = await file.text()
      const r = await api.ontoChatTurn(active.id, '', undefined, { name: file.name, content })
      setActive(r.session)
      if (r.reply) showToast(r.reply.split('\n')[0].slice(0, 80))
    } catch (e: any) {
      showToast(e?.message ?? '导入失败', 'err')
    } finally {
      setTurning(false)
    }
    return false // 阻止 antd Upload 自动上传
  }

  // REQ-272：抽取 CQ 候选（异步 job，复用轮询；done 时经 startJobPoll 填充确认卡）
  const extractCQs = async () => {
    if (!active) return
    setTurning(true)
    try {
      const r = await api.extractOntoChatCQs(active.id)
      if (r.job_id) {
        jobRef.current = r.job_id
        setJob({ id: r.job_id, session_id: active.id, status: 'running', created_at: '', updated_at: '' })
        startJobPoll(r.job_id)
      }
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      if (!jobRef.current) setTurning(false)
    }
  }

  // REQ-272：人工确认写入会话（analyze 确认步定案保留；生成草稿时回写 spec.CQ）
  const confirmCQs = async () => {
    if (!active || !cqDraft) return
    const list = cqDraft.filter((c) => c.checked && c.text.trim()).map((c) => c.text.trim())
    if (list.length === 0) {
      showToast('请至少勾选并填写一条能力问题', 'err')
      return
    }
    setTurning(true)
    try {
      const r = await api.setOntoChatCQs(active.id, list)
      setActive(r.session)
      setCqDraft(null)
      await refreshList()
      showToast(`已确认能力问题 ${list.length} 条`)
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setTurning(false)
    }
  }

  // REQ-273：CQ 去重与主题聚类（异步 job；可选簇数；结果经人工确认应用写回）
  const runAnalyze = async () => {
    if (!active) return
    setTurning(true)
    try {
      const r = await api.analyzeOntoChatCQs(active.id, analyzeMax ?? 0)
      setAnalyzeOpen(false)
      if (r.job_id) {
        jobRef.current = r.job_id
        setJob({ id: r.job_id, session_id: active.id, status: 'running', created_at: '', updated_at: '' })
        startJobPoll(r.job_id)
      }
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      if (!jobRef.current) setTurning(false)
    }
  }

  // REQ-342/OC-2：会话草稿覆盖测试（test 站——draft 后即可测试无需先入库；
  // 异步 job 共用轮询，done 时会话刷新自 context.test_report 渲染报告卡）
  const runSessionTest = async () => {
    if (!active) return
    setTurning(true)
    try {
      const r = await api.sessionCoverageTest(active.id)
      if (r.job_id) {
        jobRef.current = r.job_id
        setJob({ id: r.job_id, session_id: active.id, status: 'running', created_at: '', updated_at: '' })
        startJobPoll(r.job_id)
      }
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      if (!jobRef.current) setTurning(false)
    }
  }

  const applyClusters = async () => {
    if (!active || !clusterDraft) return
    const list = clusterDraft.flatMap((cl) => cl.rows.filter((r) => r.checked && r.text.trim()).map((r) => r.text.trim()))
    if (list.length === 0) {
      showToast('请至少勾选一条能力问题', 'err')
      return
    }
    setTurning(true)
    try {
      const r = await api.setOntoChatCQs(active.id, list)
      setActive(r.session)
      setClusterDraft(null)
      await refreshList()
      showToast(`已应用去重结果：写入能力问题 ${list.length} 条`)
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setTurning(false)
    }
  }

  // REQ-275：访谈动作
  const backStory = async () => {
    if (!active) return
    try {
      const r = await api.storyBack(active.id)
      setActive(r.session)
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }
  const finishStory = async () => {
    if (!active) return
    setTurning(true)
    try {
      const r = await api.storyFinish(active.id)
      if (r.job_id) {
        jobRef.current = r.job_id
        setJob({ id: r.job_id, session_id: active.id, status: 'running', created_at: '', updated_at: '' })
        startJobPoll(r.job_id)
      }
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      if (!jobRef.current) setTurning(false)
    }
  }
  const loadTemplates = async () => {
    if (storyTpl) return
    try {
      setStoryTpl(await api.storyTemplates())
    } catch {
      /* 引导卡失败静默（辅助功能） */
    }
  }

  // REQ-271⑥：提示词只读清单（懒加载；页面显示=运行时注入同一份数据）
  const openPrompts = async () => {
    setPromptsOpen(true)
    if (!prompts) {
      try {
        setPrompts(await api.listOntoChatPrompts())
      } catch (e: any) {
        showToast(e.message, 'err')
      }
    }
  }

  const openSession = useCallback(async (id: string) => {
    setLoading(true)
    try {
      const s = await api.getOntoChatSession(id)
      setActive(s)
      // REQ-407/M203：「已还原 N 轮」提示激活——重进既有会话（服务端持久化恢复）即如实标注
      setRestored(s.round > 0 ? { round: s.round, draft: !!(s.context?.draft_spec || s.context?.draft_story) } : null)
      // 从上下文恢复草稿预览（refine/done 阶段重进不丢）
      if (s.context?.draft_spec) {
        try {
          setDraft(s.context.draft_spec as Spec)
        } catch {
          setDraft(null)
        }
      } else {
        setDraft(null)
      }
      setDraftWarning('')
      setSaveName(s.title || '')
      // REQ-271：重进会话/刷新后恢复进行中生成任务的轮询
      if (jobRef.current == null) {
        try {
          const { job: aj } = await api.getOntoChatSessionActiveJob(id)
          if (aj) {
            setTurning(true)
            startJobPoll(aj.id)
          }
        } catch {
          /* 忽略 */
        }
      }
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setLoading(false)
    }
  }, [showToast, startJobPoll])

  useEffect(() => {
    ;(async () => {
      // REQ-354/P2 跨动线深链：对话侧「前往构建页面继续精修」携带会话焦点（一次性消费）；
      // 焦点会话存在则直达，否则回落最新会话（删除后的深链兜底）
      const focus = localStorage.getItem('eino.ontochat.session.focus')
      const list = await refreshList()
      if (focus) {
        localStorage.removeItem('eino.ontochat.session.focus')
        if (list.some((s) => s.id === focus)) {
          await openSession(focus)
          return
        }
      }
      if (list.length > 0) await openSession(list[0].id)
      else setLoading(false)
    })()
  }, [refreshList, openSession])

  // REQ-306 A2：AI 创建「改用 OntoChat」分流携带描述——REQ-598 改路由参数 ?desc=
  // 一次性预填（消费即清）；REQ-600 分治收口：旧键 eino.ontochat.preset.desc 回退读
  // 退役（写点 REQ-598 已归零，本键退出双轨窗口）
  useEffect(() => {
    const preset = takeBuildParams()?.desc
    if (preset) setInput((v) => v || preset)
  }, [])

  useEffect(() => {
    listEndRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [active?.messages?.length, turning])

  useEffect(() => () => stopJobPoll(), [stopJobPoll])

  const newSession = async (mode?: 'guided') => {
    try {
      setRestored(null)
      const s = await api.createOntoChatSession(`引导 ${new Date().toLocaleString()}`, mode)
      await refreshList()
      setActive(s)
      setDraft(null)
      setDraftWarning('')
      setSaveName('')
      setInput('')
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  const removeSession = async (id: string) => {
    try {
      await api.deleteOntoChatSession(id)
      const list = await refreshList()
      if (active?.id === id) {
        setActive(null)
        setDraft(null)
        if (list.length > 0) await openSession(list[0].id)
      }
      showToast('会话已删除')
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  const send = async (text: string, feedback?: string) => {
    if (!active) return
    if (!text.trim() && !feedback?.trim()) {
      showToast('请输入内容', 'err')
      return
    }
    setTurning(true)
    try {
      const r = await api.ontoChatTurn(active.id, text, feedback)
      setInput('')
      setActive(r.session)
      if (r.job_id) {
        // REQ-271 生成轮异步：202 → 轮询 job 终态（进度可看/可取消）
        startJobPoll(r.job_id)
        return
      }
      if (r.draft) {
        setDraft(r.draft)
        setSaveName(r.draft.name || '')
      }
      setDraftQuality(r.quality ?? null)
      if (r.warning) setDraftWarning(r.warning)
      else if (r.draft) setDraftWarning('')
      await refreshList()
    } catch (e: any) {
      if (e instanceof ApiError && e.status === 503) showToast('LLM 未配置：请在「设置-模型连接」配置默认 chat 连接', 'err')
      else showToast(e.message, 'err')
      // REQ-271 错误留痕：服务端已落 assistant 错误消息，刷新会话让错误气泡可见（不再只有转瞬 toast）
      try {
        const s = await api.getOntoChatSession(active.id)
        setActive(s)
      } catch {
        /* 忽略 */
      }
    } finally {
      if (!jobRef.current) setTurning(false)
    }
  }

  // REQ-338①：入库前增量确认——specOverride=分组勾选裁剪后的入库形态（缺省 undefined=整稿）
  const saveDraft = async (specOverride?: Spec) => {
    if (!active || !draft) return
    const nm = saveName.trim() || draft.name || ''
    if (!nm) {
      showToast('请输入本体名称', 'err')
      return
    }
    setTurning(true)
    try {
      const r = await api.ontoChatSave(active.id, nm, specOverride)
      showToast(`已创建本体「${r.ontology.name}」`)
      await refreshList()
      setActive(r.session)
      onSaved(r.ontology.id)
    } catch (e: any) {
      if (e instanceof ApiError && e.validationErrors?.length) showToast(`草稿校验未通过：${e.validationErrors[0].message}`, 'err')
      else showToast(e.message, 'err')
    } finally {
      setTurning(false)
    }
  }

  const stage = active?.stage ?? 'cq'
  const storyActive = stage === 'story'
  const draftStory = active?.context?.draft_story ?? ''
  const storyStep = active?.context?.story_step ?? 0
  useEffect(() => {
    if (storyActive) loadTemplates()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [storyActive])
  const stageTag = STAGE_TAG[stage] ?? STAGE_TAG.cq
  const isDone = stage === 'done'
  // REQ-338②：五阶段 Steps 常驻顶部（story/cq/domain/draft·refine/done——与 custom 流程的
  // antd Steps 交互语言统一；refine 归草稿确认步）。快速模式未进访谈的 story 步显式 wait 不虚标完成。
  const stageIdx = stage === 'story' ? 0 : stage === 'cq' ? 1 : stage === 'domain' ? 2 : isDone ? 4 : 3
  const guided = stage === 'story' || (active?.context?.story_step ?? 0) > 0 || !!active?.context?.draft_story
  const stepStat = (i: number): 'process' | 'finish' | 'wait' => (i === stageIdx ? 'process' : i < stageIdx ? 'finish' : 'wait')
  const stepsItems: StepsProps['items'] = [
    // 快速模式未进访谈：story 步显式 wait 不虚标完成（guided 判据=访谈制品/步进残留）
    { key: 'story', title: '① 用户故事访谈', status: stage === 'story' ? 'process' : stageIdx > 0 && guided ? 'finish' : 'wait' },
    { key: 'cq', title: '② 能力问题', status: stepStat(1) },
    { key: 'domain', title: '③ 领域补全', status: stepStat(2) },
    { key: 'draft', title: stage === 'refine' ? '④ 草稿待修正' : '④ 草稿确认', status: stepStat(3) },
    { key: 'done', title: '⑤ 已入库', status: stepStat(4) },
  ]
  const placeholder =
    stage === 'story'
      ? draftStory
        ? '回复修改意见精修用户故事…或点「完成并抽取 CQ」'
        : '回答当前问题（一问一轮）…可点下方模板快速填写'
      : stage === 'cq'
        ? `第一行领域描述，其后每行一条能力问题（CQ），如：\n${CQ_TEMPLATE}`
        : stage === 'domain'
        ? '补充领域信息（概念/层级/关系/实例来源）…或点击「生成草稿」直接产出'
        : '回复修改意见进入修正轮（如：给 Deployment 增加副本数属性）…'

  const msgs = active?.messages ?? []
  const lastAssistant = [...msgs].reverse().find((m) => m.role === 'assistant')
  const lastUserMsg = [...msgs].reverse().find((m) => m.role === 'user')
  const lastUserText = lastUserMsg?.content
  // REQ-271：末条 assistant 为错误留痕时给一键重试（重发上一条用户输入）
  const canRetry =
    !turning && !job && !!lastAssistant && !!lastUserText &&
    (lastAssistant.content.startsWith('生成失败：') || lastAssistant.content.startsWith('本轮处理失败：'))

  return (
    <Card className="work-card" size="small">
      {/* REQ-485/M284：开场 Alert 降格一句目的（机制描述收「详情」Tooltip，REQ 编号移出用户面） */}
      <PathIntro
        purpose="对话式 CQ 引导：访谈问答中长出本体，生成草稿异步校验后预览入库。"
        detail="流程：对话式 CQ 引导 → 逐轮补全领域信息 → 「生成草稿」异步产出 spec_json（生成-校验循环后端内聚；进度可看、可取消、失败留痕可重试）→ 预览确认入库。右上「提示词」可查看实际注入模型的提示词（只读）。"
      />
      <div style={{ display: 'flex', gap: 14, alignItems: 'stretch' }}>
        {/* REQ-486/M285：会话列表面板化——固定宽+底色+边框（原浮卡无面板感，多会话即散架） */}
        <div
          style={{
            width: 240,
            flexShrink: 0,
            alignSelf: 'flex-start',
            background: 'var(--ant-color-bg-layout, #f5f5f5)',
            border: '1px solid var(--oa-line)',
            borderRadius: 10,
            padding: 10,
            maxHeight: '72vh',
            overflowY: 'auto',
          }}
          data-testid="ontochat-session-panel"
        >
          <Space style={{ marginBottom: 8, width: '100%', justifyContent: 'space-between' }}>
            <Typography.Text strong style={{ fontSize: 'var(--oa-fs-body)' }}>会话</Typography.Text>
            <Dropdown
              menu={{
                items: [
                  { key: 'quick', label: '快速模式（直接描述领域）' },
                  { key: 'guided', label: '访谈模式（用户故事共创，REQ-275）' },
                  { type: 'divider' as const },
                  { key: 'agent', label: '在智能体对话中构建…（REQ-360 页面渠道）' },
                ],
                onClick: ({ key }) => {
                  if (key === 'agent') {
                    setChannelMode('build')
                    setChannelOpen(true)
                    return
                  }
                  newSession(key === 'guided' ? 'guided' : undefined)
                },
              }}
              trigger={['click']}
            >
              <Button size="small" type="primary" icon={<PlusOutlined />} data-testid="ontochat-new-session">
                新建 <DownOutlined style={{ fontSize: 'var(--oa-fs-caption)' }} />
              </Button>
            </Dropdown>
          </Space>
          {sessionsErr && (
            <LoadErrorAlert
              title="会话列表加载失败"
              message={sessionsErr}
              onRetry={() => {
                refreshList()
              }}
              style={{ marginBottom: 8 }}
            />
          )}
          <List
            size="small"
            dataSource={sessions}
            locale={{ emptyText: '暂无会话' }}
            renderItem={(s) => (
              <List.Item
                style={{
                  cursor: 'pointer',
                  padding: '6px 8px',
                  background: active?.id === s.id ? 'var(--ant-color-primary-bg, var(--oa-accent-soft))' : undefined,
                  borderRadius: 6,
                }}
                onClick={() => openSession(s.id)}
                actions={[
                  <Popconfirm key="del" title="删除该会话？" onConfirm={(e) => { e?.stopPropagation(); removeSession(s.id) }}>
                    <Button type="text" size="small" icon={<DeleteOutlined />} aria-label="删除会话" onClick={(e) => e.stopPropagation()} />
                  </Popconfirm>,
                ]}
              >
                <div style={{ minWidth: 0 }}>
                  <div style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontSize: 'var(--oa-fs-body)' }}>{s.title || s.id}</div>
                  <Tag {...(STAGE_TAG[s.stage] ?? {})} style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>
                    {STAGE_TAG[s.stage]?.text ?? s.stage}
                  </Tag>
                </div>
              </List.Item>
            )}
          />
        </div>

        {/* 对话区 */}
        <div style={{ flex: 1, minWidth: 0 }}>
          {loading ? (
            <Skeleton active paragraph={{ rows: 6 }} style={{ padding: 24, marginTop: 16 }} />
          ) : !active ? (
            // REQ-486/M285：空态三步引导（原裸 Empty——新用户不知从何开始）
            <EmptyGuide
              title="对话式建模：像聊天一样长出一个本体"
              steps={['点左侧「新建」开一个会话（快速模式直接描述领域；访谈模式逐问共创）', '回答提问 / 确认能力问题（CQ）——系统检索补全领域元素', '草稿确认后一键入库，产物进入「本体资产」栏']}
              actionLabel="新建会话开始"
              onAction={() => newSession(undefined)}
              data-testid="ontochat-empty-guide"
            />
          ) : (
            <>
              <Space size={8} style={{ marginBottom: 8 }} wrap>
                <Tag {...stageTag} style={{ margin: 0 }}>{stageTag.text}</Tag>
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>轮数 {active.round}</Typography.Text>
                {!!active.context?.cqs?.length && (
                  <Tag color="purple" style={{ margin: 0 }}>CQ {active.context.cqs.length}</Tag>
                )}
                {storyActive && !draftStory && (
                  <Tag color="geekblue" style={{ margin: 0 }}>访谈 {Math.min(storyStep + 1, 5)}/5</Tag>
                )}
                <Button size="small" icon={<FileTextOutlined />} onClick={openPrompts}>
                  提示词
                </Button>
                {/* REQ-360/M161 B2：会话中途「转到智能体对话继续」——携 session_id 预填接手指令 */}
                <Button
                  size="small"
                  icon={<RobotOutlined />}
                  data-testid="ontochat-handoff-btn"
                  onClick={() => {
                    setChannelMode('handoff')
                    setChannelOpen(true)
                  }}
                >
                  转到智能体对话继续
                </Button>
                {active.ontology_id && (
                  <Tag color="green" style={{ margin: 0 }}>产物 {active.ontology_id}</Tag>
                )}
                {restored && restored.round > 0 && (
                  <Tag color="blue" style={{ margin: 0 }}>中断恢复：已还原 {restored.round} 轮{restored.draft ? '与草稿' : ''}（服务端持久化）</Tag>
                )}
              </Space>
              {/* REQ-486/M285：五阶段细进度条（原全宽 Steps 压缩为单行段条——阶段可视化保留，
                  任意跳转无后端语义故不做点击跳转，回退仍走输入区「上一步/跳过」） */}
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 10, flexWrap: 'wrap' }} data-testid="ontochat-steps">
                {stepsItems.map((st, i) => {
                  const done = st.status === 'finish'
                  const cur = st.status === 'process'
                  return (
                    <span key={st.key} style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                      {i > 0 && <span style={{ color: 'var(--oa-fg-3)', fontSize: 'var(--oa-fs-caption)' }}>→</span>}
                      <span
                        style={{
                          fontSize: 'var(--oa-fs-caption)',
                          padding: '2px 8px',
                          borderRadius: 999,
                          fontWeight: cur ? 600 : 400,
                          background: cur ? 'var(--ant-color-primary-bg, var(--oa-accent-soft))' : done ? 'var(--ant-color-success-bg, #f6ffed)' : 'transparent',
                          color: cur ? 'var(--ant-color-primary, var(--oa-accent))' : done ? 'var(--ant-color-success, var(--oa-ok))' : 'var(--oa-fg-3)',
                          border: cur ? '1px solid var(--ant-color-primary-border, #91caff)' : '1px solid transparent',
                        }}
                      >
                        {st.title}
                      </span>
                    </span>
                  )
                })}
              </div>
              <div
                className="onto-chat-msgs"
                style={{ maxHeight: '46vh', overflowY: 'auto', padding: '4px 2px', display: 'flex', flexDirection: 'column', gap: 8 }}
              >
                {(active.messages ?? []).map((m, i) => {
                  const isErr = m.role === 'assistant' && (m.content.startsWith('生成失败：') || m.content.startsWith('本轮处理失败：') || m.content.startsWith('CQ 抽取失败：'))
                  const isCancel = m.role === 'assistant' && m.content.startsWith('已取消生成')
                  // REQ-486/M285：助手消息=机器人头像气泡（最后一条挂当前阶段徽标——问题归属可视化）；
                  // 用户回答=右侧主色气泡（原双方同款灰盒无说话人区分）
                  const isAssistant = m.role !== 'user'
                  let lastAssistantIdx = -1
                  for (let j = (active.messages ?? []).length - 1; j >= 0; j--) {
                    if ((active.messages ?? [])[j].role !== 'user') { lastAssistantIdx = j; break }
                  }
                  if (isAssistant) {
                    return (
                      <div key={i} style={{ display: 'flex', gap: 8, alignItems: 'flex-start', alignSelf: 'flex-start', maxWidth: '86%' }}>
                        <span
                          aria-hidden
                          style={{
                            width: 26, height: 26, borderRadius: '50%', flexShrink: 0,
                            display: 'inline-flex', alignItems: 'center', justifyContent: 'center',
                            background: 'var(--ant-color-primary-bg, var(--oa-accent-soft))', color: 'var(--ant-color-primary, var(--oa-accent))',
                            fontSize: 'var(--oa-fs-content)',
                          }}
                        >
                          <RobotOutlined />
                        </span>
                        <div
                          style={{
                            background: isErr ? 'var(--ant-color-error-bg, #fff2f0)' : 'var(--ant-color-bg-layout, #f5f5f5)',
                            border: isErr ? '1px solid var(--ant-color-error-border, #ffccc7)' : '1px solid var(--oa-line)',
                            borderRadius: '2px 10px 10px 10px',
                            padding: '6px 10px',
                            whiteSpace: 'pre-wrap',
                            fontSize: 'var(--oa-fs-body)',
                            lineHeight: 1.6,
                            opacity: isCancel ? 0.75 : 1,
                          }}
                        >
                          {i === lastAssistantIdx && !isErr && !isCancel && (
                            <Tag {...(STAGE_TAG[stage] ?? {})} style={{ margin: '0 6px 4px 0', fontSize: 'var(--oa-fs-caption)' }} data-testid="ontochat-stage-badge">
                              {stageTag.text}
                            </Tag>
                          )}
                          {m.content}
                        </div>
                      </div>
                    )
                  }
                  return (
                    <div
                      key={i}
                      style={{
                        alignSelf: 'flex-end',
                        maxWidth: '86%',
                        background: 'var(--ant-color-primary-bg, var(--oa-accent-soft))',
                        borderRadius: 10,
                        padding: '6px 10px',
                        whiteSpace: 'pre-wrap',
                        fontSize: 'var(--oa-fs-body)',
                        lineHeight: 1.6,
                      }}
                    >
                      {m.content}
                    </div>
                  )
                })}
                {turning && !job && (
                  <div style={{ alignSelf: 'flex-start' }}>
                    <Spin size="small" /> <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>思考中…</Typography.Text>
                  </div>
                )}
                {job && (
                  <div className="onto-chat-job-bubble" style={{ alignSelf: 'flex-start', display: 'flex', alignItems: 'center', gap: 8, background: 'var(--ant-color-bg-layout, #f5f5f5)', borderRadius: 8, padding: '6px 10px' }}>
                    <Spin size="small" />
                    <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{job.progress || '任务排队中…'}</Typography.Text>
                    <Button size="small" onClick={cancelJob}>取消</Button>
                  </div>
                )}
                <div ref={listEndRef} />
              </div>

              {/* 用户故事卡（REQ-275：访谈制品 + 精修 + 完成入口）——story 阶段视图（REQ-337 分离） */}
              {storyActive && draftStory && (
                <StoryPanel draftStory={draftStory} turning={turning} onBack={backStory} onFinish={finishStory} />
              )}

              {/* CQ 聚类结果卡（REQ-273：人工确认步——聚类仅供参考分组）——cq 阶段视图（REQ-337 分离） */}
              {clusterDraft && !isDone && (
                <ClusterConfirmCard
                  clusterDraft={clusterDraft}
                  turning={turning}
                  mergedGroups={mergedGroups ?? undefined}
                  dedupSkipped={dedupSkipped}
                  onChange={setClusterDraft}
                  onApply={applyClusters}
                  onDiscard={() => setClusterDraft(null)}
                />
              )}

              {/* CQ 候选确认卡（REQ-272：analyze 人工确认步）——cq 阶段视图（REQ-337 分离） */}
              {cqDraft && !isDone && (
                <CqCandidateCard
                  cqDraft={cqDraft}
                  turning={turning}
                  purification={cqPurify}
                  purifyDegraded={cqPurifyDegraded}
                  onChange={setCqDraft}
                  onConfirm={confirmCQs}
                  onAdd={() => setCqDraft([...cqDraft, { text: '', checked: true }])}
                />
              )}

              {/* 草稿确认 + 入库（REQ-82 门控：必须经用户确认）——draft 阶段视图（REQ-337 分离；REQ-338 双栏+增量勾选+版本链） */}
              {draft && !isDone && (
                <DraftConfirmPanel
                  sessionId={active.id}
                  draft={draft}
                  draftWarning={draftWarning}
                  draftQuality={draftQuality}
                  saveName={saveName}
                  turning={turning}
                  onSaveName={setSaveName}
                  onSave={(sp) => void saveDraft(sp)}
                  onOptimize={(ftext) => {
                    void send('请重点修复上次生成发现的质量问题：\n' + ftext, '请重点修复上次生成发现的质量问题：\n' + ftext)
                  }}
                />
              )}
              {/* 覆盖测试报告卡（REQ-342/OC-2 test 站：会话草稿的逐条判定，刷新/重进可回看） */}
              {draft && !isDone && active?.context?.test_report && <SessionTestCard report={active.context.test_report} />}
              {isDone && active.ontology_id && (
                <Alert
                  type="success"
                  showIcon
                  style={{ marginTop: 10 }}
                  title={`草稿已入库为「${active.title}」关联的本体 ${active.ontology_id}`}
                  description={<ConvergeCard ontologyId={active.ontology_id} detail="对话式建模完成" />}
                />
              )}

              {/* 引导卡 chips（REQ-275：访谈阶段 P3 模板点击填入；模板是辅助非必填）——story 阶段视图 */}
              {storyActive && storyTpl && !draftStory && (
                <StoryTemplateChips templates={storyTpl} onPick={setInput} />
              )}

              {/* 输入区 */}
              {!isDone && (
                <div style={{ marginTop: 10, display: 'flex', gap: 8, alignItems: 'flex-start' }}>
                  {canRetry && (
                    <Button danger onClick={() => lastUserText && send(lastUserText)}>
                      重试上一轮
                    </Button>
                  )}
                  <Input.TextArea
                    style={{ flex: 1 }}
                    value={input}
                    onChange={(e) => setInput(e.target.value)}
                    placeholder={placeholder}
                    autoSize={{ minRows: 2, maxRows: 5 }}
                    disabled={turning}
                    onPressEnter={(e) => {
                      if (!e.shiftKey) {
                        e.preventDefault()
                        send(input)
                      }
                    }}
                  />
                  {storyActive && !draftStory && (
                    <>
                      <Button disabled={turning || storyStep === 0} onClick={backStory}>
                        上一步
                      </Button>
                      <Button disabled={turning} onClick={() => send('（跳过）')}>
                        跳过
                      </Button>
                    </>
                  )}
                  <Upload
                    accept=".md,.markdown,.yaml,.yml,.txt,.json,.csv,.log"
                    showUploadList={false}
                    beforeUpload={(file) => {
                      importFile(file)
                      return false
                    }}
                    disabled={turning || (storyActive && !draftStory)}
                  >
                    <Button icon={<PaperClipOutlined />} disabled={turning || (storyActive && !draftStory)} title="导入文本文件材料（md/yaml/txt 等，≤2MB）——进入会话上下文供归纳/抽取/生成使用">
                      导入文件
                    </Button>
                  </Upload>
                  <Button icon={<SolutionOutlined />} disabled={turning} onClick={extractCQs}>
                    抽取 CQ
                  </Button>
                  <Button
                    icon={<ApartmentOutlined />}
                    disabled={turning || !active?.context?.cqs?.length}
                    title={active?.context?.cqs?.length ? '对已确认的能力问题做去重与主题聚类' : '先抽取或补充能力问题后再分析'}
                    onClick={() => setAnalyzeOpen(true)}
                  >
                    CQ 分析
                  </Button>
                  {draft && (
                    <Button
                      icon={<SafetyOutlined />}
                      disabled={turning || !active?.context?.cqs?.length}
                      title={
                        active?.context?.cqs?.length
                          ? '对当前草稿逐条自查能力问题覆盖（每条独立调用防泄漏，约 N 次调用）——入库前发现建模缺口'
                          : '先确认能力问题后再测试'
                      }
                      onClick={runSessionTest}
                      data-testid="session-test-btn"
                    >
                      覆盖测试
                    </Button>
                  )}
                  {(stage === 'domain' || stage === 'draft' || stage === 'refine') && (
                    <Button icon={<ThunderboltOutlined />} disabled={turning} onClick={() => send('生成草稿')}>
                      生成草稿
                    </Button>
                  )}
                  <Button type="primary" icon={<SendOutlined />} loading={turning} onClick={() => send(input)}>
                    发送
                  </Button>
                </div>
              )}
            </>
          )}
        </div>
      </div>
      <Modal title="CQ 分析：去重与主题聚类" open={analyzeOpen} onCancel={() => setAnalyzeOpen(false)} footer={null}>        <Typography.Paragraph type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
          对当前会话已确认的 {active?.context?.cqs?.length ?? 0} 条能力问题做语义去重（等价合并保留最清晰表述）与主题聚类。
          诚实边界：聚类仅供参考分组、不能单独支撑完整分析——结果须人工确认后才应用写回。
        </Typography.Paragraph>
        <Space>
          <span style={{ fontSize: 'var(--oa-fs-body)' }}>簇数（留空自动）</span>
          <InputNumber min={2} max={8} value={analyzeMax} onChange={(v) => setAnalyzeMax(v ?? null)} />
          <Button type="primary" icon={<ApartmentOutlined />} loading={turning} onClick={runAnalyze}>
            开始分析
          </Button>
        </Space>
      </Modal>
      {/* REQ-360/M161 B：页面渠道弹窗（在智能体对话中构建 / 转到智能体对话继续） */}
      <AgentChannelModal
        open={channelOpen}
        mode={channelMode}
        session={channelMode === 'handoff' ? { id: active?.id ?? '', title: active?.title, round: active?.round } : null}
        initialTopic={channelMode === 'build' ? input : ''}
        onClose={() => setChannelOpen(false)}
      />
      <Drawer
        title="OntoChat 提示词（只读）"
        open={promptsOpen}
        onClose={() => setPromptsOpen(false)}
        {...drawerSizeProps('ontoChatPrompts', DRAWER_SIZES.medium)}
      >
        {(prompts ?? []).map((p) => (
          <Card key={p.id} size="small" title={p.label} style={{ marginBottom: 12 }}>
            <Typography.Paragraph type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', marginBottom: 4 }}>{p.purpose}</Typography.Paragraph>
            <Typography.Paragraph type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', marginBottom: 8 }}>来源：{p.source}</Typography.Paragraph>
            <pre
              style={{
                margin: 0,
                padding: 10,
                background: 'var(--ant-color-bg-layout, #f5f5f5)',
                borderRadius: 6,
                fontSize: 'var(--oa-fs-caption)',
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-word',
                maxHeight: '50vh',
                overflowY: 'auto',
              }}
            >
              {p.text}
            </pre>
          </Card>
        ))}
        {!prompts && <Skeleton active />}
      </Drawer>
    </Card>
  )
}
