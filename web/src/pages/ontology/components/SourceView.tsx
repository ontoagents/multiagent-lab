import { useEffect, useMemo, useState } from 'react'
import { Alert, Button, Empty, Popconfirm, Select, Skeleton, Tabs, Tag, Typography , Input } from 'antd'
import { CopyOutlined, DownloadOutlined, UndoOutlined } from '@ant-design/icons'
import CodeMirror from '@uiw/react-codemirror'
import { codeMirrorTheme } from '../../../theme/codeMirror'
import { useAppearance } from '../../../theme/AppearanceProvider'
import { EditorView } from '@codemirror/view'
import { api } from '../../../api/client'
import type { Spec, VersionMeta , VersionRow } from '../../../api/types'
import { useUI } from '../../../store/ui'
import { LARGE_SPEC_CHARS } from '../shared'
import VersionDiff from './VersionDiff'

// REQ-509/M317：任意版本备注（纯前端单机存档——localStorage eino.onto.version-remark.{oid}.{version}）
const remarkOf = (ontologyId: string, version: number): string => {
  try { return localStorage.getItem(`eino.onto.version-remark.${ontologyId}.${version}`) ?? '' } catch { return '' }
}

// ---------------------------------------------------------------------------
// 源码视图（REQ-93）：版本选择 + CodeMirror 只读渲染 + Spec JSON 格式化视图
// 版本 Tab 内嵌版本 diff（REQ-95）
// ---------------------------------------------------------------------------

/** 源码视图：超过此体积不渲染，改为下载查看（REQ-93） */
const LARGE_SOURCE = 1_000_000

/** 版本原始源文件格式 → 展示名（与构建平面 original_format 口径一致） */
const FORMAT_LABEL: Record<string, string> = {
  turtle: 'Turtle',
  owl_rdfxml: 'OWL / RDF-XML',
  spec_json: 'Spec JSON',
  csv: 'CSV',
  graphml: 'GraphML',
}

export default function SourceView({ ontologyId, currentVersion, spec, onRestored }: { ontologyId: string; currentVersion?: number; spec: Spec | null; onRestored?: () => void }) {
const { tokens: cmTokens, mode: cmMode } = useAppearance()
  const cmTheme = useMemo(() => codeMirrorTheme(cmTokens, cmMode), [cmTokens, cmMode])
  const { showToast } = useUI()
  const [restoring, setRestoring] = useState(false)
  const [list, setList] = useState<VersionMeta[] | null>(null)
  const [listErr, setListErr] = useState<string | null>(null)
  const [listLoading, setListLoading] = useState(false)
  const [version, setVersion] = useState<number | null>(null)
  const [, setVersionRemarkTick] = useState(0) // REQ-509：备注写入触发选择器 label 刷新
  const [original, setOriginal] = useState<string | null>(null)
  const [origErr, setOrigErr] = useState<string | null>(null)
  const [origLoading, setOrigLoading] = useState(false)
  const [tooLarge, setTooLarge] = useState(false)
  const [sub, setSub] = useState<'original' | 'spec' | 'diff'>('original')

  // 版本列表（失败 → 回退仅当前版本，隐藏选择器）
  useEffect(() => {
    let alive = true
    setListLoading(true)
    setListErr(null)
    api
      .listVersions(ontologyId)
      .then((r) => {
        if (alive) setList(r.versions ?? [])
      })
      .catch((e: any) => {
        if (alive) {
          setList(null)
          setListErr(e.message)
        }
      })
      .finally(() => {
        if (alive) setListLoading(false)
      })
    return () => {
      alive = false
    }
  }, [ontologyId])

  // 默认选中最新含原始源文件的版本，否则最后一版
  useEffect(() => {
    if (!list || list.length === 0) {
      setVersion(null)
      return
    }
    const pick = [...list].reverse().find((v) => v.has_original) ?? list[list.length - 1]
    setVersion(pick.version)
  }, [list])

  // 版本列表不可用 → 回退当前版本
  useEffect(() => {
    if (listErr && currentVersion) setVersion(currentVersion)
  }, [listErr, currentVersion])

  const meta = list?.find((v) => v.version === version) ?? null

  // 原始源文件（按体积与 has_original 决定是否拉取）
  useEffect(() => {
    if (version == null) {
      setOriginal(null)
      setTooLarge(false)
      return
    }
    if (meta && !meta.has_original) {
      setOriginal(null)
      setOrigErr(null)
      setTooLarge(false)
      return
    }
    if (meta && (meta.original_size ?? 0) > LARGE_SOURCE) {
      setOriginal(null)
      setTooLarge(true)
      return
    }
    let alive = true
    setOrigLoading(true)
    setOrigErr(null)
    setTooLarge(false)
    api
      .getVersionOriginal(ontologyId, version)
      .then((t) => {
        if (!alive) return
        if (t.length > LARGE_SOURCE) {
          setOriginal(null)
          setTooLarge(true)
        } else {
          setOriginal(t)
        }
      })
      .catch((e: any) => {
        if (alive) {
          setOriginal(null)
          setOrigErr(e.message)
        }
      })
      .finally(() => {
        if (alive) setOrigLoading(false)
      })
    return () => {
      alive = false
    }
  }, [ontologyId, version, meta?.has_original, meta?.original_size])

  const copyOriginal = () => {
    navigator.clipboard
      ?.writeText(original ?? '')
      .then(() => showToast('源码已复制'))
      .catch(() => showToast('复制失败', 'err'))
  }

  // REQ-304：memo 化——此前函数体裸算，任意状态渲染（版本列表 loading 等）都全文 stringify
  const specText = useMemo(() => (spec ? JSON.stringify(spec, null, 2) : ''), [spec])
  const specTooLarge = specText.length > LARGE_SPEC_CHARS
  const dlUrl = api.versionOriginalUrl(ontologyId, version ?? currentVersion ?? 1)

  return (
    <Tabs
      size="small"
      activeKey={sub}
      onChange={(k) => setSub(k as 'original' | 'spec')}
      items={[
        {
          key: 'original',
          label: '原始源文件',
          children: (
            <>
              <div className="onto-sec" style={{ marginTop: 4 }}>
                {listErr ? (
                  <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>
                    版本列表不可用（{listErr}），仅显示当前版本 v{currentVersion ?? '—'}
                  </Typography.Text>
                ) : (
                  <>
                    <span className="onto-sec-title">版本</span>
                    {version != null && (
                      <Input
                        size="small"
                        style={{ width: 240 }}
                        value={remarkOf(ontologyId, version)}
                        onChange={(e) => {
                          try { localStorage.setItem(`eino.onto.version-remark.${ontologyId}.${version}`, e.target.value) } catch { /* 配额满静默 */ }
                          setVersionRemarkTick((t) => t + 1)
                        }}
                        placeholder={`给 v${version} 补一行备注（本地存档）`}
                        data-testid="version-remark-input"
                      />
                    )}
                    <Select
                      size="small"
                      value={version ?? undefined}
                      loading={listLoading}
                      onChange={setVersion}
                      style={{ width: 260 }}
                      placeholder="选择版本"
                      options={((list ?? []) as VersionRow[]).map((v) => ({
                        value: v.version,
                        // REQ-509/M317：发布命名+本地备注随显
                        label: `v${v.version}${v.release?.version_name ? ` · ${v.release.version_name}` : ''} · ${v.created_at}${v.has_original ? '' : '（无源文件）'}${remarkOf(ontologyId, v.version) ? ` · ${remarkOf(ontologyId, v.version)}` : ''}`,
                      }))}
                    />
                  </>
                )}
                <span className="hit-spacer" />
                {meta?.original_format && (
                  <Tag color="blue" style={{ margin: 0 }}>
                    {FORMAT_LABEL[meta.original_format] ?? meta.original_format}
                  </Tag>
                )}
                {/* REQ-239/M65⑤：历史快照回滚=恢复为新版本（审计友好，旧快照永不覆盖），恢复后回 draft 可再发布 */}
                {version != null && currentVersion != null && version !== currentVersion && (
                  <Popconfirm
                    icon={null}
                    title={`把 v${version} 恢复为新版本？`}
                    description={`内容复制为 v${currentVersion + 1} 草稿（版本号单调，历史快照保留），恢复后请检查并重新发布。`}
                    okText="恢复"
                    cancelText="取消"
                    okButtonProps={{ loading: restoring }}
                    onConfirm={async () => {
                      setRestoring(true)
                      try {
                        const r = await api.restoreOntologyVersion(ontologyId, version)
                        showToast(`已恢复 v${version} → 新版本 v${r.new_version}（draft）`)
                        onRestored?.()
                      } catch (e: any) {
                        showToast(e.message, 'err')
                      } finally {
                        setRestoring(false)
                      }
                    }}
                  >
                    <Button size="small" icon={<UndoOutlined />}>恢复此版本</Button>
                  </Popconfirm>
                )}
                {original != null && (
                  <Button size="small" icon={<CopyOutlined />} onClick={copyOriginal}>
                    复制
                  </Button>
                )}
              </div>
              {origErr ? (
                <Alert type="warning" showIcon title="原始源文件获取失败" description={origErr} />
              ) : tooLarge ? (
                <Alert
                  type="info"
                  showIcon
                  title="源文件超过 1MB，已切换为下载查看"
                  description={
                    <Button size="small" icon={<DownloadOutlined />} href={dlUrl} download target="_blank" rel="noreferrer">
                      下载查看
                    </Button>
                  }
                />
              ) : origLoading ? (
                <Skeleton active title={false} paragraph={{ rows: 8 }} />
              ) : original != null ? (
                <div className="onto-cm-wrap">
                  <CodeMirror
        theme={cmTheme}
                    value={original}
                    readOnly
                    editable={false}
                    height="360px"
                    basicSetup={{ lineNumbers: true, foldGutter: true, highlightActiveLine: false }}
                    extensions={[EditorView.lineWrapping]}
                  />
                </div>
              ) : meta && !meta.has_original ? (
                <Typography.Text type="secondary">
                  该版本无原始源文件（由编辑 / 灌装产生，仅存 Spec 快照）
                </Typography.Text>
              ) : (
                <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="选择版本查看原始源文件" />
              )}
            </>
          ),
        },
        {
          key: 'spec',
          label: 'Spec JSON',
          children: !spec ? (
            <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="尚未保存 Spec（保存后可在此查看格式化 JSON）" />
          ) : specTooLarge ? (
            // REQ-304：大 Spec 不挂 CodeMirror（同详情页口径），摘要 + 下载
            <Alert
              type="info"
              showIcon
              title={`Spec JSON 体积较大（${(specText.length / 1024).toFixed(0)} KB），已切换为下载查看`}
              description={
                <Button size="small" icon={<DownloadOutlined />} href={api.ontologyExportUrl(ontologyId, 'spec_json')} download>
                  下载 spec_json
                </Button>
              }
            />
          ) : (
            <div className="onto-cm-wrap">
              <CodeMirror
                value={specText}
                readOnly
                editable={false}
                height="360px"
                basicSetup={{ lineNumbers: true, foldGutter: true, highlightActiveLine: false }}
                extensions={[EditorView.lineWrapping]}
              />
            </div>
          ),
        },
        {
          key: 'diff',
          label: '版本对比',
          children:
            list && list.length > 0 ? (
              <VersionDiff ontologyId={ontologyId} versions={list} currentVersion={currentVersion} />
            ) : listErr ? (
              <Typography.Text type="secondary">版本列表不可用（{listErr}），无法对比</Typography.Text>
            ) : (
              <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无版本快照（保存后生成）" />
            ),
        },
      ]}
    />
  )
}
