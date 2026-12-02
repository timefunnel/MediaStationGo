import { api } from './client'

export interface SharedMediaInfoItem {
  media_id: string
  title: string
  status: string
  source?: string
  updated: boolean
  error?: string
}

export interface SharedMediaInfoReport {
  selected: number
  requests: number
  hashes: number
  cache_hits: number
  updated: number
  items: SharedMediaInfoItem[]
}

export interface SharedMediaInfoSnapshot {
  eligible: number
  missing_hash: number
  counts: Record<string, number>
  recent: { sha1: string; size_bytes: number; status: string; error?: string; checked_at: string }[]
}

const base = '/admin/shared-media-info'
export const sharedMediaInfoAPI = {
  snapshot: (libraryID: string) => api.get<SharedMediaInfoSnapshot>(base, { params: { library_id: libraryID } }).then((r) => r.data),
  fill: (libraryID: string, limit: number) => api.post<SharedMediaInfoReport>(`${base}/fill`, { library_id: libraryID, limit }, { timeout: 120_000 }).then((r) => r.data),
}
