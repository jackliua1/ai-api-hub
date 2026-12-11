<script setup lang="ts">
import { computed } from 'vue'
import MarkdownIt from 'markdown-it'

const props = defineProps<{ content: string }>()

function safeMarkdownUrl(href: string): boolean {
  const value = href.trim()
  if (!value || /[\u0000-\u0020\u007f]/.test(value) || value.startsWith('\\')) return false
  const scheme = /^([a-z][a-z\d+.-]*):/i.exec(value)?.[1]?.toLowerCase()
  if (scheme) return ['http', 'https', 'mailto'].includes(scheme)
  return true
}

const markdown = new MarkdownIt({ html: false, linkify: true, breaks: false })
markdown.validateLink = safeMarkdownUrl
const defaultLinkRenderer = markdown.renderer.rules.link_open
markdown.renderer.rules.link_open = (tokens, index, options, env, renderer) => {
  const token = tokens[index]
  const href = String(token.attrGet('href') || '')
  if (/^(?:https?:)?\/\//i.test(href)) {
    token.attrSet('target', '_blank')
    token.attrSet('rel', 'noopener noreferrer nofollow')
  }
  return defaultLinkRenderer
    ? defaultLinkRenderer(tokens, index, options, env, renderer)
    : renderer.renderToken(tokens, index, options)
}

const rendered = computed(() => markdown.render(props.content || ''))
</script>

<template>
  <div class="safe-markdown" v-html="rendered" />
</template>

<style scoped>
.safe-markdown { color: var(--text-regular); font-size: 13px; line-height: 1.85; overflow-wrap: anywhere; }
.safe-markdown :deep(:first-child) { margin-top: 0; }
.safe-markdown :deep(:last-child) { margin-bottom: 0; }
.safe-markdown :deep(h1), .safe-markdown :deep(h2), .safe-markdown :deep(h3) { color: var(--text-primary); margin: 18px 0 8px; line-height: 1.4; }
.safe-markdown :deep(h1) { font-size: 19px; }
.safe-markdown :deep(h2) { font-size: 16px; }
.safe-markdown :deep(h3) { font-size: 14px; }
.safe-markdown :deep(p), .safe-markdown :deep(ul), .safe-markdown :deep(ol), .safe-markdown :deep(blockquote), .safe-markdown :deep(pre) { margin: 0 0 12px; }
.safe-markdown :deep(ul), .safe-markdown :deep(ol) { padding-left: 22px; }
.safe-markdown :deep(a) { color: var(--accent-soft); text-decoration: underline; text-underline-offset: 2px; }
.safe-markdown :deep(code) { padding: 2px 5px; border-radius: 4px; background: var(--surface-muted); font: 12px Consolas, monospace; }
.safe-markdown :deep(pre) { overflow-x: auto; padding: 12px 14px; border: 1px solid var(--line); border-radius: 7px; background: var(--surface-soft); }
.safe-markdown :deep(pre code) { padding: 0; background: transparent; }
.safe-markdown :deep(blockquote) { padding-left: 12px; border-left: 3px solid var(--accent-border); color: var(--muted); }
.safe-markdown :deep(table) { border-collapse: collapse; width: 100%; }
.safe-markdown :deep(th), .safe-markdown :deep(td) { border: 1px solid var(--line); padding: 6px 9px; text-align: left; }
</style>
