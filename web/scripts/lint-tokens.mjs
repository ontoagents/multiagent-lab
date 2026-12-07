// ---------------------------------------------------------------------------
// 令牌防回流闸（125 号 §5.8，REQ-644 R1/P0 接入 npm run build）：
//   ① TSX/CSS 色值字面量（hex / rgba()）——基线只许减不许增（theme/ 目录豁免）；
//   ② TSX fontSize 数字字面量——同上（REQ-536 规则的机制化）；
//   ③ style={{ 内联样式计数——同上（清扫面参照，不禁止）；
//   ④ 引用未注册的 --oa-* 变量——直接报错（基线为 0）。
// 超基线即退出非零，阻塞 vite build；上限值存在 tokens-baseline.json。
// 用法：node scripts/lint-tokens.mjs [--write-baseline]
// ---------------------------------------------------------------------------
import { readdirSync, readFileSync, statSync, writeFileSync, existsSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('../src', import.meta.url))
const baselinePath = fileURLToPath(new URL('./tokens-baseline.json', import.meta.url))

// theme/ 目录是令牌单源，豁免色值字面量检查（125 号 §5.8）
const isTheme = (p) => p.startsWith(join(root, 'theme') + sep)

const KNOWN_OA_VARS = new Set([
  // 与 theme/types.ts SemanticTokens/ShapeTokens 及 SPACING 对应（新增令牌须同步）
  'bg-app', 'bg-surface', 'bg-subtle', 'bg-hover', 'bg-selected', 'bg-overlay',
  'fg', 'fg-2', 'fg-3', 'fg-disabled', 'fg-on-accent',
  'line', 'line-strong', 'line-hover',
  'accent', 'accent-hover', 'accent-active', 'accent-soft', 'on-accent',
  'ok', 'ok-soft', 'warn', 'warn-soft', 'danger', 'danger-soft',
  'viz-1', 'viz-2', 'viz-3', 'viz-4', 'viz-5', 'viz-6',
  'r-xs', 'r-sm', 'r-md', 'r-lg', 'font-reading',
  'sp-1', 'sp-2', 'sp-3', 'sp-4', 'sp-5', 'sp-6', 'sp-8', 'sp-10',
  'fs-caption', 'fs-body', 'fs-content', 'fs-reading', 'fs-title', 'fs-page',
])

function walk(dir, out = []) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    const st = statSync(p)
    if (st.isDirectory()) walk(p, out)
    else if (/\.(tsx?|css)$/.test(name)) out.push(p)
  }
  return out
}

const files = walk(root)
const count = { inlineStyle: 0, fontSize: 0, colorLiteral: 0, hexCss: 0 }
const offenders = []

for (const f of files) {
  const rel = relative(root, f)
  const src = readFileSync(f, 'utf8')
  const lines = src.split('\n')

  lines.forEach((line, i) => {
    const at = `${rel}:${i + 1}`

    // ①④ 对 theme/ 豁免；②③ 全量计数
    if (/\bstyle=\{\{/.test(line)) count.inlineStyle += (line.match(/\bstyle=\{\{/g) || []).length
    if (!isTheme(f) && /\bfontSize:\s*\d/.test(line)) count.fontSize += (line.match(/\bfontSize:\s*\d/g) || []).length
    if (!isTheme(f)) {
      const hex = line.match(/#[0-9a-fA-F]{3,8}\b/g)
      if (hex) {
        count.colorLiteral += hex.length
        count.hexCss += /\.css$/.test(f) ? hex.length : 0
      }
      const rgba = line.match(/\brgba?\(/g)
      if (rgba) count.colorLiteral += rgba.length
    }
    for (const m of line.matchAll(/--oa-[a-z0-9]+(?:-[a-z0-9]+)*/g)) {
      if (!KNOWN_OA_VARS.has(m[0].slice(5))) offenders.push(`${at} 未注册令牌 ${m[0]}（登记 theme/types.ts 与本脚本 KNOWN_OA_VARS）`)
    }
  })
}

const metric = { inlineStyle: count.inlineStyle, fontSize: count.fontSize, colorLiteral: count.colorLiteral }

if (process.argv.includes('--write-baseline')) {
  writeFileSync(baselinePath, JSON.stringify(metric, null, 1) + '\n')
  console.log(`baseline written → ${relative(process.cwd(), baselinePath)}: ${JSON.stringify(metric)}`)
  process.exit(0)
}

if (!existsSync(baselinePath)) {
  console.error('lint-tokens: 缺 tokens-baseline.json——先以 --write-baseline 生成（一次），此后只许减不许增')
  process.exit(1)
}
const baseline = JSON.parse(readFileSync(baselinePath, 'utf8'))
let failed = false
for (const k of Object.keys(metric)) {
  if (metric[k] > baseline[k]) {
    console.error(`lint-tokens: ${k} ${metric[k]} > 基线 ${baseline[k]}——超增量，回到令牌/组件（125 号 §5.8）`)
    failed = true
  }
}
for (const o of offenders.slice(0, 20)) console.error('lint-tokens: ' + o)
if (offenders.length) failed = true
if (!failed) console.log(`lint-tokens: ok（inline ${metric.inlineStyle}≤${baseline.inlineStyle}, fontSize ${metric.fontSize}≤${baseline.fontSize}, colors ${metric.colorLiteral}≤${baseline.colorLiteral}, --oa-* 引用全部已注册）`)
process.exit(failed ? 1 : 0)
