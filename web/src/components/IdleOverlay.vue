<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useIdle } from '@/composables/useIdle'

/**
 * Full-screen "brainwave" screensaver: canvas particles drift and link up
 * like a neural net while signal pulses hop between nodes, behind a breathing
 * hub with the live clock. Appears after `timeoutMs` of inactivity and
 * dissolves on the first input. Purely visual — pointer-events are disabled
 * so nothing underneath can be disturbed, and the animation only runs while
 * visible. Particle colors follow the theme accent the user picked.
 */
const props = withDefaults(defineProps<{ timeoutMs?: number }>(), { timeoutMs: 120_000 })

const { idle } = useIdle(props.timeoutMs)
const canvasRef = ref<HTMLCanvasElement | null>(null)
const clock = ref('')
const dateLabel = ref('')

interface Node { x: number, y: number, vx: number, vy: number, r: number }
interface Pulse { from: Node, to: Node, progress: number, hops: number }

const linkDistance = 130
let frame = 0
let clockTimer: ReturnType<typeof setInterval> | undefined
let accent: [number, number, number] = [53, 116, 99]
let view = { width: 0, height: 0 }
let nodes: Node[] = []
let pulses: Pulse[] = []
let lastTick = 0
let spawnDelay = 0

const formatClock = () => new Date().toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })
const formatDate = () => new Date().toLocaleDateString('zh-CN', { month: 'long', day: 'numeric', weekday: 'long' })

function readAccent() {
  const raw = getComputedStyle(document.documentElement).getPropertyValue('--accent-rgb')
  const parts = raw.split(',').map(part => Number.parseInt(part.trim(), 10))
  if (parts.length === 3 && parts.every(part => !Number.isNaN(part) && part >= 0 && part <= 255)) accent = parts as [number, number, number]
}

function sizeCanvas(canvas: HTMLCanvasElement) {
  const ratio = Math.min(window.devicePixelRatio || 1, 2)
  view = { width: canvas.clientWidth, height: canvas.clientHeight }
  canvas.width = Math.round(view.width * ratio)
  canvas.height = Math.round(view.height * ratio)
  canvas.getContext('2d')?.setTransform(ratio, 0, 0, ratio, 0, 0)
}

function seedNodes() {
  const count = Math.round(Math.min(110, Math.max(36, (view.width * view.height) / 16000)))
  nodes = Array.from({ length: count }, () => ({
    x: Math.random() * view.width,
    y: Math.random() * view.height,
    vx: (Math.random() - .5) * .45,
    vy: (Math.random() - .5) * .45,
    r: 1.4 + Math.random() * 1.2,
  }))
  pulses = []
}

const distance = (a: Node, b: Node) => Math.hypot(a.x - b.x, a.y - b.y)

function neighborOf(node: Node, exclude?: Node) {
  const near = nodes.filter(other => other !== node && other !== exclude && distance(node, other) < linkDistance)
  const pool = near.length > 0 ? near : nodes
  return pool[Math.floor(Math.random() * pool.length)]
}

function spawnPulse() {
  const from = nodes[Math.floor(Math.random() * nodes.length)]
  pulses.push({ from, to: neighborOf(from), progress: 0, hops: 2 + Math.floor(Math.random() * 3) })
}

function draw(tick: number) {
  const ctx = canvasRef.value?.getContext('2d')
  if (!ctx) return
  const [r, g, b] = accent
  const elapsed = lastTick ? tick - lastTick : 16.67
  const dt = Math.min(3, Math.max(.25, elapsed / 16.67))
  lastTick = tick
  ctx.clearRect(0, 0, view.width, view.height)

  for (const node of nodes) {
    node.x += node.vx * dt
    node.y += node.vy * dt
    if (node.x < -20) node.x = view.width + 20
    else if (node.x > view.width + 20) node.x = -20
    if (node.y < -20) node.y = view.height + 20
    else if (node.y > view.height + 20) node.y = -20
  }

  ctx.lineWidth = 1
  for (let i = 0; i < nodes.length; i++) {
    for (let j = i + 1; j < nodes.length; j++) {
      const a = nodes[i], b = nodes[j]
      const d = distance(a, b)
      if (d >= linkDistance) continue
      ctx.strokeStyle = `rgba(${r}, ${g}, ${b}, ${((1 - d / linkDistance) * .32).toFixed(3)})`
      ctx.beginPath()
      ctx.moveTo(a.x, a.y)
      ctx.lineTo(b.x, b.y)
      ctx.stroke()
    }
  }

  ctx.fillStyle = `rgba(${r}, ${g}, ${b}, .85)`
  for (const node of nodes) {
    ctx.beginPath()
    ctx.arc(node.x, node.y, node.r, 0, Math.PI * 2)
    ctx.fill()
  }

  spawnDelay -= elapsed
  if (pulses.length < 4 && spawnDelay <= 0) {
    spawnPulse()
    spawnDelay = 400 + Math.random() * 800
  }
  const dead: Pulse[] = []
  for (const pulse of pulses) {
    pulse.progress += .02 * dt
    if (pulse.progress >= 1) {
      const previous = pulse.from
      pulse.from = pulse.to
      pulse.to = neighborOf(pulse.from, previous)
      pulse.progress = 0
      pulse.hops -= 1
    }
    if (pulse.hops <= 0) { dead.push(pulse); continue }
    const x = pulse.from.x + (pulse.to.x - pulse.from.x) * pulse.progress
    const y = pulse.from.y + (pulse.to.y - pulse.from.y) * pulse.progress
    ctx.beginPath()
    ctx.fillStyle = `rgba(${r}, ${g}, ${b}, .28)`
    ctx.arc(x, y, 7, 0, Math.PI * 2)
    ctx.fill()
    ctx.beginPath()
    ctx.fillStyle = 'rgba(255, 255, 255, .92)'
    ctx.arc(x, y, 2, 0, Math.PI * 2)
    ctx.fill()
  }
  if (dead.length > 0) pulses = pulses.filter(pulse => !dead.includes(pulse))
}

function loop(tick: number) {
  draw(tick)
  if (frame) frame = requestAnimationFrame(loop)
}

function enter() {
  const canvas = canvasRef.value
  if (!canvas) return
  readAccent()
  sizeCanvas(canvas)
  seedNodes()
  clock.value = formatClock()
  dateLabel.value = formatDate()
  lastTick = 0
  clockTimer = setInterval(() => { clock.value = formatClock() }, 1000)
  if (window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) draw(0)
  else frame = requestAnimationFrame(loop)
}

function leave() {
  if (frame) cancelAnimationFrame(frame)
  frame = 0
  if (clockTimer !== undefined) { clearInterval(clockTimer); clockTimer = undefined }
  pulses = []
}

function onResize() {
  if (!idle.value || !canvasRef.value) return
  sizeCanvas(canvasRef.value)
  seedNodes()
}

// flush: 'post' so the v-if canvas exists before the first frame is drawn.
watch(idle, active => { if (active) enter(); else leave() }, { flush: 'post' })
onMounted(() => window.addEventListener('resize', onResize))
onBeforeUnmount(() => { window.removeEventListener('resize', onResize); leave() })
</script>

<template>
  <Teleport to="body">
    <Transition name="idle-fade">
      <div v-if="idle" class="idle-overlay" aria-hidden="true">
        <canvas ref="canvasRef" class="idle-canvas" />
        <div class="idle-core">
          <div class="idle-emblem">A<span>H</span></div>
          <time class="idle-clock">{{ clock }}</time>
          <div class="idle-date">{{ dateLabel }}</div>
          <div class="idle-hint">移动鼠标继续操作</div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.idle-overlay {
  position: fixed; inset: 0; z-index: 3000;
  display: flex; align-items: center; justify-content: center;
  background: radial-gradient(ellipse 60% 45% at 50% 42%, rgba(var(--accent-rgb), .16), transparent 70%), rgba(13, 18, 16, .96);
  backdrop-filter: blur(10px);
  pointer-events: none;
  overflow: hidden;
}
.idle-canvas { position: absolute; inset: 0; width: 100%; height: 100% }
.idle-core { position: relative; z-index: 1; display: flex; flex-direction: column; align-items: center; padding: 0 24px; text-align: center; }
.idle-emblem {
  width: 86px; height: 86px; margin-bottom: 26px;
  display: flex; align-items: center; justify-content: center;
  border: 1px solid rgba(var(--accent-rgb), .5); border-radius: 50%;
  font-size: 28px; font-weight: 800; letter-spacing: -1px; color: #f5f8f6;
  background: radial-gradient(circle, rgba(var(--accent-rgb), .32), rgba(var(--accent-rgb), .05) 72%);
  box-shadow: 0 0 55px rgba(var(--accent-rgb), .35);
  animation: idle-breath 5s ease-in-out infinite;
}
.idle-emblem span { color: color-mix(in srgb, rgb(var(--accent-rgb)) 55%, #ffffff) }
.idle-clock { font-size: 72px; font-weight: 300; line-height: 1; letter-spacing: 2px; color: #f5f8f6; font-variant-numeric: tabular-nums }
.idle-date { margin-top: 10px; font-size: 15px; letter-spacing: 4px; color: rgba(245, 248, 246, .5) }
.idle-hint { margin-top: 44px; font-size: 12px; letter-spacing: 5px; color: rgba(245, 248, 246, .38); animation: idle-hint-pulse 3.2s ease-in-out infinite }
@media (prefers-reduced-motion: reduce) {
  .idle-emblem, .idle-hint { animation: none }
}
.idle-fade-enter-active, .idle-fade-leave-active { transition: opacity .55s ease }
.idle-fade-enter-from, .idle-fade-leave-to { opacity: 0 }
@keyframes idle-breath { 0%, 100% { transform: scale(1) } 50% { transform: scale(1.05) } }
@keyframes idle-hint-pulse { 0%, 100% { opacity: .38 } 50% { opacity: .8 } }
</style>
