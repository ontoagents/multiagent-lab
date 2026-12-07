import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { Alert, Button, Checkbox, Col, Divider, Form, Input, Modal, Row, Select, Space, Spin } from 'antd'
import { api } from '../api/client'
import type { Agent, DirValidation, Engineering } from '../api/types'
import type { PickDirResult } from '../api/native'
import DirCheckResult from './DirCheckResult'
import { useUI } from '../store/ui'

/** 弹窗小节标题（左对齐小标题；inline 边距覆盖 antd Divider 默认间距） */
function Section({ children, first }: { children: ReactNode; first?: boolean }) {
  return (
    <Divider titlePlacement="left" plain style={{ margin: first ? '0 0 14px' : '6px 0 14px' }}>
      {children}
    </Divider>
  )
}

/**
 * 新建项目弹窗（REQ-103：编辑用途已迁至右侧边栏配置视图，本弹窗仅用于新建）。
 * 布局分组：基本信息 → 本地目录 → 协作模式 → 成员智能体 → 项目级约束；
 * 短字段走两列 Row/Col，长文本整行 autoSize。
 * REQ-615-721e/M423-721e（121 号 §4.2-B1/B2）：基本信息区新增「归属工程（可选）」Select
 *（数据源组件内 listEngineerings 拉取；创建载荷直带 engineering_id——主案=后端 CreateProject
 * §4.5-② 校验+直插，原子成功/失败）；创建 toast 按真实归属结果三分支（已归属/未归属/
 * 归属失败），归属以创建响应回读确认为准——禁止归属未确认前出现「已归属」文案。
 */
export default function ProjectModal({
  agents,
  onClose,
  onCreated,
}: {
  agents: Agent[]
  onClose: () => void
  onCreated: (id: string) => void
}) {
  const { showToast, bumpData } = useUI()
  const [form] = Form.useForm()
  const [selected, setSelected] = useState<Record<string, 'coordinator' | 'member'>>({})
  const [saving, setSaving] = useState(false)
  // REQ-615-721e B1：归属工程（可选）下拉数据源（组件内拉取；拉取失败静默降级为空列表——
  // 归属可选字段，不阻塞创建主流程）
  const [workspaces, setEngineerings] = useState<Engineering[]>([])

  // REQ-101：本地目录绑定 + 检测
  const localDir = Form.useWatch('local_dir', form)
  const collabMode = Form.useWatch('collab_mode', form) // REQ-623：mention 模式角色选择降级
  const [dirCheck, setDirCheck] = useState<DirValidation | null>(null)
  const [checking, setChecking] = useState(false)

  useEffect(() => {
    form.setFieldsValue({ collab_mode: 'agent_as_tool', workflow_mode: 'free' })
    api.listEngineerings().then(setEngineerings).catch(() => setEngineerings([]))
  }, [form])

  const checkDir = async () => {
    const dir = (localDir ?? '').trim()
    if (!dir) return
    setChecking(true)
    setDirCheck(null)
    try {
      setDirCheck(await api.validateProjectDir(dir))
    } catch (e: any) {
      setDirCheck({ format_ok: false, reachable: false, exists: null, is_dir: null, is_git: false, error: e?.message ?? '检测失败' })
    } finally {
      setChecking(false)
    }
  }

  // REQ-133：唤起系统目录选择对话框回填。桌面客户端走壳进程原生对话框（api/native.ts 补丁）；
  // 浏览器同机部署走后端端点；远程部署后端 400，提示手输。用户取消（cancelled/空 dir）静默
  // 返回——不清空已填路径、不弹提示（bugfix：此前取消也弹「已取消或不可用（远程部署…）」误导文案）。
  const [picking, setPicking] = useState(false)
  const pickDir = async () => {
    setPicking(true)
    try {
      const res = (await api.pickProjectDir()) as PickDirResult
      if (res.cancelled || !res.dir) return
      form.setFieldValue('local_dir', res.dir)
      setDirCheck(await api.validateProjectDir(res.dir))
    } catch (e: any) {
      showToast(e?.message ?? '目录选择不可用（远程部署请手填路径）', 'err')
    } finally {
      setPicking(false)
    }
  }

  const save = async () => {
    let v: any
    try {
      v = await form.validateFields()
    } catch {
      return
    }
    // REQ-623/M433：mention 分散模式不设主智能体——coordinator 角色落库降级 member（后端装配忽略 coordinator）
    const isMention = (v.collab_mode ?? 'agent_as_tool') === 'mention'
    const members = Object.entries(selected).map(([agent_id, role]) => ({
      agent_id,
      role: isMention && role === 'coordinator' ? 'member' : role,
    }))
    const wsId: string = v.engineering_id ?? ''
    setSaving(true)
    try {
      // REQ-615-721e B1 主案：创建载荷直带 engineering_id（后端 §4.5-② 存在性校验 400 人话/直插；
      // 校验失败整体 400 项目不落库——原子成功或失败，无「项目已建但归属失败」中间态，
      // 备选两段式「归属失败不回滚项目」拍板在主案原子性下自然满足）
      const p = await api.createProject({
        name: v.name,
        description: v.description ?? '',
        collab_mode: v.collab_mode ?? 'agent_as_tool',
        workflow_mode: v.workflow_mode ?? 'free',
        constraints: v.constraints ?? '',
        local_dir: v.local_dir ?? '',
        engineering_id: wsId || undefined,
      })
      if (members.length) await api.setProjectAgents(p.id, members)
      // REQ-615-721e B2：toast 三分支按真实归属结果——归属以创建响应回读确认为准
      //（防御后端静默丢弃 engineering_id 的旧版本：回读不符不谎报「已归属」，如实透出可重试）
      if (wsId && p.engineering_id === wsId) {
        const wsName = workspaces.find((w) => w.id === wsId)?.name ?? ''
        showToast(`项目已创建，已归属工程「${wsName}」——新会话自动继承其默认知识库与本体方案`)
      } else if (!wsId) {
        showToast('项目已创建（未归属——项目独立运行，可后补归属）')
      } else {
        showToast('项目已创建，但归属未生效——请在项目侧板「归属工程」重新选择（可重试）', 'err')
      }
      bumpData()
      onCreated(p.id)
    } catch (e: any) {
      showToast(e.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal
      open
      onCancel={onClose}
      title="新建项目"
      width={680}
      centered
      styles={{ body: { maxHeight: 'calc(100vh - 220px)', overflowY: 'auto', paddingRight: 8 } }}
      footer={
        <Space>
          <Button onClick={onClose}>取消</Button>
          <Button type="primary" loading={saving} onClick={save}>
            创建
          </Button>
        </Space>
      }
    >
      <Form form={form} layout="vertical" requiredMark={false}>
        <Section first>基本信息</Section>
        <Form.Item name="name" label="名称" rules={[{ required: true, message: '名称必填' }]}>
          <Input placeholder="项目名称" />
        </Form.Item>
        <Form.Item name="description" label="描述">
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 5 }} />
        </Form.Item>
        {/* REQ-615-721e B1（121 号 §4.2-B1）：归属工程（可选）——extra 沿 §4.4 正式关系句的
            归属可选句口径（「可归属…也可独立运行；两者不互相替代」） */}
        <Form.Item
          name="engineering_id"
          label="归属工程（可选）"
          extra="归属后，项目新建会话自动继承该工程默认知识库与本体方案（写时复制，已建会话不受影响）；项目也可独立运行——归属可后补（项目侧板「归属工程」）。"
        >
          <Select
            allowClear
            placeholder="未归属——项目独立运行，可后补"
            data-testid="projmodal-workspace-select"
            options={workspaces.map((w) => ({ value: w.id, label: w.name }))}
          />
        </Form.Item>

        <Section>本地目录（可选）</Section>
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 8 }}
          title="绑定即授权"
          description="保存后，项目对话中的智能体即获得该目录范围内的文件读写权限（list_files / read_file / save_file + Git 只读展示）；路径越界由系统强制防护（无法访问目录之外）。请仅绑定可信目录。"
        />
        <Form.Item
          label="本地目录（绝对路径）"
          extra="支持 Windows 盘符路径（C:\Users\…）与 POSIX 路径；绑定后，对话生成的文档（save_file）与文件列表将落在该目录；留空表示不绑定。"
        >
          <Space.Compact style={{ width: '100%' }}>
            <Form.Item name="local_dir" noStyle>
              <Input placeholder={'如 /home/me/project 或 C:\\Users\\me\\project'} allowClear />
            </Form.Item>
            <Button onClick={checkDir} loading={checking} disabled={!(localDir ?? '').trim()}>
              检测
            </Button>
            <Button
              onClick={pickDir}
              loading={picking}
              title="唤起系统目录选择对话框：桌面客户端走本机原生对话框；浏览器需与部署主机同机（远程部署请手填路径）"
            >
              选目录
            </Button>
          </Space.Compact>
        </Form.Item>
        {dirCheck && <DirCheckResult result={dirCheck} />}
        {checking && !dirCheck && (
          <div className="dir-check">
            <Spin size="small" />
          </div>
        )}

        <Section>协作模式</Section>
        <Row gutter={16}>
          <Col span={12}>
            <Form.Item name="collab_mode" label="协作模式（M4 生效）">
              <Select
                options={[
                  { value: 'agent_as_tool', label: 'agent_as_tool（主智能体调度）' },
                  { value: 'transfer', label: 'transfer（路由移交）' },
                  { value: 'single', label: 'single（单智能体）' },
                  { value: 'mention', label: 'mention（分散·@ 点名）' }, // REQ-623/M433
                ]}
              />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item name="workflow_mode" label="工作流模式（M4 生效）">
              <Select
                options={[
                  { value: 'free', label: 'free（自由协作）' },
                  { value: 'sequential', label: 'sequential（顺序）' },
                  { value: 'parallel', label: 'parallel（并行）' },
                  { value: 'loop', label: 'loop（循环）' },
                  { value: 'plan_execute', label: 'plan_execute（计划执行·已冻结）' }, // REQ-567
                  { value: 'dag', label: 'dag（DAG 计划·随 REQ-552 交付）' }, // REQ-567/M374：第 6 值
                ]}
              />
            </Form.Item>
          </Col>
        </Row>

        <Section>成员智能体</Section>
        <div className="member-block">
          <div className="member-hint">项目会话由主智能体调度（M4 生效）；勾选成员并指定主智能体。</div>
          {agents.length === 0 && <div className="empty-hint">还没有智能体，请先到「智能体」页创建</div>}
          {agents.map((a) => (
            <div key={a.id} className="member-row">
              <Checkbox
                checked={!!selected[a.id]}
                onChange={(e) =>
                  setSelected((s) => {
                    const next = { ...s }
                    if (e.target.checked) next[a.id] = 'member'
                    else delete next[a.id]
                    return next
                  })
                }
              >
                {a.name}
              </Checkbox>
              {selected[a.id] && (
                <Select
                  size="small"
                  style={{ width: 130 }}
                  value={selected[a.id]}
                  onChange={(role) => setSelected((s) => ({ ...s, [a.id]: role }))}
                  options={
                    collabMode === 'mention'
                      ? [{ value: 'member', label: '成员（分散模式不设主智能体）' }] // REQ-623/M433
                      : [
                          { value: 'member', label: '成员' },
                          { value: 'coordinator', label: '主智能体' },
                        ]
                  }
                />
              )}
            </div>
          ))}
        </div>

        <Section>项目级约束</Section>
        <Form.Item name="constraints" label="项目级约束（统一注入成员提示词，P1）">
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} />
        </Form.Item>
      </Form>
    </Modal>
  )
}
