import type { ReactNode } from 'react'
import { BookOutlined, CheckCircleOutlined, SafetyCertificateOutlined, TeamOutlined, ThunderboltOutlined } from '@ant-design/icons'
import { useLocale, useCopy } from '../i18n'
import type { L10n } from '../locale'

// ---------------------------------------------------------------------------
// 使用场景页（REQ-653 官网改版第二阶段）：典型使用场景一页纵览——
// 谁在用 / 痛点是什么 / 三步怎么用 / 用到哪些模块（chip 直链功能模块页锚点）。
// 场景按产品真实能力面组织（工程任务台/本体/知识库/多智能体），双域视觉沿用
// tech（科技感）/ rigor（工程严谨）两族着色。
// ---------------------------------------------------------------------------

type Tone = 'tech' | 'rigor'

interface Scenario {
  key: string
  tone: Tone
  icon: ReactNode
  i18n: L10n<{
    title: string
    who: string
    pain: string
    steps: [string, string, string]
    chips: string[]
  }>
}

const SCENARIOS: Scenario[] = [
  {
    key: 'defect-kb',
    tone: 'tech',
    icon: <BookOutlined />,
    i18n: {
      zh: {
        title: '软件团队 · 缺陷知识库与质量门',
        who: '适合：研发团队负责人 / 平台工程师',
        pain: '痛点：缺陷经验散落在单据与聊天记录里，新人排查全靠问老师傅。',
        steps: [
          '把历史缺陷单据与文档导入，构建「缺陷—组件—根因」本体（自定义路径或 AI 创建）',
          '智能体挂载本体与知识库，排查问答带图谱溯源——结论有依据',
          '质量门与能力问题（CQ）审收保证本体可信，团队沉淀复用',
        ],
        chips: ['本体构建', '智能体', '质量门'],
      },
      en: {
        title: 'Software teams · Defect knowledge & quality gates',
        who: 'For: team leads / platform engineers',
        pain: 'Pain: defect know-how is scattered across tickets and chats; newcomers always have to ask around.',
        steps: [
          'Import historical tickets and docs to build a "defect—component—root cause" ontology (custom path or AI-assisted)',
          'Mount the ontology and knowledge base on agents — troubleshooting answers carry graph-backed citations',
          'Quality gates and competency-question reviews keep the ontology trustworthy and reusable',
        ],
        chips: ['Ontology build', 'Agents', 'Quality gates'],
      },
    },
  },
  {
    key: 'ops-weekly',
    tone: 'rigor',
    icon: <ThunderboltOutlined />,
    i18n: {
      zh: {
        title: 'IT 运维 · 巡检周报自动化',
        who: '适合：运维工程师 / IT 主管',
        pain: '痛点：巡检数据分散在各系统，周报全靠手工汇总，口径还不统一。',
        steps: [
          '工程里一句话建任务：「汇总本周巡检记录，生成周报」',
          '分层任务自动拆解：取数 → 分析 → 生成 → 自检，每道门确认后推进',
          '交付卡回执摘要与产物，确认完成即归档到项目',
        ],
        chips: ['工程任务台', '分层任务', '交付卡'],
      },
      en: {
        title: 'IT ops · Inspection weekly reports, automated',
        who: 'For: ops engineers / IT managers',
        pain: 'Pain: inspection data lives in separate systems; weekly reports are hand-assembled and inconsistent.',
        steps: [
          'Create a task in one line in Engineering: "summarize this week\'s inspection records into a report"',
          'Layered tasks decompose automatically: collect → analyze → draft → self-check, each gate confirmed',
          'A deliverable receipt lands with summary and artifacts; confirm done and it archives to the project',
        ],
        chips: ['Engineering board', 'Layered tasks', 'Deliverables'],
      },
    },
  },
  {
    key: 'teaching',
    tone: 'tech',
    icon: <BookOutlined />,
    i18n: {
      zh: {
        title: '教师 / 培训 · 课程知识库与出题批改',
        who: '适合：教师 / 培训讲师 / 课程设计者',
        pain: '痛点：课件分散、出题靠手感、批改占用大量时间。',
        steps: [
          '教材与课件入知识库——检索问答、来源着色，学生提问有据可答',
          '学习中心七阶段上手，把课程知识点沉淀为课程本体',
          '出题与批改任务交给智能体，交付卡验收成题与评分',
        ],
        chips: ['知识库 RAG', '学习中心', '任务交付'],
      },
      en: {
        title: 'Teachers & trainers · Course knowledge, quizzing & grading',
        who: 'For: teachers / trainers / course designers',
        pain: 'Pain: courseware is scattered, quiz-writing is guesswork, and grading eats your week.',
        steps: [
          'Import textbooks and slides into a knowledge base — retrieval Q&A with source coloring answers student questions',
          'Onboard via the seven-stage learning center and distill course points into a course ontology',
          'Hand quiz-writing and grading tasks to agents; review drafts and scores on deliverable receipts',
        ],
        chips: ['Knowledge RAG', 'Learning center', 'Task delivery'],
      },
    },
  },
  {
    key: 'research',
    tone: 'tech',
    icon: <BookOutlined />,
    i18n: {
      zh: {
        title: '研究者 · 文献图谱与综述',
        who: '适合：研究者 / 分析师 / 学生',
        pain: '痛点：文献读不完，关联关系靠人脑记，综述写到深夜。',
        steps: [
          '文献批量导入，GraphRAG 导入即建知识图谱',
          '多跳关联、社区摘要、结论溯源到句——读得快、查得深',
          'LLM Wiki 跨文档综合问答，笔记随手沉淀进笔记本',
        ],
        chips: ['GraphRAG', 'LLM Wiki', '笔记本'],
      },
      en: {
        title: 'Researchers · Literature graphs & reviews',
        who: 'For: researchers / analysts / students',
        pain: 'Pain: too many papers, connections live in your head, reviews take all night.',
        steps: [
          'Batch-import literature; GraphRAG builds the knowledge graph on import',
          'Multi-hop links, community summaries and sentence-level citations — read faster, dig deeper',
          'LLM Wiki answers cross-document questions; notes drop straight into notebooks',
        ],
        chips: ['GraphRAG', 'LLM Wiki', 'Notebooks'],
      },
    },
  },
  {
    key: 'compliance',
    tone: 'rigor',
    icon: <SafetyCertificateOutlined />,
    i18n: {
      zh: {
        title: '合规与敏感行业 · 审计可溯的智能体',
        who: '适合：合规 / 医疗 / 金融从业者',
        pain: '痛点：云端 AI 数据出境难合规，过程黑盒无法审计。',
        steps: [
          '单机自部署：数据、密钥、知识不出个人掌控',
          '危险操作分级审批、副作用沙箱隔离——每一步都过人的同意',
          '本体消费全程留痕（PROV-O 溯源），决策可回放可审计',
        ],
        chips: ['单机自部署', '审批沙箱', '审计溯源'],
      },
      en: {
        title: 'Compliance & regulated teams · Auditable agents',
        who: 'For: compliance / healthcare / finance professionals',
        pain: 'Pain: cloud AI is hard to clear for data residency, and the process is a black box.',
        steps: [
          'Self-hosted: data, keys and knowledge never leave your machine',
          'Dangerous operations take tiered approvals; side effects run in a sandbox — every step passes human consent',
          'Ontology consumption is fully traced (PROV-O); decisions are replayable and auditable',
        ],
        chips: ['Self-hosted', 'Approvals & sandbox', 'Audit trail'],
      },
    },
  },
  {
    key: 'personal-tasks',
    tone: 'rigor',
    icon: <TeamOutlined />,
    i18n: {
      zh: {
        title: '每个人 · 把协作变成有回执的任务',
        who: '适合：所有用户（含非技术背景）',
        pain: '痛点：让 AI 做事容易，验收难——做完不知道对不对、完成了没有。',
        steps: [
          '一句话建任务：「要让谁做什么」输入即开工',
          '智能体（或你的团队）执行，过程轨迹与交付卡实时可查',
          '「已完成」只有你能点——做完与否、做得对不对，由你验收',
        ],
        chips: ['工程任务台', '交付卡', '多智能体'],
      },
      en: {
        title: 'Everyone · Turn collaboration into tasks with receipts',
        who: 'For: everyone (non-technical included)',
        pain: 'Pain: getting AI to do something is easy — verifying it is not. Did it finish? Was it right?',
        steps: [
          'Create the task in one line: who does what, and it starts',
          'Agents (or your team) run it; progress traces and deliverable receipts stay live',
          'Only you can mark done — completion and correctness are yours to sign off',
        ],
        chips: ['Engineering board', 'Deliverables', 'Multi-agent'],
      },
    },
  },
]

const COPY = {
  zh: {
    crumbsHome: '首页',
    title: '使用场景',
    tagline: '六个典型场景，看 OntoAgents 如何把「知识 + 智能体 + 任务」串成一条从构建到交付的完整动线。',
    whoAria: '适合谁',
    painAria: '痛点',
    stepsHead: '三步怎么用',
    modulesHead: '用到的模块',
    modulesMore: '查看功能模块 →',
  },
  en: {
    crumbsHome: 'Home',
    title: 'Use cases',
    tagline: 'Six typical scenarios showing how OntoAgents chains "knowledge + agents + tasks" into a complete path from building to delivery.',
    whoAria: 'Who it is for',
    painAria: 'The pain',
    stepsHead: 'How it works in three steps',
    modulesHead: 'Modules involved',
    modulesMore: 'Browse the modules →',
  },
}

export default function ScenariosPage() {
  const { locale } = useLocale()
  const c = useCopy(COPY)
  return (
    <main className="page">
      <div className="page-inner">
        <nav className="crumbs">
          <a href="#/">{c.crumbsHome}</a>
          {' / '}
          <span>{c.title}</span>
        </nav>
        <h1>{c.title}</h1>
        <p className="module-tagline">{c.tagline}</p>
      </div>

      <div className="page-inner">
        <div className="scn-grid">
          {SCENARIOS.map((s) => {
            const t = s.i18n[locale]
            return (
              <section key={s.key} className={`scn-card scn-${s.tone}`} aria-label={t.title}>
                <div className="scn-head">
                  <span className="scn-icon">{s.icon}</span>
                  <h2 className="scn-title">{t.title}</h2>
                </div>
                <p className="scn-who">
                  <CheckCircleOutlined className="scn-who-ic" /> {t.who}
                </p>
                <p className="scn-pain">{t.pain}</p>
                <h3 className="scn-sub">{c.stepsHead}</h3>
                <ol className="scn-steps">
                  {t.steps.map((st) => (
                    <li key={st}>{st}</li>
                  ))}
                </ol>
                <div className="scn-foot">
                  <span className="scn-modules-label">{c.modulesHead}</span>
                  <span className="scn-chips">
                    {t.chips.map((chip) => (
                      <span className="scn-chip" key={chip}>
                        {chip}
                      </span>
                    ))}
                  </span>
                  <a className="scn-more" href="#/module/agents">
                    {c.modulesMore}
                  </a>
                </div>
              </section>
            )
          })}
        </div>
      </div>
    </main>
  )
}
