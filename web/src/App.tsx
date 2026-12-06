import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertTriangle, Check, Clipboard, KeyRound, LayoutDashboard, Plug, RefreshCw, ScrollText, Server, SlidersHorizontal, UserRound } from 'lucide-react'

type Health = { ok: boolean; service: string; baseUrl: string }
type Cache = { enabled: boolean; entries?: number; hits?: number; misses?: number; ttlSeconds?: number }
type Stats = { requests: number; errors: number; streams: number; cache: Cache }
type Config = {
  baseUrl: string; model: string; cacheEnabled: boolean; contextCompress: boolean
  contextMaxTokens: number; contextKeepMessages: number; responseHistory: boolean
  reasoningEffort: string; thinking: string; quotaRefreshSeconds: number
}
type Report = { checkedAt: string; base: string; results: { name: string; ok: boolean; ms: number; error?: string }[] }
type Page = 'overview' | 'accounts' | 'channels' | 'keys' | 'logs' | 'connect' | 'settings'
type LogItem = { time: string; method: string; path: string; status: number; durationMs: number }
type Endpoint = { method: string; path: string; protocol: string; stream: boolean }
type Account = { id: string; name: string; profile: string; enabled: boolean; createdAt: string; quota?: Quota }
type Usage = { requests: number; errors: number; inputTokens: number; outputTokens: number; lastUsedAt: string }
type QuotaBalance = { balance: number; cashBalance: number; voucherBalance: number }
type QuotaWindow = { id: string; limited: boolean; usedPercent: number | null; resetsAtMs?: number }
type CreditBucket = { type: string; total: string; remaining: string; usedPercent: number | null; resetsAtMs?: number; expiresAtMs?: number }
type QuotaPlan = { accountId?: string; state: string; family: string; name?: string; subscription?: { id: string; expiresAtMs?: number }; quotaState: string; allowed: boolean; reason?: string; windows: QuotaWindow[]; creditBuckets: CreditBucket[] }
type Quota = { fetchedAt: string; balance?: QuotaBalance; balanceError?: string; plan?: QuotaPlan; planError?: string }
type DefaultAccount = { profile: string; configured: boolean; quotaSupported: boolean; inUse: boolean; quota?: Quota }
type Channel = { id: string; name: string; baseUrl: string; enabled: boolean; createdAt: string }
type ClientKey = { id: string; name: string; prefix: string; enabled: boolean; createdAt: string; lastUsedAt?: string }

const nav: { id: Page; label: string }[] = [
  { id: 'overview', label: '运行概览' },
  { id: 'accounts', label: '账号管理' },
  { id: 'channels', label: '渠道管理' },
  { id: 'keys', label: '密钥管理' },
  { id: 'logs', label: '请求日志' },
  { id: 'connect', label: '接入配置' },
  { id: 'settings', label: '系统设置' },
]

function Icon({ name }: { name: Page | 'refresh' | 'copy' | 'check' | 'alert' }) {
  const icons = { overview: LayoutDashboard, accounts: UserRound, channels: Server, keys: KeyRound, logs: ScrollText, connect: Plug, settings: SlidersHorizontal, refresh: RefreshCw, copy: Clipboard, check: Check, alert: AlertTriangle }
  const Component = icons[name]
  return <Component aria-hidden="true" />
}

function Metric({ label, value, detail }: { label: string; value: string | number; detail: string }) {
  return <article className="metric"><span>{label}</span><strong>{value}</strong><small>{detail}</small></article>
}

function Toggle({ label, enabled }: { label: string; enabled: boolean }) {
  return <div className="config-row"><span>{label}</span><span className={enabled ? 'state on' : 'state off'}>{enabled ? '开启' : '关闭'}</span></div>
}

function yuan(value: number) { return `¥${value.toFixed(2)}` }

// Credit 是数字字符串，达到万或亿才换算单位。
function compactCredit(value: string) {
  const amount = Number(value)
  if (!value || !Number.isFinite(amount)) return value || '0'
  if (amount >= 1e8) return `${(amount / 1e8).toFixed(2).replace(/\.?0+$/, '')} 亿`
  if (amount >= 1e4) return `${(amount / 1e4).toFixed(2).replace(/\.?0+$/, '')} 万`
  return value
}

function clock(ms: number) { return new Date(ms).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }) }

const windowLabel = (id: string) => id === 'five_hour' ? '5 小时' : '每周'
const bucketLabel = (type: string) => type === 'subscription' ? '套餐' : type === 'topup' ? '加油包' : type

function FailedCell({ message }: { message: string }) {
  return <td className="quota-cell"><span className="quota-failed">查询失败</span><small title={message}>{message}</small></td>
}

function BalanceCell({ quota }: { quota?: Quota }) {
  if (quota?.balance) return <td className="quota-cell"><span>{yuan(quota.balance.balance)}</span><small>代金券 {yuan(quota.balance.voucherBalance)} · 现金 {yuan(quota.balance.cashBalance)}</small></td>
  if (quota?.balanceError) return <FailedCell message={quota.balanceError} />
  return <td className="quota-cell muted-cell">—</td>
}

function PlanCell({ quota }: { quota?: Quota }) {
  const plan = quota?.plan
  if (!plan) return quota?.planError ? <FailedCell message={quota.planError} /> : <td className="quota-cell muted-cell">—</td>
  let title = plan.name || 'Step Plan'
  let detail = plan.quotaState === 'partial' ? `数据不完整${plan.reason ? ` · ${plan.reason}` : ''}` : plan.reason || ''
  if (plan.family === 'none') { title = '无生效订阅'; detail = '' }
  if (plan.state === 'unavailable') title = '套餐状态不可用'
  const usage = [
    ...plan.windows.map(item => `${windowLabel(item.id)}${item.limited ? `已用 ${Math.round(item.usedPercent ?? 0)}%` : '未限流'}`),
    ...plan.creditBuckets.map(item => `${bucketLabel(item.type)}剩 ${compactCredit(item.remaining)}`),
  ].join(' · ')
  const timing = [
    ...plan.windows.flatMap(item => item.resetsAtMs ? [`${windowLabel(item.id)} ${clock(item.resetsAtMs)} 重置`] : []),
    ...plan.creditBuckets.flatMap(item => item.expiresAtMs ? [`${bucketLabel(item.type)} ${clock(item.expiresAtMs)} 过期`] : item.resetsAtMs ? [`${bucketLabel(item.type)} ${clock(item.resetsAtMs)} 重置`] : []),
    ...(plan.subscription?.expiresAtMs ? [`订阅 ${clock(plan.subscription.expiresAtMs)} 到期`] : []),
  ].join('；')
  const line = usage || detail
  return <td className="quota-cell"><span>{title}</span>{line && <small title={[line, timing].filter(Boolean).join('；')}>{line}</small>}</td>
}

export default function App() {
  const [token, setToken] = useState(() => sessionStorage.getItem('proxy-token') || '')
  const [page, setPage] = useState<Page>('overview')
  const [health, setHealth] = useState<Health | null>(null)
  const [stats, setStats] = useState<Stats | null>(null)
  const [config, setConfig] = useState<Config | null>(null)
  const [report, setReport] = useState<Report | null>(null)
  const [logs, setLogs] = useState<LogItem[]>([])
  const [endpoints, setEndpoints] = useState<Endpoint[]>([])
  const [logFilter, setLogFilter] = useState('')
  const [accounts, setAccounts] = useState<Account[]>([])
  const [usage, setUsage] = useState<Record<string, Usage>>({})
  const [defaultAccount, setDefaultAccount] = useState<DefaultAccount | null>(null)
  const [quotaBusy, setQuotaBusy] = useState(false)
  const quotaAskedAt = useRef(0)
  const [channels, setChannels] = useState<Channel[]>([])
  const [keys, setKeys] = useState<ClientKey[]>([])
  const [accountForm, setAccountForm] = useState({ name: '', profile: 'platform_cn', apiKey: '' })
  const [channelForm, setChannelForm] = useState({ name: '', baseUrl: 'https://api.stepfun.com/v1', apiKey: '' })
  const [keyName, setKeyName] = useState('')
  const [createdKey, setCreatedKey] = useState('')
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)
  const [updated, setUpdated] = useState<Date | null>(null)
  const [copied, setCopied] = useState('')

  const applyAccounts = useCallback((data: { items?: Account[]; usage?: Record<string, Usage>; default?: DefaultAccount }) => {
    setAccounts(data.items || []); setUsage(data.usage || {}); setDefaultAccount(data.default || null)
  }, [])

  const load = useCallback(async () => {
    if (!token) return
    setLoading(true); setError('')
    try {
      const headers = { Authorization: `Bearer ${token}` }
      const [healthRes, statsRes, configRes, reportRes, logsRes, endpointsRes, accountsRes, channelsRes, keysRes] = await Promise.all([
        fetch('/health'), fetch('/stats', { headers }), fetch('/api/config', { headers }), fetch('/api/protocol-report', { headers }),
        fetch('/api/logs', { headers }), fetch('/api/endpoints', { headers }),
        fetch('/api/admin/accounts', { headers }), fetch('/api/admin/channels', { headers }), fetch('/api/admin/tokens', { headers }),
      ])
      if ([statsRes, configRes].some(res => res.status === 401)) {
        sessionStorage.removeItem('proxy-token'); setToken(''); throw new Error('本地 Token 无效，请重新输入。')
      }
      if (!healthRes.ok || !statsRes.ok || !configRes.ok) throw new Error('代理响应异常，请检查服务是否完成启动。')
      setHealth(await healthRes.json()); setStats(await statsRes.json()); setConfig(await configRes.json())
      if (reportRes.ok) setReport(await reportRes.json()); else setReport(null)
      if (logsRes.ok) setLogs((await logsRes.json()).items || []); else setLogs([])
      if (endpointsRes.ok) setEndpoints((await endpointsRes.json()).items || []); else setEndpoints([])
      if (accountsRes.ok) { applyAccounts(await accountsRes.json()) } else { setAccounts([]); setUsage({}); setDefaultAccount(null) }
      if (channelsRes.ok) setChannels((await channelsRes.json()).items || []); else setChannels([])
      if (keysRes.ok) setKeys((await keysRes.json()).items || []); else setKeys([])
      setUpdated(new Date())
    } catch (err) {
      setError(err instanceof Error ? err.message : '无法连接代理。')
    } finally { setLoading(false) }
  }, [token])

  useEffect(() => { void load() }, [load])

  const refreshQuota = useCallback(async () => {
    quotaAskedAt.current = Date.now()
    setQuotaBusy(true)
    try {
      const response = await fetch('/api/admin/quota', { method: 'POST', headers: { Authorization: `Bearer ${token}` } })
      if (!response.ok) throw new Error(await response.text())
      applyAccounts(await response.json())
    } finally { setQuotaBusy(false) }
  }, [token, applyAccounts])

  // 进入账号页时补查额度：从未查过的立即查，只是过期的遵守一分钟冷却。
  useEffect(() => {
    if (page !== 'accounts' || !health) return
    const queryable = (row: DefaultAccount | Account) => 'configured' in row ? row.configured && row.quotaSupported : true
    const rows = [defaultAccount, ...accounts].filter((row): row is DefaultAccount | Account => !!row && queryable(row))
    const missing = rows.some(row => !row.quota)
    const stale = rows.some(row => Date.now() - Date.parse(row.quota?.fetchedAt ?? '') > 5 * 60_000)
    if (missing || (stale && Date.now() - quotaAskedAt.current >= 60_000)) refreshQuota().catch(() => {})
  }, [page, health, accounts, defaultAccount, refreshQuota])

  const copy = async (label: string, value: string) => {
    await navigator.clipboard.writeText(value)
    setCopied(label); window.setTimeout(() => setCopied(''), 1600)
  }

  const mutate = async (path: string, method: string, body?: unknown) => {
    const response = await fetch(path, { method, headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' }, body: body ? JSON.stringify(body) : undefined })
    if (!response.ok) throw new Error(await response.text())
    return response.status === 204 ? null : response.json()
  }

  if (!token) {
    return <main className="login-shell">
      <section className="login-panel">
        <div className="brand-mark">S</div>
        <p className="kicker">STEPFUN LOCAL PROXY</p>
        <h1>接入本地控制台</h1>
        <p className="muted">输入 <code>data/access-token.txt</code> 中的本地 Token。它只保留在当前浏览器会话。</p>
        <form onSubmit={event => { event.preventDefault(); sessionStorage.setItem('proxy-token', token.trim()); setToken(token.trim()) }}>
          <label htmlFor="token">本地访问 Token</label>
          <input id="token" type="password" value={token} onChange={event => setToken(event.target.value)} autoComplete="off" autoFocus required />
          <button className="primary" type="submit">进入控制台</button>
        </form>
        {error && <p className="error" role="alert">{error}</p>}
      </section>
    </main>
  }

  const passed = report?.results.filter(item => item.ok).length || 0
  const total = report?.results.length || 0
  const openai = `${location.origin}/v1`
  const anthropic = location.origin

  // 默认 Key 不是账号列表里的条目，但请求会回落到它，所以固定显示在第一行。
  const accountRows = [
    ...(defaultAccount?.configured ? [{ id: '', name: '默认 Key', hint: defaultAccount.quotaSupported ? '环境变量或 data/api-key.txt' : '非 Step 官方域名，不查询额度', profile: defaultAccount.profile, on: defaultAccount.inUse, state: defaultAccount.inUse ? '使用中' : '备用', quota: defaultAccount.quota, stats: usage['default'] }] : []),
    ...accounts.map(item => ({ id: item.id, name: item.name, hint: `创建于 ${new Date(item.createdAt).toLocaleDateString('zh-CN')}`, profile: item.profile, on: item.enabled, state: item.enabled ? '启用' : '停用', quota: item.quota, stats: usage['account:' + item.id] })),
  ]

  return <div className="app-shell">
    <aside className="sidebar">
      <div className="brand"><div className="brand-mark">S</div><div><strong>StepFun Proxy</strong><span>LOCAL CONSOLE</span></div></div>
      <div className="nav-label">工作空间</div>
      <nav aria-label="主导航">{nav.map(item => <button key={item.id} className={page === item.id ? 'active' : ''} onClick={() => setPage(item.id)}><Icon name={item.id} /><span>{item.label}</span></button>)}</nav>
      <div className="sidebar-spacer" />
      <div className="environment-card">
        <div className="environment-head"><span>本地环境</span><span className={health?.ok ? 'dot live' : 'dot'} /></div>
        <strong>{health?.ok ? '服务在线' : '服务不可达'}</strong>
        <dl><div><dt>监听地址</dt><dd>127.0.0.1:8787</dd></div><div><dt>模型</dt><dd>step-5</dd></div><div><dt>运行模式</dt><dd>本机代理</dd></div></dl>
      </div>
      <button className="logout" onClick={() => { sessionStorage.removeItem('proxy-token'); setToken(''); setHealth(null); setStats(null); setConfig(null); setReport(null); setLogs([]); setEndpoints([]); setAccounts([]); setUsage({}); setDefaultAccount(null); setChannels([]); setKeys([]); setCreatedKey('') }}>退出本地会话</button>
    </aside>

    <main className="main">
      <header className="topbar">
        <div><p className="kicker">LOCAL INFRASTRUCTURE</p><h1>{nav.find(item => item.id === page)?.label}</h1></div>
        <div className="top-actions"><span className="updated">{updated ? `更新于 ${updated.toLocaleTimeString('zh-CN')}` : '尚未更新'}</span><button className="secondary" onClick={() => void load()} disabled={loading}><Icon name="refresh" />{loading ? '刷新中' : '刷新'}</button></div>
      </header>

      {error && <div className="banner error" role="alert"><Icon name="alert" /><span>{error}</span><button onClick={() => void load()}>重试</button></div>}
      {!error && !health && <div className="banner"><span>正在连接本地代理…</span></div>}

      {page === 'overview' && (() => {
        const requests = stats?.requests || 0
        const errors = stats?.errors || 0
        const hits = stats?.cache.hits || 0
        const misses = stats?.cache.misses || 0
        const successRate = requests ? ((requests - errors) / requests * 100).toFixed(1) : '—'
        const cacheRate = hits + misses ? (hits / (hits + misses) * 100).toFixed(1) : '—'
        return <>
          <section className="status-strip"><div><span className={health?.ok ? 'dot live' : 'dot'} /><strong>{health?.ok ? '运行正常' : '服务不可达'}</strong><span className="status-divider" /><span>{health?.baseUrl || '等待健康检查'}</span></div><code>GET /health</code></section>
          <section className="metrics" aria-label="运行指标">
            <Metric label="总请求" value={stats?.requests ?? '—'} detail="当前进程累计" />
            <Metric label="流式请求" value={stats?.streams ?? '—'} detail="SSE / 分块响应" />
            <Metric label="错误请求" value={stats?.errors ?? '—'} detail="HTTP 4xx / 5xx" />
            <Metric label="缓存命中" value={stats?.cache.hits ?? '—'} detail={`未命中 ${stats?.cache.misses ?? '—'}`} />
          </section>
          <section className="ratio-grid">
            <article className="ratio-panel"><div><span>请求成功率</span><strong>{successRate}<small>%</small></strong></div><div className="ratio-track"><i style={{ width: `${requests ? (requests - errors) / requests * 100 : 0}%` }} /></div><p>{requests - errors} 成功 / {errors} 失败</p></article>
            <article className="ratio-panel"><div><span>缓存命中率</span><strong>{cacheRate}<small>%</small></strong></div><div className="ratio-track cache"><i style={{ width: `${hits + misses ? hits / (hits + misses) * 100 : 0}%` }} /></div><p>{hits} 命中 / {misses} 未命中</p></article>
          </section>
          <div className="overview-grid">
            <section className="panel protocol-preview">
              <div className="section-head"><div><h2>协议检查</h2><p>最近一次真实上游一致性结果</p></div><button className="text-button" onClick={() => setPage('settings')}>全部 {total} 项</button></div>
              {report ? <><div className="protocol-score"><strong>{passed}<span>/{total}</span></strong><div><b>检查通过</b><small>{new Date(report.checkedAt).toLocaleString('zh-CN')}</small></div><span className={passed === total ? 'badge success' : 'badge warning'}>{passed === total ? '全部通过' : '存在失败'}</span></div><div className="preview-list">{report.results.slice(0, 5).map(item => <div key={item.name}><span className={item.ok ? 'dot live' : 'dot fail'} /><code>{item.name}</code><small>{item.ms} ms</small></div>)}</div></> : <p className="empty">尚无协议报告。运行 <code>npm run test:protocol</code> 后刷新。</p>}
            </section>
            <section className="panel runtime-panel">
              <div className="section-head"><div><h2>运行配置</h2><p>只读 · 重启后生效</p></div><span className="tag">STEP-5</span></div>
              <Toggle label="本地响应缓存" enabled={!!config?.cacheEnabled} />
              <Toggle label="上下文摘要压缩" enabled={!!config?.contextCompress} />
              <Toggle label="Responses 历史重放" enabled={!!config?.responseHistory} />
              <div className="runtime-facts"><div><span>压缩阈值</span><b>{config?.contextMaxTokens?.toLocaleString() || '—'}</b></div><div><span>保留消息</span><b>{config?.contextKeepMessages ?? '—'}</b></div><div><span>缓存 TTL</span><b>{stats?.cache.ttlSeconds ? `${stats.cache.ttlSeconds / 60}m` : 'OFF'}</b></div></div>
            </section>
          </div>
        </>
      })()}

      {page === 'accounts' && <section className="panel">
        <div className="section-head"><div><h2>上游账号</h2><p>Step 官方账号的余额、套餐额度和用量。启用的渠道优先，其次轮询账号，都没有时回落到默认 Key。</p></div><div className="section-actions"><span className="tag">{accounts.filter(item => item.enabled).length} 个账号启用</span><button className="secondary" onClick={() => refreshQuota().catch(err => setError(err instanceof Error ? err.message : '额度查询失败'))} disabled={quotaBusy}><Icon name="refresh" />{quotaBusy ? '查询中' : '刷新额度'}</button></div></div>
        <p className="quota-note">余额与套餐额度用账号的 API Key 向 Step 查询，{config?.quotaRefreshSeconds ? `每 ${Math.round(config.quotaRefreshSeconds / 60)} 分钟自动更新` : '未开启自动更新，请手动刷新'}。</p>
        <form className="admin-form" onSubmit={async event => { event.preventDefault(); try { await mutate('/api/admin/accounts', 'POST', accountForm); setAccountForm({ name: '', profile: 'platform_cn', apiKey: '' }); await load() } catch (err) { setError(err instanceof Error ? err.message : '保存失败') } }}>
          <input required placeholder="账号名称" value={accountForm.name} onChange={event => setAccountForm({ ...accountForm, name: event.target.value })} />
          <select value={accountForm.profile} onChange={event => setAccountForm({ ...accountForm, profile: event.target.value })}><option value="platform_cn">国内按量</option><option value="platform_oversea">国外按量</option><option value="step_plan">国内订阅</option><option value="step_plan_oversea">国外订阅</option></select>
          <input required type="password" placeholder="API Key / 订阅 Key" value={accountForm.apiKey} onChange={event => setAccountForm({ ...accountForm, apiKey: event.target.value })} />
          <button className="primary" type="submit">添加账号</button>
        </form>
        <div className="table-wrap"><table><thead><tr><th>名称</th><th className="col-profile">Profile</th><th>状态</th><th>余额</th><th>套餐额度</th><th>用量</th><th className="num">操作</th></tr></thead><tbody>{accountRows.map(row => <tr key={row.id || 'default'}><td className="name-cell"><strong>{row.name}</strong><small>{row.hint}</small></td><td className="col-profile"><code>{row.profile}</code></td><td><span className={row.on ? 'state on' : 'state off'}>{row.state}</span></td><BalanceCell quota={row.quota} /><PlanCell quota={row.quota} /><td className="usage-cell"><span>{row.stats?.requests ?? 0} 次</span><small>入 {row.stats?.inputTokens ?? 0} / 出 {row.stats?.outputTokens ?? 0}</small></td><td className="num">{row.id ? <><button className="table-action" onClick={async () => { await mutate(`/api/admin/accounts/${row.id}`, 'PATCH', { enabled: !row.on }); await load() }}>{row.on ? '停用' : '启用'}</button><button className="table-action danger" onClick={async () => { if (confirm(`删除账号 ${row.name}？`)) { await mutate(`/api/admin/accounts/${row.id}`, 'DELETE'); await load() } }}>删除</button></> : <span className="cell-dash">—</span>}</td></tr>)}</tbody></table></div>
        {accountRows.length === 0 && <p className="empty">暂无账号。添加 Step 官方账号，或在 data/api-key.txt 配置默认 Key。</p>}
      </section>}

      {page === 'channels' && <section className="panel">
        <div className="section-head"><div><h2>上游渠道</h2><p>渠道即中转站，独立配置 Base URL 和 API Key。多个启用渠道按轮询方式承接请求。</p></div><span className="tag">{channels.filter(item => item.enabled).length} 启用</span></div>
        <form className="admin-form" onSubmit={async event => { event.preventDefault(); try { await mutate('/api/admin/channels', 'POST', channelForm); setChannelForm({ name: '', baseUrl: 'https://api.stepfun.com/v1', apiKey: '' }); await load() } catch (err) { setError(err instanceof Error ? err.message : '保存失败') } }}>
          <input required placeholder="渠道名称" value={channelForm.name} onChange={event => setChannelForm({ ...channelForm, name: event.target.value })} />
          <input required placeholder="https://api.stepfun.com/v1" value={channelForm.baseUrl} onChange={event => setChannelForm({ ...channelForm, baseUrl: event.target.value })} />
          <input required type="password" placeholder="中转站 API Key" value={channelForm.apiKey} onChange={event => setChannelForm({ ...channelForm, apiKey: event.target.value })} />
          <button className="primary" type="submit">添加渠道</button>
        </form>
        <div className="table-wrap"><table><thead><tr><th>名称</th><th>Base URL</th><th>状态</th><th>用量</th><th>创建时间</th><th className="num">操作</th></tr></thead><tbody>{channels.map(item => <tr key={item.id}><td><strong>{item.name}</strong></td><td><code>{item.baseUrl}</code></td><td><span className={item.enabled ? 'state on' : 'state off'}>{item.enabled ? '启用' : '停用'}</span></td><td className="usage-cell"><span>{usage['channel:' + item.id]?.requests ?? 0} 次</span><small>入 {usage['channel:' + item.id]?.inputTokens ?? 0} / 出 {usage['channel:' + item.id]?.outputTokens ?? 0}</small></td><td className="muted-cell">{new Date(item.createdAt).toLocaleDateString('zh-CN')}</td><td className="num"><button className="table-action" onClick={async () => { await mutate(`/api/admin/channels/${item.id}`, 'PATCH', { enabled: !item.enabled }); await load() }}>{item.enabled ? '停用' : '启用'}</button><button className="table-action danger" onClick={async () => { if (confirm(`删除渠道 ${item.name}？`)) { await mutate(`/api/admin/channels/${item.id}`, 'DELETE'); await load() } }}>删除</button></td></tr>)}</tbody></table></div>
        {channels.length === 0 && <p className="empty">暂无自定义渠道，请求使用环境变量或 api-key.txt 中的默认上游。</p>}
      </section>}

      {page === 'keys' && <section className="panel">
        <div className="section-head"><div><h2>客户端密钥</h2><p>用于客户端访问本地代理。服务端只保存 SHA-256 哈希，明文仅创建时显示一次。</p></div><span className="tag">{keys.filter(item => item.enabled).length} 启用</span></div>
        <form className="admin-form key-form" onSubmit={async event => { event.preventDefault(); try { const result = await mutate('/api/admin/tokens', 'POST', { name: keyName }); setCreatedKey(result.token); setKeyName(''); await load() } catch (err) { setError(err instanceof Error ? err.message : '创建失败') } }}><input placeholder="密钥名称（可选）" value={keyName} onChange={event => setKeyName(event.target.value)} /><button className="primary" type="submit">创建密钥</button></form>
        {createdKey && <div className="notice secret-notice"><span>新密钥已创建，请立即复制：</span><code>{createdKey}</code><button className="text-button" onClick={() => copy('new-key', createdKey)}>复制</button></div>}
        <div className="table-wrap"><table><thead><tr><th>名称</th><th>密钥前缀</th><th>状态</th><th>最近使用</th><th className="num">操作</th></tr></thead><tbody>{keys.map(item => <tr key={item.id}><td><strong>{item.name}</strong></td><td><code>{item.prefix}</code></td><td><span className={item.enabled ? 'state on' : 'state off'}>{item.enabled ? '启用' : '停用'}</span></td><td className="muted-cell">{item.lastUsedAt ? new Date(item.lastUsedAt).toLocaleString('zh-CN') : '未使用'}</td><td className="num"><button className="table-action" onClick={async () => { await mutate(`/api/admin/tokens/${item.id}`, 'PATCH', { enabled: !item.enabled }); await load() }}>{item.enabled ? '停用' : '启用'}</button><button className="table-action danger" onClick={async () => { if (confirm(`删除密钥 ${item.name}？`)) { await mutate(`/api/admin/tokens/${item.id}`, 'DELETE'); await load() } }}>删除</button></td></tr>)}</tbody></table></div>
        {keys.length === 0 && <p className="empty">暂无额外客户端密钥。data/access-token.txt 中的引导 Token 始终有效。</p>}
      </section>}

      {page === 'logs' && <section className="panel">
        <div className="section-head"><div><h2>请求日志</h2><p>当前进程最近 200 条请求，不记录请求体和响应体。</p></div><input className="filter-input" value={logFilter} onChange={event => setLogFilter(event.target.value)} placeholder="筛选路径或状态码" /></div>
        <div className="table-wrap"><table><thead><tr><th>时间</th><th>方法</th><th>路径</th><th>状态</th><th>耗时</th></tr></thead><tbody>{[...logs].reverse().filter(item => `${item.path} ${item.status}`.toLowerCase().includes(logFilter.toLowerCase())).map((item, index) => <tr key={`${item.time}-${index}`}><td className="muted-cell">{new Date(item.time).toLocaleTimeString('zh-CN')}</td><td><span className="method">{item.method}</span></td><td><code>{item.path}</code></td><td><span className={item.status < 400 ? 'state on' : 'state off'}>{item.status}</span></td><td className="num">{item.durationMs} ms</td></tr>)}</tbody></table></div>
        {logs.length === 0 && <p className="empty">暂无请求日志。</p>}
      </section>}

      {page === 'settings' && <div className="settings-grid">
        <section className="panel"><div className="section-head"><div><h2>端点与协议</h2><p>代理当前真实支持的接口。</p></div></div><div className="table-wrap"><table><thead><tr><th>方法</th><th>端点</th><th>协议</th><th>流式</th></tr></thead><tbody>{endpoints.map(item => <tr key={item.path}><td><span className="method">{item.method}</span></td><td><code>{item.path}</code></td><td>{item.protocol}</td><td><span className={item.stream ? 'state on' : 'state off'}>{item.stream ? '支持' : '—'}</span></td></tr>)}</tbody></table></div></section>
        <section className="panel"><div className="section-head"><div><h2>系统配置</h2><p>只读配置来自进程环境变量。</p></div><span className="tag">STEP-5</span></div><Toggle label="本地响应缓存" enabled={!!config?.cacheEnabled} /><Toggle label="上下文摘要压缩" enabled={!!config?.contextCompress} /><Toggle label="Responses 历史重放" enabled={!!config?.responseHistory} /><div className="runtime-facts"><div><span>压缩阈值</span><b>{config?.contextMaxTokens?.toLocaleString() || '—'}</b></div><div><span>保留消息</span><b>{config?.contextKeepMessages ?? '—'}</b></div><div><span>缓存 TTL</span><b>{stats?.cache.ttlSeconds ? `${stats.cache.ttlSeconds / 60}m` : 'OFF'}</b></div></div></section>
        <section className="panel settings-report"><div className="section-head"><div><h2>协议检查报告</h2><p>{report ? `${report.checkedAt} · ${report.base}` : '尚未生成真实协议报告'}</p></div><span className={report && passed === total ? 'badge success' : 'badge warning'}>{report ? `${passed}/${total}` : '无报告'}</span></div>{report ? <div className="table-wrap"><table><thead><tr><th>检查项</th><th>状态</th><th>耗时</th></tr></thead><tbody>{report.results.map(item => <tr key={item.name}><td><code>{item.name}</code>{item.error && <small>{item.error}</small>}</td><td><span className={item.ok ? 'state on' : 'state off'}>{item.ok ? '通过' : '失败'}</span></td><td className="num">{item.ms} ms</td></tr>)}</tbody></table></div> : <p className="empty">运行 <code>npm run test:protocol</code> 后刷新。</p>}</section>
      </div>}

      {page === 'connect' && <div className="connect-grid">
        <section className="panel"><div className="section-head"><div><h2>OpenAI 兼容客户端</h2><p>适用于 Cline、Cherry Studio、OpenCode 等。</p></div></div><CodeBlock label="Base URL" value={openai} onCopy={copy} copied={copied} /><CodeBlock label="Model" value="step-5" onCopy={copy} copied={copied} /><div className="notice">API Key 使用 <code>data/access-token.txt</code> 中的本地 Token，不是 StepFun API Key。</div></section>
        <section className="panel"><div className="section-head"><div><h2>Claude Code</h2><p>通过 Anthropic 兼容端点接入。</p></div></div><CodeBlock label="ANTHROPIC_BASE_URL" value={anthropic} onCopy={copy} copied={copied} /><CodeBlock label="ANTHROPIC_AUTH_TOKEN" value="<data/access-token.txt 中的本地 Token>" onCopy={copy} copied={copied} /><div className="notice">模型名称设置为 <code>step-5</code>。</div></section>
      </div>}
    </main>
  </div>
}

function CodeBlock({ label, value, onCopy, copied }: { label: string; value: string; onCopy: (label: string, value: string) => void; copied: string }) {
  return <div className="code-block"><div><span>{label}</span><button onClick={() => onCopy(label, value)} aria-label={`复制 ${label}`}><Icon name={copied === label ? 'check' : 'copy'} />{copied === label ? '已复制' : '复制'}</button></div><code>{value}</code></div>
}
