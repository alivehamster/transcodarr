<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { ring } from 'ldrs'
import { FitAddon } from '@xterm/addon-fit'
import { Terminal } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css'

import LibraryModal from '../components/LibraryModal.vue'
import SkiplistModal from '../components/Skiplist/SkiplistModal.vue'

interface Library {
  id: number
  name: string
  cron: string
  lastRun: string | undefined
  nextRun: string | undefined
}

const libraries = ref<Library[]>([])
const showModal = ref(false)
const editingId = ref<number | undefined>(undefined)
const showSkiplistModal = ref(false)
const skiplistLibraryId = ref<number | undefined>(undefined)

const term = new Terminal({
  disableStdin: true, // Prevents internal input handling
  convertEol: true,
  cursorBlink: false,
  cursorStyle: 'underline',
  cursorInactiveStyle: 'none',
})
const fitAddon = new FitAddon()
const terminalContainer = ref<HTMLElement | null>(null)
const jobInProgress = ref(0)
let terminalResizeObserver: ResizeObserver | undefined

const dateTimeFormatter = new Intl.DateTimeFormat(undefined, {
  dateStyle: 'medium',
  timeStyle: 'short',
})

async function fetchLibraries() {
  try {
    const response = await fetch('/api/libraries/list')
    libraries.value = (await response.json()) ?? []
  } catch (error) {
    console.error('Error fetching libraries:', error)
  }
}

let ws: WebSocket | null = null
let reconnectTimer: ReturnType<typeof setTimeout> | undefined
let isUnmounted = false

function connectWebSocket() {
  if (isUnmounted) return

  const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
  ws = new WebSocket(`${protocol}//${location.host}/api/jobs/running`)

  ws.onmessage = (event) => {
    try {
      const data = JSON.parse(event.data) as { type: string; job?: number; terminal?: string }
      if (data.type === 'terminal' && typeof data.terminal === 'string') {
        const bytes = Uint8Array.from(atob(data.terminal), (character) => character.charCodeAt(0))
        term.write(bytes)
      }
      if (data.type === 'job' && typeof data.job === 'number') {
        if (jobInProgress.value !== data.job) {
          term.clear()
          jobInProgress.value = data.job
          fetchLibraries()
        }
      }
    } catch (error) {
      console.error('Invalid job state event:', error)
    }
  }

  ws.onclose = () => {
    if (!isUnmounted) {
      reconnectTimer = setTimeout(connectWebSocket, 10000)
    }
  }
}

onMounted(() => {
  ring.register()
  fetchLibraries()
  if (terminalContainer.value) {
    term.loadAddon(fitAddon)
    term.open(terminalContainer.value)
    fitAddon.fit()
    terminalResizeObserver = new ResizeObserver(() => fitAddon.fit())
    terminalResizeObserver.observe(terminalContainer.value)
  }
  term.write('\x1b[?25l');

  connectWebSocket()
})

onUnmounted(() => {
  isUnmounted = true
  if (reconnectTimer !== undefined) clearTimeout(reconnectTimer)
  ws?.close()
  terminalResizeObserver?.disconnect()
  term.dispose()
})

function openCreate() {
  editingId.value = undefined
  showModal.value = true
}

function openEdit(id: number) {
  editingId.value = id
  showModal.value = true
}

function openSkiplist(id: number) {
  skiplistLibraryId.value = id
  showSkiplistModal.value = true
}

async function deleteLibrary(id: number) {
  try {
    await fetch(`/api/libraries/delete/${id}`, {
      method: 'DELETE',
    })
    libraries.value = libraries.value.filter((l) => l.id !== id)
  } catch (error) {
    console.error('Error deleting library:', error)
  }
}

async function startScan(id: number) {
  try {
    await fetch(`/api/jobs/run/${id}`, {
      method: 'POST',
    })
  } catch (error) {
    console.error('Error starting scan for library:', error)
  }
}

function onSaved() {
  showModal.value = false
  fetchLibraries()
}

function formatDate(dateString: string | undefined) {
  if (!dateString) return ''
  const date = new Date(dateString)
  if (Number.isNaN(date.getTime())) return dateString
  return dateTimeFormatter.format(date)
}

function getLibName(id: number) {
  const lib = libraries.value?.find((l) => l.id === id)
  return lib ? lib.name : 'unknown library'
}
</script>

<template>
  <div class="p-6">
    <div class="mb-2 flex items-center justify-between">
      <h1 class="text-2xl font-semibold">Libraries</h1>
      <button
        class="flex items-center gap-1 rounded-lg bg-blue-600 px-3 py-2 text-sm text-white hover:bg-blue-700 cursor-pointer"
        @click="openCreate"
      >
        <span class="text-lg leading-none">+</span> Add Library
      </button>
    </div>

    <div v-show="jobInProgress !== 0" class="flex flex-col mb-4 bg-gray-300 p-4 rounded-lg">
      <h2 class="text-lg">Job in Progress:</h2>
      <span class="flex items-center gap-2">
        <l-ring size="12" stroke="2" bg-opacity="0" speed="2" color="black"></l-ring>
        <p>{{ getLibName(jobInProgress) }}</p>
      </span>
      <details>
        <summary class="text-sm text-gray-700 cursor-pointer">Log</summary>
        <div ref="terminalContainer" class="h-80 overflow-hidden"></div>
      </details>
    </div>

    <div v-if="libraries === null || libraries.length === 0" class="text-gray-500">
      No libraries found.
    </div>
    <div v-else class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
      <div
        v-for="lib in libraries"
        :key="lib.id"
        class="rounded-xl border border-gray-200 bg-white p-4 shadow-sm"
      >
        <h2 class="text-lg font-medium">{{ lib.name }}</h2>
        <p class="mt-1 text-sm text-gray-500">Schedule: {{ lib.cron }}</p>
        <p v-if="lib.lastRun" class="mt-1 text-sm text-gray-500">
          Last run: <time :datetime="lib.lastRun">{{ formatDate(lib.lastRun) }}</time>
        </p>
        <p v-if="lib.nextRun" class="mt-1 text-sm text-gray-500">
          Next run: <time :datetime="lib.nextRun">{{ formatDate(lib.nextRun) }}</time>
        </p>
        <div class="mt-3 flex gap-2">
          <button
            class="rounded-lg border border-gray-300 px-3 py-1 text-sm hover:bg-gray-100 cursor-pointer"
            @click="openEdit(lib.id)"
          >
            Edit
          </button>
          <button
            class="rounded-lg border border-gray-300 px-3 py-1 text-sm hover:bg-gray-100 cursor-pointer"
            @click="openSkiplist(lib.id)"
          >
            Skip List
          </button>
          <button
            class="rounded-lg border border-red-300 px-3 py-1 text-sm text-red-600 hover:bg-red-50 cursor-pointer"
            @click="deleteLibrary(lib.id)"
          >
            Delete
          </button>
          <button
            class="rounded-lg border border-green-300 px-3 py-1 text-sm text-green-600 hover:bg-green-50 cursor-pointer"
            @click="startScan(lib.id)"
          >
            Run
          </button>
        </div>
      </div>
    </div>
  </div>

  <LibraryModal v-if="showModal" :id="editingId" @cancel="showModal = false" @saved="onSaved" />

  <SkiplistModal
    v-if="showSkiplistModal && skiplistLibraryId !== undefined"
    :id="skiplistLibraryId"
    @close="showSkiplistModal = false"
  />
</template>
