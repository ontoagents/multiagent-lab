// REQ-401/M197：todo 清单呈现（自 ChatWindow.tsx 拆出）。
// REQ-668-79d0/M478-79d0：会话顶部的常驻卡退役（它把「最后一次写入」当「当前状态」永久挂在列表最上方
// ——会话早已结束仍显示未完成）。清单改为入流、按轮留档：本文件只提供清单明细/计数与两个流尾承载件，
// 运行中=工作行里的进度钮（WorkingTodoLine）、done 轮=轮次元信息条的可展开项（RunMetaLine）、
// 空闲且最近一轮仍有未勾选项=流尾提示行（TodoTail）。每份清单只属于写下它的那一轮。
import { useState } from 'react'
import { CaretDownOutlined } from '@ant-design/icons'

export type TodoItem = { title: string; status: string }

export function parseTodos(json?: string | null): TodoItem[] {
  if (!json) return []
  try {
    const arr = JSON.parse(json)
    if (!Array.isArray(arr)) return []
    return arr.filter((it) => it && typeof it.title === 'string')
  } catch {
    return []
  }
}

/**
 * parseTodoReceipt 解析流内 todo_write 的工具回执（{count,todos:["[x] 标题",…]}）——每次写入后的
 * 整张清单。回执带错误或形状不符返回 null（保持上一份快照）；显式清空返回 []。
 */
export function parseTodoReceipt(result?: string): TodoItem[] | null {
  if (!result) return null
  try {
    const obj = JSON.parse(result)
    if (!obj || typeof obj !== 'object' || !Array.isArray(obj.todos)) return null
    const items: TodoItem[] = []
    for (const line of obj.todos) {
      if (typeof line !== 'string') continue
      const m = /^\[( |x|~|-)\] ?(.*)$/.exec(line)
      if (!m) continue
      const status = m[1] === 'x' ? 'done' : m[1] === '~' ? 'in_progress' : m[1] === '-' ? 'cancelled' : 'pending'
      items.push({ title: m[2], status })
    }
    return items
  } catch {
    return null
  }
}

export interface TodoCounts {
  total: number // 不含已取消
  done: number
  open: number // 未勾选：待办＋进行中
  active: number // 进行中
  cancelled: number
}

export function todoCounts(items: TodoItem[]): TodoCounts {
  let done = 0
  let active = 0
  let cancelled = 0
  for (const t of items) {
    if (t.status === 'done') done++
    else if (t.status === 'in_progress') active++
    else if (t.status === 'cancelled') cancelled++
  }
  const total = items.length - cancelled
  return { total, done, open: total - done, active, cancelled }
}

/** todoProgress 清单进度一句话：「清单 2/3 · 1 项未勾选 · 1 已取消」（零值段省略） */
export function todoProgress(items: TodoItem[]): string {
  const c = todoCounts(items)
  let s = `清单 ${c.done}/${c.total}`
  if (c.open > 0) s += ` · ${c.open} 项未勾选`
  if (c.cancelled > 0) s += ` · ${c.cancelled} 已取消`
  return s
}

/** todoActiveTitle 首个进行中的项（工作行「正在：…」） */
export function todoActiveTitle(items: TodoItem[]): string {
  const it = items.find((t) => t.status === 'in_progress')
  if (!it) return ''
  return it.title.length > 40 ? `${it.title.slice(0, 40)}…` : it.title
}

const TODO_STATUS_META: Record<string, { icon: string; color: string; label: string }> = {
  pending: { icon: '○', color: 'var(--oa-fg-3)', label: '待办' },
  in_progress: { icon: '◐', color: 'var(--oa-accent)', label: '进行中' },
  done: { icon: '●', color: 'var(--oa-ok)', label: '完成' },
  cancelled: { icon: '⊘', color: 'var(--oa-fg-3)', label: '已取消' },
}

/**
 * TodoList 清单明细（标题行由宿主承载）。列表限高滚动——超长清单在固定高 .msg-list flex 列里
 * 不收缩会撑爆消息区（2026-10-20 报障迭代的双兜底之一）。idle=运行已结束：残留的「进行中」
 * 如实改标「未收尾」——没有事在进行。
 */
export function TodoList({ items, idle = false }: { items: TodoItem[]; idle?: boolean }) {
  return (
    <ul className="todo-card-list" data-testid="todo-list">
      {items.map((t, i) => {
        const st = TODO_STATUS_META[t.status] ? t.status : 'pending'
        const meta = TODO_STATUS_META[st]
        const closed = st === 'done' || st === 'cancelled'
        return (
          <li key={i} className={`todo-card-item st-${st}`}>
            <span className="todo-card-icon" style={{ color: meta.color }}>{meta.icon}</span>
            <span className="todo-card-title" style={closed ? { textDecoration: 'line-through', color: 'var(--oa-fg-3)' } : undefined}>
              {t.title}
            </span>
            <span className="todo-card-status" style={{ color: meta.color }}>{idle && st === 'in_progress' ? '未收尾' : meta.label}</span>
          </li>
        )
      })}
    </ul>
  )
}

/**
 * WorkingTodoLine 流尾工作行（REQ-483③ 计时行）：计时＋本轮清单进度钮，点开就地看全表。
 * 随流滚动、运行结束即离场——清单进度与「工作中」同一生命周期。
 */
export function WorkingTodoLine({ elapsed, todo }: { elapsed: string; todo?: TodoItem[] | null }) {
  const [open, setOpen] = useState(false)
  const active = todo ? todoActiveTitle(todo) : ''
  return (
    <div className="chat-workingline" data-testid="chat-workingline">
      <span>工作中 {elapsed}</span>
      {todo && todo.length > 0 && (
        <button
          type="button"
          className="chat-workingline-todo"
          data-testid="working-todo-toggle"
          aria-expanded={open}
          title="本次运行的任务清单（点击展开）"
          onClick={() => setOpen((o) => !o)}
        >
          <span aria-hidden>☑</span>
          <span>{todoProgress(todo)}</span>
          {active && <span className="chat-workingline-active">正在：{active}</span>}
          <CaretDownOutlined className={`todo-caret${open ? ' open' : ''}`} aria-hidden="true" />
        </button>
      )}
      {open && todo && <TodoList items={todo} />}
    </div>
  )
}

/**
 * TodoTail 流尾提示行：空闲且最近一轮清单仍有未勾选项才出现（沿 REQ-579 记忆候选行形态——
 * 无信号零打扰）；点开看该轮结束时的清单。后续新一轮开始即离场（上一轮清单留在上一轮位置）。
 */
export function TodoTail({ items }: { items: TodoItem[] }) {
  const [open, setOpen] = useState(false)
  return (
    <div className="todo-tail" data-testid="todo-card">
      <button
        type="button"
        className="todo-tail-btn"
        data-testid="todo-card-toggle"
        aria-expanded={open}
        title="最近一轮已结束时的任务清单（点击展开）"
        onClick={() => setOpen((o) => !o)}
      >
        <span aria-hidden>☑</span>
        <span>{todoProgress(items)}</span>
        <CaretDownOutlined className={`todo-caret${open ? ' open' : ''}`} aria-hidden="true" />
      </button>
      {open && <TodoList items={items} idle />}
    </div>
  )
}
