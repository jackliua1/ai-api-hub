import { onBeforeUnmount, onMounted, ref } from 'vue'

/**
 * Interactions that count as "the user is still here". `scroll` is registered
 * on the capture phase because panels scrolling inside the page never bubble
 * up to the window.
 */
const windowEvents = ['mousemove', 'mousedown', 'keydown', 'wheel', 'touchstart'] as const
const captureEvents = ['scroll'] as const

/**
 * Flips `idle` to true after `timeoutMs` without any interaction, and back to
 * false on the first activity, restarting the countdown. High-frequency
 * pointer events are throttled so mousemove storms stay cheap.
 */
export function useIdle(timeoutMs = 120_000, throttleMs = 200) {
  const idle = ref(false)
  let timer: ReturnType<typeof setTimeout> | undefined
  let lastSeen = -Infinity

  function restart() {
    if (timer !== undefined) clearTimeout(timer)
    timer = setTimeout(() => { timer = undefined, idle.value = true }, timeoutMs)
  }

  function onActivity() {
    const now = Date.now()
    if (now - lastSeen < throttleMs) return
    lastSeen = now
    idle.value = false
    restart()
  }

  onMounted(() => {
    for (const event of windowEvents) window.addEventListener(event, onActivity, { passive: true })
    for (const event of captureEvents) window.addEventListener(event, onActivity, { passive: true, capture: true })
    restart()
  })
  onBeforeUnmount(() => {
    for (const event of windowEvents) window.removeEventListener(event, onActivity)
    for (const event of captureEvents) window.removeEventListener(event, onActivity, { capture: true })
    if (timer !== undefined) clearTimeout(timer)
  })

  return { idle }
}
