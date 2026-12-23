import { useEffect, useMemo, useState } from 'react'
import { Button, DatePicker, Dropdown, Menu, Popconfirm, Result, Segmented, Space, Splitter, Table, Tag, Tooltip, Typography, Upload } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import type { Dayjs } from 'dayjs'
import { ApiOutlined, CheckCircleOutlined, DeleteOutlined, DownloadOutlined, EditOutlined, MoreOutlined, UploadOutlined } from '@ant-design/icons'
import { api } from '../api/client'
import type { ProviderGroupMeta } from '../api/client'
import HintIcon from './settings/HintIcon'
import LoadErrorAlert from '../components/LoadErrorAlert'
import type { InferenceBackendStatus, ModelConnection, UsageGroupBy, UsageRow } from '../api/types'
import { useUI } from '../store/ui'
import { SIDEBAR_WIDTH, sidebarDefaultSize, sidebarRemember } from '../lib/layout'
import { DiscoverPanel } from './settings/DiscoverPanel'
import { ModelModal } from './settings/ModelModal'
import { ProviderModal } from './settings/ProviderModal'
import { RuntimeEnvPane } from './settings/RuntimeEnvPane'
import { ConnectorsPane } from './settings/ConnectorsPane'
import { ProtocolPane } from './settings/ProtocolPane'
import { isBuiltinVendor, providerOfName, vendorDisplayOf, vendorKeyOf, type ProviderGroup } from './settings/grouping'
import AppearancePanel from './settings/AppearancePanel'
import ManagedInstallControl from '../components/ManagedInstallControl'

type Category = 'models' | 'connectors' | 'stats' | 'inference' | 'runtime' | 'security' | 'diag' | 'protocol' | 'appearance'
/** 统计维度：供应商为前端归并（后端无提供商实体），其余直接映射后端 group_by */
type StatsDimension = 'model' | 'supplier' | 'agent' | 'project' | 'member'

const fmtNum = (n?: number) => (n ?? 0).toLocaleString()

/**
 * 设置页（原型 06 §3.6 v0.4 布局）：
 * - 左栏设置分类：模型管理（默认选中）/ 使用统计 / 全局参数（P1 预留）/ 数据与安全（P2 预留），同级独立；
 * - 右栏「模型管理」：提供商与模型合并为单个可折叠列表；
 * - 右栏「使用统计」：按模型 / 供应商 / 智能体 / 项目聚合 + 时间范围筛选。
 * REQ-172：添加/编辑提供商、添加/编辑模型弹窗与自动发现面板拆分至 ./settings/ 组件。
 */
import ScheduleList from '../components/ScheduleList'
import { CollapsedRail, SidebarCollapseButton, useSidebarCollapse } from '../lib/sidebar'
export default function SettingsPage() {
  const rail = useSidebarCollapse('eino.settings.sidebar.collapsed')
  const { showToast } = useUI()
  const [conns, setConns] = useState<ModelConnection[]>([])
  // REQ-174：支持外部深链（对话输入区「模型管理」入口经 localStorage 预置分类）
  // REQ-191：旧分类 key global（全局参数）已更名 runtime（运行环境），历史记忆兼容重定向
  const [category, setCategory] = useState<Category>(() => {
    const stored = localStorage.getItem('eino.settings.section')
    // 旧深链兼容重定向（REQ-191 global 分区退役 / REQ-213 assistant 分区删除，配置统一走智能体侧板）
    if (stored === 'global') return 'runtime'
    if (stored === 'assistant') return 'models'
    return (stored as Category) || 'models'
  })
  // undefined = 关闭；'new' = 新建；对象 = 编辑
  const [providerModal, setProviderModal] = useState<ProviderGroup | 'new' | undefined>(undefined)
  const [modelModal, setModelModal] = useState<ModelConnection | 'new' | undefined>(undefined)
  // 新建模型时预选的提供商分组 key（从某提供商行「＋添加模型」进入）
  const [modelInitProvider, setModelInitProvider] = useState<string | undefined>(undefined)
  const [testing, setTesting] = useState<string | null>(null)
  // 合并列表：展开的提供商行；以及当前触发「自动获取模型」的提供商 key
  const [expandedKeys, setExpandedKeys] = useState<string[]>([])
  const [discoverKey, setDiscoverKey] = useState<string | null>(null)

  const [groupMetas, setGroupMetas] = useState<ProviderGroupMeta[]>([])
  const [loadErr, setLoadErr] = useState<string | null>(null) // REQ-515/M322 三态收口
  const reload = () => {
    // REQ-515/M322 三态收口：连接/组列表失败进错误态（LoadErrorAlert），不再吞成空列表引导重建
    api.listConnections().then((cs) => { setConns(cs); setLoadErr(null) }).catch((e) => { setConns([]); setLoadErr(e?.message ?? '模型连接列表加载失败') })
    api.listProviderGroups().then(setGroupMetas).catch(() => setGroupMetas([]))
  }
  useEffect(reload, [])

  // 供应商归组（界面优化批 2026-10-16）：按厂商聚合——同厂商多协议/多地址连接归同一条供应商行
  //（不再供应商×协议正交拆行）；锚点=组内首个成员（Key 共享 copy_key_from 沿用）；展示名别名优先。
  const groups = useMemo<ProviderGroup[]>(() => {
    const aliasOf = new Map(groupMetas.map((g) => [g.id, g.alias]))
    const map = new Map<string, ProviderGroup>()
    for (const c of conns) {
      const key = vendorKeyOf(c.name)
      let g = map.get(key)
      if (!g) {
        const alias = c.provider_group_id ? aliasOf.get(c.provider_group_id) ?? '' : ''
        g = { key, id: c.provider_group_id ?? '', alias, name: alias || vendorDisplayOf(c.name), baseUrl: c.base_url, protocol: c.protocol, anchor: c, members: [] }
        map.set(key, g)
      }
      g.members.push(c)
    }
    return [...map.values()]
  }, [conns, groupMetas])

  const hasChat = conns.some((c) => c.conn_type === 'chat' && c.has_key && c.enabled)

  const openModelModal = (conn: ModelConnection | 'new', providerKey?: string) => {
    setModelInitProvider(providerKey)
    setModelModal(conn)
  }

  const setDefault = async (c: ModelConnection) => {
    try {
      await api.setDefaultConnection(c.id)
      showToast(`已设为默认 ${c.conn_type === 'chat' ? '对话' : '向量'}模型`)
      reload()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  const remove = async (c: ModelConnection) => {
    try {
      await api.deleteConnection(c.id)
      showToast('已删除')
      reload()
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  // 提供商删除 = 删除组内全部连接（Popconfirm 中明示数量；被智能体引用的后端会拒绝并中断）
  const removeGroup = async (g: ProviderGroup) => {
    for (const c of g.members) {
      try {
        await api.deleteConnection(c.id)
      } catch (e: any) {
        showToast(e.message, 'err')
        reload()
        return
      }
    }
    showToast(`已删除提供商「${g.name}」及 ${g.members.length} 个模型连接`)
    reload()
  }

  const test = async (c: ModelConnection) => {
    setTesting(c.id)
    try {
      const r = await api.testConnection({ id: c.id })
      showToast(r.ok ? `连接成功（${r.elapsed_ms}ms）` : `失败：${r.error}`, r.ok ? 'ok' : 'err')
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setTesting(null)
    }
  }

  // 「自动获取模型」：展开该提供商行并挂载发现面板（面板内自行拉取，失败降级为手动添加）
  const startDiscover = (g: ProviderGroup) => {
    setExpandedKeys((prev) => (prev.includes(g.key) ? prev : [...prev, g.key]))
    setDiscoverKey(g.key)
  }

  // 提供商行：名称（REQ-177①：协议为连接属性，行上不再显示协议徽标）/ Base URL / API Key 掩码 / 启用 / 模型数 / 行内操作
  const providerColumns: ColumnsType<ProviderGroup> = [
    {
      title: '提供商',
      dataIndex: 'name',
      width: '15%', // 界面优化批：列宽百分比动态适配（随侧栏拖拽/窗口变化等比伸缩，供应商列不再被挤压；展开表多一列图标列，百分比总和留 7% 量）
      render: (_, g) => (
        <Typography.Text strong>
          {g.name}
          {/* 界面优化批：只区分内置/自定义供应商（不再供应商×协议正交拆行） */}
          {/* REQ-493：分类标注灰字化 */}
          <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', fontWeight: 400, marginInlineStart: 6 }}>
            {isBuiltinVendor(g.anchor.name) ? '内置' : '自定义'}
          </Typography.Text>
        </Typography.Text>
      ),
    },
    {
      // 界面优化批：协议↔接入地址配对展示（组内 distinct 对）——同一供应商多协议时逐对可见，
      // 不再只显示锚点连接的单条地址
      title: '协议 / 接入地址',
      key: 'proto',
      width: '30%',
      render: (_, g) => {
        const pairs = [...new Map(g.members.filter((m) => m.base_url).map((m) => [`${m.protocol}::${m.base_url}`, m])).values()]
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 2, minWidth: 0 }} data-testid="provider-proto-pairs">
            {pairs.map((m) => (
              <div key={`${m.protocol}::${m.base_url}`} style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
                <Typography.Text type="secondary" style={{ margin: 0, fontSize: 'var(--oa-fs-caption)' }}>{m.protocol === 'anthropic' ? 'anthropic' : 'openai'}</Typography.Text>
                <Typography.Text code style={{ fontSize: 'var(--oa-fs-caption)' }} ellipsis>{m.base_url}</Typography.Text>
              </div>
            ))}
          </div>
        )
      },
    },
    {
      title: 'API Key',
      key: 'key',
      width: '14%',
      render: (_, g) => {
        const withKey = g.members.find((m) => m.has_key)
        return <Typography.Text type={withKey ? 'secondary' : 'warning'} style={{ fontSize: 'var(--oa-fs-caption)' }}>{withKey ? withKey.api_key_hint : '未设置'}</Typography.Text>
      },
    },
    {
      title: '启用',
      key: 'status',
      width: '9%',
      render: (_, g) => {
        const on = g.members.filter((m) => m.enabled).length
        if (on === g.members.length) return <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>启用</Typography.Text>
        if (on === 0) return <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>停用</Typography.Text>
        return <Tag color="orange" style={{ margin: 0 }}>启用 {on}/{g.members.length}</Tag>
      },
    },
    { title: '模型数', key: 'count', width: '6%', align: 'center', render: (_, g) => <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{g.members.length}</Typography.Text> },
    {
      title: '操作',
      key: 'ops',
      width: '19%',
      render: (_, g) => {
        // 测试代表连接：优先取组内存有 Key 的成员
        const rep = g.members.find((m) => m.has_key) ?? g.anchor
        return (
          // REQ-493：操作列灰图标+「更多」菜单收纳（添加/自动获取）；hover 显隐随 provider-ops
          <Space size={0} wrap className="provider-ops">
            <Tooltip title="测试连接">
              <Button type="text" size="small" aria-label="测试连接" icon={<ApiOutlined />} loading={testing === rep.id} onClick={() => test(rep)} />
            </Tooltip>
            <Tooltip title="编辑提供商">
              <Button type="text" size="small" aria-label="编辑" icon={<EditOutlined />} onClick={() => setProviderModal(g)} />
            </Tooltip>
            <Popconfirm
              title={`删除提供商「${g.name}」？`}
              description={`将同时删除其下全部 ${g.members.length} 个模型连接；被智能体引用的连接需先解除引用。`}
              okText="删除"
              okButtonProps={{ danger: true }}
              cancelText="取消"
              onConfirm={() => removeGroup(g)}
            >
              <Tooltip title="删除提供商">
                <Button type="text" size="small" danger aria-label="删除" icon={<DeleteOutlined />} />
              </Tooltip>
            </Popconfirm>
            <Dropdown
              menu={{
                items: [
                  { key: 'add', label: '＋ 添加模型' },
                  { key: 'discover', label: '自动获取模型' },
                ],
                onClick: ({ key }) => (key === 'add' ? openModelModal('new', g.key) : startDiscover(g)),
              }}
            >
              <Button type="text" size="small" aria-label="更多操作" icon={<MoreOutlined />} />
            </Dropdown>
          </Space>
        )
      },
    },
  ]

  // 展开区：一条连接一行（模型名 / 类型 / 默认 / 操作）
  const modelColumns: ColumnsType<ModelConnection> = [
    { title: '模型', dataIndex: 'model_name', render: (v: string) => <Typography.Text code style={{ fontSize: 'var(--oa-fs-caption)' }}>{v}</Typography.Text> },
    { title: '类型', dataIndex: 'conn_type', width: '24%', render: (t: string, c) => (
      <Space size={4}>
        {/* REQ-493：类型标注灰字化 */}
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{t === 'chat' ? 'chat' : 'embedding'}</Typography.Text>
        {/* REQ-177①：协议为连接属性，混合协议组内逐连接可见 */}
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{c.protocol === 'anthropic' ? 'anthropic' : 'openai'}</Typography.Text>
      </Space>
    ) },
    { title: '默认', dataIndex: 'is_default', width: '16%', render: (_, c) => (c.is_default ? <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{c.conn_type} 默认</Typography.Text> : <Typography.Text type="secondary">—</Typography.Text>) },
    {
      title: '操作',
      key: 'ops',
      width: '26%',
      render: (_, c) => (
        // REQ-493：模型行操作列灰图标化
        <Space size={0} wrap className="provider-ops">
          <Tooltip title="测试连接">
            <Button type="text" size="small" aria-label="测试连接" icon={<ApiOutlined />} loading={testing === c.id} onClick={() => test(c)} />
          </Tooltip>
          <Tooltip title="编辑连接">
            <Button type="text" size="small" aria-label="编辑" icon={<EditOutlined />} onClick={() => openModelModal(c)} />
          </Tooltip>
          {c.is_default ? null : (
            <Tooltip title="设为默认">
              <Button type="text" size="small" aria-label="设为默认" icon={<CheckCircleOutlined />} onClick={() => setDefault(c)} />
            </Tooltip>
          )}
          <Popconfirm
            title={`删除模型「${c.model_name}」？`}
            description="仅删除该模型连接；同提供商的其他模型不受影响。"
            okText="删除"
            okButtonProps={{ danger: true }}
            cancelText="取消"
            onConfirm={() => remove(c)}
          >
            <Tooltip title="删除连接">
              <Button type="text" size="small" danger aria-label="删除" icon={<DeleteOutlined />} />
            </Tooltip>
          </Popconfirm>
        </Space>
      ),
    },
  ]

  const expandedRowRender = (g: ProviderGroup) => (
    <div className="provider-models">
      {discoverKey === g.key && (
        <DiscoverPanel
          key={g.key}
          group={g}
          conns={conns}
          onManualAdd={() => openModelModal('new', g.key)}
          onClose={() => setDiscoverKey(null)}
          onAdded={() => { setDiscoverKey(null); reload() }}
        />
      )}
      <Table<ModelConnection>
        rowKey="id"
        columns={modelColumns}
        dataSource={g.members}
        pagination={false}
        size="small"
        showHeader={false}
        locale={{ emptyText: '暂无模型，点击该行「＋添加模型」' }}
      />
    </div>
  )

  return (
    <Splitter
      className="main sidebar-splitter"
      onResizeEnd={sidebarRemember}
    >
      <Splitter.Panel defaultSize={sidebarDefaultSize()} min={SIDEBAR_WIDTH.min} max={SIDEBAR_WIDTH.max} className="sidebar-panel">
        {rail.collapsed ? (
        <CollapsedRail onExpand={rail.toggle} ariaLabel="设置侧栏（已收起）" />
      ) : (
        <aside className="sidebar">
          <div className="side-head">
            <span className="side-title">设置</span>
            <SidebarCollapseButton onClick={rail.toggle} />
          </div>
          <Menu
            mode="vertical"
            selectedKeys={[category]}
            onClick={({ key }) => setCategory(key as Category)}
            style={{ padding: '0 10px', background: 'transparent' }}
            items={[
              { key: 'models', label: '模型管理' },
              { key: 'connectors', label: '连接器' },
              { key: 'protocol', label: '协议' },
              { key: 'inference', label: '推理后端' },
              { key: 'stats', label: '使用统计' },
              { key: 'runtime', label: <Space size={6}>运行环境</Space> },
              { key: 'security', label: '数据与安全' },
              { key: 'diag', label: '诊断与备份' },
              { key: 'appearance', label: '外观' },
            ]}
          />
          <div className="settings-note" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <HintIcon text="模型连接集中在此维护，智能体配置只做引用（chat / embedding 各至多一条默认）。" />
            <span>模型连接引用口径</span>
          </div>
        </aside>
      )}
      </Splitter.Panel>
      <Splitter.Panel className="content-panel">

        <div className="settings-main">
          {category === 'inference' ? (
            <InferencePanel />
          ) : category === 'connectors' ? (
            <ConnectorsPane />
          ) : category === 'protocol' ? (
            <ProtocolPane />
          ) : category === 'runtime' ? (
            <RuntimeEnvPane />
          ) : category === 'security' ? (
            <SecurityPanel />
          ) : category === 'appearance' ? (
            <AppearancePanel />
          ) : category === 'diag' ? (
            <div>
              <div className="settings-head">
                <Typography.Title level={5} style={{ marginTop: 0, marginBottom: 4 }}>
                  诊断与备份
                  <HintIcon text="诊断包=healthz 快照+最近错误样本+脱敏配置（JSON，不出模型 Key 与地址）。备份沿 16 号：停服后复制 data/ 目录（WAL 热复制亦可读）。" />
                </Typography.Title>
              </div>
              <Space direction="vertical" size={8}>
                <Space size={8} wrap>
                  <Button
                    data-testid="export-diagnostics"
                    onClick={() => window.open('/api/diagnostics/export', '_blank')}
                  >
                    导出诊断包（JSON）
                  </Button>
                  <Button
                    data-testid="export-backup"
                    onClick={async () => {
                      // REQ-517/M324：备份钮同步提示——X-Backup-Warnings 头携带跳过数，
                      // 失败非 200 显错误（原 window.open 静默下载缺库 zip 无提示形态根除）
                      try {
                        const res = await fetch('/api/backup/export')
                        if (!res.ok) {
                          showToast((await res.text()) || `备份失败（HTTP ${res.status}）`, 'err')
                          return
                        }
                        const warn = res.headers.get('X-Backup-Warnings')
                        const blob = await res.blob()
                        const a = document.createElement('a')
                        a.href = URL.createObjectURL(blob)
                        a.download = res.headers.get('Content-Disposition')?.match(/filename=(\S+)/)?.[1] ?? 'backup.zip'
                        a.click()
                        URL.revokeObjectURL(a.href)
                        if (warn && warn !== '0') {
                          showToast(`备份完成，${warn} 项被跳过（详见压缩包根 manifest.json）`)
                        }
                      } catch (e: any) {
                        showToast(e?.message ?? '备份失败', 'err')
                      }
                    }}
                  >
                    一键备份（zip：三库快照+项目文件+密钥+伴生快照+智能体文件）
                  </Button>
                </Space>
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                  升级指南见平台知识「部署与运行」（16 号）：桌面覆盖升级 / 引擎容器重建（REQ-236）/ 迁移自动跑（REQ-391 schema_migrations）。
                </Typography.Text>
              </Space>
              <div style={{ marginTop: 16 }}>
                <Typography.Title level={5} style={{ marginTop: 0 }}>定时任务（REQ-412 周期化）</Typography.Title>
                <ScheduleList />
              </div>
            </div>
          ) : category === 'stats' ? (
            <>
              <div className="settings-head">
                <Typography.Title level={5} style={{ marginTop: 0, marginBottom: 4 }}>
                  使用统计
                  <HintIcon text="按模型 / 供应商 / 智能体 / 项目聚合调用次数与 token 消耗；「按供应商」在前端按接入配置归并。支持按时间范围（含首尾）筛选。" />
                </Typography.Title>
              </div>
              <div style={{ marginTop: 12 }}>
                <StatsView />
              </div>
            </>
          ) : (
            <>
              <div className="settings-head">
                <Typography.Title level={5} style={{ marginTop: 0, marginBottom: 4 }}>
                  模型管理
                  <HintIcon text="每个供应商一条（按接入配置聚合，同一供应商可多实例）；供应商内支持多协议，切换协议自动联动接入地址（同商既有地址优先，其次厂商预设）。chat / embedding 各设一条默认连接供智能体「跟随全局默认」引用；API Key 加密存储本地；添加提供商可从厂商预设快速填充。" />
                </Typography.Title>
              </div>

              {loadErr && (
                <LoadErrorAlert
                  title="模型连接列表加载失败"
                  message={loadErr}
                  onRetry={reload}
                  style={{ marginTop: 12 }}
                />
              )}

              {!hasChat && !loadErr && (
                // REQ-493：开场 Alert 降盒——一行灰字引导
                <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)', display: 'block', marginTop: 12, lineHeight: 1.7 }}>
                  尚未配置可用的对话模型——预置了「DeepSeek（预置）」连接：填入 API Key 并启用、设为默认，即可开始对话。
                </Typography.Text>
              )}

              <div style={{ marginTop: 12 }}>
                <Table<ProviderGroup>
                  rowKey="key"
                  columns={providerColumns}
                  dataSource={groups}
                  pagination={false}
                  size="middle"
                  tableLayout="fixed"
                  expandable={{
                    expandedRowKeys: expandedKeys,
                    onExpandedRowsChange: (keys) => {
                      const arr = keys as string[]
                      setExpandedKeys(arr)
                      if (discoverKey && !arr.includes(discoverKey)) setDiscoverKey(null)
                    },
                    expandedRowRender,
                  }}
                  locale={{ emptyText: loadErr ? <span /> : '暂无提供商，点击下方按钮添加' }}
                />
                <div className="tab-footer">
                  <Button type="primary" onClick={() => setProviderModal('new')}>＋ 添加提供商</Button>
                  <Button onClick={() => openModelModal('new')}>＋ 添加模型</Button>
                  <HintIcon text="展开提供商行查看其模型；「自动获取模型」从接入点拉取可用模型并批量创建连接" />
                </div>
              </div>
            </>
          )}
        </div>

        {providerModal !== undefined && (
          <ProviderModal
            group={providerModal}
            conns={conns}
            onClose={() => setProviderModal(undefined)}
            onSaved={(providerKey) => {
              setProviderModal(undefined)
              reload()
              // REQ-106 串联 REQ-48：从预设/表单新建提供商后，展开该分组并挂自动发现面板，
              // 可直接拉取该厂商可用模型批量建连（面板失败仍有手动添加降级）。
              if (providerKey) {
                setExpandedKeys((prev) => (prev.includes(providerKey) ? prev : [...prev, providerKey]))
                setDiscoverKey(providerKey)
              }
            }}
          />
        )}
        {modelModal !== undefined && (
          <ModelModal
            conn={modelModal}
            groups={groups}
            conns={conns}
            initialProvider={modelInitProvider}
            onClose={() => { setModelModal(undefined); setModelInitProvider(undefined) }}
            onSaved={() => { setModelModal(undefined); setModelInitProvider(undefined); reload() }}
          />
        )}
      </Splitter.Panel>
    </Splitter>
  )
}

const UNMATCHED_PROVIDER = '未匹配供应商'

/**
 * 按供应商聚合（前端归并，后端无提供商实体）：
 * - 以 `model_name → 提供商名` 建立索引（提供商名沿用命名约定 `{提供商}·{模型}` 的前缀，复用 providerOfName）；
 * - 将 group_by=model 的统计行按提供商累加 calls / tokens；
 * - 未匹配到任何连接的模型归入「未匹配供应商」（恒排末位），其余按总 tokens 降序。
 */
function aggregateByProvider(rows: UsageRow[], conns: ModelConnection[], groupAliasOf: (c: ModelConnection) => string): UsageRow[] {
  // run.started 的 model 标签 = `{连接名}@{模型名}`（assembler.buildModel），按该键映射供应商展示名；
  // 兼容更早版本只以模型名为 label 的存量统计行（同模型名多实例时映射取先到者）
  const labelToProvider = new Map<string, string>()
  for (const c of conns) {
    labelToProvider.set(`${c.name}@${c.model_name}`, groupAliasOf(c))
    if (!labelToProvider.has(c.model_name)) labelToProvider.set(c.model_name, groupAliasOf(c))
  }
  const acc = new Map<string, UsageRow>()
  for (const r of rows) {
    const label = labelToProvider.get(r.label) ?? UNMATCHED_PROVIDER
    const key = `provider::${label}`
    let a = acc.get(key)
    if (!a) {
      a = { key, label, calls: 0, prompt_tokens: 0, completion_tokens: 0, total_tokens: 0 }
      acc.set(key, a)
    }
    a.calls += r.calls || 0
    a.prompt_tokens += r.prompt_tokens || 0
    a.completion_tokens += r.completion_tokens || 0
    a.total_tokens += r.total_tokens || 0
  }
  return [...acc.values()].sort((a, b) => {
    if (a.label === UNMATCHED_PROVIDER) return 1
    if (b.label === UNMATCHED_PROVIDER) return -1
    return b.total_tokens - a.total_tokens
  })
}

/**
 * 使用统计（ASSUMED 契约 `GET /api/stats/usage?group_by=…&from=…&to=…`）：
 * - 维度切换：按模型 / 按供应商（前端归并）/ 按智能体 / 按项目；
 * - 时间范围：DatePicker.RangePicker（含首尾），转为 YYYY-MM-DD 传给后端；
 * - 总 tokens 用纯 CSS 横条表示（不引入图表依赖）；接口未就绪 → Result 提示 + 重试。
 */
function StatsView() {
  const [dimension, setDimension] = useState<StatsDimension>('model')
  const [range, setRange] = useState<[Dayjs, Dayjs] | null>(null)
  const [rows, setRows] = useState<UsageRow[] | null>(null)
  const [conns, setConns] = useState<ModelConnection[]>([])
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const [tick, setTick] = useState(0)

  // 供应商为前端维度：数据仍取后端 model 维度行（label = model_name）
  const apiGroupBy: UsageGroupBy = dimension === 'supplier' ? 'model' : dimension
  const from = range ? range[0].format('YYYY-MM-DD') : undefined
  const to = range ? range[1].format('YYYY-MM-DD') : undefined

  useEffect(() => {
    let alive = true
    setLoading(true)
    setError(null)
    if (apiGroupBy === 'member') {
      // REQ-557/M364：成员维度行形态不同——归一到 UsageRow（calls=runs；token 双列 0/总）
      void (async () => {
        try {
          const r: any = await api.usageStats('member' as any, { from, to })
          if (!alive) return
          const ls = (Array.isArray(r?.rows) ? r.rows : []).map((x: any) => ({
            key: x.member, label: x.member, calls: x.runs ?? 0,
            prompt_tokens: 0, completion_tokens: 0, total_tokens: x.total_tokens ?? 0,
          }))
          setRows(ls)
        } catch (e: any) {
          if (alive) { setError(e?.message ?? '请求失败'); setRows(null) }
        } finally {
          if (alive) setLoading(false)
        }
      })()
      return
    }
    api.usageStats(apiGroupBy, { from, to })
      .then((r) => { if (alive) setRows(Array.isArray(r.rows) ? r.rows : []) })
      .catch((e: any) => { if (alive) { setError(e?.message ?? '请求失败'); setRows(null) } })
      .finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [apiGroupBy, from, to, tick])

  // 「按供应商」需连接列表做归并；连接拉取失败仅退化为「未匹配供应商」，不影响统计本身
  useEffect(() => {
    if (dimension !== 'supplier') return
    let alive = true
    api.listConnections()
      .then((c) => { if (alive) setConns(c) })
      .catch(() => { if (alive) setConns([]) })
    return () => { alive = false }
  }, [dimension, tick])

  const groupAliasOf = (c: ModelConnection) =>
    c.provider_alias
      ? c.name.includes('·')
        ? `${c.provider_alias}·${c.name.slice(c.name.indexOf('·') + 1)}`
        : `${c.provider_alias}·${c.model_name}`
      : providerOfName(c.name)
  const list = dimension === 'supplier' ? aggregateByProvider(rows ?? [], conns, groupAliasOf) : (rows ?? [])
  const totalCalls = list.reduce((s, r) => s + (r.calls || 0), 0)
  const totalTokens = list.reduce((s, r) => s + (r.total_tokens || 0), 0)
  const maxTotal = Math.max(1, ...list.map((r) => r.total_tokens || 0))

  const columns: ColumnsType<UsageRow> = [
    { title: '名称', dataIndex: 'label', render: (v: string, r) => <Typography.Text strong>{v || r.key}</Typography.Text> },
    { title: '调用次数', dataIndex: 'calls', width: 120, align: 'right', render: (v: number) => fmtNum(v) },
    { title: 'Prompt tokens', dataIndex: 'prompt_tokens', width: 150, align: 'right', render: (v: number) => fmtNum(v) },
    { title: 'Completion tokens', dataIndex: 'completion_tokens', width: 170, align: 'right', render: (v: number) => fmtNum(v) },
    {
      title: '总 tokens',
      dataIndex: 'total_tokens',
      width: 260,
      render: (v: number) => (
        <div className="usage-bar-cell">
          <div className="usage-bar-track">
            <div className="usage-bar-fill" style={{ width: `${Math.round(((v || 0) / maxTotal) * 100)}%` }} />
          </div>
          <span className="usage-bar-num">{fmtNum(v)}</span>
        </div>
      ),
    },
  ]

  if (error) {
    return (
      <div className="usage-main">
        <Result
          status="warning"
          title="统计接口未就绪"
          subTitle={`${error}（后端车道跟进）`}
          extra={<Button onClick={() => setTick((t) => t + 1)}>重试</Button>}
        />
      </div>
    )
  }

  return (
    <div className="usage-main">
      <div className="usage-toolbar">
        <Segmented
          value={dimension}
          onChange={(v) => setDimension(v as StatsDimension)}
          options={[
            { label: '按模型', value: 'model' },
            { label: '按供应商', value: 'supplier' },
            { label: '按智能体', value: 'agent' },
            { label: '按项目', value: 'project' },
            { label: '按协作成员', value: 'member' }, // REQ-557/M364：过程账本成员维度（run 内含委派子成员）
          ]}
        />
        <DatePicker.RangePicker
          value={range}
          onChange={(dates) => {
            const s = dates?.[0]
            const e = dates?.[1]
            setRange(s && e ? [s, e] : null)
          }}
          placeholder={['开始日期', '结束日期']}
          allowClear
        />
        {range && (
          <>
            <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{from} ~ {to}</Typography.Text>
            <Button type="link" size="small" onClick={() => setRange(null)}>清除</Button>
          </>
        )}
        <span className="usage-hint">时间范围含首尾；留空为全部</span>
        <Button size="small" style={{ marginLeft: 'auto' }} loading={loading} onClick={() => setTick((t) => t + 1)}>刷新</Button>
      </div>
      <div className="usage-summary">
        <div className="usage-stat">
          <div className="usage-stat-label">条目数</div>
          <div className="usage-stat-value">{fmtNum(list.length)}</div>
        </div>
        <div className="usage-stat">
          <div className="usage-stat-label">总调用次数</div>
          <div className="usage-stat-value">{fmtNum(totalCalls)}</div>
        </div>
        <div className="usage-stat">
          <div className="usage-stat-label">总 tokens</div>
          <div className="usage-stat-value">{fmtNum(totalTokens)}</div>
        </div>
      </div>
      <Table<UsageRow>
        rowKey="key"
        columns={columns}
        dataSource={list}
        loading={loading}
        pagination={false}
        size="middle"
        locale={{ emptyText: '暂无统计数据' }}
      />
    </div>
  )
}

/** M13/D-O13 §6.16：推理后端面板——已发现清单（PATH 探测 + 版本）+ 重新探测；能力矩阵（§6.16.4） */
function InferencePanel() {
  const { showToast } = useUI()
  const [backends, setBackends] = useState<InferenceBackendStatus[]>([])
  const [loading, setLoading] = useState(true)
  const [probing, setProbing] = useState(false)

  const load = (force = false) => {
    setLoading(true)
    const p = force ? api.reprobeInferenceBackends() : api.listInferenceBackends()
    p.then((r) => setBackends(r.backends ?? []))
      .catch((e) => showToast(e.message, 'err'))
      .finally(() => setLoading(false))
  }
  useEffect(() => { load(false) }, [])

  const columns: ColumnsType<InferenceBackendStatus> = [
    {
      title: '后端', dataIndex: 'name', width: 160,
      render: (v: string, r) => (
        <Space size={6}>
          <span style={{ fontWeight: 600 }}>{v}</span>
          {r.default && <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>默认</Typography.Text>}
        </Space>
      ),
    },
    {
      title: '状态', dataIndex: 'available', width: 110,
      render: (ok: boolean, r) => ok
        ? <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>可用{r.version ? ` · ${r.version}` : ''}</Typography.Text>
        : <Tag color="default" style={{ margin: 0 }}>未发现</Tag>,
    },
    {
      title: '能力', key: 'caps',
      render: (_, r) => {
        const c = r.capabilities
        if (c.agent_as_tool) return <span>对话 / 流式 / 技能(工具) / MCP(工具) / 多 Agent / 工作流 / 可恢复</span>
        return <span>对话 / 流式；技能→instruction 注入；MCP→prompt 注入；无多 Agent 与工作流；仅中断</span>
      },
    },
    {
      title: '托管安装', key: 'managed',
      render: (_, r) => r.install
        ? <ManagedInstallControl backend={r} onChanged={(bs) => setBackends(bs)} />
        : <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>-</Typography.Text>,
    },
    {
      title: '路径 / 说明', key: 'where',
      render: (_, r) => <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>{r.path || r.reason || '-'}</Typography.Text>,
    },
  ]

  return (
    <div style={{ marginTop: 12 }}>
      <Table<InferenceBackendStatus>
        rowKey="name"
        loading={loading}
        columns={columns}
        dataSource={backends}
        pagination={false}
        size="middle"
        locale={{ emptyText: '暂无推理后端' }}
      />
      <div className="tab-footer">
        <Button loading={probing} onClick={() => { setProbing(true); load(true); setProbing(false) }}>重新探测</Button>
        <HintIcon text="外部 CLI 后端探测序＝托管安装目录优先（REQ-670 一键安装）→ 系统 PATH 兜底（结果缓存 10 分钟）；eino-adk 为平台自研默认（完整能力），外部后端能力降级（技能/MCP 注入为提示，不支持多 Agent 编排）" />
      </div>
    </div>
  )
}

/**
 * 数据与安全（REQ-113② 最小版）：
 * - 数据量概览：DB 文件体积 + 各表行数（SQLite 单文件，学习尺度全表 COUNT）；
 * - 会话/项目管理：列表附级联规模（消息数 / 会话数），删除 Popconfirm 明示级联范围——
 *   删除对话级联其消息与过程事件；删除项目级联其全部对话（含消息与事件）。
 */
function SecurityPanel() {
  const { showToast } = useUI()
  const [data, setData] = useState<Awaited<ReturnType<typeof api.storageOverview>> | null>(null)
  const [loading, setLoading] = useState(true)
  const [tick, setTick] = useState(0)

  useEffect(() => {
    let alive = true
    setLoading(true)
    api
      .storageOverview()
      .then((r) => alive && setData(r))
      .catch((e) => alive && showToast(e.message, 'err'))
      .finally(() => alive && setLoading(false))
    return () => {
      alive = false
    }
  }, [tick, showToast])

  const delConv = async (c: { id: string; title: string; messages: number }) => {
    try {
      await api.deleteConversation(c.id)
      showToast(`已删除对话「${c.title}」及其 ${c.messages} 条消息与过程事件`)
      setTick((t) => t + 1)
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }
  // M23①：配置面导入/导出（四域 JSON；key 脱敏——连接导入后需重录 key）
  const exportSettings = async () => {
    try {
      const data = await api.settingsExport()
      const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' })
      const a = document.createElement('a')
      a.href = URL.createObjectURL(blob)
      a.download = `ontoagents-settings-${new Date().toISOString().slice(0, 10)}.json`
      a.click()
      URL.revokeObjectURL(a.href)
      showToast('配置已导出（模型连接 key 不含在内——导入后需重录）')
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }
  const importSettings = async (file: File) => {
    try {
      const text = await file.text()
      const payload = JSON.parse(text)
      const r = await api.settingsImport(payload)
      const lines = Object.entries(r.imported).map(([domain, s2]) => `${domain}：新建 ${s2.created} · 跳过 ${s2.skipped.length} · 失败 ${s2.failed}`)
      showToast(`配置导入完成——${lines.join('；')}（模型连接需手工重录 key）`)
      // REQ-660/REQ-411 售后：引用重映射未命中与机器相关域的手工挂接提醒（导入回执 hints）
      for (const h of r.hints ?? []) showToast(h, 'err')
      setTick((t) => t + 1)
    } catch (e: any) {
      showToast(e?.message ?? '导入失败（文件格式不正确？）', 'err')
    }
  }
  const delProject = async (p: { id: string; name: string; conversations: number }) => {
    try {
      await api.deleteProject(p.id)
      showToast(`已删除项目「${p.name}」及其 ${p.conversations} 个对话（含消息与事件）`)
      setTick((t) => t + 1)
    } catch (e: any) {
      showToast(e.message, 'err')
    }
  }

  const fmtBytes = (n: number) => (n >= 1 << 20 ? `${(n / 1024 / 1024).toFixed(1)} MB` : `${(n / 1024).toFixed(1)} KB`)
  const s = data?.stats

  return (
    <>
      <div className="settings-head">
        <Typography.Title level={5} style={{ marginTop: 0, marginBottom: 4 }}>
          数据与安全
          <HintIcon text="全部数据存于本机 SQLite 单文件（密钥 AES-256-GCM 加密）；删除对话/项目会级联删除其下数据，操作前请确认级联范围。API Key 只能整库管理，无单独导出。" />
        </Typography.Title>
      </div>
      {/* M23①：配置面导入/导出（REQ-113 互补——配置面 vs 记录面；换机/备份） */}
      <div style={{ marginTop: 12, display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }} data-testid="settings-import-export">
        <Button icon={<DownloadOutlined />} onClick={exportSettings} data-testid="settings-export-btn">
          导出配置
        </Button>
        <Upload
          accept=".json"
          showUploadList={false}
          beforeUpload={(file: any) => {
            void importSettings(file)
            return false
          }}
        >
          <Button icon={<UploadOutlined />} data-testid="settings-import-btn">
            导入配置
          </Button>
        </Upload>
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
          智能体 / 项目 / 模型连接 / 技能 四域 JSON（换机与备份；key 脱敏不导出——连接导入后需重录密钥；同名配置跳过不覆盖）
        </Typography.Text>
      </div>
      <div className="usage-summary" style={{ marginTop: 12 }}>
        {[
          { label: 'DB 体积', value: data ? fmtBytes(data.db_bytes) : '—' },
          { label: '会话', value: s?.conversations },
          { label: '消息', value: s?.messages },
          { label: '过程事件', value: s?.run_events },
          { label: '智能体', value: s?.agents },
          { label: '项目', value: s?.projects },
          { label: '技能', value: s?.skills },
          { label: '知识库', value: s?.knowledge_bases },
          { label: '模型连接', value: s?.model_conns },
        ].map((it) => (
          <div key={it.label} className="usage-stat">
            <div className="usage-stat-label">{it.label}</div>
            <div className="usage-stat-value">{typeof it.value === 'number' ? fmtNum(it.value) : (it.value ?? '—')}</div>
          </div>
        ))}
      </div>

      <Typography.Title level={5} style={{ marginTop: 20, marginBottom: 8 }}>项目管理（删除级联其全部对话）</Typography.Title>
      <Table
        rowKey="id"
        size="small"
        loading={loading}
        pagination={false}
        dataSource={data?.projects ?? []}
        columns={[
          { title: '项目', dataIndex: 'name' },
          { title: '会话数', dataIndex: 'conversations', width: 100, render: (v: number) => fmtNum(v) },
          {
            title: '操作', width: 100,
            render: (_: unknown, p) => (
              <Popconfirm
                title={`删除项目「${p.name}」？`}
                description={`将级联删除其下全部 ${p.conversations} 个对话（含消息与过程事件），不可恢复。`}
                okText="删除" okButtonProps={{ danger: true }} cancelText="取消"
                onConfirm={() => delProject(p)}
              >
                <Button size="small" danger>删除</Button>
              </Popconfirm>
            ),
          },
        ]}
        locale={{ emptyText: '暂无项目' }}
      />

      <Typography.Title level={5} style={{ marginTop: 20, marginBottom: 8 }}>会话管理（删除级联其消息与事件）</Typography.Title>
      <Table
        rowKey="id"
        size="small"
        loading={loading}
        pagination={{ pageSize: 10 }}
        dataSource={data?.conversations ?? []}
        columns={[
          { title: '标题', dataIndex: 'title', ellipsis: true },
          { title: '归属', dataIndex: 'scope', width: 90, render: (v: string) => (v === 'agent' ? <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>智能体</Typography.Text> : <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>项目</Typography.Text>) },
          { title: '消息数', dataIndex: 'messages', width: 90, render: (v: number) => fmtNum(v) },
          { title: '更新时间', dataIndex: 'updated_at', width: 180, render: (v: string) => (v || '').replace('T', ' ').slice(0, 16) },
          {
            title: '操作', width: 100,
            render: (_: unknown, c) => (
              <Popconfirm
                title={`删除对话「${c.title}」？`}
                description={`将级联删除其 ${c.messages} 条消息与全部过程事件，不可恢复。`}
                okText="删除" okButtonProps={{ danger: true }} cancelText="取消"
                onConfirm={() => delConv(c)}
              >
                <Button size="small" danger>删除</Button>
              </Popconfirm>
            ),
          },
        ]}
        locale={{ emptyText: '暂无会话' }}
      />
    </>
  )
}

