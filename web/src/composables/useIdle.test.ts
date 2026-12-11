import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent, type Ref } from 'vue'
import { useIdle } from './useIdle'

function mountIdle(timeoutMs = 1000) {
  let idle!: Ref<boolean>
  const wrapper = mount(defineComponent({
    setup() { idle = useIdle(timeoutMs).idle; return () => null },
  }))
  return { wrapper, idle }
}

const act = (event: string) => window.dispatchEvent(new Event(event))

describe('useIdle', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('goes idle exactly after the quiet period', () => {
    const { idle } = mountIdle(1000)
    expect(idle.value).toBe(false)
    vi.advanceTimersByTime(999)
    expect(idle.value).toBe(false)
    vi.advanceTimersByTime(1)
    expect(idle.value).toBe(true)
  })

  it('restarts the countdown on activity', () => {
    const { idle } = mountIdle(1000)
    vi.advanceTimersByTime(600)
    act('mousemove')
    vi.advanceTimersByTime(999)
    expect(idle.value).toBe(false)
    vi.advanceTimersByTime(1)
    expect(idle.value).toBe(true)
  })

  it('wakes immediately and restarts after going idle', () => {
    const { idle } = mountIdle(1000)
    vi.advanceTimersByTime(1000)
    expect(idle.value).toBe(true)
    act('keydown')
    expect(idle.value).toBe(false)
    vi.advanceTimersByTime(999)
    expect(idle.value).toBe(false)
    vi.advanceTimersByTime(1)
    expect(idle.value).toBe(true)
  })

  it('counts inner scrolling as activity', () => {
    const { idle } = mountIdle(1000)
    vi.advanceTimersByTime(600)
    act('scroll')
    vi.advanceTimersByTime(999)
    expect(idle.value).toBe(false)
    vi.advanceTimersByTime(1)
    expect(idle.value).toBe(true)
  })

  it('ignores activity bursts inside the throttle window', () => {
    const { idle } = mountIdle(1000)
    vi.advanceTimersByTime(600)
    act('mousemove')
    vi.advanceTimersByTime(150)
    act('mousemove')
    vi.advanceTimersByTime(850)
    expect(idle.value).toBe(true)
  })

  it('stops tracking after unmount', () => {
    const { wrapper, idle } = mountIdle(1000)
    wrapper.unmount()
    vi.advanceTimersByTime(5000)
    expect(idle.value).toBe(false)
  })
})
