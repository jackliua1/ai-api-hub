import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { defaultThemeColor, themePresets, themeStorageKey, useThemeStore } from './theme'

function contrastRatio(first: string, second: string) {
  const luminance = (hex: string) => {
    const channels = [1, 3, 5].map(offset => {
      const value = Number.parseInt(hex.slice(offset, offset + 2), 16) / 255
      return value <= .04045 ? value / 12.92 : ((value + .055) / 1.055) ** 2.4
    })
    return channels[0]! * .2126 + channels[1]! * .7152 + channels[2]! * .0722
  }
  const light = luminance(first), dark = luminance(second)
  return (Math.max(light, dark) + .05) / (Math.min(light, dark) + .05)
}

beforeEach(() => {
  setActivePinia(createPinia())
  localStorage.clear()
  document.documentElement.removeAttribute('style')
})

describe('interface theme', () => {
  it('initializes the pine green default when no preference is saved', () => {
    const theme = useThemeStore()
    theme.initialize()

    expect(defaultThemeColor).toBe('#357463')
    expect(theme.primary).toBe(defaultThemeColor)
    expect(document.documentElement.style.getPropertyValue('--accent')).toBe(defaultThemeColor)
    expect(document.documentElement.style.getPropertyValue('--el-color-primary')).toBe(defaultThemeColor)
  })

  it('restores a valid saved color and falls back for invalid values', () => {
    localStorage.setItem(themeStorageKey, '#AbCdEf')
    const theme = useThemeStore()
    theme.initialize()
    expect(theme.primary).toBe('#abcdef')

    localStorage.setItem(themeStorageKey, 'blue')
    theme.initialize()
    expect(theme.primary).toBe(defaultThemeColor)
  })

  it('migrates the previous cyan default to pine green once', () => {
    localStorage.setItem('ai-api-hub-theme-color', '#22D3EE')
    const theme = useThemeStore()
    theme.initialize()

    expect(theme.primary).toBe(defaultThemeColor)
    expect(localStorage.getItem(themeStorageKey)).toBe(defaultThemeColor)

    theme.setColor('#22d3ee')
    theme.initialize()
    expect(theme.primary).toBe('#22d3ee')
  })

  it('preserves a custom legacy color and gives the new preference priority', () => {
    localStorage.setItem('ai-api-hub-theme-color', '#FB923C')
    const theme = useThemeStore()
    theme.initialize()
    expect(theme.primary).toBe('#fb923c')
    expect(localStorage.getItem(themeStorageKey)).toBe('#fb923c')

    theme.setColor('#4668ac')
    theme.initialize()
    expect(theme.primary).toBe('#4668ac')
  })

  it('applies and persists a valid color with a readable button contrast', () => {
    const theme = useThemeStore()

    expect(theme.setColor('#ffff00')).toBe(true)
    expect(theme.primary).toBe('#ffff00')
    expect(localStorage.getItem(themeStorageKey)).toBe('#ffff00')
    expect(document.documentElement.style.getPropertyValue('--accent')).toBe('#ffff00')
    expect(document.documentElement.style.getPropertyValue('--el-color-primary')).toBe('#ffff00')
    expect(document.documentElement.style.getPropertyValue('--accent-contrast')).toBe('#102030')

    theme.setColor('#fb923c')
    expect(document.documentElement.style.getPropertyValue('--accent-contrast')).toBe('#102030')
  })

  it('keeps selected surfaces pale without changing the neutral page background', () => {
    const theme = useThemeStore()
    const properties = ['--accent-surface', '--el-color-primary-light-7', '--el-color-primary-light-8', '--el-color-primary-light-9']

    for (const color of ['#357463', '#fb923c', '#ffffff', '#000000']) {
      theme.setColor(color)
      for (const property of properties) {
        const value = document.documentElement.style.getPropertyValue(property)
        expect(value).toMatch(/^#[\da-f]{6}$/)
        const channels = [1, 3, 5].map(offset => Number.parseInt(value.slice(offset, offset + 2), 16))
        expect(Math.min(...channels)).toBeGreaterThanOrEqual(160)
      }
      expect(document.documentElement.style.getPropertyValue('--page-bg')).toBe('')
      expect(document.documentElement.style.getPropertyValue('--sidebar-bg')).toBe('')
    }
  })

  it('keeps text readable on light surfaces and buttons in every control state', () => {
    const theme = useThemeStore()
    const style = document.documentElement.style

    for (const color of [...themePresets.map(preset => preset.value), '#ffff00', '#ffffff', '#000000', '#8e8e8e']) {
      theme.setColor(color)
      const text = style.getPropertyValue('--accent-soft')
      for (const background of ['#ffffff', '#f4f3ef', '#eae9e3', style.getPropertyValue('--accent-surface')]) {
        expect(contrastRatio(text, background)).toBeGreaterThanOrEqual(4.5)
      }
      const buttonText = style.getPropertyValue('--accent-contrast')
      for (const property of ['--accent', '--el-color-primary-light-3', '--el-color-primary-dark-2']) {
        expect(contrastRatio(buttonText, style.getPropertyValue(property))).toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it('rejects invalid colors without changing the current preference', () => {
    const theme = useThemeStore()
    theme.initialize()

    expect(theme.setColor('not-a-color')).toBe(false)
    expect(theme.primary).toBe(defaultThemeColor)
    expect(localStorage.getItem(themeStorageKey)).toBeNull()
  })

  it('resets the saved preference to the default color', () => {
    const theme = useThemeStore()
    theme.setColor('#123456')
    theme.reset()

    expect(theme.primary).toBe(defaultThemeColor)
    expect(localStorage.getItem(themeStorageKey)).toBe(defaultThemeColor)
  })
})
