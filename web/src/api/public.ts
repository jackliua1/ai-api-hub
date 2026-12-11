import { api, type Page } from './http'
import type { PublicAnnouncement, PublicPrice, PublicStatus } from './types'

export const publicApi = {
  prices() {
    return api.get<Page<PublicPrice>>('/api/prices')
  },
  status() {
    return api.get<PublicStatus>('/api/status')
  },
  announcements() {
    return api.get<Page<PublicAnnouncement>>('/api/announcements')
  },
}
