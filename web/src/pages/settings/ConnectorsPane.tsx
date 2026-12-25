/**
 * 设置页「连接器」分区（REQ-214/M46）：
 * 外部连接器统一管理面（与「模型管理」平级）——连接器 = 连接对象 × 交付驱动两轴的产品抽象：
 * - 自定义 MCP 连接器：外部 MCP server URL 直通（兼容存量挂载与 oo 预设）；
 * - Kubernetes 连接器：集群 + kubeconfig 凭据（凭据可路径引用或加密内容二选一）；
 * - SSH 连接器：主机 + 私钥/口令凭据。
 * K8s/SSH 由平台托管自研 Go MCP 插件服务承载（进程内嵌 loopback 端口），凭据服务端
 * 绑定（AES-256-GCM）——不进 LLM 上下文、不进工具参数。侧板勾选授权（连接白名单），
 * 本分区只做连接器的生命周期管理与连接测试（REQ-191 先例）。
 */
import { useCallback, useEffect, useState } from 'react'
import HintIcon from './HintIcon'
import { Alert, Button, Empty, Form, Input, InputNumber, Modal, Popconfirm, Select, Space, Spin, Switch, Table, Tag, Tooltip, Typography } from 'antd'
import { ApiOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons'
import { api } from '../../api/client'
import type { Connector } from '../../api/types'
import { useUI } from '../../store/ui'

const KIND_META: { value: Connector['kind']; label: string; color: string; desc: string }[] = [
  { value: 'mcp', label: '自定义 MCP', color: 'blue', desc: '外部 MCP server Streamable HTTP 直通' },
  { value: 'kubernetes', label: 'Kubernetes', color: 'purple', desc: '集群连接（kubectl CLI 包装，凭据服务端绑定）' },
  { value: 'ssh', label: 'SSH', color: 'cyan', desc: '远程主机命令执行（每次调用独立连接）' },
  { value: 'a2a', label: 'A2A 智能体', color: 'geekblue', desc: '外部 A2A 智能体（agent card 握手注册；agent_as_tool 项目协作面作外部成员委派）' },
  // REQ-426/M222：CLI 外部智能体成员（PATH 探测真握手；协作面 channel=cli 委派）
  { value: 'cli', label: 'CLI 智能体', color: 'volcano', desc: '外部 CLI 智能体（Claude Code 等，PATH 探测真握手注册；agent_as_tool 项目协作面作外部成员委派，执行复用平台 CLI 适配器；可入 docker 沙箱〔REQ-427 三前置〕，凭据 env 服务端绑定）' },
  // REQ-433/M229：stdio 桥接（本地 npx/node MCP server）
  { value: 'stdio', label: 'stdio 桥接', color: 'gold', desc: '本地 npx/node MCP server 桥接（平台托管 spawn 进程；命令白名单 npx/node——uvx/Python 触 D-O15 先裁定；每调用独立 spawn 零孤儿进程）' },
  // REQ-658/M466：研发数据源连接器编辑面（数据源四组；写类工具显式开启）
  { value: 'devops', label: '研发数据源', color: 'green', desc: '研发数据源接入（git/issues/CI/测试报告——git·gh CLI 白名单子命令包装，凭据服务端绑定；只读工具带官方 readOnlyHint 标注，写类工具默认关闭、开启后危险档全审）' },
]
const kindMeta = (k: string) => KIND_META.find((x) => x.value === k) ?? KIND_META[0]

/** CLI 后端候选（与后端 inference 注册表 CLI 适配器矩阵一致；claude-code 首件） */
const CLI_BACKENDS = [
  { value: 'claude-code', label: 'Claude Code（claude -p stream-json）' },
  { value: 'opencode', label: 'OpenCode（opencode run）' },
  { value: 'aider', label: 'Aider（aider --message）' },
  { value: 'deepseek-harness', label: 'DeepSeek Harness（dsh headless）' },
]

/** REQ-429：能力矩阵对象 → 展示摘要（与后端 profileMatrixSummary 同口径） */
function fmtMatrix(m: unknown): string | null {
  if (!m || typeof m !== 'object') return null
  const x = m as Record<string, unknown>
  return `对话${x.chat ? '✓' : '✗'} · 流式${x.stream ? '✓' : '✗'} · 技能:${String(x.skills_mode ?? '—')} · MCP:${String(x.mcp_mode ?? '—')}`
}

/** config 摘要（非敏感字段展示） */
function configSummary(c: Connector): string {
  if (c.kind === 'stdio') {
    const args = typeof c.config?.args_json === 'string' ? String(c.config.args_json) : '[]'
    return [c.config?.command, args].filter(Boolean).join(' ')
  }
  if (c.kind === 'mcp' || c.kind === 'a2a') return String(c.config?.url ?? '—')
  if (c.kind === 'cli') {
    const parts = [c.config?.backend, c.config?.cwd, c.config?.sandbox_mode === 'docker' ? 'docker 沙箱' : null].filter(Boolean)
    return parts.length ? parts.join(' · ') : '—'
  }
  if (c.kind === 'kubernetes') {
    const parts = [c.config?.kubeconfig_path, c.config?.context, c.config?.namespace].filter(Boolean)
    return parts.length ? parts.join(' · ') : (c.has_credentials ? '凭据态 kubeconfig' : '—')
  }
  if (c.kind === 'devops') {
    const parts = [c.config?.datasource, c.config?.repo, c.config?.repo_dir].filter(Boolean)
    return parts.length ? parts.join(' · ') : '—'
  }
  const host = c.config?.host ?? '—'
  const user = c.config?.user ? `${c.config.user}@` : ''
  const port = c.config?.port ? `:${c.config.port}` : ''
  return `${user}${host}${port}`
}

export function ConnectorsPane() {
  const { showToast, bumpData } = useUI()
  const [connectors, setConnectors] = useState<Connector[] | null>(null)
  const [modal, setModal] = useState<{ open: boolean; editing?: Connector }>({ open: false })
  const [testing, setTesting] = useState<string | null>(null)
  // REQ-214 P2④：Modal 内「测试连接（不保存）」预检结果
  const [preview, setPreview] = useState<{ ok: boolean; detail: string; tools: string[] } | null>(null)
  const [previewing, setPreviewing] = useState(false)
  const [form] = Form.useForm()
  const kindWatched = (Form.useWatch('kind', form) ?? 'mcp') as Connector['kind']
  const sandboxWatched = Form.useWatch('sandbox_mode', form)
  const datasourceWatched = Form.useWatch('datasource', form)

  const load = useCallback(() => {
    api
      .listConnectors()
      .then((r) => setConnectors(r.connectors ?? []))
      .catch((e) => {
        setConnectors([])
        showToast(`加载连接器失败：${e.message}`, 'err')
      })
  }, [showToast])

  useEffect(() => {
    load()
  }, [load])

  const openCreate = () => {
    form.resetFields()
    form.setFieldsValue({ kind: 'mcp' })
    setPreview(null)
    setModal({ open: true })
  }
  const openEdit = (c: Connector) => {
    form.resetFields()
    form.setFieldsValue({
      kind: c.kind,
      name: c.name,
      description: c.description,
      url: c.config?.url ?? '',
      backend: c.config?.backend ?? '',
      task_prefix: c.config?.task_prefix ?? '',
      cwd: c.config?.cwd ?? '',
      command: c.config?.command ?? '',
      args_json: c.config?.args_json ?? '',
      stdio_env_json: '',
      sandbox_mode: c.config?.sandbox_mode ?? undefined,
      sandbox_image: c.config?.sandbox_image ?? '',
      context_injection: c.config?.context_injection ?? undefined,
      kubeconfig_path: c.config?.kubeconfig_path ?? '',
      context: c.config?.context ?? '',
      namespace: c.config?.namespace ?? '',
      host: c.config?.host ?? '',
      port: c.config?.port ?? undefined,
      user: c.config?.user ?? '',
      read_only: c.config?.read_only === true,
      datasource: c.config?.datasource ?? undefined,
      repo: c.config?.repo ?? '',
      repo_dir: c.config?.repo_dir ?? '',
      git_bin: c.config?.git_bin ?? '',
      gh_bin: c.config?.gh_bin ?? '',
      write: c.config?.write === true,
      // 凭据永不回填——占位提示「已加密存储」
    })
    setPreview(null)
    setModal({ open: true, editing: c })
  }

  const submit = async () => {
    try {
      const v = await form.validateFields()
      const kind = v.kind as Connector['kind']
      const config: Record<string, unknown> = {}
      const credentials: Record<string, unknown> = {}
      if (kind === 'mcp') config.url = (v.url ?? '').trim()
      if (kind === 'a2a') {
        // REQ-416/M212：A2A 外部智能体端点（注册时后端真握手拉 agent card，不可达即注册失败）
        config.url = (v.url ?? '').trim()
        const poll = Number(v.poll_interval_seconds)
        if (Number.isFinite(poll) && poll > 0) config.poll_interval_seconds = poll
        // REQ-430/M226：上下文注入（auto=委派时项目上下文随任务外发对端）
        if (v.context_injection === 'auto') config.context_injection = 'auto'
      }
      if (kind === 'stdio') {
        // REQ-433/M229：stdio 桥接（spawn 进程托管——注册时真握手列工具清单）
        config.command = (v.command ?? '').trim()
        if ((v.args_json ?? '').trim()) config.args_json = (v.args_json ?? '').trim()
        if ((v.env_json ?? '').trim()) {
          try {
            const parsed = JSON.parse(v.env_json)
            if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) credentials.env = parsed
            else {
              showToast('env_json 须为 JSON 对象', 'err')
              return
            }
          } catch {
            showToast('env_json 须为合法 JSON 对象', 'err')
            return
          }
        }
      }
      if (kind === 'cli') {
        // REQ-426/M222：CLI 外部智能体（注册时 PATH 探测真握手，能力入库；不可达即注册失败）
        config.backend = (v.backend ?? '').trim()
        if ((v.task_prefix ?? '').trim()) config.task_prefix = (v.task_prefix ?? '').trim()
        if ((v.cwd ?? '').trim()) config.cwd = (v.cwd ?? '').trim()
        // REQ-427/M223②：沙箱执行世界（docker=三前置闸门在装配期校验；空=宿主进程）
        if (v.sandbox_mode === 'docker') {
          config.sandbox_mode = 'docker'
          if ((v.sandbox_image ?? '').trim()) config.sandbox_image = (v.sandbox_image ?? '').trim()
        }
        // REQ-430/M226：上下文注入（auto=委派时项目上下文随任务外发对端）
        if (v.context_injection === 'auto') config.context_injection = 'auto' 
        // REQ-427/M223③：凭据 env（API key 等，加密落库，注入子进程/容器环境，不进 LLM 上下文）
        if ((v.env_json ?? '').trim()) {
          try {
            const parsed = JSON.parse(v.env_json)
            if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
              credentials.env = parsed
            } else {
              showToast('凭据 env 须为 JSON 对象（如 {"ANTHROPIC_API_KEY": "sk-…"}）', 'err')
              return
            }
          } catch {
            showToast('凭据 env 须为合法 JSON 对象', 'err')
            return
          }
        }
      }
      if (kind === 'kubernetes') {
        if ((v.kubeconfig_path ?? '').trim()) config.kubeconfig_path = (v.kubeconfig_path ?? '').trim()
        if ((v.context ?? '').trim()) config.context = (v.context ?? '').trim()
        if ((v.namespace ?? '').trim()) config.namespace = (v.namespace ?? '').trim()
        config.read_only = v.read_only === true // REQ-214 P2⑦：只读=插件服务不注册 apply
        if ((v.kubeconfig ?? '').trim()) credentials.kubeconfig = v.kubeconfig
      }
      if (kind === 'devops') {
        // REQ-658/M466：数据源白名单；写类工具显式开启（默认关）；gh token 加密落库走子进程 env
        config.datasource = v.datasource
        if ((v.repo ?? '').trim()) config.repo = (v.repo ?? '').trim()
        if ((v.repo_dir ?? '').trim()) config.repo_dir = (v.repo_dir ?? '').trim()
        if ((v.git_bin ?? '').trim()) config.git_bin = (v.git_bin ?? '').trim()
        if ((v.gh_bin ?? '').trim()) config.gh_bin = (v.gh_bin ?? '').trim()
        if (v.datasource === 'issues' || v.datasource === 'ci') config.write = v.write === true
        if ((v.gh_token ?? '').trim()) credentials.gh_token = v.gh_token
      }
      if (kind === 'ssh') {
        config.host = (v.host ?? '').trim()
        if (v.port) config.port = String(v.port)
        if ((v.user ?? '').trim()) config.user = (v.user ?? '').trim()
        if ((v.password ?? '').trim()) credentials.password = v.password
        if ((v.private_key ?? '').trim()) credentials.private_key = v.private_key
        if ((v.passphrase ?? '').trim()) credentials.passphrase = v.passphrase
      }
      if ((kind === 'mcp' || kind === 'a2a') && (v.headers_json ?? '').trim()) {
        // REQ-214 P2③：认证头（JSON 对象，加密进 credentials.headers；如 {"Authorization": "Bearer …"}）
        // REQ-416：a2a 同款凭据头先例（需鉴权的外部 A2A 端点）
        try {
          const parsed = JSON.parse(v.headers_json)
          if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
            credentials.headers = parsed
          }
        } catch {
          showToast('认证头须为合法 JSON 对象', 'err')
          return
        }
      }
      if (modal.editing) {
        const payload: Record<string, unknown> = { name: v.name, description: v.description ?? '', config }
        if (Object.keys(credentials).length > 0) payload.credentials = credentials // 空 = 保留原凭据
        await api.updateConnector(modal.editing.id, payload)
        showToast('连接器已更新')
      } else {
        await api.createConnector({
          kind, name: v.name, description: v.description ?? '', config,
          ...(Object.keys(credentials).length > 0 ? { credentials } : {}),
        })
        showToast('连接器已创建——可在智能体侧板勾选授权')
      }
      setModal({ open: false })
      setPreview(null)
      load()
      bumpData()
    } catch (e: any) {
      if (e?.errorFields) return
      showToast(e.message, 'err')
    }
  }

  const runTest = async (c: Connector) => {
    setTesting(c.id)
    try {
      const r = await api.testConnector(c.id)
      showToast(`${c.name}：${r.detail}`, r.ok ? 'ok' : 'err')
      load()
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setTesting(null)
    }
  }

  // REQ-214 P2④：Modal 内预检（不落库）——创建前先测通
  const runPreview = async () => {
    try {
      const v = await form.validateFields()
      const kind = v.kind as Connector['kind']
      const config: Record<string, unknown> = {}
      const credentials: Record<string, unknown> = {}
      if (kind === 'mcp' || kind === 'a2a') {
        config.url = (v.url ?? '').trim()
        if (kind === 'a2a') {
          const poll = Number(v.poll_interval_seconds)
          if (Number.isFinite(poll) && poll > 0) config.poll_interval_seconds = poll
          if (v.context_injection === 'auto') config.context_injection = 'auto'
        }
        if ((v.headers_json ?? '').trim()) {
          try {
            const parsed = JSON.parse(v.headers_json)
            if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) credentials.headers = parsed
          } catch {
            showToast('认证头须为合法 JSON 对象', 'err')
            return
          }
        }
      }
      if (kind === 'stdio') {
        config.command = (v.command ?? '').trim()
        if ((v.args_json ?? '').trim()) config.args_json = (v.args_json ?? '').trim()
        if ((v.stdio_env_json ?? '').trim()) {
          try {
            const parsed = JSON.parse(v.env_json)
            if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) credentials.env = parsed
          } catch {
            showToast('env_json 须为合法 JSON 对象', 'err')
            return
          }
        }
      }
      if (kind === 'cli') {
        // REQ-426/M222：CLI 外部智能体预检（PATH 探测 + --version，不落库）
        config.backend = (v.backend ?? '').trim()
        if ((v.task_prefix ?? '').trim()) config.task_prefix = (v.task_prefix ?? '').trim()
        if ((v.cwd ?? '').trim()) config.cwd = (v.cwd ?? '').trim()
        if (v.sandbox_mode === 'docker') {
          config.sandbox_mode = 'docker'
          if ((v.sandbox_image ?? '').trim()) config.sandbox_image = (v.sandbox_image ?? '').trim()
        }
        if (v.context_injection === 'auto') config.context_injection = 'auto'
        if ((v.env_json ?? '').trim()) {
          try {
            const parsed = JSON.parse(v.env_json)
            if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) credentials.env = parsed
          } catch {
            showToast('凭据 env 须为合法 JSON 对象', 'err')
            return
          }
        }
      }
      if (kind === 'kubernetes') {
        if ((v.kubeconfig_path ?? '').trim()) config.kubeconfig_path = (v.kubeconfig_path ?? '').trim()
        if ((v.context ?? '').trim()) config.context = (v.context ?? '').trim()
        if ((v.namespace ?? '').trim()) config.namespace = (v.namespace ?? '').trim()
        config.read_only = v.read_only === true
        if ((v.kubeconfig ?? '').trim()) credentials.kubeconfig = v.kubeconfig
      }
      if (kind === 'devops') {
        config.datasource = v.datasource
        if ((v.repo ?? '').trim()) config.repo = (v.repo ?? '').trim()
        if ((v.repo_dir ?? '').trim()) config.repo_dir = (v.repo_dir ?? '').trim()
        if ((v.git_bin ?? '').trim()) config.git_bin = (v.git_bin ?? '').trim()
        if ((v.gh_bin ?? '').trim()) config.gh_bin = (v.gh_bin ?? '').trim()
        if (v.datasource === 'issues' || v.datasource === 'ci') config.write = v.write === true
        if ((v.gh_token ?? '').trim()) credentials.gh_token = v.gh_token
      }
      if (kind === 'ssh') {
        config.host = (v.host ?? '').trim()
        if (v.port) config.port = String(v.port)
        if ((v.user ?? '').trim()) config.user = (v.user ?? '').trim()
        if ((v.password ?? '').trim()) credentials.password = v.password
        if ((v.private_key ?? '').trim()) credentials.private_key = v.private_key
        if ((v.passphrase ?? '').trim()) credentials.passphrase = v.passphrase
      }
      setPreviewing(true)
      const r = await api.previewConnector({ kind, name: v.name || 'preview', config, credentials })
      setPreview(r)
      load()
    } catch (e: any) {
      if (e?.errorFields) return
      showToast(e.message, 'err')
    } finally {
      setPreviewing(false)
    }
  }

  const doDelete = async (c: Connector) => {
    try {
      await api.deleteConnector(c.id)
      showToast('连接器已删除')
      load()
      bumpData()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  if (connectors === null) {
    return <div style={{ padding: 40, textAlign: 'center' }}><Spin /></div>
  }

  return (
    <>
      <div className="settings-head">
        <Typography.Title level={5} style={{ marginTop: 0, marginBottom: 4 }}>
          连接器（REQ-214）
          <HintIcon text="统一 agent 连接外部能力的产品抽象：连接对象（自定义 MCP / Kubernetes / SSH / A2A 智能体 / CLI 智能体）× 交付驱动（MCP 直通 / 平台托管插件服务）。凭据服务端加密绑定，不进模型上下文、不进工具参数；智能体侧板勾选授权（连接白名单）。MCP 工具以 {连接器名}__{tool} 前缀并入白名单候选；A2A 连接器保存时握手注册（agent card），CLI 连接器保存时 PATH 探测真握手（版本入库），二者在项目 agent_as_tool 协作面成为外部成员（REQ-416/426——channel=a2a/cli 区分）。" />
        </Typography.Title>
      </div>
      <Space style={{ margin: '12px 0' }}>
        <Button type="primary" size="small" icon={<PlusOutlined />} onClick={openCreate}>新建连接器</Button>
        <Button size="small" icon={<ReloadOutlined />} onClick={load}>刷新</Button>
      </Space>
      <Table
        size="small"
        rowKey="id"
        dataSource={connectors}
        pagination={false}
        scroll={{ x: 860 }} /* REQ-237 F15：横向滚动兜底 */
        expandable={{
          // REQ-214 P2①：工具清单预览（授权前知道将得到什么工具；未测试过则不可展开）
          // REQ-416：a2a 行展开=注册握手卡片摘要（名称/描述/技能——tools 即技能名）
          rowExpandable: (c) => (c.tools?.length ?? 0) > 0 || ((c.kind === 'a2a' || c.kind === 'cli') && !!c.card),
          expandedRowRender: (c) => (
            <div style={{ padding: '4px 0' }}>
              {c.kind === 'cli' && c.card ? (
                // REQ-426/M222：cli-probe 探测载荷预览（backend/版本/路径）
                <>
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                    CLI 探测（注册握手来源 {String(c.config?.backend ?? '')}）：版本 <b>{String(c.card.version ?? '—')}</b>
                    {c.card.path ? <>，路径 <code>{String(c.card.path)}</code></> : null}
                  </Typography.Text>
                  {c.profile && (
                    <div style={{ marginTop: 6 }}>
                      <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                        {/* REQ-429/M225：能力画像（技能/在环性/成本档——协调者路由信号同源呈现） */}
                        画像：{[
                          c.profile.backend ? `后端 ${String(c.profile.backend)}` : null,
                          c.profile.version ? String(c.profile.version) : null,
                          fmtMatrix(c.profile.matrix),
                          c.profile.inloop ? String(c.profile.inloop) : null,
                          c.profile.cost ? `成本${String(c.profile.cost)}` : null,
                        ].filter(Boolean).join(' · ')}
                      </Typography.Text>
                    </div>
                  )}
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 6 }}>
                    授权后该智能体在项目 agent_as_tool 协作面成为外部成员：协调者委派任务经 CLI 子进程执行（模型由 CLI 自身配置决定），纯文本结果回传，失败沿 REQ-319 语义降级回喂。
                  </Typography.Text>
                </>
              ) : c.kind === 'a2a' && c.card ? (
                <>
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                    Agent Card（注册握手来源 {String(c.config?.url ?? '')}）：对端名 <b>{String(c.card.name ?? '—')}</b>
                    {c.card.description ? <>——{String(c.card.description)}</> : null}
                    ，协议 {String(c.card.preferredTransport ?? 'JSONRPC')}
                  </Typography.Text>
                  <div style={{ marginTop: 6, display: 'flex', flexWrap: 'wrap', gap: 4 }}>
                    {(c.tools ?? []).map((t) => <Tag key={t} color="geekblue" style={{ margin: 0 }}>技能：{t}</Tag>)}
                  </div>
                  {c.profile && (
                    <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 6 }}>
                      画像：{[
                        c.profile.protocol ? `协议 ${String(c.profile.protocol)}` : null,
                        c.profile.inloop ? String(c.profile.inloop) : null,
                        c.profile.cost ? `成本${String(c.profile.cost)}` : null,
                      ].filter(Boolean).join(' · ')}
                    </Typography.Text>
                  )}
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 6 }}>
                    授权后该智能体在项目 agent_as_tool 协作面成为外部成员：协调者委派任务经 message/send + tasks/get 轮询，纯文本结果回传。
                  </Typography.Text>
                </>
              ) : (
                <>
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>授权本连接器后，模型将获得以下工具（<code>{'{连接器名}__{工具名}'}</code> 前缀）：</Typography.Text>
                  <div style={{ marginTop: 6, display: 'flex', flexWrap: 'wrap', gap: 4 }}>
                    {(c.tools ?? []).map((t) => <Tag key={t} style={{ margin: 0 }}><code style={{ fontSize: 'var(--oa-fs-caption)' }}>{t}</code></Tag>)}
                  </div>
                </>
              )}
            </div>
          ),
        }}
        locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无连接器——点「新建连接器」创建；智能体侧板勾选授权后生效" /> }}
        columns={[
          {
            title: '名称', key: 'name', render: (_, c) => (
              <span>
                <Typography.Text strong style={{ fontSize: 'var(--oa-fs-body)' }}>{c.name}</Typography.Text>
                {c.is_builtin && <Tag style={{ marginInlineStart: 6 }}>内置</Tag>}
              </span>
            ),
          },
          {
            title: '类型', key: 'kind', width: 120, render: (_, c) => {
              const m = kindMeta(c.kind)
              return <Tooltip title={m.desc}><Tag color={m.color} style={{ margin: 0 }}>{m.label}</Tag></Tooltip>
            },
          },
          { title: '连接目标', key: 'target', render: (_, c) => <Typography.Text code style={{ fontSize: 'var(--oa-fs-caption)' }}>{configSummary(c)}</Typography.Text> },
          {
            title: '凭据', key: 'cred', width: 80, align: 'center', render: (_, c) =>
              c.has_credentials ? <Tag color="green" style={{ margin: 0 }}>已加密</Tag> : <Tag style={{ margin: 0 }}>无</Tag>,
          },
          {
            title: '状态', key: 'status', width: 90, render: (_, c) => {
              // REQ-214 P2⑤：状态时效——Tooltip 带最近测试时间（状态为时点快照不自动刷新）
              const tested = c.tested_at ? new Date(c.tested_at).toLocaleString() : ''
              const tip = c.status === 'unknown' ? '未测试' : `${c.status_detail || ''}${tested ? `（${tested} 测试）` : ''}`
              return (
                <Tooltip title={tip}>
                  <Tag color={c.status === 'ok' ? 'green' : c.status === 'error' ? 'red' : 'default'} style={{ margin: 0 }}>
                    {c.status === 'ok' ? '可达' : c.status === 'error' ? '不可达' : '未测试'}
                  </Tag>
                </Tooltip>
              )
            },
          },
          {
            title: '被引用', key: 'refs', width: 140, render: (_, c) =>
              c.refs.length ? <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{c.refs.join('、')}</Typography.Text> : <Typography.Text type="secondary">—</Typography.Text>,
          },
          {
            title: '操作', key: 'ops', width: 190, render: (_, c) => (
              <Space size={4}>
                <Button size="small" icon={<ApiOutlined />} loading={testing === c.id} onClick={() => runTest(c)}>测试</Button>
                <Button size="small" onClick={() => openEdit(c)} disabled={c.is_builtin}>编辑</Button>
                {c.is_builtin ? (
                  <Tooltip title="内置连接器不可删除"><Button size="small" disabled>删除</Button></Tooltip>
                ) : (
                  <Popconfirm
                    title="删除连接器？"
                    description={c.refs.length ? `仍被 ${c.refs.join('、')} 引用，须先取消授权` : '删除后引用它的智能体装配时将告警降级'}
                    onConfirm={() => doDelete(c)}
                  >
                    <Button size="small" danger>删除</Button>
                  </Popconfirm>
                )}
              </Space>
            ),
          },
        ]}
      />
      <Alert
        style={{ marginTop: 12 }}
        type="info"
        showIcon
        title="安全边界：凭据仅在创建/编辑时提交一次（AES-256-GCM 加密落库），平台不回传明文；K8s/SSH 连接器由平台托管插件服务承载，工具调用仍受智能体「工具调用人工审批」约束。"
      />

      <Modal
        title={modal.editing ? `编辑连接器 · ${modal.editing.name}` : '新建连接器'}
        open={modal.open}
        onCancel={() => setModal({ open: false })}
        onOk={submit}
        okText="保存"
        cancelText="取消"
        width={520}
        destroyOnHidden
      >
        <Form form={form} layout="vertical" requiredMark={false} size="small">
          <Space.Compact block style={{ marginBottom: 0 }}>
            <Form.Item name="kind" label="类型" style={{ width: 160 }} extra={kindMeta(kindWatched).desc}>
              <Select
                disabled={!!modal.editing}
                options={KIND_META.map((k) => ({ value: k.value, label: k.label }))}
              />
            </Form.Item>
            <Form.Item
              name="name"
              label="实例名"
              style={{ flex: 1, marginInlineStart: 8 }}
              rules={[
                { required: true, message: '实例名必填' },
                { pattern: /^[a-zA-Z0-9_-]+$/, message: '字母/数字/下划线/连字符（装配前缀槽位）' },
              ]}
              extra="工具前缀 {实例名}__{tool}；同类多实例天然区分"
            >
              <Input placeholder="如 prod-k8s / ops-ssh" disabled={!!modal.editing} />
            </Form.Item>
          </Space.Compact>
          <Form.Item name="description" label="描述">
            <Input placeholder="一句话说明（可选）" />
          </Form.Item>

          {(kindWatched === 'mcp' || kindWatched === 'a2a') && (
            <>
              <Form.Item
                name="url"
                label={kindWatched === 'a2a' ? 'A2A 智能体端点 URL' : 'MCP 端点 URL'}
                rules={[{ required: true, message: 'URL 必填' }, { pattern: /^https?:\/\//, message: '须为 http(s) URL' }]}
                extra={kindWatched === 'a2a'
                  ? '如 http://host:8080/api/a2a/agents/{id}；卡地址自动兼容（惯例 /.well-known/agent-card.json 优先，实现变体 <端点>/agent-card.json 回退，也可直接填卡地址）——保存时即握手拉卡，均未命中则注册失败'
                  : '如 http://127.0.0.1:8092/mcp；指向本平台 /mcp 属自引用会被装配拒绝'}
              >
                <Input placeholder={kindWatched === 'a2a' ? 'http://other-host:8080/api/a2a/agents/{id}' : 'http://127.0.0.1:8092/mcp'} />
              </Form.Item>
              {kindWatched === 'a2a' && (
                <>
                  <Form.Item name="poll_interval_seconds" label="任务轮询间隔（秒）" extra="委派后经 tasks/get 轮询至终态（无 stream 订阅，与对端 capabilities.streaming=false 对称）；缺省 2 秒">
                    <InputNumber min={0.2} max={30} step={0.5} style={{ width: 160 }} placeholder="2" />
                  </Form.Item>
                  <Form.Item name="context_injection" label="上下文注入（REQ-430）" extra="auto=委派时平台项目上下文（文件清单/知识库检索/本体概念）随任务提供给对端——内容将外发，请确认数据边界；默认关">
                    <Select
                      allowClear
                      placeholder="关（默认，任务须自包含）"
                      options={[{ value: 'auto', label: 'auto（自动注入项目上下文）' }]}
                    />
                  </Form.Item>
                </>
              )}
              <Form.Item
                name="headers_json"
                label="认证头（凭据，可选）"
                extra={modal.editing?.has_credentials ? '已加密存储，留空保持不变' : '需鉴权的外部服务填写，如 {"Authorization": "Bearer sk-…"}（JSON 对象；加密落库，请求时注入）'}
              >
                <Input.TextArea rows={2} placeholder='{"Authorization": "Bearer …"}' />
              </Form.Item>
            </>
          )}

          {kindWatched === 'stdio' && (
            <>
              {/* REQ-433/M229：stdio 桥接——命令白名单 npx/node（uvx/Python 触 D-O15 先裁定） */}
              <Form.Item
                name="command"
                label="启动命令"
                rules={[{ required: true, message: '命令必填' }]}
                extra="仅 npx | node（REQ-433 先行范围；uvx/Python 触 D-O15 需先裁定）；保存时即 spawn+握手列工具清单"
              >
                <Input placeholder="npx" />
              </Form.Item>
              <Form.Item name="args_json" label="启动参数（JSON 数组）" extra={'如 ["-y","@modelcontextprotocol/server-memory"]'}>
                <Input.TextArea rows={2} placeholder='["-y","@modelcontextprotocol/server-memory"]' />
              </Form.Item>
              <Form.Item
                name="stdio_env_json"
                label="进程环境变量（可选）"
                extra='注入 spawn 进程（如 {"API_KEY":"…"}）；加密落库，不进模型上下文'
              >
                <Input.TextArea rows={2} placeholder='{"API_KEY": "…"}' />
              </Form.Item>
            </>
          )}

          {kindWatched === 'devops' && (
            <>
              {/* REQ-554/M361 数据源四组；REQ-658/M466 编辑面与写类工具开关（后端白名单子命令，不经 shell） */}
              <Form.Item name="datasource" label="数据源" rules={[{ required: true, message: '数据源必填' }]} extra="git=仓库只读五工具；issues=gh issue 清单/详情；ci=gh run 清单/详情；testreport=测试报告解析（纯 Go 零子进程）">
                <Select
                  allowClear={false}
                  placeholder="选择数据源"
                  options={[
                    { value: 'git', label: 'git 仓库（本地工作目录）' },
                    { value: 'issues', label: 'GitHub Issues（gh CLI）' },
                    { value: 'ci', label: 'GitHub Actions（gh CLI）' },
                    { value: 'testreport', label: '测试报告解析' },
                  ]}
                />
              </Form.Item>
              {datasourceWatched === 'git' && (
                <>
                  <Form.Item name="repo_dir" label="仓库工作目录" rules={[{ required: true, message: '仓库工作目录必填' }]} extra="git 子命令在该目录内执行（绝对路径）；每次调用一条构造好的只读子命令，不经 shell">
                    <Input placeholder="D:/work/my-repo" />
                  </Form.Item>
                  <Form.Item name="git_bin" label="git 可执行文件（可选）" extra="默认 git（PATH 查找）">
                    <Input placeholder="git" />
                  </Form.Item>
                </>
              )}
              {(datasourceWatched === 'issues' || datasourceWatched === 'ci') && (
                <>
                  <Form.Item name="repo" label="仓库（owner/name）" extra="gh -R 参数；留空用 gh 默认仓库配置">
                    <Input placeholder="ontoagents/ontoagents" />
                  </Form.Item>
                  <Form.Item name="gh_bin" label="gh 可执行文件（可选）" extra="默认 gh（PATH 查找）">
                    <Input placeholder="gh" />
                  </Form.Item>
                  <Form.Item
                    name="write"
                    label="写类工具"
                    valuePropName="checked"
                    tooltip="开启后追加写工具（issues：gh_issue_create / gh_issue_comment；ci：gh_run_dispatch）——非只读且破坏性标注，危险档审批下每次全审；默认关闭只读"
                    extra="开启后建议把使用它的智能体的审批档设为危险档；工具调用事件照常进账本（审计记录）"
                  >
                    <Switch size="small" />
                  </Form.Item>
                  <Form.Item
                    name="gh_token"
                    label="gh token（凭据，可选）"
                    extra={modal.editing?.has_credentials ? '已加密存储，留空保持不变' : '可选——加密落库，经子进程环境变量注入，不进模型上下文、不进工具参数'}
                  >
                    <Input.Password placeholder="ghp_…" />
                  </Form.Item>
                </>
              )}
              {datasourceWatched === 'testreport' && (
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                  test_report_parse 把测试输出解析为结构化 pass/fail 清单（go test -json 或 junit XML）；执行面仍走沙箱命令工具。
                </Typography.Text>
              )}
            </>
          )}
          {kindWatched === 'cli' && (
            <>
              {/* REQ-426/M222：CLI 外部智能体——backend 候选沿 inference 适配器矩阵；保存时 PATH 探测真握手 */}
              <Form.Item
                name="backend"
                label="CLI 后端"
                rules={[{ required: true, message: 'CLI 后端必填' }]}
                extra="保存时即 PATH 探测 + --version 真握手（二进制不可达注册失败）；执行复用平台 CLI 适配器子进程，模型由 CLI 自身配置决定"
              >
                <Select options={CLI_BACKENDS} placeholder="claude-code" />
              </Form.Item>
              <Form.Item name="task_prefix" label="角色约束前缀（可选）" extra="每次委派拼在任务描述前，如「只输出 diff 不改文件」——成员角色化约束">
                <Input placeholder="只输出审查结论，不修改任何文件" />
              </Form.Item>
              <Form.Item name="cwd" label="子进程工作目录（可选）" extra="空 = 继承平台后端进程工作目录；填绝对路径则 CLI 在该目录内执行（编码类成员指向项目目录）；docker 沙箱模式下为容器绑定目录（安全根）">
                <Input placeholder="/home/user/my-project" />
              </Form.Item>
              <Form.Item name="sandbox_mode" label="执行世界" extra="宿主进程=CLI 直接跑在平台宿主（默认）；docker 沙箱=子进程迁入容器（REQ-427 三前置闸门：docker 可达 + 绑定目录 + 审批档 danger/all，任一不满足不装配）">
                <Select
                  allowClear
                  placeholder="宿主进程（默认）"
                  options={[
                    { value: 'docker', label: 'docker 沙箱（三前置闸门）' },
                  ]}
                />
              </Form.Item>
              {sandboxWatched === 'docker' && (
                <Form.Item name="sandbox_image" label="沙箱镜像" extra="须自备目标 CLI 二进制与登录态（如 eino-lab/agentd:dev 定制镜像）；必填于 docker 模式">
                  <Input placeholder="registry.example.com/cli-agent:latest" />
                </Form.Item>
              )}
              <Form.Item name="context_injection" label="上下文注入（REQ-430）" extra="auto=委派时平台项目上下文（文件清单/知识库检索/本体概念）拼入任务描述发给 CLI——内容将外发（沙箱模式随容器），请确认数据边界；默认关">
                <Select
                  allowClear
                  placeholder="关（默认，任务须自包含）"
                  options={[{ value: 'auto', label: 'auto（自动注入项目上下文）' }]}
                />
              </Form.Item>
              <Form.Item
                name="env_json"
                label="凭据 env（可选）"
                extra={modal.editing?.has_credentials ? '已加密存储，留空保持不变' : 'CLI 登录凭据以环境变量注入（REQ-427③，如 {"ANTHROPIC_API_KEY": "sk-…"}）；加密落库，不进模型上下文、不进工具参数'}
              >
                <Input.TextArea rows={2} placeholder='{"ANTHROPIC_API_KEY": "sk-…"}' />
              </Form.Item>
            </>
          )}

          {kindWatched === 'kubernetes' && (
            <>
              <Form.Item name="kubeconfig_path" label="kubeconfig 路径" extra="与下方凭据内容二选一；路径引用（REQ-191 同口径，如 ~/.kube/config）">
                <Input placeholder="/home/user/.kube/config" />
              </Form.Item>
              <Space.Compact block>
                <Form.Item name="context" label="context" style={{ width: '50%', paddingInlineEnd: 8 }}>
                  <Input placeholder="空 = 当前 context" />
                </Form.Item>
                <Form.Item name="namespace" label="缺省命名空间" style={{ width: '50%' }}>
                  <Input placeholder="空 = kubeconfig 默认" />
                </Form.Item>
              </Space.Compact>
              <Form.Item
                name="read_only"
                label="只读模式"
                valuePropName="checked"
                tooltip="开启后不注册 kubectl_apply 写工具（模型只能 get/describe/logs）——工具级白名单的最轻形态"
                extra="生产集群建议开启；需要写操作时关闭并配合「工具调用人工审批」使用"
              >
                <Switch size="small" />
              </Form.Item>
              <Form.Item
                name="kubeconfig"
                label="kubeconfig 内容（凭据）"
                extra={modal.editing?.has_credentials ? '已加密存储，留空保持不变' : '可选——粘贴 kubeconfig 文件内容（加密落库，永不上模型上下文）'}
              >
                <Input.TextArea rows={4} placeholder="apiVersion: v1&#10;kind: Config…" />
              </Form.Item>
            </>
          )}

          {kindWatched === 'ssh' && (
            <>
              <Space.Compact block>
                <Form.Item
                  name="host" label="主机" style={{ width: '45%', paddingInlineEnd: 8 }}
                  rules={[{ required: true, message: '主机必填' }]}
                >
                  <Input placeholder="10.0.0.5" />
                </Form.Item>
                <Form.Item name="port" label="端口" style={{ width: '20%', paddingInlineEnd: 8 }}>
                  <InputNumber min={1} max={65535} style={{ width: '100%' }} placeholder="22" />
                </Form.Item>
                <Form.Item name="user" label="用户" style={{ width: '35%' }}>
                  <Input placeholder="root（默认）" />
                </Form.Item>
              </Space.Compact>
              <Form.Item name="password" label="口令（凭据）" extra={modal.editing?.has_credentials ? '已加密存储，留空保持不变' : '与私钥二选一；加密落库'}>
                <Input.Password placeholder="••••••••" autoComplete="new-password" />
              </Form.Item>
              <Form.Item name="private_key" label="私钥（凭据）" extra={modal.editing?.has_credentials ? '已加密存储，留空保持不变' : 'PEM 内容；加密落库，永不上模型上下文'}>
                <Input.TextArea rows={4} placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" />
              </Form.Item>
              <Form.Item name="passphrase" label="私钥口令（凭据）">
                <Input.Password placeholder="私钥无口令则留空" autoComplete="new-password" />
              </Form.Item>
            </>
          )}
        </Form>
        <div style={{ borderTop: '1px solid var(--oa-line)', paddingTop: 10, marginTop: 4 }}>
          <Space size={8} align="center">
            <Button size="small" icon={<ApiOutlined />} loading={previewing} onClick={runPreview}>
              测试连接（不保存）
            </Button>
            {preview && (
              <Typography.Text type={preview.ok ? 'secondary' : 'danger'} style={{ fontSize: 'var(--oa-fs-caption)' }}>
                {preview.ok ? '✓ ' : '✗ '}{preview.detail}
              </Typography.Text>
            )}
          </Space>
          {preview?.ok && (preview.tools?.length ?? 0) > 0 && (
            <div style={{ marginTop: 6, display: 'flex', flexWrap: 'wrap', gap: 4 }}>
              {preview.tools.map((t) => <Tag key={t} style={{ margin: 0 }}><code style={{ fontSize: 'var(--oa-fs-caption)' }}>{t}</code></Tag>)}
            </div>
          )}
        </div>
      </Modal>
    </>
  )
}
