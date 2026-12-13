<template>
  <div class="min-h-screen bg-white text-gray-900 dark:bg-dark-950 dark:text-gray-100">
    <header class="border-b border-gray-200 dark:border-dark-700">
      <div class="mx-auto flex max-w-6xl items-center justify-between gap-4 px-5 py-3">
        <RouterLink to="/home" class="flex min-w-0 items-center gap-3 font-semibold">
          <img :src="app.siteLogo || '/logo.svg'" alt="" width="32" height="32" class="h-8 w-8 object-contain" />
          <span class="break-words">{{ app.siteName }}</span>
        </RouterLink>
        <RouterLink to="/keys" class="btn btn-secondary">{{ zh ? '我的密钥' : 'My API keys' }}</RouterLink>
      </div>
    </header>
    <main class="mx-auto grid max-w-6xl gap-8 px-5 py-8 lg:grid-cols-[15rem_minmax(0,1fr)] lg:gap-14">
      <aside>
        <h1 class="text-xl font-semibold">{{ zh ? 'API 接入文档' : 'API reference' }}</h1>
        <label for="docs-search" class="mt-6 block text-sm font-medium">{{ zh ? '搜索文档' : 'Search articles' }}</label>
        <input id="docs-search" v-model="query" type="search" class="input mt-2 w-full" />
        <nav :aria-label="zh ? '文章目录' : 'Articles'" class="mt-4 grid grid-cols-2 gap-1 lg:grid-cols-1">
          <RouterLink v-for="item in matches" :key="item.id" :to="`/docs/${item.id}`"
            :aria-current="item.id === article?.id ? 'page' : undefined"
            class="flex min-h-11 items-center border-l-2 px-3 text-sm"
            :class="item.id === article?.id ? 'border-primary-600 bg-primary-50 font-semibold text-primary-800 dark:bg-dark-800 dark:text-primary-300' : 'border-transparent hover:bg-gray-50 dark:hover:bg-dark-800'">
            {{ item.title }}
          </RouterLink>
        </nav>
        <p v-if="!matches.length" role="status" class="mt-3 text-sm">{{ zh ? '没有匹配的文章' : 'No matching articles' }}</p>
      </aside>
      <article v-if="article" class="min-w-0 max-w-3xl">
        <div class="flex items-center justify-between gap-3 border-b border-gray-200 pb-4 dark:border-dark-700">
          <h2 ref="heading" tabindex="-1" class="text-3xl font-semibold">{{ article.title }}</h2>
          <button type="button" class="btn btn-ghost h-11 w-11 shrink-0" :aria-label="shareLabel" :title="shareLabel" @click="copyLink">
            <Icon name="link" aria-hidden="true" />
          </button>
        </div>
        <p class="mt-5 leading-7">{{ article.lead }}</p>
        <p v-if="article.endpoint" class="mt-5 break-words font-mono text-sm"><strong class="mr-2 text-emerald-700 dark:text-emerald-400">POST</strong>{{ article.endpoint }}</p>
        <section v-for="block in article.sections" :key="block.title" class="mt-6">
          <h3 class="text-base font-semibold">{{ block.title }}</h3>
          <p class="mt-1 leading-7 text-gray-700 dark:text-gray-300">{{ block.text }}</p>
        </section>
        <section v-if="article.example" class="mt-7">
          <div class="flex items-center justify-between border-b border-gray-200 dark:border-dark-700">
            <h3 class="font-semibold">cURL</h3>
            <button type="button" class="btn btn-ghost h-11 w-11" :title="copyLabel" :aria-label="copyLabel" @click="copyToClipboard(article.example)">
              <Icon name="copy" aria-hidden="true"/>
            </button>
          </div>
          <pre class="overflow-x-auto bg-gray-50 p-4 text-sm leading-6 dark:bg-dark-900" tabindex="0"><code>{{ article.example }}</code></pre>
        </section>
      </article>
      <section v-else>
        <h2 class="text-2xl font-semibold">{{ zh ? '文章不存在' : 'Article not found' }}</h2>
        <RouterLink to="/docs" class="mt-4 inline-flex text-primary-700 underline dark:text-primary-300">{{ zh ? '返回文档目录' : 'Return to the reference' }}</RouterLink>
      </section>
    </main>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import { useClipboard } from '@/composables/useClipboard'
import { useAppStore } from '@/stores/app'
import { gatewayArticles } from './gatewayDocs'

const app = useAppStore()
const route = useRoute()
const { locale } = useI18n()
const { copyToClipboard } = useClipboard()
const zh = computed(() => locale.value.startsWith('zh'))
const articles = computed(() => gatewayArticles(zh.value, window.location.origin))
const article = computed(() => articles.value.find(a => a.id === (route.params.article || 'responses')))
const query = ref('')
const heading = ref<HTMLElement>()
const matches = computed(() => {
  const needle = query.value.trim().toLowerCase()
  return articles.value.filter(a => [a.id, a.title, a.lead, a.endpoint, ...a.sections.map(s => `${s.title} ${s.text}`)].join(' ').toLowerCase().includes(needle))
})
const copyLabel = computed(() => zh.value ? '复制示例' : 'Copy example')
const shareLabel = computed(() => zh.value ? '复制文章链接' : 'Copy article link')
const copyLink = () => article.value && copyToClipboard(new URL(`/docs/${article.value.id}`, window.location.origin).href)
watch(() => route.params.article, async () => { await nextTick(); heading.value?.focus({ preventScroll: true }) })
</script>
