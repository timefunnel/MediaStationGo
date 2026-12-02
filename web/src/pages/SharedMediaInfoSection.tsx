import { useCallback, useEffect, useState } from 'react'
import { sharedMediaInfoAPI, type SharedMediaInfoReport, type SharedMediaInfoSnapshot } from '../api/sharedMediaInfo'
import { libraryAPI } from '../api/library'
import type { Library } from '../types'

const labels: Record<string, string> = {
  hit: '共享命中', local: '本地复用', miss: '未命中', invalid: '校验失败', error: '请求失败', changed: '文件已变化',
}
const sources: Record<string, string> = { local: '本地同文件', p115center: 'P115Center', 'local+p115center': '本地 + P115Center' }

function errorMessage(cause: unknown): string {
  return (cause as { response?: { data?: { error?: string } } })?.response?.data?.error
    || (cause instanceof Error ? cause.message : '共享媒体信息操作失败')
}

export function SharedMediaInfoSection() {
  const [snapshot, setSnapshot] = useState<SharedMediaInfoSnapshot | null>(null)
  const [libraries, setLibraries] = useState<Library[]>([])
  const [libraryID, setLibraryID] = useState('')
  const [limit, setLimit] = useState(100)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [report, setReport] = useState<SharedMediaInfoReport | null>(null)
  const [libraryError, setLibraryError] = useState('')

  const refresh = useCallback(async () => {
    setSnapshot(await sharedMediaInfoAPI.snapshot(libraryID))
  }, [libraryID])

  useEffect(() => {
    let active = true
    setSnapshot(null)
    sharedMediaInfoAPI.snapshot(libraryID).then((data) => {
      if (active) { setSnapshot(data); setError('') }
    }).catch((cause) => { if (active) setError(errorMessage(cause)) })
    return () => { active = false }
  }, [libraryID])

  useEffect(() => {
    let active = true
    libraryAPI.list({ includeHidden: true }).then((items) => {
      if (active) setLibraries(items)
    }).catch((cause) => { if (active) setLibraryError(errorMessage(cause)) })
    return () => { active = false }
  }, [])

  const fill = async () => {
    if (busy) return
    setBusy(true); setError(''); setReport(null)
    try { setReport(await sharedMediaInfoAPI.fill(libraryID, limit)) }
    catch (cause) {
      setError(errorMessage(cause))
      setReport((cause as { response?: { data?: { result?: SharedMediaInfoReport } } })?.response?.data?.result ?? null)
    }
    finally {
      try { await refresh() } catch (cause) { setError((current) => [current, `统计刷新失败：${errorMessage(cause)}`].filter(Boolean).join('；')) }
      setBusy(false)
    }
  }

  return <section className="glass-panel space-y-4" aria-labelledby="shared-media-info-title">
    <div>
      <h2 id="shared-media-info-title" className="font-display text-lg font-semibold text-ink-600">共享媒体信息补齐</h2>
      <p className="mt-1 text-xs leading-6 text-sand-500">优先复用本地同文件信息，再查询 P115Center 共享技术参数。只发送已保存的 SHA-1；不读取视频、不调用 OpenList 或 115、不触发 FFprobe。</p>
    </div>
    <fieldset disabled={busy} className="flex flex-wrap items-end gap-3 disabled:opacity-60">
      <label className="space-y-1 text-xs text-sand-600">媒体库<select aria-label="共享补齐媒体库" value={libraryID} onChange={(e) => { setLibraryID(e.target.value); setReport(null) }} className="block rounded-lg border border-gray-200 bg-white p-2 text-sm text-ink-600"><option value="">全部媒体库</option>{libraries.map((library) => <option key={library.id} value={library.id}>{library.name}</option>)}</select></label>
      <label className="space-y-1 text-xs text-sand-600">每轮最多影片数<input type="number" min={1} max={200} step={1} value={limit} onChange={(e) => setLimit(Number(e.target.value))} className="block w-28 rounded-lg border border-gray-200 bg-white p-2 text-sm text-ink-600" /></label>
      <button type="button" disabled={!snapshot || !snapshot.eligible || !Number.isInteger(limit) || limit < 1 || limit > 200} onClick={() => void fill()} className="neon-button px-3 py-2 text-xs disabled:opacity-50">{busy ? '正在补齐…' : '补齐一轮共享信息'}</button>
      <button type="button" className="btn-outline px-3 py-2 text-xs" onClick={() => void refresh().then(() => setError('')).catch((cause) => setError(errorMessage(cause)))}>刷新统计</button>
    </fieldset>
    {libraryError && <p role="alert" className="text-sm text-red-500">媒体库加载失败：{libraryError}</p>}
    {error && <p role="alert" className="text-sm text-red-500">{error}</p>}
    {snapshot && <p className="text-sm text-ink-100">当前可处理 {snapshot.eligible} 部；缺少 SHA-1 {snapshot.missing_hash} 部。缺失 hash 等待正常扫描带回，不会为此额外刷新目录。</p>}
    <p className="text-xs leading-6 text-sand-500">每轮至多 1 次共享服务请求，相同 SHA-1 去重；请求间隔至少 5 秒。只填缺失字段，文件大小必须完全一致；未命中或校验失败保留 7 天，请求失败保留 1 小时。每轮手动启动，不自动转入文件探测。</p>
    {report && <div className="space-y-2" aria-live="polite">
      <p className="text-sm text-ink-600">已处理 {report.items.length}/{report.selected} 部，补充 {report.updated} 部；共享请求 {report.requests} 次、{report.hashes} 个 SHA-1，缓存复用 {report.cache_hits} 组。</p>
      <div className="max-h-72 overflow-auto text-xs"><table className="w-full text-left"><thead><tr><th className="p-2">影片</th><th className="p-2">结果</th><th className="p-2">补充来源</th></tr></thead><tbody>{report.items.map((item) => <tr key={item.media_id} className="border-t border-gray-200"><td className="p-2">{item.title}</td><td className="p-2">{labels[item.status] ?? item.status}{item.updated ? ' · 已补充字段' : ''}{item.error && <p className="mt-1 text-red-500">{item.error}</p>}</td><td className="p-2">{sources[item.source ?? ''] ?? '—'}</td></tr>)}</tbody></table></div>
    </div>}
    {snapshot && snapshot.recent.length > 0 && <details className="rounded-xl border border-gray-200 p-3">
      <summary className="cursor-pointer text-sm text-ink-600">全库共享查询记录（最近 20 组）</summary>
      <div className="mt-3 space-y-2 text-xs text-sand-600">{snapshot.recent.map((item) => <div key={`${item.sha1}:${item.size_bytes}`} className="break-all"><span>{new Date(item.checked_at).toLocaleString()} · {labels[item.status] ?? item.status} · {item.sha1} · {item.size_bytes} 字节</span>{item.error && <p className="text-red-500">{item.error}</p>}</div>)}</div>
    </details>}
  </section>
}
