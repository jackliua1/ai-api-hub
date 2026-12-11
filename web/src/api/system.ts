import { api, type Page } from './http'
export interface Announcement { id: number; title: string; content: string; level: string; status: string; published_at: string | null; created_at: string }
export interface AnnouncementInput { title: string; content: string; level: string; status?: string }
export const systemApi = {
  announcements: () => api.get<Page<Announcement>>('/api/admin/announcements'),
  createAnnouncement: (value: AnnouncementInput) => api.post<Announcement>('/api/admin/announcements', { title: value.title, content: value.content, level: value.level }),
  updateAnnouncement: (id: number, value: AnnouncementInput) => api.put<Announcement>(`/api/admin/announcements/${id}`, value),
  deleteAnnouncement: (id: number) => api.delete(`/api/admin/announcements/${id}`),
  settings: () => api.get<Record<string, string>>('/api/admin/settings'),
  updateSettings: (value: Record<string, string>) => api.put<Record<string, string>>('/api/admin/settings', value),
}
