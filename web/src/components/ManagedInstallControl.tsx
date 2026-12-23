import { useEffect, useRef } from 'react'
import { Button, Popconfirm, Progress, Space, Tag, Tooltip, Typography } from 'antd'
import { api } from '../api/client'
import type { InferenceBackendStatus } from '../api/types'

/**
 * REQ-670：托管安装控件（单二进制形态后端一键安装/进度/卸载，状态机自驱动）。
 * absent=安装钮（标注 pin 版本）；installing=进度条＋1.5s 轮询（下载 ~130MB 不进请求链，
 * 后端无取消面——如实不提供）；installed=托管徽标＋卸载（Popconfirm）；error=失败徽标
 * （悬停看原因）＋重试钮。installed 落定后自动 reprobe 一次刷新可用态。onChanged 回传
 * 刷新后的清单供宿主（安装指引 Popover / 设置页表格）更新。
 */
export default function ManagedInstallControl({
  backend,
  onChanged,
}: {
  backend: InferenceBackendStatus
  onChanged?: (backends: InferenceBackendStatus[]) => void
}) {
  const inst = backend.install
  const st = inst?.state
  const prevSt = useRef(st)

  // 安装中轮询：普通清单拉取即可（进度在内存运行态，10min 探测缓存不影响 install 字段）
  useEffect(() => {
    if (st !== 'installing') return
    const timer = setInterval(async () => {
      try {
        const r = await api.listInferenceBackends()
        onChanged?.(r.backends ?? [])
      } catch {
        // 轮询失败静默，下个周期续拉
      }
    }, 1500)
    return () => clearInterval(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [st])

  // installed 落定：自动 reprobe 一次（探测缓存失效由后端保证，此次仅为刷新可用态展示）
  useEffect(() => {
    if (prevSt.current === 'installing' && st === 'installed') {
      api.reprobeInferenceBackends().then((r) => onChanged?.(r.backends ?? [])).catch(() => {})
    }
    prevSt.current = st
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [st])

  if (!inst) return null
  const refresh = () =>
    api.listInferenceBackends().then((r) => onChanged?.(r.backends ?? [])).catch(() => {})

  if (st === 'installing') {
    return (
      <Space size={6}>
        <Progress percent={Math.floor(inst.progress ?? 0)} size="small" style={{ width: 120, marginBottom: 0 }} />
        <Typography.Text type="secondary" style={{ fontSize: 'var(--oa-fs-caption)' }}>下载安装中</Typography.Text>
      </Space>
    )
  }
  if (st === 'installed') {
    return (
      <Space size={6}>
        <Tag color="success" style={{ margin: 0 }}>托管 {inst.version || inst.pinned}</Tag>
        <Popconfirm
          title={`卸载托管安装的 ${backend.name}？`}
          description={'删除托管目录中的二进制与版本标记（PATH 中自装的副本不受影响）。'}
          okText="卸载"
          cancelText="取消"
          onConfirm={async () => {
            try {
              await api.uninstallInferenceBackend(backend.name)
              await api.reprobeInferenceBackends().then((r) => onChanged?.(r.backends ?? []))
            } catch {
              refresh()
            }
          }}
        >
          <Button size="small" danger type="text">卸载</Button>
        </Popconfirm>
      </Space>
    )
  }
  // absent / error 共用安装钮（error 附失败原因徽标；点击即重试）
  return (
    <Space size={6}>
      {st === 'error' && (
        <Tooltip title={inst.error}>
          <Tag color="error" style={{ margin: 0 }}>失败</Tag>
        </Tooltip>
      )}
      <Button
        size="small"
        onClick={async () => {
          try {
            await api.installInferenceBackend(backend.name)
          } catch {
            // 启动冲突（如已在安装中）不弹错——刷新回落服务端真值
          }
          refresh()
        }}
      >
        {st === 'error' ? '重试安装' : '一键安装'}{inst.pinned ? ` ${inst.pinned}` : ''}
      </Button>
    </Space>
  )
}
