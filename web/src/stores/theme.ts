import { defineStore } from 'pinia'
import { ref } from 'vue'

export const themeStorageKey = 'ai-api-hub-theme-color-v2'
export const defaultThemeColor = '#357463'
export const themePresets = [
  { name: '松绿', value: '#357463' },
  { name: '蓝色', value: '#4668ac' },
  { name: '紫色', value: '#7954a1' },
  { name: '青色', value: '#267b83' },
  { name: '橙色', value: '#a9632d' },
  { name: '玫红', value: '#a94f6b' },
]

export function isThemeColor(value: unknown): value is string {
  return typeof value === 'string' && /^#[\da-f]{6}$/i.test(value)
}

function hexToRgb(color: string) {
  return {
    r: Number.parseInt(color.slice(1, 3), 16),
    g: Number.parseInt(color.slice(3, 5), 16),
    b: Number.parseInt(color.slice(5, 7), 16),
  }
}

function mix(color: string, target: string, amount: number) {
  const sourceRgb = hexToRgb(color), targetRgb = hexToRgb(target)
  const channel = (source: number, targetValue: number) => Math.round(source + (targetValue - source) * amount).toString(16).padStart(2, '0')
  return `#${channel(sourceRgb.r, targetRgb.r)}${channel(sourceRgb.g, targetRgb.g)}${channel(sourceRgb.b, targetRgb.b)}`
}

function luminance(color: string) {
  const { r, g, b } = hexToRgb(color)
  const channel = (value: number) => {
    const normalized = value / 255
    return normalized <= .04045 ? normalized / 12.92 : ((normalized + .055) / 1.055) ** 2.4
  }
  return .2126 * channel(r) + .7152 * channel(g) + .0722 * channel(b)
}

function contrastRatio(color: string, background: string) {
  const first = luminance(color), second = luminance(background)
  return (Math.max(first, second) + .05) / (Math.min(first, second) + .05)
}

function contrastColor(color: string) {
  return contrastRatio(color, '#102030') >= contrastRatio(color, '#ffffff') ? '#102030' : '#ffffff'
}

function readableAccent(color: string, surface: string) {
  for (let step = 0; step <= 20; step++) {
    const candidate = mix(color, '#29332f', step / 20)
    if (['#eae9e3', surface].every(background => contrastRatio(candidate, background) >= 4.5)) return candidate
  }
  return '#29332f'
}

function readStoredColor() {
  try {
    const value = localStorage.getItem(themeStorageKey)
    if (value !== null) return isThemeColor(value) ? value.toLowerCase() : defaultThemeColor
    const legacy = localStorage.getItem('ai-api-hub-theme-color')
    const color = isThemeColor(legacy) && legacy.toLowerCase() !== '#22d3ee' ? legacy.toLowerCase() : defaultThemeColor
    if (legacy !== null) localStorage.setItem(themeStorageKey, color)
    return color
  } catch {
    return defaultThemeColor
  }
}

function applyColor(color: string) {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  const { r, g, b } = hexToRgb(color)
  const surface = mix(color, '#f4f3ef', .9)
  const foreground = contrastColor(color)
  const contrastTarget = foreground === '#ffffff' ? '#29332f' : '#ffffff'
  root.style.setProperty('--accent', color)
  root.style.setProperty('--accent-rgb', `${r}, ${g}, ${b}`)
  root.style.setProperty('--accent-soft', readableAccent(color, surface))
  root.style.setProperty('--accent-surface', surface)
  root.style.setProperty('--accent-border', mix(color, '#f4f3ef', .6))
  root.style.setProperty('--accent-contrast', foreground)
  root.style.setProperty('--el-color-primary', color)
  root.style.setProperty('--el-color-primary-light-3', mix(color, contrastTarget, .15))
  root.style.setProperty('--el-color-primary-light-5', mix(color, '#f4f3ef', .5))
  root.style.setProperty('--el-color-primary-light-7', mix(color, '#f4f3ef', .7))
  root.style.setProperty('--el-color-primary-light-8', mix(color, '#f4f3ef', .82))
  root.style.setProperty('--el-color-primary-light-9', surface)
  root.style.setProperty('--el-color-primary-dark-2', mix(color, contrastTarget, .25))
}

export const useThemeStore = defineStore('theme', () => {
  const primary = ref(defaultThemeColor)

  function initialize() {
    primary.value = readStoredColor()
    applyColor(primary.value)
  }

  function setColor(value: string) {
    if (!isThemeColor(value)) return false
    const color = value.toLowerCase()
    primary.value = color
    applyColor(color)
    try { localStorage.setItem(themeStorageKey, color) } catch { /* local storage may be unavailable */ }
    return true
  }

  function reset() {
    setColor(defaultThemeColor)
  }

  return { primary, initialize, setColor, reset }
})
