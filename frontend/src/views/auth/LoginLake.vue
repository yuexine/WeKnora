<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { createLakeRenderer, lakeSize } from './loginLakeMotion'

const surface = ref<HTMLCanvasElement>()
const reduceMotion = window.matchMedia('(prefers-reduced-motion: reduce)')
const still = ref(reduceMotion.matches)
let dispose: (() => void) | undefined

onMounted(() => {
  const canvas = surface.value
  const ctx = canvas?.getContext('2d')
  if (!canvas || !ctx || typeof IntersectionObserver === 'undefined') {
    still.value = true
    return
  }

  let render: ReturnType<typeof createLakeRenderer> | undefined
  let frame = 0
  let previous = 0
  let seconds = 0
  let visible = false

  const tick = (now: number) => {
    const delta = now - previous
    if (!previous || delta >= 1000 / 30 - 1) {
      // Resume from the same position after a tab switch or a long frame.
      if (previous) seconds += Math.min(delta, 100) / 1000
      previous = now
      render ??= createLakeRenderer(ctx)
      render(seconds)
    }
    frame = requestAnimationFrame(tick)
  }

  function sync() {
    still.value = reduceMotion.matches
    cancelAnimationFrame(frame)
    previous = 0
    if (still.value || !visible || document.hidden) return
    frame = requestAnimationFrame(tick)
  }

  const observer = new IntersectionObserver(([entry]) => {
    visible = entry.isIntersecting && entry.intersectionRect.height > 0
    sync()
  })
  observer.observe(canvas)
  reduceMotion.addEventListener('change', sync)
  document.addEventListener('visibilitychange', sync)
  dispose = () => {
    cancelAnimationFrame(frame)
    observer.disconnect()
    reduceMotion.removeEventListener('change', sync)
    document.removeEventListener('visibilitychange', sync)
  }
})

onUnmounted(() => dispose?.())
</script>

<template>
  <div class="lake-scene" aria-hidden="true">
    <div class="lake-art" :class="{ still }">
      <canvas ref="surface" :width="lakeSize" :height="lakeSize"></canvas>
    </div>
  </div>
</template>

<style scoped>
.lake-scene {
  --lake-position: 53% 50%;
  position: relative;
  pointer-events: none;
}

.lake-art {
  position: absolute;
  inset: 0;
  background: #eef7f2 url('@/assets/img/login-water.webp') var(--lake-position) / cover no-repeat;
}

/* Crop the transparent animation and the shoreline in the same coordinate system. */
canvas {
  display: block;
  width: 100%;
  height: 100%;
  object-fit: cover;
  object-position: var(--lake-position);
}

.still { background-image: url('@/assets/img/login-lake.webp'); }
.still canvas { visibility: hidden; }

/* Keep the entire course in view on portrait tablets and wide displays. */
@media (min-width: 861px) and (max-aspect-ratio: 1/1) {
  .lake-scene { --lake-position: 62% 50%; }
}

@media (min-aspect-ratio: 3/1) {
  .lake-scene {
    --lake-position: 53% 64%;
    mask-image: linear-gradient(transparent, black 40%);
  }
}

@media (max-width: 860px) {
  .lake-scene {
    --lake-position: 54% 63%;
    grid-row: 3;
    container: lake / size;
    mask-image: linear-gradient(transparent, black 45%);
  }
  @container lake (max-height: 128px) or (min-aspect-ratio: 3/1) {
    .lake-art { display: none; }
  }
}

@media (prefers-reduced-motion: no-preference) {
  .lake-scene { animation: lake-in var(--app-motion-slow) ease-out; }
}

@keyframes lake-in {
  from { opacity: 0; }
}
</style>
